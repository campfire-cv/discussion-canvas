package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/blob"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/ids"
	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
	"github.com/yoavschneider/discussion-canvas/server/internal/research"
	"github.com/yoavschneider/discussion-canvas/server/internal/speech"
	"github.com/yoavschneider/discussion-canvas/server/internal/store"
	"github.com/yoavschneider/discussion-canvas/server/internal/svggen"
)

// --- fake clock ---

type fakeClock struct {
	mu     sync.Mutex
	now    time.Duration
	timers []*fakeTimer
}

type fakeTimer struct {
	at      time.Duration
	f       func()
	stopped bool
}

func (t *fakeTimer) Stop() bool { s := !t.stopped; t.stopped = true; return s }

func (c *fakeClock) AfterFunc(d time.Duration, f func()) Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeTimer{at: c.now + d, f: f}
	c.timers = append(c.timers, t)
	return t
}

// Advance moves time forward and runs timers that came due.
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now += d
	var due []*fakeTimer
	keep := c.timers[:0]
	for _, t := range c.timers {
		if !t.stopped && t.at <= c.now {
			due = append(due, t)
		} else if !t.stopped {
			keep = append(keep, t)
		}
	}
	c.timers = keep
	c.mu.Unlock()
	for _, t := range due {
		t.f()
	}
}

// --- fixture ---

type fixture struct {
	st   *store.Mem
	eng  *canvas.Engine
	reg  *mcp.Registry
	sid  string
	loop *Loop
	clk  *fakeClock
}

func newFixture(t *testing.T, model Model, cfg LoopConfig) *fixture {
	t.Helper()
	ctx := context.Background()
	st := store.NewMem()
	sid := ids.NewSession()
	now := time.Now()
	if err := st.CreateSession(ctx, &canvas.Session{ID: sid, Status: canvas.SessionIdle, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	mgr := canvas.NewManager(st)
	eng, err := mgr.Get(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	reg := mcp.New(mcp.Deps{Engines: mgr, Research: research.NewMock(), SVG: svggen.NewMock(), Blobs: blob.NewMemStore()})
	f := &fixture{st: st, eng: eng, reg: reg, sid: sid, clk: &fakeClock{}}
	f.loop = NewLoop(ctx, eng, reg, model, cfg, WithClock(f.clk))
	t.Cleanup(f.loop.Close)
	return f
}

func (f *fixture) events(t *testing.T) []canvas.Event {
	t.Helper()
	evs, err := f.st.EventsAfter(context.Background(), f.sid, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

func (f *fixture) count(t *testing.T, typ string) int {
	n := 0
	for _, ev := range f.events(t) {
		if ev.Type == typ {
			n++
		}
	}
	return n
}

func drain(t *testing.T, l *Loop) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := l.Drain(ctx); err != nil {
		t.Fatalf("drain: %v", err)
	}
}

// waitIdle waits for a turn started by a timer or word count to finish,
// without forcing one.
func waitIdle(t *testing.T, l *Loop) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		l.mu.Lock()
		idle := !l.running
		l.mu.Unlock()
		if idle {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("loop did not become idle")
}

// counting is a Model that records prompts and ends every turn at once.
type counting struct {
	mu      sync.Mutex
	prompts []string
}

func (c *counting) Generate(_ context.Context, _ string, h []Message, _ []mcp.Tool) (Response, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.prompts = append(c.prompts, h[0].Text)
	return Done, nil
}

func (c *counting) turns() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.prompts)
}

func newSection(prompt string) string {
	_, after, _ := strings.Cut(prompt, "## New since your last turn")
	return after
}

// --- debounce & single flight ---

func TestDebounceWaitsForQuiet(t *testing.T) {
	m := &counting{}
	f := newFixture(t, m, LoopConfig{})
	f.loop.Notify("[00:01] we should get a dog")
	f.clk.Advance(2 * time.Second)
	f.loop.Notify("[00:03] maybe a beagle")
	f.clk.Advance(2 * time.Second) // only 2 s since the last line
	waitIdle(t, f.loop)
	if n := len(m.turns()); n != 0 {
		t.Fatalf("turn ran before 2.5 s of quiet (%d turns)", n)
	}
	f.clk.Advance(600 * time.Millisecond)
	waitIdle(t, f.loop)
	turns := m.turns()
	if len(turns) != 1 {
		t.Fatalf("want 1 turn after quiet, got %d", len(turns))
	}
	if n := newSection(turns[0]); !strings.Contains(n, "get a dog") || !strings.Contains(n, "beagle") {
		t.Errorf("both lines belong in one turn:\n%s", n)
	}
}

func TestManyWordsTriggerWithoutWaiting(t *testing.T) {
	m := &counting{}
	f := newFixture(t, m, LoopConfig{MaxWords: 5})
	f.loop.Notify("one two three four five six")
	waitIdle(t, f.loop)
	if len(m.turns()) != 1 {
		t.Fatalf("≥ MaxWords should start a turn immediately, got %d turns", len(m.turns()))
	}
}

func TestSingleFlightBatchesLinesIntoNextTurn(t *testing.T) {
	release := make(chan struct{})
	var inFlight, maxInFlight atomic.Int32
	var mu sync.Mutex
	var prompts []string
	model := ModelFunc(func(ctx context.Context, _ string, h []Message, _ []mcp.Tool) (Response, error) {
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		for {
			if m := maxInFlight.Load(); n <= m || maxInFlight.CompareAndSwap(m, n) {
				break
			}
		}
		mu.Lock()
		first := len(prompts) == 0
		prompts = append(prompts, h[0].Text)
		mu.Unlock()
		if first {
			<-release
		}
		return Done, nil
	})
	f := newFixture(t, model, LoopConfig{MaxWords: 3})
	f.loop.Notify("first line of the talk") // ≥ 3 words: turn 1 starts and blocks
	for inFlight.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	f.loop.Notify("second")
	f.loop.Notify("third line here") // would trigger by words, but a turn is running
	f.clk.Advance(10 * time.Second)
	mu.Lock()
	if len(prompts) != 1 {
		t.Fatalf("a second turn started while the first was running")
	}
	mu.Unlock()
	close(release)
	drain(t, f.loop)

	if maxInFlight.Load() != 1 {
		t.Errorf("max concurrent turns = %d, want 1", maxInFlight.Load())
	}
	if len(prompts) != 2 {
		t.Fatalf("want 2 turns, got %d", len(prompts))
	}
	second := prompts[1]
	if n := newSection(second); !strings.Contains(n, "second") || !strings.Contains(n, "third line") || strings.Contains(n, "first line") {
		t.Errorf("turn 2 new lines:\n%s", n)
	}
	if !strings.Contains(second, "first line of the talk") {
		t.Error("turn 2 should show turn 1's lines as earlier transcript")
	}
}

// --- turn behaviour ---

func TestToolErrorGoesBackToModel(t *testing.T) {
	var sawError string
	step := 0
	model := ModelFunc(func(_ context.Context, _ string, h []Message, _ []mcp.Tool) (Response, error) {
		step++
		if step == 1 {
			return Calls(Call("focus_viz", `{"viz_id": "v_nope"}`)), nil
		}
		sawError = h[len(h)-1].Results[0].Error
		return Done, nil
	})
	f := newFixture(t, model, LoopConfig{})
	f.loop.Notify("go back to the chart")
	drain(t, f.loop)
	if !strings.Contains(sawError, "unknown viz_id") {
		t.Errorf("model should see the tool error, got %q", sawError)
	}
	if f.count(t, canvas.EventError) != 0 {
		t.Error("tool errors must not reach users as error events")
	}
}

func TestModelFailureEmitsRetryableError(t *testing.T) {
	model := ModelFunc(func(context.Context, string, []Message, []mcp.Tool) (Response, error) {
		return Response{}, errors.New("503 from model")
	})
	f := newFixture(t, model, LoopConfig{})
	f.loop.Notify("hello")
	drain(t, f.loop)
	evs := f.events(t)
	var errEv *canvas.ErrorPayload
	for _, ev := range evs {
		if ev.Type == canvas.EventError {
			errEv = &canvas.ErrorPayload{}
			_ = json.Unmarshal(ev.Payload, errEv)
		}
	}
	if errEv == nil || !errEv.Retryable || errEv.Code != "agent_failed" {
		t.Fatalf("want retryable agent_failed error event, got %+v", errEv)
	}
	var last canvas.AgentStatusPayload
	_ = json.Unmarshal(evs[len(evs)-1].Payload, &last)
	if evs[len(evs)-1].Type != canvas.EventAgentStatus || last.Status != canvas.AgentIdle {
		t.Errorf("turn should end with agent.status idle, got %s %s", evs[len(evs)-1].Type, evs[len(evs)-1].Payload)
	}
}

func TestStepLimit(t *testing.T) {
	var calls atomic.Int32
	model := ModelFunc(func(context.Context, string, []Message, []mcp.Tool) (Response, error) {
		calls.Add(1)
		return Calls(Call("list_topics", `{}`)), nil
	})
	f := newFixture(t, model, LoopConfig{MaxSteps: 3})
	f.loop.Notify("hello")
	drain(t, f.loop)
	if calls.Load() != 3 {
		t.Errorf("model called %d times, want MaxSteps=3", calls.Load())
	}
}

func TestStatusFollowsTools(t *testing.T) {
	model := NewScripted(
		Calls(Call("set_topic", `{"title": "Dogs", "summary": "x"}`)),
		Calls(Call("research", `{"query": "dog breed", "topic_id": "$topic_id"}`)),
		Done,
	)
	f := newFixture(t, model, LoopConfig{})
	f.loop.Notify("dogs")
	drain(t, f.loop)
	var statuses []string
	for _, ev := range f.events(t) {
		if ev.Type == canvas.EventAgentStatus {
			var p canvas.AgentStatusPayload
			_ = json.Unmarshal(ev.Payload, &p)
			statuses = append(statuses, p.Status+":"+p.Detail)
		}
	}
	want := []string{"thinking:", "researching:Researching: dog breed", "thinking:", "idle:"}
	if fmt.Sprint(statuses) != fmt.Sprint(want) {
		t.Errorf("statuses:\n got %q\nwant %q", statuses, want)
	}
}

// --- acceptance: dogs conversation through speech ---

func TestDogsConversation(t *testing.T) {
	model := NewScripted(
		// Turn 1: new topic → research → visualize.
		Calls(Call("set_topic", `{"title": "Dog breeds", "summary": "Choosing a family dog"}`)),
		Calls(Call("research", `{"query": "dog breed size energy", "topic_id": "$topic_id"}`)),
		Calls(Call("generate_svg", `{"topic_id": "$topic_id", "title": "Breed weights", "prompt": "compare weights", "style": "chart", "unit": "kg",
			"series": [{"label": "Labrador", "value": 30}, {"label": "French Bulldog", "value": 10}]}`)),
		Done,
		// Turn 2: shift to another topic.
		Calls(Call("set_topic", `{"title": "Solar panels", "summary": "Roof solar"}`)),
		Done,
		// Turn 3: back to breeds → reuse the topic and focus its existing viz.
		Calls(Call("set_topic", `{"title": "Dog breeds", "summary": "Back to dogs"}`)),
		Calls(Call("focus_viz", `{"viz_id": "$viz_ids.0"}`)),
		Done,
	)
	f := newFixture(t, model, LoopConfig{})
	ctx := context.Background()

	say := func(lines ...string) {
		t.Helper()
		var segs []speech.Segment
		for i, text := range lines {
			segs = append(segs, speech.Segment{Text: text, StartMs: int64(i * 1000), Final: true})
		}
		st, err := (&speech.Script{Segments: segs, Speed: 1000}).Start(ctx, speech.StreamOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.loop.Listen(ctx, st); err != nil {
			t.Fatal(err)
		}
		drain(t, f.loop)
	}

	say("we should get a dog", "which breeds are good with kids?")
	if f.count(t, canvas.EventVizCreated) != 1 || f.count(t, canvas.EventTopicUpdated) != 1 {
		t.Fatalf("turn 1 should research and create one viz; events: %v", f.types(t))
	}
	say("unrelated, did you look at solar panels for the roof?")
	say("ok back to the dog breeds, which one was lightest?")

	if n := f.count(t, canvas.EventVizCreated); n != 1 {
		t.Errorf("returning to breeds must not create a new viz (got %d)", n)
	}
	if f.count(t, canvas.EventVizFocus) != 1 {
		t.Errorf("returning to breeds should focus the existing viz; events: %v", f.types(t))
	}
	if model.Remaining() != 0 {
		t.Errorf("%d scripted responses unused", model.Remaining())
	}
	// Transcript: partials and finals published, finals persisted.
	segs, _ := f.st.ListSegments(ctx, f.sid, 0)
	if len(segs) != 4 || f.count(t, canvas.EventTranscript) != 8 {
		t.Errorf("segments = %d, transcript events = %d", len(segs), f.count(t, canvas.EventTranscript))
	}
	prompts := model.Prompts()
	last := prompts[len(prompts)-1]
	if !strings.Contains(last, "Breed weights") || !strings.Contains(newSection(last), "back to the dog breeds") {
		t.Errorf("turn 3 prompt should show the existing viz and the new line:\n%s", last)
	}
}

func (f *fixture) types(t *testing.T) []string {
	var out []string
	for _, ev := range f.events(t) {
		out = append(out, ev.Type)
	}
	return out
}
