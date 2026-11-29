// Command transcript-sim runs a conversation through a session's agent loop
// and prints every emitted canvas event as JSON.
//
//	go run ./cmd/transcript-sim -script talk.txt [-fast]   # timed transcript file
//	go run ./cmd/transcript-sim -audio talk.wav [-lang en] # live Gradium STT (GRADIUM_API_KEY)
//	go run ./cmd/transcript-sim -serve :8090               # browser test bench (see README.md)
//
// -audio streams at real-time pace like a microphone (-realtime=false to go
// as fast as Gradium allows), can write the transcript (-o talk.txt), and logs
// a session report (segments, stored vs partial events, reconnects) at the end.
package main

import (
	"bytes"
	"context"
	"encoding/json"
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
	"github.com/yoavschneider/discussion-canvas/server/internal/htmlgen"
	"github.com/yoavschneider/discussion-canvas/server/internal/ids"
	"github.com/yoavschneider/discussion-canvas/server/internal/infographic"
	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
	"github.com/yoavschneider/discussion-canvas/server/internal/research"
	"github.com/yoavschneider/discussion-canvas/server/internal/store"
	"github.com/yoavschneider/discussion-canvas/server/internal/svggen"
)

func main() {
	scriptPath := flag.String("script", "cmd/transcript-sim/testdata/dogs.txt", "Path to transcript script file")
	fast := flag.Bool("fast", false, "Skip real-time delays using a fake clock (-script only)")
	audio := flag.String("audio", "", "audio file (16-bit WAV) to transcribe live with Gradium; replaces -script")
	lang := flag.String("lang", "en", "STT language for -audio")
	realtime := flag.Bool("realtime", true, "With -audio, send audio at real-time pace like a microphone")
	transcriptOut := flag.String("o", "", "With -audio, also write the final transcript to this file")
	partials := flag.Bool("partials", false, "Also print partial (ephemeral) transcript events")
	serveAddr := flag.String("serve", "", "serve the browser test bench on this address (e.g. :8090) instead of running a script")
	flag.Parse()

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if *serveAddr != "" {
		if err := runServe(ctx, *serveAddr, logger); err != nil {
			logger.Error("transcript-sim serve failed", "error", err)
			os.Exit(1)
		}
		return
	}

	opts := simOptions{Script: *scriptPath, Fast: *fast, Audio: *audio, Lang: *lang,
		Realtime: *realtime, TranscriptOut: *transcriptOut, Partials: *partials}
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

	Realtime      bool   // -audio: pace like a microphone
	TranscriptOut string // -audio: write finals here
	Partials      bool   // also print ephemeral partial transcripts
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

	d, err := newDeps(ctx, cfg, logger)
	if err != nil {
		return err
	}
	defer d.close()
	st, mgr, reg, model := d.st, d.mgr, d.reg, d.model
	eng, err := canvas.CreateSession(ctx, st, "Transcript Simulation", nil)
	if err != nil {
		return err
	}
	mgr.Register(eng)

	evCh, unsub, err := eng.Subscribe(ctx, 0)
	if err != nil {
		return err
	}
	printDone := make(chan struct{})
	go func() {
		defer close(printDone)
		enc := json.NewEncoder(out)
		for ev := range evCh {
			simStats.observe(ev)
			if ev.Ephemeral && !opts.Partials {
				continue
			}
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
		QuietDuration:  time.Duration(cfg.AgentQuietMs) * time.Millisecond, // AGENT_* env, 0 = defaults
		MinWords:       cfg.AgentMinWords,
		MaxHold:        time.Duration(cfg.AgentMaxHoldMs) * time.Millisecond,
		LongSpeech:     time.Duration(cfg.AgentLongSpeechMs) * time.Millisecond,
		WaitForSpeaker: cfg.AgentWaitForSpeaker,
		Clock:          clock,
		Logger:         logger,
	})

	if opts.Audio != "" {
		err := runAudio(ctx, opts, loop, eng, logger)
		waitForDrawings(ctx, eng, logger)
		loop.Close()
		unsub()
		<-printDone
		simStats.report(logger, eng, st)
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
	waitForDrawings(ctx, eng, logger)

	loop.Close()
	unsub()
	<-printDone
	return nil
}

// waitForDrawings blocks until no visualization is still being generated in the
// background (generate_svg returns before the SVG is drawn), so the run's output and
// stats include the finished pictures.
func waitForDrawings(ctx context.Context, eng *canvas.Engine, logger *slog.Logger) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for logged := false; ; {
		pending := 0
		for _, v := range eng.Snapshot().Visualizations {
			if v.Pending() {
				pending++
			}
		}
		if pending == 0 {
			return
		}
		if !logged {
			logger.Info("waiting for background drawings", "pending", pending)
			logged = true
		}
		select {
		case <-ctx.Done():
			logger.Warn("gave up waiting for background drawings", "pending", pending)
			return
		case <-tick.C:
		}
	}
}

// simDeps is the wiring shared by -script/-audio runs and -serve: store, tools, model.
type simDeps struct {
	st    store.Store
	mgr   *canvas.Manager
	reg   *mcp.Registry
	blobs blob.BlobStore
	model agent.Model
	close func()
}

// newDeps picks real backends when their env vars are set (MONGO_URI, TAVILY_API_KEY,
// GEMINI_API_KEY, F13_API_KEY) and offline fakes otherwise.
func newDeps(ctx context.Context, cfg config.Config, logger *slog.Logger) (*simDeps, error) {
	d := &simDeps{close: func() {}}
	if mongoURI := strings.TrimSpace(os.Getenv("MONGO_URI")); mongoURI != "" {
		dbName := strings.TrimSpace(os.Getenv("MONGO_DB"))
		if dbName == "" {
			dbName = "discussion_canvas"
		}
		ms, client, err := store.ConnectMongo(ctx, mongoURI, dbName)
		if err != nil {
			return nil, fmt.Errorf("connect mongo: %w", err)
		}
		d.close = func() { _ = client.Disconnect(context.Background()) }
		d.st = ms
		logger.Info("using MongoDB store", "db", dbName)
	} else {
		d.st = store.NewMem()
		logger.Info("MONGO_URI unset; using in-memory store")
	}
	fail := func(err error) (*simDeps, error) { d.close(); return nil, err }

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

	if geminiKey := strings.TrimSpace(os.Getenv("GEMINI_API_KEY")); geminiKey != "" {
		modelName := strings.TrimSpace(os.Getenv("AGENT_MODEL"))
		if modelName == "" {
			modelName = agent.DefaultModelName
		}
		thinking := strings.TrimSpace(os.Getenv("AGENT_THINKING"))
		if thinking == "" {
			thinking = agent.DefaultThinkingLevel
		}
		gm, err := agent.NewGemini(ctx, agent.GeminiOptions{
			APIKey:        geminiKey,
			Model:         modelName,
			ThinkingLevel: thinking,
		})
		if err != nil {
			return fail(err)
		}
		d.model = gm
		logger.Info("using Gemini model", "model", modelName, "thinking", thinking)
	} else {
		d.model = newOfflineScriptedModel()
		logger.Warn("GEMINI_API_KEY unset; using offline scripted model")
	}

	d.mgr = canvas.NewManager(d.st)
	d.reg = mcp.NewRegistry()
	blobs, err := blob.New(cfg)
	if err != nil {
		return fail(err)
	}
	d.blobs = blobs
	rawGenerator := svggen.New(cfg)
	generator := rawGenerator
	var htmlPlanner htmlgen.Planner = htmlgen.NewMockPlanner()
	var infographicPlanner infographic.Planner = infographic.MockPlanner{}
	if cfg.GeminiAPIKey != "" {
		planner, err := agent.NewGemini(ctx, agent.GeminiOptions{APIKey: cfg.GeminiAPIKey, Model: agent.DefaultSVGPlannerModel, ThinkingLevel: agent.DefaultPlannerThinkingLevel})
		if err != nil {
			return fail(fmt.Errorf("configure visualization planner: %w", err))
		}
		htmlPlanner = agent.NewHTMLPlanner(planner)
		infographicPlanner = agent.NewInfographicPlanner(planner)
		if cfg.HasF13APIKey() {
			generator = agent.NewSVGComposer(planner, rawGenerator)
		}
	}
	mcp.RegisterCanvasTools(d.reg, mcp.Deps{
		Engines:            d.mgr,
		Searcher:           searcher,
		SVGGenerator:       generator,
		HTMLPlanner:        htmlPlanner,
		InfographicPlanner: infographicPlanner,
		Geocoder:           cfg.Geocoder(),
		Logos:              cfg.Logos(),
		ImageGenerator:     rawGenerator,
		Blobs:              blobs,
		Assets:             d.st,
		MaxAssetBytes:      cfg.AssetMaxBytes,
		BackgroundContext:  ctx,
	})
	return d, nil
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
						Name: "generate_svg",
						Args: json.RawMessage(`{
							"topic_id":"` + out.TopicID + `",
							"title":"Apartment-Friendly Dog Breeds",
							"prompt":"Low-shedding breeds that suit a small apartment, by adult weight.",
							"style":"chart",
							"unit":"kg",
							"series":[
								{"label":"French Bulldog","value":12},
								{"label":"Miniature Poodle","value":6},
								{"label":"Bichon Frise","value":5},
								{"label":"Havanese","value":5}
							]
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
		if strings.Contains(lowerNew, "dog") && !strings.Contains(userTurn, "[svg]") {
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
