// Command transcript-sim runs a conversation through the agent loop without
// the web app, and prints the canvas events it produces.
//
//	go run ./cmd/transcript-sim -script talk.txt     # transcript file ("[+12.3s] text" lines)
//	go run ./cmd/transcript-sim -audio talk.wav      # live Gradium STT (GRADIUM_API_KEY)
//	go run ./cmd/transcript-sim -script talk.txt -speed 1 -v
//
// The model is Gemini when GEMINI_API_KEY is set (AGENT_MODEL picks the
// model); otherwise "echo", which prints each turn's prompt and changes
// nothing, so you can see how lines are batched into turns. Research and SVG
// generation use the offline mocks. The canvas lives in memory unless
// -mongo is given (then MONGO_URI / MONGO_DB).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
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
	script := flag.String("script", "", "transcript file to replay")
	audio := flag.String("audio", "", "audio file (16-bit WAV) to transcribe live with Gradium")
	speed := flag.Float64("speed", 4, "script playback speed (1 = real time)")
	model := flag.String("model", "", `"gemini" or "echo" (default: gemini if GEMINI_API_KEY is set)`)
	useMongo := flag.Bool("mongo", false, "persist to MongoDB (MONGO_URI / MONGO_DB) instead of memory")
	lang := flag.String("lang", "en", "STT language for -audio")
	verbose := flag.Bool("v", false, "also print partial transcript events and agent status")
	flag.Parse()
	if (*script == "") == (*audio == "") {
		fmt.Fprintln(os.Stderr, "usage: transcript-sim (-script talk.txt | -audio talk.wav) [-speed 4] [-model gemini|echo] [-mongo] [-v]")
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, *script, *audio, *speed, *model, *useMongo, *lang, *verbose); err != nil {
		slog.Error("transcript-sim failed", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, script, audio string, speed float64, modelName string, useMongo bool, lang string, verbose bool) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	var st store.Store = store.NewMem()
	if useMongo {
		m, client, err := store.ConnectMongo(ctx, cfg.MongoURI, cfg.MongoDB)
		if err != nil {
			return err
		}
		defer client.Disconnect(context.Background())
		if err := m.EnsureIndexes(ctx); err != nil {
			return err
		}
		st = m
	}

	sid := ids.NewSession()
	now := time.Now().UTC()
	if err := st.CreateSession(ctx, &canvas.Session{ID: sid, Title: "transcript-sim", Status: canvas.SessionListening, CreatedAt: now, UpdatedAt: now}); err != nil {
		return fmt.Errorf("create session: %w", err)
	}
	mgr := canvas.NewManager(st)
	eng, err := mgr.Get(ctx, sid)
	if err != nil {
		return err
	}
	tools := mcp.New(mcp.Deps{Engines: mgr, Research: research.NewMock(), SVG: svggen.NewMock(), Blobs: blob.NewMemStore()})

	m, err := pickModel(ctx, cfg, modelName)
	if err != nil {
		return err
	}
	loop := agent.NewLoop(ctx, eng, tools, m, agent.LoopConfig{})
	defer loop.Close()

	events, unsub, err := eng.Subscribe(ctx, 0)
	if err != nil {
		return err
	}
	printed := make(chan struct{})
	go func() {
		defer close(printed)
		for ev := range events {
			printEvent(ev, verbose)
		}
	}()
	fmt.Printf("session %s\n", sid)

	stream, err := openStream(ctx, cfg, script, audio, speed, lang)
	if err != nil {
		return err
	}
	if err := loop.Listen(ctx, stream); err != nil {
		return err
	}
	if err := stream.Close(); err != nil {
		return fmt.Errorf("speech stream: %w", err)
	}
	if err := loop.Drain(ctx); err != nil { // last lines don't wait for the debounce
		return err
	}
	unsub()
	<-printed
	return nil
}

func pickModel(ctx context.Context, cfg config.Config, name string) (agent.Model, error) {
	if name == "" {
		name = "echo"
		if cfg.GeminiAPIKey != "" {
			name = "gemini"
		} else {
			slog.Warn("GEMINI_API_KEY is unset: using the echo model (prints prompts, changes nothing)")
		}
	}
	switch name {
	case "gemini":
		return agent.NewGemini(ctx, agent.GeminiConfig{APIKey: cfg.GeminiAPIKey, Model: cfg.AgentModel})
	case "echo":
		turn := 0
		return agent.ModelFunc(func(_ context.Context, _ string, h []agent.Message, _ []mcp.Tool) (agent.Response, error) {
			turn++
			fmt.Printf("\n----- turn %d prompt -----\n%s\n-------------------------\n", turn, strings.TrimSpace(h[0].Text))
			return agent.Done, nil
		}), nil
	}
	return nil, fmt.Errorf("unknown -model %q", name)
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

func printEvent(ev canvas.Event, verbose bool) {
	p := string(ev.Payload)
	switch ev.Type {
	case canvas.EventTranscript:
		var seg canvas.TranscriptSegment
		_ = json.Unmarshal(ev.Payload, &seg)
		if !seg.Final && !verbose {
			return
		}
		mark := "…"
		if seg.Final {
			mark = "✓"
		}
		p = fmt.Sprintf("%s %s", mark, agent.FormatLine(seg))
	case canvas.EventAgentStatus, canvas.EventAssetCreated:
		if !verbose {
			return
		}
	case canvas.EventTopicSet, canvas.EventTopicUpdated:
		var tp struct{ Topic canvas.Topic }
		_ = json.Unmarshal(ev.Payload, &tp)
		p = fmt.Sprintf("%s %q (%s, %d sources)", tp.Topic.ID, tp.Topic.Title, tp.Topic.Status, tp.Topic.SourceCount)
	case canvas.EventVizCreated, canvas.EventVizUpdated, canvas.EventVizReplaced:
		var vp struct{ Viz canvas.Viz }
		_ = json.Unmarshal(ev.Payload, &vp)
		p = fmt.Sprintf("%s %q v%d topic=%s", vp.Viz.ID, vp.Viz.Title, vp.Viz.Version, vp.Viz.TopicID)
	}
	fmt.Printf("%4d %-14s %s\n", ev.Seq, ev.Type, p)
}
