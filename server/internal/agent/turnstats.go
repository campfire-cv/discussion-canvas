package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
)

// TurnStats is where one agent turn spent its time. Logged as "agent turn"
// and passed to Config.OnTurn.
type TurnStats struct {
	Trigger       string         // "quiet" (debounce timer), "words" (MinWords reached), "long_speech", "flush"
	Inputs        map[string]int // what was pending: transcript, focus, layout, context
	Start         time.Time      // wall clock
	WaitedMs      int64          // first pending input → turn start (debounce + waiting for the previous turn)
	SinceSpeechMs int64          // last final transcript line → turn start (0 if no transcript input)
	Steps         []StepStats
	TotalMs       int64
	Outcome       string // done | max_steps | error | timeout | closed
	// StillSpeaking: the turn started while someone was mid-sentence (the
	// live words went into the turn input as "still speaking").
	StillSpeaking bool

	liveText string
}

// StepStats is one model call and the tool calls it asked for.
type StepStats struct {
	ModelMs     int64
	Tools       []ToolStats
	ToolsWallMs int64 // wall time for all of the step's tools (they run concurrently)
}

// ToolStats is one tool call's duration.
type ToolStats struct {
	Name   string
	Ms     int64
	Failed bool
}

// ModelMs is the total time spent waiting on the model.
func (t TurnStats) ModelMs() int64 {
	var n int64
	for _, s := range t.Steps {
		n += s.ModelMs
	}
	return n
}

// ToolsMs is the wall time spent in tools (concurrent calls counted once).
func (t TurnStats) ToolsMs() int64 {
	var n int64
	for _, s := range t.Steps {
		n += s.ToolsWallMs
	}
	return n
}

// Timeline renders the steps compactly, e.g.
// "model 1200ms → research 1830ms ∥ start_page 25ms (1830ms) | model 800ms".
func (t TurnStats) Timeline() string {
	parts := make([]string, 0, len(t.Steps))
	for _, s := range t.Steps {
		p := fmt.Sprintf("model %dms", s.ModelMs)
		if len(s.Tools) > 0 {
			tools := make([]string, len(s.Tools))
			for i, tl := range s.Tools {
				tools[i] = fmt.Sprintf("%s %dms", tl.Name, tl.Ms)
				if tl.Failed {
					tools[i] += " (failed)"
				}
			}
			p += " → " + strings.Join(tools, " ∥ ")
			if len(s.Tools) > 1 {
				p += fmt.Sprintf(" (%dms)", s.ToolsWallMs)
			}
		}
		parts = append(parts, p)
	}
	return strings.Join(parts, " | ")
}

func (l *Loop) finishStats(s *TurnStats) {
	s.TotalMs = time.Since(s.Start).Milliseconds()
	inputs := make([]string, 0, len(s.Inputs))
	for _, k := range []string{"transcript", "speech", "focus", "layout", "context"} {
		if n := s.Inputs[k]; n > 0 {
			inputs = append(inputs, fmt.Sprintf("%s:%d", k, n))
		}
	}
	l.cfg.Logger.Info("agent turn",
		"session_id", l.engine.Session().ID,
		"trigger", s.Trigger,
		"inputs", strings.Join(inputs, ","),
		"waited_ms", s.WaitedMs,
		"since_speech_ms", s.SinceSpeechMs,
		"steps", len(s.Steps),
		"model_ms", s.ModelMs(),
		"tools_ms", s.ToolsMs(),
		"total_ms", s.TotalMs,
		"outcome", s.Outcome,
		"still_speaking", s.StillSpeaking,
		"timeline", s.Timeline(),
	)
	if l.cfg.OnTurn != nil {
		l.cfg.OnTurn(*s)
	}
}

// runTools executes one model step's tool calls and returns results in call
// order. Independent calls run concurrently (up to MaxParallelTools); calls
// that could interfere stay in the model's order: every set_topic (which
// switches the active topic), calls naming the same viz_id, and calls that
// create a viz with the same topic + title.
func (l *Loop) runTools(ctx context.Context, sessionID string, calls []ToolCall) []ToolResult {
	results := make([]ToolResult, len(calls))
	l.statusForStep(ctx, calls)

	lanes := map[string][]int{}
	var order []string
	for i, tc := range calls {
		key := laneKey(i, tc)
		if _, ok := lanes[key]; !ok {
			order = append(order, key)
		}
		lanes[key] = append(lanes[key], i)
	}

	sem := make(chan struct{}, l.cfg.MaxParallelTools)
	var wg sync.WaitGroup
	for _, key := range order {
		idx := lanes[key]
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, i := range idx {
				sem <- struct{}{}
				results[i] = l.callTool(ctx, sessionID, calls[i])
				<-sem
			}
		}()
	}
	wg.Wait()
	return results
}

func laneKey(i int, tc ToolCall) string {
	if tc.Name == "set_topic" {
		return "set_topic"
	}
	var args struct {
		VizID   string `json:"viz_id"`
		TopicID string `json:"topic_id"`
		Topic   string `json:"topic"` // a topic title, instead of topic_id
		Title   string `json:"title"`
	}
	if json.Unmarshal(tc.Args, &args) != nil {
		return fmt.Sprintf("call:%d", i)
	}
	if args.VizID != "" {
		return "viz:" + args.VizID
	}
	topic := args.TopicID
	if topic == "" && args.Topic != "" {
		topic = "title:" + strings.ToLower(strings.TrimSpace(args.Topic))
	}
	if args.Title != "" && topic != "" {
		// New viz: generate_* reuse a pending viz with the same topic + title,
		// which only works if the second call sees the first one's placeholder.
		return "new:" + topic + "|" + strings.ToLower(strings.TrimSpace(args.Title))
	}
	return fmt.Sprintf("call:%d", i)
}

func (l *Loop) callTool(ctx context.Context, sessionID string, tc ToolCall) ToolResult {
	start := time.Now()
	out, err := l.tools.Call(ctx, sessionID, tc.Name, tc.Args)
	r := ToolResult{CallID: tc.ID, Name: tc.Name, DurationMs: time.Since(start).Milliseconds()}
	if err != nil {
		l.cfg.Logger.Info("tool call returned error to model", "session_id", sessionID, "tool", tc.Name, "error", err)
		r.Error = err.Error()
		var toolErr *mcp.ToolError
		if errors.As(err, &toolErr) {
			r.ErrorCode = toolErr.Code
		}
	} else {
		r.Output = out
	}
	return r
}

// statusForStep shows "researching" while any research runs, otherwise
// "visualizing" if the step draws or edits the canvas.
func (l *Loop) statusForStep(ctx context.Context, calls []ToolCall) {
	pick := ""
	for _, tc := range calls {
		if tc.Name == "research" || tc.Name == "read_url" {
			pick = tc.Name
			break
		}
		if pick == "" {
			pick = tc.Name
		}
	}
	if pick != "" {
		l.updateStatusForTool(ctx, pick)
	}
}
