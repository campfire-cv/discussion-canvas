package agent_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/agent"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/ids"
	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
	"github.com/yoavschneider/discussion-canvas/server/internal/research"
	"github.com/yoavschneider/discussion-canvas/server/internal/store"
)

func setupHarness(t *testing.T, model agent.Model, clock agent.Clock) (*canvas.Engine, *agent.Loop, *research.Mock, <-chan canvas.Event) {
	t.Helper()
	ctx := context.Background()
	st := store.NewMem()
	mgr := canvas.NewManager(st)
	eng, err := canvas.CreateSession(ctx, st, "Dog discussion", nil)
	if err != nil {
		t.Fatal(err)
	}
	mgr.Register(eng)

	searcher := research.NewMock()
	reg := mcp.NewRegistry()
	mcp.RegisterCanvasTools(reg, mcp.Deps{
		Engines:  mgr,
		Searcher: searcher,
	})

	ch, unsub, err := eng.Subscribe(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(unsub)

	loop := agent.NewLoop(ctx, eng, model, reg, agent.Config{
		QuietDuration: 2500 * time.Millisecond,
		MinWords:      25,
		MaxSteps:      8,
		TurnTimeout:   60 * time.Second,
		Clock:         clock,
	})
	t.Cleanup(loop.Close)

	return eng, loop, searcher, ch
}

func TestDogsScriptTopicResearchVizAndRefocus(t *testing.T) {
	f, err := os.Open("../../cmd/transcript-sim/testdata/dogs.txt")
	if err != nil {
		t.Fatalf("open dogs.txt: %v", err)
	}
	defer f.Close()

	lines, err := agent.ParseScript(f)
	if err != nil {
		t.Fatalf("ParseScript: %v", err)
	}

	vizIDRe := regexp.MustCompile(`(v_[A-Za-z0-9]+)\s+\[infographic\]`)
	scripted := agent.NewScripted()

	// Turn 1: initial dog breeds discussion -> set_topic -> research -> create_viz -> done.
	scripted.Enqueue(agent.Response{
		ToolCalls: []agent.ToolCall{{
			ID:   "c1",
			Name: "set_topic",
			Args: json.RawMessage(`{"title":"Apartment dog breeds","summary":"Comparing low-shedding family dog breeds for an apartment"}`),
		}},
	})
	scripted.EnqueueFunc(func(_ context.Context, _ string, history []agent.Message) (agent.Response, error) {
		topicID := extractFieldFromLastTool(t, history, "topic_id")
		return agent.Response{
			ToolCalls: []agent.ToolCall{{
				ID:   "c2",
				Name: "research",
				Args: json.RawMessage(`{"query":"dog breed apartment low shedding","topic_id":"` + topicID + `","max_results":4}`),
			}},
		}, nil
	})
	scripted.EnqueueFunc(func(_ context.Context, _ string, history []agent.Message) (agent.Response, error) {
		var resOut struct {
			TopicID string `json:"topic_id"`
		}
		last := history[len(history)-1].ToolResults[0].Output
		if err := json.Unmarshal(last, &resOut); err != nil {
			t.Fatalf("unmarshal research output: %v", err)
		}
		return agent.Response{
			ToolCalls: []agent.ToolCall{{
				ID:   "c3",
				Name: "create_viz",
				Args: json.RawMessage(`{
					"topic_id":"` + resOut.TopicID + `",
					"kind":"infographic",
					"title":"Apartment-Friendly Dog Breeds",
					"sources":["https://www.akc.org/dog-breeds/french-bulldog/","https://en.wikipedia.org/wiki/Poodle"],
					"data":{
						"layout":"comparison",
						"items":[
							{"id":"french_bulldog","label":"French Bulldog","facts":[{"label":"Shedding","value":"Low"}]},
							{"id":"poodle","label":"Poodle","facts":[{"label":"Shedding","value":"Low"}]}
						],
						"icons":[]
					}
				}`),
			}},
		}, nil
	})
	scripted.Enqueue(agent.Response{})

	// Turn 2: brief shift to puppy training classes -> set_topic -> done.
	// The prompt carries the active (dogs) topic's context file with turn 1's research.
	scripted.EnqueueFunc(func(_ context.Context, _ string, history []agent.Message) (agent.Response, error) {
		userPrompt := history[0].Text
		for _, want := range []string{"<context_file topic=\"t_", `## "dog breed apartment low shedding"`, "https://"} {
			if !strings.Contains(userPrompt, want) {
				t.Errorf("turn 2 prompt missing %q:\n%s", want, userPrompt)
			}
		}
		return agent.Response{
			ToolCalls: []agent.ToolCall{{
				ID:   "c4",
				Name: "set_topic",
				Args: json.RawMessage(`{"title":"Puppy training classes","summary":"Budgeting for training"}`),
			}},
		}, nil
	})
	scripted.Enqueue(agent.Response{})

	// Turn 3: "back to the breeds" -> reads existing comparison viz id from turn prompt and calls focus_viz!
	scripted.EnqueueFunc(func(_ context.Context, _ string, history []agent.Message) (agent.Response, error) {
		userPrompt := history[0].Text
		if !strings.Contains(userPrompt, "back to the breeds") {
			t.Fatalf("expected 'back to the breeds' in turn 3 prompt:\n%s", userPrompt)
		}
		m := vizIDRe.FindStringSubmatch(userPrompt)
		if m == nil {
			t.Fatalf("expected displayed comparison viz id in turn 3 prompt:\n%s", userPrompt)
		}
		existingVizID := m[1]
		// The whole conversation is there, with the comparison's creation marked where it happened.
		created := strings.Index(userPrompt, ">> canvas: you created "+existingVizID+" [infographic]")
		if created < 0 || created > strings.Index(userPrompt, "back to the breeds") || !strings.Contains(userPrompt, lines[0].Text) {
			t.Errorf("turn 3 prompt missing full timeline with creation marker:\n%s", userPrompt)
		}
		// Active topic is now puppy training; the dogs topic rides along as a recent context file.
		if !strings.Contains(userPrompt, `recent="true"`) || !strings.Contains(userPrompt, `## "dog breed apartment low shedding"`) {
			t.Errorf("turn 3 prompt missing recent dogs context file:\n%s", userPrompt)
		}
		return agent.Response{
			ToolCalls: []agent.ToolCall{{
				ID:   "c5",
				Name: "focus_viz",
				Args: json.RawMessage(`{"viz_id":"` + existingVizID + `","highlight":["poodle","french_bulldog"]}`),
			}},
		}, nil
	})
	scripted.Enqueue(agent.Response{})

	clock := agent.NewFakeClock(time.Time{})
	eng, loop, searcher, evCh := setupHarness(t, scripted, clock)
	ctx := context.Background()

	var elapsedMs int64
	for _, ln := range lines {
		// Advance clock in 500ms steps so any 2.5s quiet threshold fires before the next line arrives.
		rem := ln.Delay
		for rem > 0 {
			step := min(rem, 500*time.Millisecond)
			clock.Advance(step)
			if err := loop.WaitIdle(ctx); err != nil {
				t.Fatal(err)
			}
			rem -= step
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
			t.Fatal(err)
		}
		loop.OnSegment(seg)
	}

	// Advance past final quiet debounce for the last utterance.
	clock.Advance(3 * time.Second)
	if err := loop.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}

	var events []canvas.Event
	for len(evCh) > 0 {
		events = append(events, <-evCh)
	}

	var types []string
	var createdCount, focusCount int
	var createdVizID, focusedVizID string
	for _, ev := range events {
		types = append(types, ev.Type)
		switch ev.Type {
		case canvas.EventVizCreated:
			createdCount++
			var p canvas.VizCreatedPayload
			_ = json.Unmarshal(ev.Payload, &p)
			createdVizID = p.Viz.ID
		case canvas.EventVizFocus:
			focusCount++
			var p canvas.VizFocusPayload
			_ = json.Unmarshal(ev.Payload, &p)
			focusedVizID = p.VizID
		case canvas.EventError:
			t.Fatalf("unexpected error event: %s", string(ev.Payload))
		}
	}

	idxTopic := slices.Index(types, canvas.EventTopicSet)
	idxResearch := slices.Index(types, canvas.EventTopicUpdated)
	idxViz := slices.Index(types, canvas.EventVizCreated)
	idxFocus := slices.Index(types, canvas.EventVizFocus)

	if idxTopic < 0 || idxResearch < 0 || idxViz < 0 || idxFocus < 0 {
		t.Fatalf("missing expected events in %v", types)
	}
	if !(idxTopic < idxResearch && idxResearch < idxViz && idxViz < idxFocus) {
		t.Fatalf("unexpected event order: topic=%d research=%d viz=%d focus=%d (%v)",
			idxTopic, idxResearch, idxViz, idxFocus, types)
	}
	if len(searcher.Calls()) != 1 {
		t.Fatalf("searcher calls = %d, want 1", len(searcher.Calls()))
	}
	if createdCount != 1 {
		t.Fatalf("viz.created count = %d, want 1 (should focus existing viz, not create duplicate)", createdCount)
	}
	if focusCount != 1 || focusedVizID != createdVizID {
		t.Fatalf("viz.focus count=%d id=%q, want 1 and %q", focusCount, focusedVizID, createdVizID)
	}

	snap := eng.Snapshot()
	if snap.AgentStatus != canvas.AgentIdle {
		t.Errorf("final agent_status = %q, want idle", snap.AgentStatus)
	}
	if snap.AgentFocus == nil || *snap.AgentFocus != createdVizID {
		t.Errorf("snapshot agent_focus = %v, want %q", snap.AgentFocus, createdVizID)
	}
}

func TestDebounceQuietAndWordThreshold(t *testing.T) {
	ctx := context.Background()
	scripted := agent.NewScripted()
	clock := agent.NewFakeClock(time.Time{})
	eng, loop, _, _ := setupHarness(t, scripted, clock)

	// 1. Partials never trigger turns.
	loop.OnSegment(canvas.TranscriptSegment{ID: "p1", Text: "partial words here", Final: false})
	clock.Advance(10 * time.Second)
	_ = loop.WaitIdle(ctx)
	if got := len(scripted.Calls()); got != 0 {
		t.Fatalf("partial triggered %d calls, want 0", got)
	}

	// 2. Two short finals 1.5s apart reset the 2.5s timer: shouldn't fire at +2.5s, fires at +4.0s.
	s1, _ := eng.AppendTranscript(ctx, canvas.TranscriptSegment{Text: "first short line", Final: true})
	loop.OnSegment(s1)
	clock.Advance(1500 * time.Millisecond)

	s2, _ := eng.AppendTranscript(ctx, canvas.TranscriptSegment{Text: "second short line", Final: true})
	loop.OnSegment(s2)

	clock.Advance(1500 * time.Millisecond) // 3.0s total, only 1.5s since s2
	_ = loop.WaitIdle(ctx)
	if got := len(scripted.Calls()); got != 0 {
		t.Fatalf("debounce fired early: got %d calls at 1.5s after second segment", got)
	}

	clock.Advance(1100 * time.Millisecond) // 2.6s since s2 -> fires!
	_ = loop.WaitIdle(ctx)
	calls := scripted.Calls()
	if len(calls) != 1 {
		t.Fatalf("got %d calls after quiet period, want 1", len(calls))
	}
	if !strings.Contains(calls[0].History[0].Text, "first short line") || !strings.Contains(calls[0].History[0].Text, "second short line") {
		t.Fatalf("batched prompt missing lines:\n%s", calls[0].History[0].Text)
	}

	// 3. >= 25 new words triggers immediately without advancing FakeClock.
	twentySixWords := strings.TrimSpace(strings.Repeat("word ", 26))
	s3, _ := eng.AppendTranscript(ctx, canvas.TranscriptSegment{Text: twentySixWords, Final: true})
	loop.OnSegment(s3)
	_ = loop.WaitIdle(ctx)
	if got := len(scripted.Calls()); got != 2 {
		t.Fatalf("26-word segment did not trigger immediately: calls = %d, want 2", got)
	}
}

func TestSingleFlightBatchesMidTurnInputs(t *testing.T) {
	ctx := context.Background()
	clock := agent.NewFakeClock(time.Time{})

	turn1Entered := make(chan struct{})
	unblockTurn1 := make(chan struct{})
	var active atomic.Int32
	var maxActive atomic.Int32

	scripted := agent.NewScripted()
	scripted.EnqueueFunc(func(_ context.Context, _ string, _ []agent.Message) (agent.Response, error) {
		cur := active.Add(1)
		defer active.Add(-1)
		if cur > maxActive.Load() {
			maxActive.Store(cur)
		}
		close(turn1Entered)
		<-unblockTurn1
		return agent.Response{}, nil
	})
	scripted.EnqueueFunc(func(_ context.Context, _ string, _ []agent.Message) (agent.Response, error) {
		cur := active.Add(1)
		defer active.Add(-1)
		if cur > maxActive.Load() {
			maxActive.Store(cur)
		}
		return agent.Response{}, nil
	})

	eng, loop, _, _ := setupHarness(t, scripted, clock)

	// Trigger Turn 1
	seg1, _ := eng.AppendTranscript(ctx, canvas.TranscriptSegment{Text: "turn one trigger", Final: true})
	loop.OnSegment(seg1)
	clock.Advance(3 * time.Second)
	<-turn1Entered

	// Mid-turn: send two more final segments and advance past debounce while Turn 1 is still running.
	seg2, _ := eng.AppendTranscript(ctx, canvas.TranscriptSegment{Text: "mid-turn alpha", Final: true})
	loop.OnSegment(seg2)
	seg3, _ := eng.AppendTranscript(ctx, canvas.TranscriptSegment{Text: "mid-turn beta", Final: true})
	loop.OnSegment(seg3)
	clock.Advance(3 * time.Second)

	if got := len(scripted.Calls()); got != 1 {
		t.Fatalf("expected single-flight (1 call while turn 1 blocked), got %d", got)
	}

	// Release Turn 1; Turn 2 should run once with both mid-turn segments batched.
	close(unblockTurn1)
	if err := loop.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}

	if maxActive.Load() != 1 {
		t.Fatalf("max concurrent Generate calls = %d, want 1", maxActive.Load())
	}
	calls := scripted.Calls()
	if len(calls) != 2 {
		t.Fatalf("total calls = %d, want 2", len(calls))
	}
	turn2Prompt := calls[1].History[0].Text
	if !strings.Contains(turn2Prompt, "mid-turn alpha") || !strings.Contains(turn2Prompt, "mid-turn beta") {
		t.Fatalf("turn 2 did not batch mid-turn segments:\n%s", turn2Prompt)
	}
}

func TestToolErrorReturnedToModelAndHardFailureEmitsErrorEvent(t *testing.T) {
	ctx := context.Background()
	clock := agent.NewFakeClock(time.Time{})

	scripted := agent.NewScripted()
	// Turn 1: model sets topic, tries invalid bar viz (gets validation error), then fixes it.
	scripted.Enqueue(agent.Response{
		ToolCalls: []agent.ToolCall{{ID: "1", Name: "set_topic", Args: json.RawMessage(`{"title":"Solar","summary":"Panels"}`)}},
	})
	scripted.EnqueueFunc(func(_ context.Context, _ string, history []agent.Message) (agent.Response, error) {
		tid := extractFieldFromLastTool(t, history, "topic_id")
		return agent.Response{
			ToolCalls: []agent.ToolCall{{
				ID: "2", Name: "create_viz",
				Args: json.RawMessage(`{"topic_id":"` + tid + `","kind":"infographic","title":"Bad","data":{"layout":"bar","items":[{"id":"mono","label":"Mono"}],"icons":[]}}`),
			}},
		}, nil
	})
	scripted.EnqueueFunc(func(_ context.Context, _ string, history []agent.Message) (agent.Response, error) {
		errMsg := history[len(history)-1].ToolResults[0].Error
		if !strings.Contains(errMsg, "needs a value") {
			t.Fatalf("expected readable validation error back to model, got %q", errMsg)
		}
		// Extract topic_id from earlier tool result
		tid := extractFieldFromToolMsg(t, history[2], "topic_id")
		return agent.Response{
			ToolCalls: []agent.ToolCall{{
				ID: "3", Name: "create_viz",
				Args: json.RawMessage(`{"topic_id":"` + tid + `","kind":"infographic","title":"Efficiency","data":{"layout":"bar","items":[{"id":"mono","label":"Mono","value":22}],"icons":[]}}`),
			}},
		}, nil
	})
	scripted.Enqueue(agent.Response{})

	// Turn 2: model returns hard error -> error event with retryable=true.
	scripted.EnqueueFunc(func(context.Context, string, []agent.Message) (agent.Response, error) {
		return agent.Response{}, errors.New("upstream 503")
	})

	eng, loop, _, evCh := setupHarness(t, scripted, clock)

	seg1, _ := eng.AppendTranscript(ctx, canvas.TranscriptSegment{Text: "let's compare solar panel efficiency", Final: true})
	loop.OnSegment(seg1)
	clock.Advance(3 * time.Second)
	_ = loop.WaitIdle(ctx)

	if len(eng.Snapshot().Visualizations) != 1 {
		t.Fatal("expected model to recover from tool error and create viz")
	}

	seg2, _ := eng.AppendTranscript(ctx, canvas.TranscriptSegment{Text: "what about wind turbines", Final: true})
	loop.OnSegment(seg2)
	clock.Advance(3 * time.Second)
	_ = loop.WaitIdle(ctx)

	var errEvents []canvas.ErrorPayload
	for len(evCh) > 0 {
		ev := <-evCh
		if ev.Type == canvas.EventError {
			var p canvas.ErrorPayload
			_ = json.Unmarshal(ev.Payload, &p)
			errEvents = append(errEvents, p)
		}
	}
	if len(errEvents) != 1 || !errEvents[0].Retryable {
		t.Fatalf("expected exactly 1 retryable error event (from hard failure, none from tool validation), got %+v", errEvents)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGeminiGenerateFunctionCallingOffline(t *testing.T) {
	ctx := context.Background()
	var step int
	httpClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			step++
			bodyBytes, _ := io.ReadAll(r.Body)
			if step == 1 {
				if !strings.Contains(string(bodyBytes), "set_topic") {
					t.Errorf("expected tool declaration in request: %s", string(bodyBytes))
				}
				respJSON := `{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"id":"fc_1","name":"set_topic","args":{"title":"Coffee","summary":"Caffeine"}}}]}}]}`
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewBufferString(respJSON)),
				}, nil
			}
			if !strings.Contains(string(bodyBytes), "functionResponse") {
				t.Errorf("expected functionResponse in step 2 request: %s", string(bodyBytes))
			}
			respJSON := `{"candidates":[{"content":{"role":"model","parts":[{"text":""}]}}]}`
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(bytes.NewBufferString(respJSON)),
			}, nil
		}),
	}

	gm, err := agent.NewGemini(ctx, agent.GeminiOptions{
		APIKey:     "test-key",
		Model:      "gemini-3-pro",
		HTTPClient: httpClient,
	})
	if err != nil {
		t.Fatalf("NewGemini: %v", err)
	}

	tools := []mcp.Tool{{
		Name:        "set_topic",
		Description: "Set active topic",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"title":{"type":"string"},"summary":{"type":"string"}}}`),
	}}
	history := []agent.Message{{Role: agent.RoleUser, Text: "A: Let's talk about coffee"}}
	r1, err := gm.Generate(ctx, "System instructions", history, tools)
	if err != nil {
		t.Fatalf("Generate step 1: %v", err)
	}
	if len(r1.ToolCalls) != 1 || r1.ToolCalls[0].Name != "set_topic" {
		t.Fatalf("unexpected tool calls: %+v", r1.ToolCalls)
	}

	history = append(history,
		agent.Message{Role: agent.RoleModel, ToolCalls: r1.ToolCalls, Raw: r1.Raw},
		agent.Message{Role: agent.RoleTool, ToolResults: []agent.ToolResult{{
			CallID: "fc_1", Name: "set_topic", Output: json.RawMessage(`{"topic_id":"t_1"}`),
		}}},
	)
	r2, err := gm.Generate(ctx, "System instructions", history, tools)
	if err != nil {
		t.Fatalf("Generate step 2: %v", err)
	}
	if len(r2.ToolCalls) != 0 {
		t.Fatalf("expected no more tool calls, got %+v", r2.ToolCalls)
	}
}

func extractFieldFromLastTool(t *testing.T, history []agent.Message, field string) string {
	t.Helper()
	return extractFieldFromToolMsg(t, history[len(history)-1], field)
}

func extractFieldFromToolMsg(t *testing.T, msg agent.Message, field string) string {
	t.Helper()
	if len(msg.ToolResults) == 0 {
		t.Fatalf("expected tool results in message: %+v", msg)
	}
	var m map[string]any
	if err := json.Unmarshal(msg.ToolResults[0].Output, &m); err != nil {
		t.Fatalf("unmarshal tool output %s: %v", string(msg.ToolResults[0].Output), err)
	}
	val, _ := m[field].(string)
	if val == "" {
		t.Fatalf("missing %q in %v", field, m)
	}
	return val
}
