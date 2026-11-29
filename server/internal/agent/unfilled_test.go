package agent_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/agent"
)

// A page announced with start_page that the turn never draws (its research
// failed, say) comes down when the turn ends instead of spinning on the canvas,
// and it is not named as the lead of the turn's batch.
func TestUnfilledStartPageIsRemovedAtTurnEnd(t *testing.T) {
	ctx := context.Background()
	scripted := agent.NewScripted()
	eng, loop, _, ch := setupHarness(t, scripted, agent.NewFakeClock(time.Time{}))

	scripted.Enqueue(agent.Response{ToolCalls: []agent.ToolCall{{
		ID: "c1", Name: "set_topic",
		Args: json.RawMessage(`{"title":"Apartment dogs","summary":"Breeds for a flat"}`),
	}}})
	scripted.EnqueueFunc(func(_ context.Context, _ string, history []agent.Message) (agent.Response, error) {
		topicID := extractFieldFromLastTool(t, history, "topic_id")
		return agent.Response{ToolCalls: []agent.ToolCall{
			{ID: "c2", Name: "start_page", Args: json.RawMessage(`{"topic_id":"` + topicID + `","title":"Never drawn"}`)},
			{ID: "c3", Name: "create_viz", Args: vizArgs(topicID, "Shedding")},
		}}, nil
	})
	scripted.Enqueue(agent.Response{})

	focused, created := drainFocus(t, ctx, eng, loop, ch)

	if created != 2 {
		t.Fatalf("viz created = %d, want 2", created)
	}
	var titles []string
	for _, v := range eng.Snapshot().Visualizations {
		titles = append(titles, v.Title)
	}
	if len(titles) != 1 || titles[0] != "Shedding" {
		t.Errorf("canvas holds %v, want only the drawn viz", titles)
	}
	if len(focused) != 0 {
		t.Errorf("viz.focus events = %v, want none: only one viz is left from the batch", focused)
	}
}
