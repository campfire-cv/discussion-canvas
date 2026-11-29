package agent

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
	"github.com/yoavschneider/discussion-canvas/server/prompts"
)

const (
	// DefaultQuietDuration is the pause after speech before a turn starts. Live
	// words (partials) restart it, so it counts from when people stop talking.
	DefaultQuietDuration = 1200 * time.Millisecond
	// DefaultMaxHold caps how long live speech can hold back a pending turn
	// (from its first input), so a long monologue still gets answered.
	DefaultMaxHold = 10 * time.Second
	// DefaultLongSpeech: someone talking this long without a finished line
	// (no pause) gets an early turn from the live words, so research and the
	// page start while they finish.
	DefaultLongSpeech  = 6 * time.Second
	DefaultMinWords    = 25
	DefaultMaxSteps    = 8
	DefaultTurnTimeout = 60 * time.Second
	// DefaultTranscriptChars caps the conversation timeline in the turn prompt; the
	// oldest lines are dropped first. Big enough for a long discussion.
	DefaultTranscriptChars = 60000
	// DefaultRecentContextTopics is how many recently researched topics (besides the
	// active and user-focused ones) get their context file in the turn prompt.
	DefaultRecentContextTopics = 2
	// DefaultRecentContextBytes caps each of those recent topics' context files.
	DefaultRecentContextBytes = 2000
	// DefaultMaxParallelTools is how many tool calls of one model step run concurrently.
	DefaultMaxParallelTools = 4
)

// Config configures a session's agent Loop.
type Config struct {
	QuietDuration time.Duration // AGENT_QUIET_MS; 0 = DefaultQuietDuration
	MinWords      int           // AGENT_MIN_WORDS; 0 = DefaultMinWords
	// MaxHold caps how long partials can delay a pending turn (AGENT_MAX_HOLD_MS;
	// 0 = DefaultMaxHold).
	MaxHold time.Duration
	// LongSpeech starts an early turn from the live partial once one utterance
	// has run this long and the agent is idle (AGENT_LONG_SPEECH_MS;
	// 0 = DefaultLongSpeech, negative = off).
	LongSpeech time.Duration
	// WaitForSpeaker makes the agent hold back while someone is mid-sentence
	// (AGENT_WAIT_FOR_SPEAKER): live words delay a pending turn (up to MaxHold),
	// a turn started mid-sentence may only research and is cancelled once the
	// sentence is final, and the prompt says not to draw yet. Off (the default),
	// none of that waits: the agent acts on the unfinished words at once.
	WaitForSpeaker bool
	MaxSteps       int
	TurnTimeout    time.Duration
	// DocumentTurnTimeout bounds a dropped document's turn (0 = DefaultDocumentTurnTimeout).
	DocumentTurnTimeout time.Duration
	// TranscriptLines optionally limits the timeline to the last N segments (0 = whole conversation).
	TranscriptLines int
	// TranscriptChars caps the timeline size (0 = DefaultTranscriptChars).
	TranscriptChars int
	// ContextFileBytes caps each topic context file in the turn prompt
	// (0 = canvas.DefaultContextFileBytes).
	ContextFileBytes int
	// RecentContextTopics is how many other recently researched topics to include
	// (0 = DefaultRecentContextTopics, negative = none).
	RecentContextTopics int
	// RecentContextBytes caps each recent topic's file (0 = DefaultRecentContextBytes).
	RecentContextBytes int
	// MaxParallelTools bounds how many of one step's tool calls run at once
	// (0 = DefaultMaxParallelTools, 1 = sequential).
	MaxParallelTools int
	// OnTurn, if set, receives each finished turn's timings (benches, tests).
	OnTurn func(TurnStats)
	Clock  Clock
	Logger *slog.Logger
}

func (c Config) withDefaults() Config {
	if c.QuietDuration <= 0 {
		c.QuietDuration = DefaultQuietDuration
	}
	if c.MinWords <= 0 {
		c.MinWords = DefaultMinWords
	}
	if c.MaxHold <= 0 {
		c.MaxHold = DefaultMaxHold
	}
	if c.LongSpeech == 0 {
		c.LongSpeech = DefaultLongSpeech
	}
	if c.MaxSteps <= 0 {
		c.MaxSteps = DefaultMaxSteps
	}
	if c.TurnTimeout <= 0 {
		c.TurnTimeout = DefaultTurnTimeout
	}
	if c.DocumentTurnTimeout <= 0 {
		c.DocumentTurnTimeout = DefaultDocumentTurnTimeout
	}
	if c.TranscriptChars <= 0 {
		c.TranscriptChars = DefaultTranscriptChars
	}
	if c.MaxParallelTools <= 0 {
		c.MaxParallelTools = DefaultMaxParallelTools
	}
	if c.RecentContextTopics == 0 {
		c.RecentContextTopics = DefaultRecentContextTopics
	}
	if c.RecentContextBytes <= 0 {
		c.RecentContextBytes = DefaultRecentContextBytes
	}
	if c.Clock == nil {
		c.Clock = RealClock()
	}
	if c.Logger == nil {
		c.Logger = slog.Default()
	}
	return c
}

// Loop coordinates debounced, single-flight agent turns for one session.
type Loop struct {
	engine *canvas.Engine
	model  Model
	tools  *mcp.Registry
	cfg    Config

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	mu            sync.Mutex
	cond          *sync.Cond
	timer         Timer
	pendingEvents int
	pendingWords  int
	turnReady     bool
	inFlight      bool
	seenSeq       int64
	docs          []queuedDocument // dropped documents waiting for their turn

	// For TurnStats: what is pending and since when.
	trigger        string
	firstPendingAt time.Time
	lastSpeechAt   time.Time
	inputs         map[string]int

	// Batching (see OnSegment): the quiet wait for what is pending (shorter
	// after a question, longer after an unfinished line), whether everything
	// pending is filler ("yeah", "okay"), and the latest live partial.
	quiet      time.Duration
	fillerOnly bool
	live       liveSpeech
	// punctuated: some final so far ended in . ? or ! — the source punctuates
	// (Gradium does), so a line without it is unfinished. Until then lines
	// are taken as they come (transcript scripts, unpunctuated STT).
	punctuated bool

	// The running turn, so an early (long speech) turn can be cancelled when
	// its sentence is finished and the real turn should start.
	turnCancel context.CancelFunc
	turnEarly  bool
}

// liveSpeech is the most recent partial transcript: someone is mid-sentence.
type liveSpeech struct {
	id, text string
	at       time.Time
	since    time.Time // first partial of this utterance
	early    bool      // an early (long speech) turn was started for it
}

// NewLoop starts a background single-flight worker for the given session Engine.
func NewLoop(parentCtx context.Context, engine *canvas.Engine, model Model, tools *mcp.Registry, cfg Config) *Loop {
	cfg = cfg.withDefaults()
	ctx, cancel := context.WithCancel(parentCtx)
	l := &Loop{
		engine: engine,
		model:  model,
		tools:  tools,
		cfg:    cfg,
		ctx:    ctx,
		cancel: cancel,
		done:   make(chan struct{}),
	}
	l.cond = sync.NewCond(&l.mu)
	go l.run()
	return l
}

// Close cancels any in-flight turn, stops timers, and waits for the worker to exit.
func (l *Loop) Close() {
	l.cancel()
	l.mu.Lock()
	if l.timer != nil {
		l.timer.Stop()
		l.timer = nil
	}
	l.cond.Broadcast()
	l.mu.Unlock()
	<-l.done
	l.mu.Lock()
	for _, d := range l.docs {
		close(d.done)
	}
	l.docs = nil
	l.mu.Unlock()
}

// OnSegment handles an incoming transcript segment. Final segments trigger
// the loop with debounce (quiet timer or word threshold). Partials never start
// a turn, but they mean someone is still talking, so they restart the quiet
// timer of a pending turn (for at most MaxHold) instead of letting it fire
// mid-sentence.
func (l *Loop) OnSegment(seg canvas.TranscriptSegment) {
	if !seg.Final {
		l.mu.Lock()
		defer l.mu.Unlock()
		now := l.cfg.Clock.Now()
		if l.live.id != seg.ID {
			l.live = liveSpeech{id: seg.ID, since: now}
		}
		l.live.text, l.live.at = seg.Text, now
		// A long run of speech with no pause produces no finished line, so
		// nothing would reach the agent until it ends: start one early turn
		// from the live words (shown as "Still speaking") if the agent is idle.
		if l.ctx.Err() == nil && l.cfg.LongSpeech > 0 && !l.live.early && !l.inFlight &&
			l.pendingEvents == 0 && now.Sub(l.live.since) >= l.cfg.LongSpeech {
			l.live.early = true
			l.notePendingLocked("speech")
			l.fillerOnly = false
			l.trigger = "long_speech"
			l.turnReady = true
			l.cond.Broadcast()
			return
		}
		if l.cfg.WaitForSpeaker && l.ctx.Err() == nil && l.pendingEvents > 0 && l.timer != nil && !l.turnReady &&
			l.cfg.Clock.Now().Sub(l.firstPendingAt) < l.cfg.MaxHold {
			l.resetTimerLocked()
		}
		return
	}
	words := len(strings.Fields(seg.Text))
	end := sentenceEnd(seg.Text)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ctx.Err() != nil {
		return
	}
	if end != endNone {
		l.punctuated = true
	} else if !l.punctuated {
		end = endStatement // no punctuation from this source: can't tell, treat as complete
	}
	if l.live.id == seg.ID {
		if l.cfg.WaitForSpeaker && l.live.early && l.turnEarly && l.turnCancel != nil {
			// The early turn for this utterance is still running: stop it so
			// the real turn starts now with the whole sentence. Its research
			// is already stored on the topic.
			l.turnCancel()
		}
		l.live = liveSpeech{} // that sentence is finished
	}
	l.notePendingLocked("transcript")
	if !isFiller(seg.Text) {
		l.fillerOnly = false
	}
	l.lastSpeechAt = l.cfg.Clock.Now()
	l.pendingWords += words
	// The wait depends on how the latest line ends (Gradium punctuates):
	// a question gets an answer sooner, an unfinished line (cut by an "um")
	// waits for the rest of the sentence.
	switch end {
	case endQuestion:
		l.quiet = l.cfg.QuietDuration / 2
	case endNone:
		l.quiet = l.cfg.QuietDuration * 2
	default:
		l.quiet = l.cfg.QuietDuration
	}
	// Enough words start a turn at once, but only at the end of a sentence,
	// never mid-thought; otherwise the quiet timer decides.
	if l.pendingWords >= l.cfg.MinWords && end != endNone {
		if l.timer != nil {
			l.timer.Stop()
			l.timer = nil
		}
		l.trigger = "words"
		l.turnReady = true
		l.cond.Broadcast()
		return
	}
	l.resetTimerLocked()
}

// OnContextAdded schedules a debounced turn after mid-session context is added.
func (l *Loop) OnContextAdded() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ctx.Err() != nil {
		return
	}
	l.notePendingLocked("context")
	l.quiet, l.fillerOnly = l.cfg.QuietDuration, false
	l.resetTimerLocked()
}

// OnUserFocus records user focus on the engine and schedules a debounced turn.
func (l *Loop) OnUserFocus(vizID *string) error {
	if err := l.engine.SetUserFocus(vizID); err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ctx.Err() != nil {
		return nil
	}
	l.notePendingLocked("focus")
	l.quiet, l.fillerOnly = l.cfg.QuietDuration, false
	l.resetTimerLocked()
	return nil
}

// OnLayoutUpdated schedules a debounced turn when the user rearranges visualizations.
// Auto-placement changes (reason != "user") do not trigger an agent turn.
func (l *Loop) OnLayoutUpdated(reason string) {
	if reason != canvas.LayoutUser {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ctx.Err() != nil {
		return
	}
	l.notePendingLocked("layout")
	l.quiet, l.fillerOnly = l.cfg.QuietDuration, false
	l.resetTimerLocked()
}

// Flush immediately triggers any pending debounced inputs and waits for all
// queued and in-flight turns to finish.
func (l *Loop) Flush(ctx context.Context) error {
	l.mu.Lock()
	if l.pendingEvents > 0 {
		if l.timer != nil {
			l.timer.Stop()
			l.timer = nil
		}
		l.trigger = "flush"
		l.turnReady = true
		l.cond.Broadcast()
	}
	l.mu.Unlock()
	return l.WaitIdle(ctx)
}

// WaitIdle blocks until no turn is ready or in-flight (ignoring un-fired timers),
// or until ctx is cancelled.
func (l *Loop) WaitIdle(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			l.mu.Lock()
			l.cond.Broadcast()
			l.mu.Unlock()
		case <-done:
		}
	}()
	defer close(done)

	l.mu.Lock()
	defer l.mu.Unlock()
	for (l.inFlight || (l.turnReady && l.pendingEvents > 0) || len(l.docs) > 0) && l.ctx.Err() == nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		l.cond.Wait()
	}
	return ctx.Err()
}

// notePendingLocked records one more input waiting for the next turn.
func (l *Loop) notePendingLocked(kind string) {
	if l.pendingEvents == 0 {
		l.firstPendingAt = l.cfg.Clock.Now()
		l.inputs = map[string]int{}
		l.fillerOnly = true
	}
	l.pendingEvents++
	l.inputs[kind]++
}

func (l *Loop) resetTimerLocked() {
	if l.timer != nil {
		l.timer.Stop()
	}
	quiet := l.quiet
	if quiet <= 0 {
		quiet = l.cfg.QuietDuration
	}
	l.timer = l.cfg.Clock.AfterFunc(quiet, func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.ctx.Err() != nil || l.pendingEvents == 0 {
			return
		}
		if l.fillerOnly {
			// Only "yeah" / "okay" since the last turn: not worth a turn (which
			// would make the next real sentence wait for it). The lines stay
			// in the transcript, so the next turn still sees them.
			l.cfg.Logger.Debug("skipping turn for filler-only input", "session_id", l.engine.Session().ID)
			l.pendingEvents, l.pendingWords, l.inputs, l.timer = 0, 0, nil, nil
			return
		}
		l.trigger = "quiet"
		l.turnReady = true
		l.cond.Broadcast()
	})
}

func (l *Loop) run() {
	defer close(l.done)
	for {
		l.mu.Lock()
		for !(l.turnReady && l.pendingEvents > 0) && len(l.docs) == 0 && l.ctx.Err() == nil {
			l.cond.Wait()
		}
		if l.ctx.Err() != nil {
			l.mu.Unlock()
			return
		}
		if len(l.docs) > 0 {
			// A dropped document goes first; pending speech keeps its own turn.
			l.runDocumentLocked()
			continue
		}
		l.turnReady = false
		l.pendingEvents = 0
		l.pendingWords = 0
		if l.timer != nil {
			l.timer.Stop()
			l.timer = nil
		}
		l.inFlight = true
		seenSeq := l.seenSeq
		// Waits are measured on cfg.Clock (the debounce clock, fake in tests);
		// the turn itself on the wall clock.
		now := l.cfg.Clock.Now()
		stats := TurnStats{Trigger: l.trigger, Inputs: l.inputs, Start: time.Now()}
		stats.WaitedMs = now.Sub(l.firstPendingAt).Milliseconds()
		if !l.lastSpeechAt.IsZero() && l.inputs["transcript"] > 0 {
			stats.SinceSpeechMs = now.Sub(l.lastSpeechAt).Milliseconds()
		}
		// Someone mid-sentence (a recent partial): tell the agent the thought
		// is unfinished. Forced turns (MinWords, MaxHold) are where this shows.
		if l.live.text != "" && now.Sub(l.live.at) < liveSpeechFresh {
			stats.StillSpeaking = true
			stats.liveText = l.live.text
		}
		l.trigger, l.inputs = "", nil
		l.mu.Unlock()

		newSeenSeq := l.executeTurn(seenSeq, &stats)
		l.finishStats(&stats)

		l.mu.Lock()
		if newSeenSeq > l.seenSeq {
			l.seenSeq = newSeenSeq
		}
		l.inFlight = false
		l.cond.Broadcast()
		l.mu.Unlock()
	}
}

// runDocumentLocked takes the next queued document and runs its turn. Called
// with l.mu held; returns with it released.
func (l *Loop) runDocumentLocked() {
	q := l.docs[0]
	l.docs = l.docs[1:]
	l.inFlight = true
	seenSeq := l.seenSeq
	l.mu.Unlock()
	defer close(q.done)

	stats := TurnStats{Trigger: "document", Inputs: map[string]int{"document": 1}, Start: time.Now()}
	newSeenSeq := l.executeDocumentTurn(q.doc, seenSeq, &stats)
	l.finishStats(&stats)

	l.mu.Lock()
	if newSeenSeq > l.seenSeq {
		l.seenSeq = newSeenSeq
	}
	l.inFlight = false
	l.cond.Broadcast()
	l.mu.Unlock()
}

func (l *Loop) executeTurn(seenSeq int64, stats *TurnStats) int64 {
	return l.executeTurnWith(seenSeq, stats, nil)
}

// executeTurnWith runs one agent turn; doc, when set, is a dropped document
// the turn answers (in the prompt, attached if the model reads it natively).
func (l *Loop) executeTurnWith(seenSeq int64, stats *TurnStats, doc *Document) int64 {
	timeout := l.cfg.TurnTimeout
	if doc != nil {
		timeout = l.cfg.DocumentTurnTimeout
	}
	turnCtx, cancel := context.WithTimeout(l.ctx, timeout)
	defer cancel()
	// An early (long speech) turn is research-only and cancellable only when
	// the agent waits for speakers; otherwise it is an ordinary turn.
	early := stats.Trigger == "long_speech" && l.cfg.WaitForSpeaker
	l.mu.Lock()
	l.turnCancel, l.turnEarly = cancel, early
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		l.turnCancel, l.turnEarly = nil, false
		l.mu.Unlock()
	}()
	// superseded: an early turn cancelled because its sentence is finished.
	superseded := func() bool {
		return early && l.ctx.Err() == nil && errors.Is(turnCtx.Err(), context.Canceled)
	}

	// Ensure status returns to idle when the turn ends (unless session is closing).
	defer func() {
		if l.ctx.Err() == nil {
			_ = l.engine.SetAgentStatus(l.ctx, canvas.AgentIdle, "")
		}
	}()

	// Visualizations this turn launched, in the model's call order. When there
	// is more than one, the first is the lead and the turn says so on its way
	// out, however it ends — see lead.go. Deferred, not emitted inside the step
	// loop, so the declaration covers the whole turn's batch and goes out once.
	var launched []string
	defer func() {
		if l.ctx.Err() != nil || len(launched) < 2 {
			return
		}
		if err := l.engine.FocusViz(l.ctx, launched[0], nil); err != nil {
			l.cfg.Logger.Warn("failed to focus the lead visualization",
				"session_id", l.engine.Session().ID, "viz_id", launched[0], "error", err)
		}
	}()

	// Pages this turn announced with start_page but never filled are taken
	// down as it ends (unfilled.go). Deferred after the lead, so it runs first
	// and the lead is never a page that is about to go.
	var pages pageClaims
	defer func() {
		if l.ctx.Err() != nil {
			return
		}
		for _, id := range pages.unfilled() {
			if !l.stillEmptyPage(id) {
				continue
			}
			if err := l.engine.RemoveViz(l.ctx, id, "announced page was never drawn"); err != nil {
				l.cfg.Logger.Warn("failed to remove an unfilled page",
					"session_id", l.engine.Session().ID, "viz_id", id, "error", err)
				continue
			}
			l.cfg.Logger.Info("removed unfilled page", "session_id", l.engine.Session().ID, "viz_id", id)
			launched = slices.DeleteFunc(launched, func(v string) bool { return v == id })
		}
	}()

	detail := ""
	if doc != nil {
		detail = "reading " + doc.Name
	}
	if err := l.engine.SetAgentStatus(turnCtx, canvas.AgentThinking, detail); err != nil {
		l.cfg.Logger.Warn("failed to set thinking status", "error", err)
	}

	turnData, maxSegSeq := l.buildTurnPromptData(seenSeq)
	turnData.StillSpeaking = stats.liveText
	turnData.ActOnUnfinished = !l.cfg.WaitForSpeaker
	var attachments []Attachment
	if doc != nil {
		turnData.Document = doc.promptData()
		attachments = doc.attachments()
	}
	userPrompt, err := prompts.RenderTurn(turnData)
	if err != nil {
		l.cfg.Logger.Error("failed to render turn prompt", "error", err)
		_ = l.engine.EmitError(l.ctx, "prompt_error", err.Error(), false)
		stats.Outcome = "error"
		return maxSegSeq
	}

	systemPrompt := prompts.System()
	history := []Message{{
		Role:        RoleUser,
		Text:        userPrompt,
		Attachments: attachments,
	}}
	sessionID := l.engine.Session().ID
	toolDefs := l.tools.Tools()
	if early {
		// Mid-sentence: gather facts only. Pages and drawings wait for the
		// finished sentence (the next turn), so nothing is left half-made.
		toolDefs = slices.DeleteFunc(toolDefs, func(t mcp.Tool) bool { return !earlyTurnTools[t.Name] })
	}

	// Once this turn has read a web page, its tool calls are gated (untrusted.go).
	var gate untrustedGate

	stats.Outcome = "max_steps"
	for step := 0; step < l.cfg.MaxSteps; step++ {
		modelStart := time.Now()
		resp, err := l.model.Generate(turnCtx, systemPrompt, history, toolDefs)
		stats.Steps = append(stats.Steps, StepStats{ModelMs: time.Since(modelStart).Milliseconds()})
		cur := &stats.Steps[len(stats.Steps)-1]
		if err != nil {
			stats.Outcome = "error"
			if errors.Is(err, context.DeadlineExceeded) {
				stats.Outcome = "timeout"
			}
			if l.ctx.Err() != nil {
				stats.Outcome = "closed"
				return seenSeq
			}
			if superseded() {
				stats.Outcome = "superseded"
				return seenSeq
			}
			l.cfg.Logger.Warn("agent model generate failed", "session_id", sessionID, "step", step, "error", err)
			msg := err.Error()
			if errors.Is(err, context.DeadlineExceeded) {
				msg = "agent turn timed out"
			}
			_ = l.engine.EmitError(l.ctx, "agent_turn_failed", msg, true)
			return maxSegSeq
		}

		if len(resp.ToolCalls) == 0 {
			stats.Outcome = "done"
			return maxSegSeq
		}

		history = append(history, Message{
			Role:      RoleModel,
			Text:      resp.Text,
			ToolCalls: resp.ToolCalls,
			Raw:       resp.Raw,
		})

		toolsStart := time.Now()
		results := l.runGated(turnCtx, sessionID, resp.ToolCalls, &gate, launched)
		gate.observe(resp.ToolCalls)
		cur.ToolsWallMs = time.Since(toolsStart).Milliseconds()
		launched = noteLaunched(launched, resp.ToolCalls, results)
		pages.note(resp.ToolCalls, results)
		for _, r := range results {
			cur.Tools = append(cur.Tools, ToolStats{Name: r.Name, Ms: r.DurationMs, Failed: r.Error != ""})
		}

		history = append(history, Message{
			Role:        RoleTool,
			ToolResults: results,
		})

		if step+1 < l.cfg.MaxSteps {
			_ = l.engine.SetAgentStatus(turnCtx, canvas.AgentThinking, "")
		}
	}

	return maxSegSeq
}

func (l *Loop) updateStatusForTool(ctx context.Context, toolName string) {
	switch toolName {
	case "research", "read_url":
		_ = l.engine.SetAgentStatus(ctx, canvas.AgentResearching, "")
	case "create_viz", "update_viz", "replace_viz", "remove_viz", "focus_viz", "generate_svg", "start_page", "generate_html", "generate_infographic", "show_image":
		_ = l.engine.SetAgentStatus(ctx, canvas.AgentVisualizing, "")
	}
}

func (l *Loop) buildTurnPromptData(seenSeq int64) (prompts.Turn, int64) {
	sess := l.engine.Session()
	snap := l.engine.Snapshot()
	segs := l.engine.RecentSegments(l.cfg.TranscriptLines)

	var ctxParts []string
	for _, entry := range sess.Context {
		if entry.Document != nil {
			if ln := documentContextLine(entry); ln != "" {
				ctxParts = append(ctxParts, ln)
			}
			continue
		}
		if t := strings.TrimSpace(entry.Text); t != "" {
			ctxParts = append(ctxParts, t)
		}
		if len(entry.URLs) > 0 {
			ctxParts = append(ctxParts, "URLs: "+strings.Join(entry.URLs, ", "))
		}
	}

	topics := make([]prompts.TopicLine, len(snap.Topics))
	for i, t := range snap.Topics {
		topics[i] = prompts.TopicLine{
			ID:     t.ID,
			Title:  t.Title,
			Status: t.Status,
			VizIDs: t.VizIDs,
		}
	}

	placementByViz := make(map[string]string, len(snap.Layout.Placements))
	for _, p := range snap.Layout.Placements {
		desc := fmt.Sprintf("x=%.0f y=%.0f %.0fx%.0f", p.X, p.Y, p.W, p.H)
		if p.Collapsed {
			desc += ", collapsed"
		}
		placementByViz[p.VizID] = desc
	}

	vizs := make([]prompts.VizLine, len(snap.Visualizations))
	for i, v := range snap.Visualizations {
		vizs[i] = prompts.VizLine{
			ID:        v.ID,
			Kind:      v.Kind,
			Title:     v.Title,
			TopicID:   v.TopicID,
			Version:   v.Version,
			Placement: placementByViz[v.ID],
			Status:    l.vizStatusLine(v),
		}
	}

	var activeTopic string
	if snap.ActiveTopicID != nil {
		activeTopic = *snap.ActiveTopicID
	}
	var userFocus string
	if snap.UserFocus != nil {
		userFocus = *snap.UserFocus
	}
	researchCtx := l.topicContexts(snap, activeTopic, userFocus)

	earlier, newer, maxSeq := buildTimeline(segs, l.engine.VizHistory(), seenSeq, l.cfg.TranscriptChars)

	return prompts.Turn{
		Context:        strings.Join(ctxParts, "\n"),
		ActiveTopic:    activeTopic,
		Topics:         topics,
		Visualizations: vizs,
		UserFocus:      userFocus,
		Research:       researchCtx,
		Earlier:        earlier,
		New:            newer,
	}, maxSeq
}

// vizStatusLine describes a viz that isn't simply showing its current picture.
func (l *Loop) vizStatusLine(v canvas.Viz) string {
	switch v.Status {
	case canvas.VizGenerating:
		age := l.cfg.Clock.Now().Sub(v.UpdatedAt).Round(time.Second)
		return fmt.Sprintf("generating for %s (do not regenerate; it appears when ready)", max(age, 0))
	case canvas.VizFailed:
		if v.StatusDetail == "" {
			return "failed"
		}
		return "failed: " + v.StatusDetail
	}
	return ""
}

// topicContexts returns the context files for this turn: the topics in play
// (active topic, then the user-focused viz's topic) at full size, then up to
// RecentContextTopics other topics, most recently researched first, at a smaller size
// so the agent can pick an earlier topic back up without re-searching.
func (l *Loop) topicContexts(snap canvas.CanvasSnapshot, activeTopic, userFocus string) []prompts.TopicContext {
	type pick struct {
		id       string
		maxBytes int
		recent   bool
	}
	var picks []pick
	inPlay := map[string]bool{}
	add := func(id string, maxBytes int, recent bool) {
		if id == "" || inPlay[id] {
			return
		}
		inPlay[id] = true
		picks = append(picks, pick{id, maxBytes, recent})
	}
	add(activeTopic, l.cfg.ContextFileBytes, false)
	if userFocus != "" {
		for _, v := range snap.Visualizations {
			if v.ID == userFocus {
				add(v.TopicID, l.cfg.ContextFileBytes, false)
				break
			}
		}
	}
	for _, id := range recentlyResearched(l.engine.Topics(), inPlay, l.cfg.RecentContextTopics) {
		add(id, l.cfg.RecentContextBytes, true)
	}

	out := make([]prompts.TopicContext, 0, len(picks))
	for _, p := range picks {
		file, err := l.engine.TopicContext(p.id, p.maxBytes)
		if err != nil {
			l.cfg.Logger.Warn("topic context unavailable", "topic_id", p.id, "error", err)
			continue
		}
		out = append(out, prompts.TopicContext{TopicID: p.id, File: file, Recent: p.recent})
	}
	return out
}

// recentlyResearched returns up to n ids of topics with research that are not in
// skip, most recently researched first (later-created topics win ties).
func recentlyResearched(topics []canvas.Topic, skip map[string]bool, n int) []string {
	if n <= 0 {
		return nil
	}
	var cands []canvas.Topic
	for i := len(topics) - 1; i >= 0; i-- {
		if t := topics[i]; len(t.Research) > 0 && !skip[t.ID] {
			cands = append(cands, t)
		}
	}
	slices.SortStableFunc(cands, func(a, b canvas.Topic) int {
		return b.LastResearchedAt().Compare(a.LastResearchedAt())
	})
	ids := make([]string, 0, min(n, len(cands)))
	for _, t := range cands[:min(n, len(cands))] {
		ids = append(ids, t.ID)
	}
	return ids
}

// timelineEntry is one line of the conversation timeline: a transcript segment or
// a canvas change, ordered by session seq (segments and viz changes share it).
type timelineEntry struct {
	seq     int64
	segment bool
	line    string
}

// buildTimeline merges the transcript with the canvas changes (viz created, and its
// latest update/replace/remove) in the order they happened. It splits the result into
// lines the agent already saw (up to the first segment after seenSeq) and new ones,
// drops the oldest seen lines beyond maxChars, and returns the highest segment seq.
func buildTimeline(segs []canvas.TranscriptSegment, vizs []canvas.Viz, seenSeq int64, maxChars int) (earlier, newer []string, maxSegSeq int64) {
	maxSegSeq = seenSeq
	entries := make([]timelineEntry, 0, len(segs)+2*len(vizs))
	for _, seg := range segs {
		entries = append(entries, timelineEntry{seg.Seq, true, formatSegmentLine(seg)})
		maxSegSeq = max(maxSegSeq, seg.Seq)
	}
	var firstSeg int64
	if len(segs) > 0 {
		firstSeg = segs[0].Seq
	}
	for _, v := range vizs {
		// Changes before the window's first segment would float to the top out of context.
		if v.CreatedSeq >= firstSeg {
			entries = append(entries, timelineEntry{v.CreatedSeq, false, formatVizCreated(v)})
		}
		if v.UpdatedSeq > v.CreatedSeq && v.UpdatedSeq >= firstSeg {
			entries = append(entries, timelineEntry{v.UpdatedSeq, false, formatVizChanged(v)})
		}
	}
	slices.SortStableFunc(entries, func(a, b timelineEntry) int { return cmp.Compare(a.seq, b.seq) })

	split := len(entries)
	for i, e := range entries {
		if e.segment && e.seq > seenSeq {
			split = i
			break
		}
	}
	for _, e := range entries[:split] {
		earlier = append(earlier, e.line)
	}
	for _, e := range entries[split:] {
		newer = append(newer, e.line)
	}

	size := 0
	for _, ln := range newer {
		size += len(ln) + 1
	}
	keep := len(earlier)
	for keep > 0 && size+len(earlier[keep-1])+1 <= maxChars {
		size += len(earlier[keep-1]) + 1
		keep--
	}
	if keep > 0 {
		earlier = append([]string{fmt.Sprintf("(%d earlier lines omitted)", keep)}, earlier[keep:]...)
	}
	return earlier, newer, maxSegSeq
}

func formatSegmentLine(seg canvas.TranscriptSegment) string {
	ts := fmt.Sprintf("[%02d:%02d]", seg.StartMs/60000, seg.StartMs/1000%60)
	if seg.Speaker != nil && strings.TrimSpace(*seg.Speaker) != "" {
		return fmt.Sprintf("%s %s: %s", ts, strings.TrimSpace(*seg.Speaker), seg.Text)
	}
	return ts + " " + seg.Text
}

func formatVizCreated(v canvas.Viz) string {
	return fmt.Sprintf("    >> canvas: you created %s [%s] %q (topic %s)", v.ID, v.Kind, v.Title, v.TopicID)
}

func formatVizChanged(v canvas.Viz) string {
	if v.Removed {
		return fmt.Sprintf("    >> canvas: you removed %s %q", v.ID, v.Title)
	}
	return fmt.Sprintf("    >> canvas: you last changed %s (now v%d [%s] %q)", v.ID, v.Version, v.Kind, v.Title)
}
