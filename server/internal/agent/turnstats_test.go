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
		QuietDuration: 1200 * time.Millisecond, MaxHold: 5 * time.Second, Clock: clock,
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
