package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
	"github.com/yoavschneider/discussion-canvas/server/prompts"
)

// LoopConfig tunes when and how long the agent acts. Zero values get defaults.
type LoopConfig struct {
	Quiet        time.Duration // act after this much quiet (default 2.5 s)
	MaxWords     int           // …or as soon as this many new words arrived (default 25)
	MaxSteps     int           // model calls per turn (default 8)
	TurnTimeout  time.Duration // default 60 s
	EarlierLines int           // already-seen transcript lines in the prompt (default 40)
}

func (c LoopConfig) withDefaults() LoopConfig {
	if c.Quiet == 0 {
		c.Quiet = 2500 * time.Millisecond
	}
	if c.MaxWords == 0 {
		c.MaxWords = 25
	}
	if c.MaxSteps == 0 {
		c.MaxSteps = 8
	}
	if c.TurnTimeout == 0 {
		c.TurnTimeout = 60 * time.Second
	}
	if c.EarlierLines == 0 {
		c.EarlierLines = 40
	}
	return c
}

// Clock is the time source for debouncing (fake in tests).
type Clock interface {
	AfterFunc(d time.Duration, f func()) Timer
}

// Timer is a stoppable pending call.
type Timer interface{ Stop() bool }

type realClock struct{}

func (realClock) AfterFunc(d time.Duration, f func()) Timer { return time.AfterFunc(d, f) }

// Loop is one session's agent. Feed it final transcript lines with Notify;
// it debounces them into turns and runs at most one turn at a time. Lines
// that arrive during a turn are batched into the next one.
type Loop struct {
	eng   *canvas.Engine
	tools *mcp.Registry
	model Model
	cfg   LoopConfig
	clock Clock
	log   *slog.Logger

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu       sync.Mutex
	pending  []string
	words    int
	timer    Timer
	running  bool
	turnDone chan struct{} // closed when the running turn ends
	earlier  []string
	closed   bool
}

// Option customises a Loop.
type Option func(*Loop)

// WithClock replaces the debounce clock (tests).
func WithClock(c Clock) Option { return func(l *Loop) { l.clock = c } }

// WithLogger sets the logger.
func WithLogger(lg *slog.Logger) Option { return func(l *Loop) { l.log = lg } }

// NewLoop creates the agent loop for one session. The loop stops when ctx is
// cancelled or Close is called.
func NewLoop(ctx context.Context, eng *canvas.Engine, tools *mcp.Registry, model Model, cfg LoopConfig, opts ...Option) *Loop {
	ctx, cancel := context.WithCancel(ctx)
	l := &Loop{
		eng: eng, tools: tools, model: model, cfg: cfg.withDefaults(), clock: realClock{},
		log: slog.Default(), ctx: ctx, cancel: cancel,
	}
	for _, o := range opts {
		o(l)
	}
	l.log = l.log.With("session_id", eng.SessionID())
	for _, s := range eng.RecentTranscript(l.cfg.EarlierLines) { // resume an existing session
		l.earlier = append(l.earlier, FormatLine(s))
	}
	return l
}

// FormatLine renders a transcript segment for the prompt: "[01:23] text".
func FormatLine(s canvas.TranscriptSegment) string {
	sec := s.StartMs / 1000
	return fmt.Sprintf("[%02d:%02d] %s", sec/60, sec%60, s.Text)
}

// NotifySegment queues a final transcript segment for the next turn.
func (l *Loop) NotifySegment(s canvas.TranscriptSegment) {
	if s.Final && strings.TrimSpace(s.Text) != "" {
		l.Notify(FormatLine(s))
	}
}

// Notify queues one transcript line (or other input, e.g. "(user is now
// looking at v_123)") and schedules a turn.
func (l *Loop) Notify(line string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return
	}
	l.pending = append(l.pending, line)
	l.words += len(strings.Fields(line))
	l.schedule()
}

// schedule decides when the next turn starts. Callers hold l.mu.
func (l *Loop) schedule() {
	if l.running || len(l.pending) == 0 || l.closed {
		return // a running turn reschedules when it ends
	}
	if l.timer != nil {
		l.timer.Stop()
		l.timer = nil
	}
	if l.words >= l.cfg.MaxWords {
		l.start()
		return
	}
	l.timer = l.clock.AfterFunc(l.cfg.Quiet, l.fire)
}

func (l *Loop) fire() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.timer = nil
	if !l.running && len(l.pending) > 0 && !l.closed {
		l.start()
	}
}

// start launches a turn with everything pending. Callers hold l.mu.
func (l *Loop) start() {
	lines := l.pending
	l.pending, l.words = nil, 0
	l.running = true
	l.turnDone = make(chan struct{})
	done := l.turnDone
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		l.runTurn(lines)
		l.mu.Lock()
		l.running = false
		l.earlier = append(l.earlier, lines...)
		if n := len(l.earlier); n > l.cfg.EarlierLines {
			l.earlier = l.earlier[n-l.cfg.EarlierLines:]
		}
		close(done)
		l.schedule()
		l.mu.Unlock()
	}()
}

// Drain runs a turn for anything still pending right away (no debounce) and
// waits until the loop is idle. Use it at the end of a recording.
func (l *Loop) Drain(ctx context.Context) error {
	for {
		l.mu.Lock()
		if !l.running && len(l.pending) == 0 {
			l.mu.Unlock()
			return nil
		}
		if !l.running {
			if l.timer != nil {
				l.timer.Stop()
				l.timer = nil
			}
			l.start()
		}
		done := l.turnDone
		l.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// Close stops scheduling, cancels a running turn and waits for it.
func (l *Loop) Close() {
	l.mu.Lock()
	l.closed = true
	if l.timer != nil {
		l.timer.Stop()
		l.timer = nil
	}
	l.mu.Unlock()
	l.cancel()
	l.wg.Wait()
}

// runTurn is one agent turn: prompt → tool calls → results → … until the
// model stops calling tools, MaxSteps, or the timeout.
func (l *Loop) runTurn(lines []string) {
	ctx, cancel := context.WithTimeout(l.ctx, l.cfg.TurnTimeout)
	defer cancel()
	// Status/error events must still go out if the turn context expired.
	evCtx := context.WithoutCancel(ctx)
	defer l.status(evCtx, canvas.AgentIdle, "")

	l.mu.Lock()
	earlier := append([]string(nil), l.earlier...)
	l.mu.Unlock()
	prompt, err := l.renderTurn(ctx, earlier, lines)
	if err != nil {
		l.fail(evCtx, fmt.Errorf("render turn: %w", err))
		return
	}

	history := []Message{{Role: RoleUser, Text: prompt}}
	tools := l.tools.Tools()
	for step := 0; step < l.cfg.MaxSteps; step++ {
		l.status(evCtx, canvas.AgentThinking, "") // no-op unless a tool changed it
		resp, err := l.model.Generate(ctx, prompts.System(), history, tools)
		if err != nil {
			l.fail(evCtx, err)
			return
		}
		history = append(history, Message{Role: RoleModel, Text: resp.Text, Calls: resp.Calls, Raw: resp.Raw})
		if len(resp.Calls) == 0 {
			return
		}
		results := make([]ToolResult, 0, len(resp.Calls))
		for _, c := range resp.Calls {
			results = append(results, l.callTool(ctx, evCtx, c))
		}
		history = append(history, Message{Role: RoleTool, Results: results})
	}
	l.log.Warn("agent turn hit the step limit", "max_steps", l.cfg.MaxSteps)
}

func (l *Loop) callTool(ctx, evCtx context.Context, c ToolCall) ToolResult {
	res := ToolResult{CallID: c.ID, Name: c.Name}
	status, detail := canvas.AgentThinking, ""
	if t, ok := l.tools.Lookup(c.Name); ok && t.Status != "" {
		status, detail = t.Status, toolDetail(c)
	}
	l.status(evCtx, status, detail)
	out, err := l.tools.Call(ctx, l.eng.SessionID(), c.Name, c.Args)
	if err != nil {
		// Tool errors go back to the model so it can correct itself.
		l.log.Info("tool call failed", "tool", c.Name, "error", err)
		res.Error = err.Error()
		return res
	}
	res.Output = out
	return res
}

// toolDetail is a short human description for agent.status.
func toolDetail(c ToolCall) string {
	var a struct{ Query, Title string }
	_ = json.Unmarshal(c.Args, &a)
	switch {
	case a.Query != "":
		return "Researching: " + a.Query
	case a.Title != "":
		return "Drawing: " + a.Title
	}
	return ""
}

func (l *Loop) status(ctx context.Context, status, detail string) {
	if err := l.eng.SetAgentStatus(ctx, status, detail); err != nil {
		l.log.Warn("publish agent status", "error", err)
	}
}

func (l *Loop) fail(ctx context.Context, err error) {
	if errors.Is(err, context.Canceled) && l.ctx.Err() != nil {
		return // loop closed
	}
	l.log.Error("agent turn failed", "error", err)
	msg := "The agent could not finish its turn."
	if errors.Is(err, context.DeadlineExceeded) {
		msg = "The agent timed out."
	}
	if e := l.eng.EmitError(ctx, "agent_failed", msg, true); e != nil {
		l.log.Warn("publish agent error", "error", e)
	}
}

func (l *Loop) renderTurn(ctx context.Context, earlier, lines []string) (string, error) {
	snap, err := l.eng.Snapshot(ctx)
	if err != nil {
		return "", err
	}
	t := prompts.Turn{Context: l.eng.Context(), Earlier: earlier, New: lines}
	titles := map[string]string{}
	for _, tp := range snap.Topics {
		titles[tp.ID] = tp.Title
		t.Topics = append(t.Topics, prompts.TopicLine{ID: tp.ID, Title: tp.Title, Status: tp.Status, VizIDs: tp.VizIDs})
	}
	if snap.ActiveTopicID != nil {
		t.ActiveTopic = fmt.Sprintf("%s %q", *snap.ActiveTopicID, titles[*snap.ActiveTopicID])
	}
	for _, v := range snap.Visualizations {
		t.Visualizations = append(t.Visualizations, prompts.VizLine{ID: v.ID, Kind: v.Kind, Title: v.Title, TopicID: v.TopicID, Version: v.Version})
	}
	if snap.UserFocus != nil {
		t.UserFocus = *snap.UserFocus
	}
	return prompts.RenderTurn(t)
}
