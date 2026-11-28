package agent_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/agent"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
)

// vizArgs is a minimal valid infographic for create_viz.
func vizArgs(topicID, title string) json.RawMessage {
	return json.RawMessage(`{
		"topic_id":"` + topicID + `",
		"kind":"infographic",
		"title":"` + title + `",
		"data":{
			"layout":"comparison",
			"items":[
				{"id":"frenchie","label":"French Bulldog","facts":[{"label":"Shedding","value":"Low"}]},
				{"id":"poodle","label":"Poodle","facts":[{"label":"Shedding","value":"Low"}]}
			],
			"icons":[]
		}
	}`)
}

// drainFocus runs the loop to idle and reports every viz.focus it emitted,
// with how many viz were created along the way.
func drainFocus(t *testing.T, ctx context.Context, eng *canvas.Engine, loop *agent.Loop, ch <-chan canvas.Event) (focused []string, created int) {
	t.Helper()
	seg, err := eng.AppendTranscript(ctx, canvas.TranscriptSegment{Text: "so which breed suits a flat", Final: true})
	if err != nil {
		t.Fatal(err)
	}
	loop.OnSegment(seg)
	if err := loop.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if err := loop.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}

	for {
		select {
		case ev := <-ch:
			switch ev.Type {
			case canvas.EventVizCreated:
				created++
			case canvas.EventVizFocus:
				var p canvas.VizFocusPayload
				if err := json.Unmarshal(ev.Payload, &p); err != nil {
					t.Fatal(err)
				}
				focused = append(focused, p.VizID)
			case canvas.EventError:
				t.Fatalf("unexpected error event: %s", string(ev.Payload))
			}
		case <-time.After(250 * time.Millisecond):
			return focused, created
		}
	}
}

// A turn that launches several visualizations names the first one, so the
// canvas lands on the one that answers the question just asked rather than on
// whichever drawing happens to finish first.
func TestMultiVizTurnDeclaresTheFirstLaunchedAsLead(t *testing.T) {
	ctx := context.Background()
	scripted := agent.NewScripted()
	eng, loop, _, ch := setupHarness(t, scripted, agent.NewFakeClock(time.Time{}))

	scripted.Enqueue(agent.Response{
		ToolCalls: []agent.ToolCall{{
			ID:   "c1",
			Name: "set_topic",
			Args: json.RawMessage(`{"title":"Apartment dogs","summary":"Breeds for a flat"}`),
		}},
	})
	// Three viz in one step. Their titles differ, so they run in parallel and
	// their viz.created events arrive in whatever order they finish — the lead
	// must still be the first one the model asked for.
	scripted.EnqueueFunc(func(_ context.Context, _ string, history []agent.Message) (agent.Response, error) {
		topicID := extractFieldFromLastTool(t, history, "topic_id")
		return agent.Response{ToolCalls: []agent.ToolCall{
			{ID: "c2", Name: "create_viz", Args: vizArgs(topicID, "Shedding")},
			{ID: "c3", Name: "create_viz", Args: vizArgs(topicID, "Size")},
			{ID: "c4", Name: "create_viz", Args: vizArgs(topicID, "Exercise")},
		}}, nil
	})
	// Tool results come back in call order, so this is the batch as the model
	// asked for it: "Shedding" first.
	var launched []string
	scripted.EnqueueFunc(func(_ context.Context, _ string, history []agent.Message) (agent.Response, error) {
		for _, r := range history[len(history)-1].ToolResults {
			var out struct {
				VizID string `json:"viz_id"`
			}
			if err := json.Unmarshal(r.Output, &out); err != nil {
				t.Fatalf("unmarshal create_viz output: %v", err)
			}
			launched = append(launched, out.VizID)
		}
		return agent.Response{}, nil
	})

	focused, created := drainFocus(t, ctx, eng, loop, ch)

	if created != 3 || len(launched) != 3 {
		t.Fatalf("created %d viz, %d launched, want 3 and 3", created, len(launched))
	}
	if len(focused) != 1 {
		t.Fatalf("viz.focus events = %v, want exactly one (the lead)", focused)
	}
	if focused[0] != launched[0] {
		t.Errorf("lead = %q, want the first viz the model launched (%q); launched order was %v",
			focused[0], launched[0], launched)
	}
	if snap := eng.Snapshot(); snap.AgentFocus == nil || *snap.AgentFocus != launched[0] {
		t.Errorf("agent_focus = %v, want %q", snap.AgentFocus, launched[0])
	}
}

// One visualization needs no lead: there is only one picture coming and the
// canvas flies to a picture that arrives unclaimed.
func TestSingleVizTurnDeclaresNoLead(t *testing.T) {
	ctx := context.Background()
	scripted := agent.NewScripted()
	eng, loop, _, ch := setupHarness(t, scripted, agent.NewFakeClock(time.Time{}))

	scripted.Enqueue(agent.Response{
		ToolCalls: []agent.ToolCall{{
			ID:   "c1",
			Name: "set_topic",
			Args: json.RawMessage(`{"title":"Apartment dogs","summary":"Breeds for a flat"}`),
		}},
	})
	scripted.EnqueueFunc(func(_ context.Context, _ string, history []agent.Message) (agent.Response, error) {
		topicID := extractFieldFromLastTool(t, history, "topic_id")
		return agent.Response{ToolCalls: []agent.ToolCall{
			{ID: "c2", Name: "create_viz", Args: vizArgs(topicID, "Shedding")},
		}}, nil
	})
	scripted.Enqueue(agent.Response{})

	focused, created := drainFocus(t, ctx, eng, loop, ch)

	if created != 1 {
		t.Fatalf("viz created = %d, want 1", created)
	}
	if len(focused) != 0 {
		t.Errorf("viz.focus events = %v, want none for a single-viz turn", focused)
	}
}
