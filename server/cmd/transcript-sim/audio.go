package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/agent"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/speech"
	"github.com/yoavschneider/discussion-canvas/server/internal/store"
)

// runAudio streams a WAV through Gradium into the loop, like a live mic.
func runAudio(ctx context.Context, opts simOptions, loop *agent.Loop, eng *canvas.Engine, logger *slog.Logger) error {
	key := strings.TrimSpace(os.Getenv("GRADIUM_API_KEY"))
	if key == "" {
		return errors.New("-audio needs GRADIUM_API_KEY")
	}
	raw, err := os.ReadFile(opts.Audio)
	if err != nil {
		return fmt.Errorf("read audio: %w", err)
	}
	pcm, err := speech.WAVToPCM(raw)
	if err != nil {
		return err
	}
	simStats.start(len(pcm))

	tr := &speech.Gradium{Client: &speech.Client{APIKey: key, URL: speech.DefaultURL}, Logger: logger}
	stream, done, err := loop.StartListening(ctx, tr, speech.StreamOptions{Language: opts.Lang})
	if err != nil {
		return err
	}
	logger.Info("streaming audio", "file", opts.Audio, "duration", audioDuration(len(pcm)).Round(time.Second), "realtime", opts.Realtime)

	var tick *time.Ticker
	if opts.Realtime {
		tick = time.NewTicker(80 * time.Millisecond) // one 80 ms chunk per tick, like a mic
		defer tick.Stop()
	}
	var sendErr error
	for i := 0; i < len(pcm) && sendErr == nil; i += speech.ChunkBytes {
		if tick != nil {
			select {
			case <-tick.C:
			case <-ctx.Done():
				sendErr = ctx.Err()
				continue
			}
		}
		sendErr = stream.Write(pcm[i:min(i+speech.ChunkBytes, len(pcm))])
	}
	closeErr := stream.Close() // pads with silence, waits for the last finals
	listenErr := <-done
	if r, ok := stream.(interface{ Reconnects() int }); ok {
		simStats.setReconnects(r.Reconnects())
	}
	if err := loop.Flush(ctx); err != nil { // last lines don't wait for the debounce
		logger.Warn("flush agent loop", "error", err)
	}
	if opts.TranscriptOut != "" {
		if err := writeTranscript(opts.TranscriptOut, eng.RecentSegments(0)); err != nil {
			return err
		}
	}
	return errors.Join(sendErr, closeErr, listenErr)
}

func writeTranscript(path string, segs []canvas.TranscriptSegment) error {
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create transcript: %w", err)
	}
	for _, s := range segs {
		if err := speech.WriteFinal(f, speech.Segment{Text: s.Text, StartMs: s.StartMs, Final: true}); err != nil {
			f.Close()
			return err
		}
	}
	return f.Close()
}

func audioDuration(pcmBytes int) time.Duration {
	return time.Duration(pcmBytes) * time.Second / (speech.SampleRate * 2)
}

// stats summarises an -audio run.
type stats struct {
	mu         sync.Mutex
	began      time.Time
	audioBytes int
	partials   int
	finals     int
	words      int
	turns      int
	errors     int
	reconnects int
	lastFinal  time.Time
}

var simStats stats

func (s *stats) start(audioBytes int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.began, s.audioBytes = time.Now(), audioBytes
}

func (s *stats) setReconnects(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reconnects = n
}

func (s *stats) observe(ev canvas.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case ev.Type == canvas.EventTranscript && ev.Ephemeral:
		s.partials++
	case ev.Type == canvas.EventTranscript:
		s.finals++
		s.lastFinal = time.Now()
		var seg canvas.TranscriptSegment
		if json.Unmarshal(ev.Payload, &seg) == nil {
			s.words += len(strings.Fields(seg.Text))
		}
	case ev.Type == canvas.EventAgentStatus && strings.Contains(string(ev.Payload), `"thinking"`):
		s.turns++
	case ev.Type == canvas.EventError:
		s.errors++
	}
}

func (s *stats) report(logger *slog.Logger, eng *canvas.Engine, st store.Store) {
	if s.began.IsZero() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	stored, _ := st.EventsAfter(context.Background(), eng.Session().ID, 0, 0)
	logger.Info("session report",
		"audio", audioDuration(s.audioBytes).Round(time.Second),
		"wall_time", time.Since(s.began).Round(time.Second),
		"final_segments", s.finals,
		"words", s.words,
		"partial_events_not_stored", s.partials,
		"stored_events", len(stored),
		"transcript_end", (time.Duration(eng.TranscriptEndMs()) * time.Millisecond).Round(time.Second),
		"agent_thinking_events", s.turns,
		"error_events", s.errors,
		"gradium_reconnects", s.reconnects,
	)
}
