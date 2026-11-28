package canvas

import (
	"encoding/json"
	"testing"
	"time"
)

func TestOpenAPIJSONRoundTrip(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	speaker := "A"
	prevTopic := "t_prev"
	focus := "v_a1b2c3"

	tests := []struct {
		name     string
		value    any
		wantKeys []string
	}{
		{
			name: "session",
			value: Session{
				ID:        "s_8f2kq1",
				Title:     "Choosing a family dog",
				Status:    SessionIdle,
				CreatedAt: now,
				UpdatedAt: now,
				Context:   []ContextEntry{{Text: "Small apartment", URLs: []string{"https://example.org"}, AddedAt: now}},
				WSURL:     "/ws/sessions/s_8f2kq1",
			},
			wantKeys: []string{"id", "title", "status", "created_at", "updated_at", "topic_count", "viz_count", "context", "ws_url"},
		},
		{
			name: "topic",
			value: Topic{
				ID:          "t_dogbreeds",
				Title:       "Dog breeds",
				Summary:     "Low shedding breeds",
				Status:      TopicActive,
				VizIDs:      []string{"v_a1b2c3"},
				SourceCount: 2,
				CreatedAt:   now,
			},
			wantKeys: []string{"id", "title", "summary", "status", "viz_ids", "created_at"},
		},
		{
			name: "viz",
			value: Viz{
				ID:        "v_a1b2c3",
				TopicID:   "t_dogbreeds",
				Kind:      KindCards,
				Title:     "Breeds",
				Version:   1,
				Sources:   []Source{{URL: "https://akc.org", Title: "AKC"}},
				Data:      json.RawMessage(`{"items":[{"id":"poodle","title":"Poodle"}]}`),
				CreatedAt: now,
				UpdatedAt: now,
			},
			wantKeys: []string{"id", "topic_id", "kind", "title", "version", "sources", "data", "created_at", "updated_at"},
		},
		{
			name: "transcript segment",
			value: TranscriptSegment{
				ID:      "seg_1",
				Seq:     4,
				Speaker: &speaker,
				Text:    "we should get a dog",
				StartMs: 2000,
				EndMs:   3500,
				Final:   true,
			},
			wantKeys: []string{"id", "seq", "speaker", "text", "start_ms", "end_ms", "final"},
		},
		{
			name: "snapshot",
			value: CanvasSnapshot{
				SessionID:      "s_8f2kq1",
				Seq:            5,
				ActiveTopicID:  &prevTopic,
				Topics:         []Topic{},
				Visualizations: []Viz{},
				Layout:         CanvasLayout{Version: 0, Placements: []VizPlacement{}},
				AgentFocus:     &focus,
				UserFocus:      nil,
				AgentStatus:    AgentIdle,
			},
			wantKeys: []string{"session_id", "seq", "active_topic_id", "topics", "visualizations", "layout", "agent_focus", "user_focus", "agent_status"},
		},
		{
			name: "topic.set event",
			value: Event{
				Type:      EventTopicSet,
				SessionID: "s_8f2kq1",
				Seq:       1,
				At:        now,
				Payload:   mustMarshal(t, TopicSetPayload{Topic: Topic{ID: "t_1", Title: "Dogs", Summary: "", Status: TopicActive, VizIDs: []string{}, CreatedAt: now}, PreviousTopicID: nil}),
			},
			wantKeys: []string{"type", "session_id", "seq", "at", "payload"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, err := json.Marshal(tt.value)
			if err != nil {
				t.Fatalf("Marshal error: %v", err)
			}
			var m map[string]any
			if err := json.Unmarshal(raw, &m); err != nil {
				t.Fatalf("Unmarshal error: %v", err)
			}
			for _, k := range tt.wantKeys {
				if _, ok := m[k]; !ok {
					t.Errorf("missing key %q in %s", k, string(raw))
				}
			}
		})
	}
}

func mustMarshal(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
