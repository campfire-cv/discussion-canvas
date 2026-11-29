package agent_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/agent"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
	"github.com/yoavschneider/discussion-canvas/server/internal/store"
)

// probe is a tool registry whose tools sleep and record start/end order.
type probe struct {
	mu    sync.Mutex
	log   []string
	delay time.Duration
}

func (p *probe) registry(names ...string) *mcp.Registry {
	reg := mcp.NewRegistry()
	for _, name := range names {
		reg.Register(mcp.Tool{
			Name:        name,
			InputSchema: json.RawMessage(`{"type":"object"}`),
			Handler: func(ctx context.Context, _ string, args json.RawMessage) (json.RawMessage, error) {
				var a struct {
					Tag string `json:"tag"`
				}
				_ = json.Unmarshal(args, &a)
				p.mark("start " + a.Tag)
				time.Sleep(p.delay)
				p.mark("end " + a.Tag)
				return json.RawMessage(`{"ok":true,"tag":"` + a.Tag + `"}`), nil
			},
		})
	}
	return reg
}

func (p *probe) mark(s string) {
	p.mu.Lock()
	p.log = append(p.log, s)
	p.mu.Unlock()
}

func call(name, args string) agent.ToolCall {
	return agent.ToolCall{ID: name + args, Name: name, Args: json.RawMessage(args)}
}

func runOneStep(t *testing.T, reg *mcp.Registry, calls ...agent.ToolCall) (agent.TurnStats, []agent.ToolResult) {
	t.Helper()
	ctx := context.Background()
	st := store.NewMem()
	eng, err := canvas.CreateSession(ctx, st, "Timing", nil)
	if err != nil {
		t.Fatal(err)
	}
	scripted := agent.NewScripted(agent.Response{ToolCalls: calls}, agent.Response{Text: "done"})
	var (
		mu    sync.Mutex
		stats []agent.TurnStats
	)
	loop := agent.NewLoop(ctx, eng, scripted, reg, agent.Config{
		MinWords: 3,
		OnTurn: func(s agent.TurnStats) {
			mu.Lock()
			stats = append(stats, s)
			mu.Unlock()
		},
	})
	defer loop.Close()
	seg, _ := eng.AppendTranscript(ctx, canvas.TranscriptSegment{Text: "compare dog breeds please", Final: true})
	loop.OnSegment(seg)
	if err := loop.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(stats) != 1 {
		t.Fatalf("OnTurn called %d times", len(stats))
	}
	sc := scripted.Calls()
	return stats[0], sc[len(sc)-1].History[len(sc[len(sc)-1].History)-1].ToolResults
}

func TestIndependentToolCallsRunConcurrently(t *testing.T) {
	p := &probe{delay: 150 * time.Millisecond}
	reg := p.registry("research", "start_page", "read_url")
	stats, results := runOneStep(t, reg,
		call("research", `{"tag":"a","topic_id":"t1"}`),
		call("start_page", `{"tag":"b","topic_id":"t1","title":"Breeds"}`),
		call("read_url", `{"tag":"c","topic_id":"t1"}`),
	)
	if stats.Trigger != "words" || stats.Inputs["transcript"] != 1 || stats.Outcome != "done" || len(stats.Steps) != 2 {
		t.Errorf("stats = %+v", stats)
	}
	step := stats.Steps[0]
	if len(step.Tools) != 3 {
		t.Fatalf("step tools = %+v", step.Tools)
	}
	if step.ToolsWallMs >= 300 { // 3 × 150 ms sequentially = 450 ms
		t.Errorf("tools took %d ms wall; want them concurrent (~150 ms)", step.ToolsWallMs)
	}
	for i, want := range []string{"a", "b", "c"} { // results stay in call order
		if !strings.Contains(string(results[i].Output), `"tag":"`+want+`"`) {
			t.Errorf("result %d = %s, want tag %s", i, results[i].Output, want)
		}
	}
	if tl := stats.Timeline(); !strings.Contains(tl, "research") || !strings.Contains(tl, "∥") {
		t.Errorf("timeline = %q", tl)
	}
}

func TestConflictingToolCallsKeepModelOrder(t *testing.T) {
	p := &probe{delay: 30 * time.Millisecond}
	reg := p.registry("set_topic", "update_viz", "generate_svg")
	runOneStep(t, reg,
		call("set_topic", `{"tag":"topic1"}`),
		call("update_viz", `{"tag":"v1-first","viz_id":"v_1"}`),
		call("set_topic", `{"tag":"topic2"}`),
		call("update_viz", `{"tag":"v1-second","viz_id":"v_1"}`),
		call("generate_svg", `{"tag":"new-first","topic_id":"t1","title":"Breeds"}`),
		call("generate_svg", `{"tag":"new-second","topic_id":"t1","title":" breeds "}`),
	)
	p.mu.Lock()
	log := strings.Join(p.log, ",")
	p.mu.Unlock()
	for _, pair := range [][2]string{{"topic1", "topic2"}, {"v1-first", "v1-second"}, {"new-first", "new-second"}} {
		if !strings.Contains(log, fmt.Sprintf("end %s", pair[0])) ||
			strings.Index(log, "end "+pair[0]) > strings.Index(log, "start "+pair[1]) {
			t.Errorf("%s must finish before %s starts: %s", pair[0], pair[1], log)
		}
	}
}

// Live words (partials) hold a pending turn back while someone is talking,
// but never start one, and stop holding after MaxHold.
func TestPartialsHoldPendingTurn(t *testing.T) {
	ctx := context.Background()
	scripted := agent.NewScripted()
	clock := agent.NewFakeClock(time.Time{})
	st := store.NewMem()
	eng, err := canvas.CreateSession(ctx, st, "Hold", nil)
	if err != nil {
		t.Fatal(err)
	}
	loop := agent.NewLoop(ctx, eng, scripted, mcp.NewRegistry(), agent.Config{
		QuietDuration: 1200 * time.Millisecond, MaxHold: 5 * time.Second, Clock: clock, WaitForSpeaker: true,
	})
	defer loop.Close()
	partial := canvas.TranscriptSegment{ID: "p", Text: "and another", Final: false}
	calls := func() int { _ = loop.WaitIdle(ctx); return len(scripted.Calls()) }

	// A partial with nothing pending does nothing.
	loop.OnSegment(partial)
	clock.Advance(3 * time.Second)
	if n := calls(); n != 0 {
		t.Fatalf("partial alone started %d turns", n)
	}

	// Final, then the speaker keeps talking: each partial restarts the 1.2 s wait.
	seg, _ := eng.AppendTranscript(ctx, canvas.TranscriptSegment{Text: "we should get a dog", Final: true})
	loop.OnSegment(seg)
	for range 3 {
		clock.Advance(1000 * time.Millisecond)
		loop.OnSegment(partial)
	}
	if n := calls(); n != 0 {
		t.Fatalf("turn fired while someone was talking (%d)", n)
	}
	clock.Advance(1300 * time.Millisecond) // speech stopped: fires 1.2 s after the last word
	if n := calls(); n != 1 {
		t.Fatalf("turn did not fire after the pause: %d", n)
	}

	// MaxHold: endless live speech can delay a pending turn only 5 s.
	seg, _ = eng.AppendTranscript(ctx, canvas.TranscriptSegment{Text: "what about cats", Final: true})
	loop.OnSegment(seg)
	for range 10 {
		clock.Advance(800 * time.Millisecond)
		loop.OnSegment(partial)
	}
	clock.Advance(1300 * time.Millisecond)
	if n := calls(); n != 2 {
		t.Fatalf("MaxHold did not release the turn: %d", n)
	}
}

type batchHarness struct {
	t        *testing.T
	ctx      context.Context
	eng      *canvas.Engine
	loop     *agent.Loop
	clock    *agent.FakeClock
	scripted *agent.Scripted
}

func newBatchHarness(t *testing.T) *batchHarness {
	t.Helper()
	ctx := context.Background()
	eng, err := canvas.CreateSession(ctx, store.NewMem(), "Batching", nil)
	if err != nil {
		t.Fatal(err)
	}
	h := &batchHarness{t: t, ctx: ctx, eng: eng, clock: agent.NewFakeClock(time.Time{}), scripted: agent.NewScripted()}
	h.loop = agent.NewLoop(ctx, eng, h.scripted, mcp.NewRegistry(), agent.Config{
		QuietDuration: 1200 * time.Millisecond, MinWords: 25, Clock: h.clock,
	})
	t.Cleanup(h.loop.Close)
	return h
}

func (h *batchHarness) final(text string) {
	seg, err := h.eng.AppendTranscript(h.ctx, canvas.TranscriptSegment{Text: text, Final: true})
	if err != nil {
		h.t.Fatal(err)
	}
	h.loop.OnSegment(seg)
}

func (h *batchHarness) turns() int {
	_ = h.loop.WaitIdle(h.ctx)
	return len(h.scripted.Calls())
}

func (h *batchHarness) advance(d time.Duration) int {
	h.clock.Advance(d)
	return h.turns()
}

// A: with a punctuating source, 25+ words start a turn only at a sentence end.
func TestWordTriggerWaitsForSentenceEnd(t *testing.T) {
	h := newBatchHarness(t)
	h.final("we should get a dog.")
	h.advance(2 * time.Second) // turn 1
	h.final(strings.Repeat("and then the breeds ", 7)) // 28 words, mid-sentence
	if n := h.turns(); n != 1 {
		t.Fatalf("word trigger fired mid-sentence: %d turns", n)
	}
	h.final("that are good with kids.")
	if n := h.turns(); n != 2 {
		t.Fatalf("word trigger did not fire at the sentence end: %d turns", n)
	}
}

// B + C: unfinished lines wait twice as long, questions half as long.
func TestQuietDependsOnHowTheLineEnds(t *testing.T) {
	h := newBatchHarness(t)
	h.final("we should get a dog.") // the source punctuates
	if n := h.advance(1300 * time.Millisecond); n != 1 {
		t.Fatalf("statement: %d turns after 1.3 s", n)
	}
	h.final("which breeds are good") // cut by a pause
	if n := h.advance(1300 * time.Millisecond); n != 1 {
		t.Fatalf("unfinished line fired after 1.3 s (%d turns)", n)
	}
	if n := h.advance(1200 * time.Millisecond); n != 2 {
		t.Fatalf("unfinished line: %d turns after 2.5 s, want 2", n)
	}
	h.final("can you show the breeds?")
	if n := h.advance(700 * time.Millisecond); n != 3 {
		t.Fatalf("question: %d turns after 0.7 s, want 3", n)
	}
}

// Without punctuation from the source, lines count as complete (old behaviour).
func TestUnpunctuatedSourceKeepsPlainTiming(t *testing.T) {
	h := newBatchHarness(t)
	h.final("we should get a dog")
	if n := h.advance(1300 * time.Millisecond); n != 1 {
		t.Fatalf("unpunctuated source: %d turns after 1.3 s, want 1", n)
	}
}

// D: filler alone starts no turn; the next turn still sees it.
func TestFillerOnlyInputSkipsTurn(t *testing.T) {
	h := newBatchHarness(t)
	h.final("Okay, got it.")
	if n := h.advance(3 * time.Second); n != 0 {
		t.Fatalf("filler started %d turns", n)
	}
	h.final("what about beagles?")
	if n := h.advance(time.Second); n != 1 {
		t.Fatalf("real question: %d turns", n)
	}
	prompt := h.scripted.Calls()[0].History[0].Text
	if !strings.Contains(prompt, "Okay, got it.") || !strings.Contains(prompt, "what about beagles?") {
		t.Errorf("turn input misses lines:\n%s", prompt)
	}
}

// E: a turn that starts while someone is mid-sentence tells the agent.
func TestTurnInputShowsUnfinishedSpeech(t *testing.T) {
	h := newBatchHarness(t)
	h.loop.OnSegment(canvas.TranscriptSegment{ID: "seg_live", Text: "and the one with the", Final: false})
	h.final(strings.Repeat("we compare the dog breeds now ", 5) + "okay.") // 31 words, ends a sentence
	if n := h.turns(); n != 1 {
		t.Fatalf("turns = %d", n)
	}
	prompt := h.scripted.Calls()[0].History[0].Text
	if !strings.Contains(prompt, "Still speaking") || !strings.Contains(prompt, "and the one with the") {
		t.Errorf("no still-speaking section:\n%s", prompt)
	}

	// Once that sentence is final, it's no longer "still speaking".
	h.loop.OnSegment(canvas.TranscriptSegment{ID: "seg_live", Text: "and the one with the long ears.", Final: true})
	h.advance(2 * time.Second)
	if p := h.scripted.Calls()[1].History[0].Text; strings.Contains(p, "Still speaking") {
		t.Errorf("finished sentence still shown as unfinished:\n%s", p)
	}
}

// Long speech with no pause (no finished line) gets one early turn from the
// live words, so the agent can research and start the page meanwhile.
func TestLongSpeechStartsEarlyTurn(t *testing.T) {
	h := newBatchHarness(t)
	words := "help me have a meaningful conversation about Switzerland what sort of mountains"
	partial := func(n int) {
		h.loop.OnSegment(canvas.TranscriptSegment{ID: "seg_long", Text: strings.Join(strings.Fields(words)[:n], " "), Final: false})
	}
	for i := 1; i <= 7; i++ { // one partial per second
		partial(i)
		h.clock.Advance(time.Second)
	}
	if n := h.turns(); n != 1 {
		t.Fatalf("turns after 7 s of speech = %d, want 1 early turn", n)
	}
	prompt := h.scripted.Calls()[0].History[0].Text
	if !strings.Contains(prompt, "Still speaking") || !strings.Contains(prompt, "meaningful conversation about") {
		t.Errorf("early turn input lacks the live words:\n%s", prompt)
	}
	for i := 8; i <= 12; i++ { // same utterance keeps going: no second early turn
		partial(i)
		h.clock.Advance(time.Second)
	}
	if n := h.turns(); n != 1 {
		t.Fatalf("second early turn for the same utterance: %d", n)
	}
	h.loop.OnSegment(canvas.TranscriptSegment{ID: "seg_long", Text: words + " do you have there", Final: true})
	if n := h.advance(2 * time.Second); n != 2 {
		t.Fatalf("finished line did not get its normal turn: %d", n)
	}
}

// An early turn may only research, and is cancelled as soon as its sentence
// is finished so the real turn starts at once.
func TestEarlyTurnResearchOnlyAndCancelledByFinal(t *testing.T) {
	ctx := context.Background()
	eng, err := canvas.CreateSession(ctx, store.NewMem(), "Early", nil)
	if err != nil {
		t.Fatal(err)
	}
	events, unsub, err := eng.Subscribe(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unsub()
	reg := (&probe{}).registry("research", "start_page", "generate_infographic", "get_canvas_state")
	scripted := agent.NewScripted()
	started := make(chan struct{})
	scripted.EnqueueFunc(func(ctx context.Context, _ string, _ []agent.Message) (agent.Response, error) {
		close(started)
		<-ctx.Done() // a slow model step, until the turn is cancelled
		return agent.Response{}, ctx.Err()
	})
	var (
		mu    sync.Mutex
		stats []agent.TurnStats
	)
	clock := agent.NewFakeClock(time.Time{})
	loop := agent.NewLoop(ctx, eng, scripted, reg, agent.Config{
		Clock: clock, OnTurn: func(s agent.TurnStats) { mu.Lock(); stats = append(stats, s); mu.Unlock() },
		WaitForSpeaker: true,
	})
	defer loop.Close()

	for i := 0; i < 7; i++ {
		loop.OnSegment(canvas.TranscriptSegment{ID: "seg_u", Text: "talking about the alps and", Final: false})
		clock.Advance(time.Second)
	}
	<-started
	if tools := scripted.Calls()[0].Tools; len(tools) != 2 { // research + get_canvas_state
		names := []string{}
		for _, tl := range tools {
			names = append(names, tl.Name)
		}
		t.Fatalf("early turn offered %v, want research/read tools only", names)
	}

	seg, _ := eng.AppendTranscript(ctx, canvas.TranscriptSegment{ID: "seg_u", Text: "talking about the alps and their glaciers.", Final: true})
	loop.OnSegment(seg)
	clock.Advance(2 * time.Second)
	if err := loop.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(stats) != 2 || stats[0].Outcome != "superseded" || stats[1].Trigger != "quiet" {
		t.Fatalf("turns = %+v", stats)
	}
	if got := len(scripted.Calls()[1].Tools); got != 4 {
		t.Errorf("real turn offered %d tools, want all 4", got)
	}
	for {
		select {
		case ev := <-events:
			if ev.Type == canvas.EventError {
				t.Errorf("cancelled early turn emitted an error event: %+v", ev)
			}
			continue
		default:
		}
		break
	}
}

// Without WaitForSpeaker (the default), live words don't hold a pending turn
// back: it fires on the quiet timer even while someone keeps talking.
func TestPartialsDoNotHoldWithoutWaitForSpeaker(t *testing.T) {
	ctx := context.Background()
	scripted := agent.NewScripted()
	clock := agent.NewFakeClock(time.Time{})
	eng, err := canvas.CreateSession(ctx, store.NewMem(), "NoHold", nil)
	if err != nil {
		t.Fatal(err)
	}
	loop := agent.NewLoop(ctx, eng, scripted, mcp.NewRegistry(), agent.Config{
		QuietDuration: 1200 * time.Millisecond, MaxHold: 5 * time.Second, Clock: clock,
	})
	defer loop.Close()
	seg, _ := eng.AppendTranscript(ctx, canvas.TranscriptSegment{Text: "we should get a dog", Final: true})
	loop.OnSegment(seg)
	clock.Advance(700 * time.Millisecond)
	loop.OnSegment(canvas.TranscriptSegment{ID: "p", Text: "and another", Final: false})
	clock.Advance(600 * time.Millisecond) // 1.3 s after the final, despite the partial
	if err := loop.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(scripted.Calls()); n != 1 {
		t.Fatalf("turns = %d, want 1 (partials must not hold it back)", n)
	}
	if p := scripted.Calls()[0].History[0].Text; !strings.Contains(p, "Don't wait for the rest") {
		t.Errorf("still-speaking section should say to act now:\n%s", p)
	}
}

// Without WaitForSpeaker, an early (long speech) turn gets every tool and is
// not cancelled when its sentence is finished.
func TestEarlyTurnFullAndKeptWithoutWaitForSpeaker(t *testing.T) {
	ctx := context.Background()
	eng, err := canvas.CreateSession(ctx, store.NewMem(), "EarlyFull", nil)
	if err != nil {
		t.Fatal(err)
	}
	reg := (&probe{}).registry("research", "start_page", "generate_infographic", "get_canvas_state")
	scripted := agent.NewScripted()
	started, release := make(chan struct{}), make(chan struct{})
	scripted.EnqueueFunc(func(ctx context.Context, _ string, _ []agent.Message) (agent.Response, error) {
		close(started)
		select {
		case <-release:
			return agent.Response{}, nil
		case <-ctx.Done():
			return agent.Response{}, ctx.Err()
		}
	})
	var (
		mu    sync.Mutex
		stats []agent.TurnStats
	)
	clock := agent.NewFakeClock(time.Time{})
	loop := agent.NewLoop(ctx, eng, scripted, reg, agent.Config{
		Clock: clock, OnTurn: func(s agent.TurnStats) { mu.Lock(); stats = append(stats, s); mu.Unlock() },
	})
	defer loop.Close()

	for i := 0; i < 7; i++ {
		loop.OnSegment(canvas.TranscriptSegment{ID: "seg_u", Text: "talking about the alps and", Final: false})
		clock.Advance(time.Second)
	}
	<-started
	if got := len(scripted.Calls()[0].Tools); got != 4 {
		t.Fatalf("early turn offered %d tools, want all 4", got)
	}
	seg, _ := eng.AppendTranscript(ctx, canvas.TranscriptSegment{ID: "seg_u", Text: "talking about the alps and their glaciers.", Final: true})
	loop.OnSegment(seg)
	close(release)
	clock.Advance(2 * time.Second)
	if err := loop.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(stats) == 0 || stats[0].Trigger != "long_speech" || stats[0].Outcome != "done" {
		t.Fatalf("early turn should run to completion: %+v", stats)
	}
}
