// Command transcript-sim runs a conversation through a session's agent loop
// and prints every emitted canvas event as JSON.
//
//	go run ./cmd/transcript-sim -script talk.txt [-fast]   # timed transcript file
//	go run ./cmd/transcript-sim -audio talk.wav [-lang en] # live Gradium STT (GRADIUM_API_KEY)
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/agent"
	"github.com/yoavschneider/discussion-canvas/server/internal/blob"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/config"
	"github.com/yoavschneider/discussion-canvas/server/internal/ids"
	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
	"github.com/yoavschneider/discussion-canvas/server/internal/research"
	"github.com/yoavschneider/discussion-canvas/server/internal/speech"
	"github.com/yoavschneider/discussion-canvas/server/internal/store"
	"github.com/yoavschneider/discussion-canvas/server/internal/svggen"
)

func main() {
	scriptPath := flag.String("script", "cmd/transcript-sim/testdata/dogs.txt", "Path to transcript script file")
	fast := flag.Bool("fast", false, "Skip real-time delays using a fake clock (-script only)")
	audio := flag.String("audio", "", "audio file (16-bit WAV) to transcribe live with Gradium; replaces -script")
	lang := flag.String("lang", "en", "STT language for -audio")
	flag.Parse()

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	opts := simOptions{Script: *scriptPath, Fast: *fast, Audio: *audio, Lang: *lang}
	if err := run(ctx, opts, os.Stdout, logger); err != nil {
		logger.Error("transcript-sim failed", "error", err)
		os.Exit(1)
	}
}

// simOptions selects the input: a timed transcript Script, or an Audio file
// transcribed live with Gradium (Fast applies to Script only).
type simOptions struct {
	Script string
	Fast   bool
	Audio  string
	Lang   string
}

func run(ctx context.Context, opts simOptions, out io.Writer, logger *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	fast := opts.Fast && opts.Audio == ""
	var lines []agent.ScriptLine
	if opts.Audio == "" {
		f, err := os.Open(opts.Script)
		if err != nil {
			return fmt.Errorf("open script %s: %w", opts.Script, err)
		}
		lines, err = agent.ParseScript(f)
		f.Close()
		if err != nil {
			return err
		}
	}

	var st store.Store
	if mongoURI := strings.TrimSpace(os.Getenv("MONGO_URI")); mongoURI != "" {
		dbName := strings.TrimSpace(os.Getenv("MONGO_DB"))
		if dbName == "" {
			dbName = "discussion_canvas"
		}
		ms, client, err := store.ConnectMongo(ctx, mongoURI, dbName)
		if err != nil {
			return fmt.Errorf("connect mongo: %w", err)
		}
		defer func() { _ = client.Disconnect(context.Background()) }()
		st = ms
		logger.Info("using MongoDB store", "db", dbName)
	} else {
		st = store.NewMem()
		logger.Info("MONGO_URI unset; using in-memory store")
	}

	var searcher research.Searcher
	if tavilyKey := strings.TrimSpace(os.Getenv("TAVILY_API_KEY")); tavilyKey != "" {
		searcher = &tavilyHTTP{
			apiKey: tavilyKey,
			client: &http.Client{Timeout: 15 * time.Second},
		}
		logger.Info("using Tavily searcher")
	} else {
		searcher = research.NewMock()
		logger.Info("TAVILY_API_KEY unset; using research.Mock")
	}

	var model agent.Model
	if geminiKey := strings.TrimSpace(os.Getenv("GEMINI_API_KEY")); geminiKey != "" {
		modelName := strings.TrimSpace(os.Getenv("AGENT_MODEL"))
		if modelName == "" {
			modelName = agent.DefaultModelName
		}
		gm, err := agent.NewGemini(ctx, agent.GeminiOptions{
			APIKey: geminiKey,
			Model:  modelName,
		})
		if err != nil {
			return err
		}
		model = gm
		logger.Info("using Gemini model", "model", modelName)
	} else {
		model = newOfflineScriptedModel()
		logger.Warn("GEMINI_API_KEY unset; using offline scripted model")
	}

	mgr := canvas.NewManager(st)
	eng, err := canvas.CreateSession(ctx, st, "Transcript Simulation", nil)
	if err != nil {
		return err
	}
	mgr.Register(eng)

	reg := mcp.NewRegistry()
	blobs, err := blob.New(cfg)
	if err != nil {
		return err
	}
	mcp.RegisterCanvasTools(reg, mcp.Deps{
		Engines:       mgr,
		Searcher:      searcher,
		SVGGenerator:  svggen.New(cfg),
		Blobs:         blobs,
		Assets:        st,
		MaxAssetBytes: cfg.AssetMaxBytes,
	})

	evCh, unsub, err := eng.Subscribe(ctx, 0)
	if err != nil {
		return err
	}
	printDone := make(chan struct{})
	go func() {
		defer close(printDone)
		enc := json.NewEncoder(out)
		for ev := range evCh {
			_ = enc.Encode(ev)
		}
	}()

	var clock agent.Clock = agent.RealClock()
	var fakeClock *agent.FakeClock
	if fast {
		fakeClock = agent.NewFakeClock(time.Time{})
		clock = fakeClock
	}

	loop := agent.NewLoop(ctx, eng, model, reg, agent.Config{
		Clock:  clock,
		Logger: logger,
	})

	if opts.Audio != "" {
		err := runAudio(ctx, cfg, loop, opts.Audio, opts.Lang)
		loop.Close()
		unsub()
		<-printDone
		return err
	}

	var elapsedMs int64
	for _, ln := range lines {
		if fast {
			rem := ln.Delay
			for rem > 0 {
				step := min(rem, 500*time.Millisecond)
				fakeClock.Advance(step)
				if err := loop.WaitIdle(ctx); err != nil {
					break
				}
				rem -= step
			}
		} else if ln.Delay > 0 {
			timer := time.NewTimer(ln.Delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				loop.Close()
				unsub()
				<-printDone
				return ctx.Err()
			case <-timer.C:
			}
		}

		elapsedMs += ln.Delay.Milliseconds()
		sp := ln.Speaker
		seg, err := eng.AppendTranscript(ctx, canvas.TranscriptSegment{
			ID:      ids.NewSegment(),
			Speaker: &sp,
			Text:    ln.Text,
			StartMs: elapsedMs,
			EndMs:   elapsedMs + 800,
			Final:   true,
		})
		if err != nil {
			loop.Close()
			unsub()
			<-printDone
			return err
		}
		loop.OnSegment(seg)
	}

	if fast {
		fakeClock.Advance(3 * time.Second)
		_ = loop.WaitIdle(ctx)
	} else {
		_ = loop.Flush(ctx)
	}

	loop.Close()
	unsub()
	<-printDone
	return nil
}

// runAudio feeds live Gradium transcription of an audio file into the loop
// (Avgustina's Listen + openStream flow) and flushes the last lines.
func runAudio(ctx context.Context, cfg config.Config, loop *agent.Loop, audio, lang string) error {
	stream, err := openStream(ctx, cfg, "", audio, 0, lang)
	if err != nil {
		return err
	}
	if err := loop.Listen(ctx, stream); err != nil {
		return err
	}
	if err := stream.Close(); err != nil {
		return fmt.Errorf("speech stream: %w", err)
	}
	return loop.Flush(ctx) // last lines don't wait for the debounce
}

func openStream(ctx context.Context, cfg config.Config, script, audio string, speed float64, lang string) (speech.Stream, error) {
	if script != "" {
		sc, err := speech.LoadScript(script)
		if err != nil {
			return nil, err
		}
		sc.Speed = speed
		return sc.Start(ctx, speech.StreamOptions{})
	}
	if cfg.GradiumAPIKey == "" {
		return nil, errors.New("-audio needs GRADIUM_API_KEY")
	}
	raw, err := os.ReadFile(audio)
	if err != nil {
		return nil, fmt.Errorf("read audio: %w", err)
	}
	pcm, err := speech.WAVToPCM(raw)
	if err != nil {
		return nil, err
	}
	g := &speech.Gradium{Client: &speech.Client{APIKey: cfg.GradiumAPIKey, URL: speech.DefaultURL}}
	stream, err := g.Start(ctx, speech.StreamOptions{Language: lang})
	if err != nil {
		return nil, err
	}
	go func() {
		for i := 0; i < len(pcm); i += speech.ChunkBytes {
			if err := stream.Write(pcm[i:min(i+speech.ChunkBytes, len(pcm))]); err != nil {
				slog.Error("send audio", "err", err)
				return
			}
		}
		_ = stream.Close() // pads, ends the stream; Listen returns when it closes
	}()
	return stream, nil
}

type tavilyHTTP struct {
	apiKey string
	client *http.Client
}

func (t *tavilyHTTP) Search(ctx context.Context, req research.SearchRequest) (research.SearchResult, error) {
	if err := req.Validate(); err != nil {
		return research.SearchResult{}, err
	}
	body, err := json.Marshal(req.ToTavily())
	if err != nil {
		return research.SearchResult{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.tavily.com/search", bytes.NewReader(body))
	if err != nil {
		return research.SearchResult{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+t.apiKey)

	resp, err := t.client.Do(httpReq)
	if err != nil {
		return research.SearchResult{}, fmt.Errorf("tavily request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized {
		return research.SearchResult{}, research.ErrUnauthorized
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return research.SearchResult{}, research.ErrRateLimited
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return research.SearchResult{}, fmt.Errorf("tavily unexpected status %d", resp.StatusCode)
	}

	var tr research.TavilyResponse
	if err := json.NewDecoder(resp.Body).Decode(&tr); err != nil {
		return research.SearchResult{}, fmt.Errorf("tavily decode: %w", err)
	}
	return research.FromTavily(tr, time.Now().UTC()), nil
}

var displayedVizRe = regexp.MustCompile(`(v_[A-Za-z0-9]+)\s+\[([a-z_]+)\]`)

// newOfflineScriptedModel provides a deterministic offline fallback when GEMINI_API_KEY is unset.
func newOfflineScriptedModel() *agent.Scripted {
	s := agent.NewScripted()
	s.SetFallback(func(_ context.Context, _ string, history []agent.Message) (agent.Response, error) {
		if len(history) == 0 {
			return agent.Response{}, nil
		}
		userTurn := history[0].Text
		last := history[len(history)-1]

		// Continuation inside a multi-step tool turn:
		if last.Role == agent.RoleTool && len(last.ToolResults) > 0 {
			tr := last.ToolResults[0]
			if tr.Error != "" {
				return agent.Response{}, nil
			}
			switch tr.Name {
			case "set_topic":
				var out struct {
					TopicID string `json:"topic_id"`
					Title   string `json:"title"`
				}
				_ = json.Unmarshal(tr.Output, &out)
				if strings.Contains(strings.ToLower(out.Title), "dog") {
					return agent.Response{
						ToolCalls: []agent.ToolCall{{
							ID:   "sim_res",
							Name: "research",
							Args: json.RawMessage(`{"query":"dog breed apartment low shedding","topic_id":"` + out.TopicID + `","max_results":4}`),
						}},
					}, nil
				}
				return agent.Response{}, nil
			case "research":
				var out struct {
					TopicID string `json:"topic_id"`
				}
				_ = json.Unmarshal(tr.Output, &out)
				return agent.Response{
					ToolCalls: []agent.ToolCall{{
						ID:   "sim_viz",
						Name: "create_viz",
						Args: json.RawMessage(`{
							"topic_id":"` + out.TopicID + `",
							"kind":"cards",
							"title":"Apartment-Friendly Dog Breeds",
							"sources":["https://www.akc.org/dog-breeds/french-bulldog/","https://en.wikipedia.org/wiki/Poodle"],
							"data":{"items":[
								{"id":"french-bulldog","title":"French Bulldog","attributes":[{"label":"Shedding","value":"Low"}]},
								{"id":"poodle","title":"Poodle","attributes":[{"label":"Shedding","value":"Low"}]}
							]}
						}`),
					}},
				}, nil
			default:
				return agent.Response{}, nil
			}
		}

		// First step of a turn: inspect new transcript lines.
		_, newSec, _ := strings.Cut(userTurn, "## New since your last turn")
		lowerNew := strings.ToLower(newSec)

		if strings.Contains(lowerNew, "back to") && strings.Contains(lowerNew, "breed") {
			if m := displayedVizRe.FindStringSubmatch(userTurn); m != nil {
				return agent.Response{
					ToolCalls: []agent.ToolCall{{
						ID:   "sim_focus",
						Name: "focus_viz",
						Args: json.RawMessage(`{"viz_id":"` + m[1] + `","highlight":["poodle","french-bulldog"]}`),
					}},
				}, nil
			}
		}
		if strings.Contains(lowerNew, "dog") && !strings.Contains(userTurn, "[cards]") {
			return agent.Response{
				ToolCalls: []agent.ToolCall{{
					ID:   "sim_topic",
					Name: "set_topic",
					Args: json.RawMessage(`{"title":"Apartment dog breeds","summary":"Comparing low-shedding breeds"}`),
				}},
			}, nil
		}
		if strings.Contains(lowerNew, "training") {
			return agent.Response{
				ToolCalls: []agent.ToolCall{{
					ID:   "sim_topic_2",
					Name: "set_topic",
					Args: json.RawMessage(`{"title":"Puppy training","summary":"Training classes and budget"}`),
				}},
			}, nil
		}
		return agent.Response{}, nil
	})
	return s
}
