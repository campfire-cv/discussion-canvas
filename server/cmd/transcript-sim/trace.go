package main

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/agent"
	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
)

// traceEntry is one observable step of an agent turn, for the test page:
//   - "turn.start": the turn input the model sees (rendered turn prompt)
//   - "tool.results": results of the tool calls the model asked for in its previous step
//   - "model.response": the model's text output and the tool calls it requested
type traceEntry struct {
	ID          int64              `json:"id"`
	Kind        string             `json:"kind"`
	At          time.Time          `json:"at"`
	Turn        int                `json:"turn"`
	Step        int                `json:"step"`
	Prompt      string             `json:"prompt,omitempty"`
	Text        string             `json:"text,omitempty"`
	ToolCalls   []agent.ToolCall   `json:"tool_calls,omitempty"`
	ToolResults []agent.ToolResult `json:"tool_results,omitempty"`
	Error       string             `json:"error,omitempty"`
	DurationMs  int64              `json:"duration_ms,omitempty"`
}

// traceLog keeps a session's trace in memory and fans entries out to subscribers.
type traceLog struct {
	mu      sync.Mutex
	entries []traceEntry
	subs    map[chan traceEntry]struct{}
	turn    int
}

func newTraceLog() *traceLog { return &traceLog{subs: map[chan traceEntry]struct{}{}} }

func (t *traceLog) add(e traceEntry) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e.ID = int64(len(t.entries) + 1)
	e.At = time.Now().UTC()
	t.entries = append(t.entries, e)
	for ch := range t.subs {
		select {
		case ch <- e:
		default: // slow page; it can refetch /trace
		}
	}
}

// subscribe returns the backlog and a channel of later entries.
func (t *traceLog) subscribe() ([]traceEntry, chan traceEntry, func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	ch := make(chan traceEntry, 256)
	t.subs[ch] = struct{}{}
	backlog := append([]traceEntry(nil), t.entries...)
	return backlog, ch, func() {
		t.mu.Lock()
		delete(t.subs, ch)
		t.mu.Unlock()
	}
}

func (t *traceLog) all() []traceEntry {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]traceEntry(nil), t.entries...)
}

// tracingModel wraps the agent's Model and records every step into a traceLog.
// The loop calls Generate once per step; history[0] is the turn input and the
// last message carries the previous step's tool results.
type tracingModel struct {
	inner agent.Model
	log   *traceLog
}

func (m *tracingModel) Generate(ctx context.Context, system string, history []agent.Message, tools []mcp.Tool) (agent.Response, error) {
	m.log.mu.Lock()
	if len(history) <= 1 {
		m.log.turn++
	}
	turn := m.log.turn
	m.log.mu.Unlock()
	step := (len(history) + 1) / 2 // user, (model, tool)*

	if len(history) == 1 {
		m.log.add(traceEntry{Kind: "turn.start", Turn: turn, Step: step, Prompt: history[0].Text})
	}
	if n := len(history); n > 1 && history[n-1].Role == agent.RoleTool {
		m.log.add(traceEntry{Kind: "tool.results", Turn: turn, Step: step - 1, ToolResults: history[n-1].ToolResults})
	}

	start := time.Now()
	resp, err := m.inner.Generate(ctx, system, history, tools)
	e := traceEntry{Kind: "model.response", Turn: turn, Step: step, Text: resp.Text, ToolCalls: resp.ToolCalls, DurationMs: time.Since(start).Milliseconds()}
	if err != nil {
		e.Error = err.Error()
	}
	m.log.add(e)
	return resp, err
}

func marshalTrace(e traceEntry) []byte {
	b, _ := json.Marshal(e)
	return b
}
