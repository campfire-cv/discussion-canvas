package prompts

import (
	"strings"
	"testing"
)

func TestSystemNotEmpty(t *testing.T) {
	if !strings.Contains(System(), "get_canvas_state") {
		t.Fatal("system prompt missing expected content")
	}
}

func TestRenderTurn(t *testing.T) {
	tests := []struct {
		name string
		in   Turn
		want []string
	}{
		{"blank canvas", Turn{New: []string{"A: let's pick a dog"}},
			[]string{"(none — blank canvas)", "Topics: (none)", "A: let's pick a dog"}},
		{"with state", Turn{
			Context:        "Small apartment",
			ActiveTopic:    "t_dogs",
			Topics:         []TopicLine{{ID: "t_dogs", Title: "Dog breeds", Status: "active", VizIDs: []string{"v_1", "v_2"}}},
			Visualizations: []VizLine{{ID: "v_1", Kind: "cards", Title: "Breeds", TopicID: "t_dogs", Version: 2, Placement: "x=40 y=60 640x400"}},
			UserFocus:      "v_1",
		}, []string{"Small apartment", `t_dogs "Dog breeds" (active) viz: v_1, v_2`, "v_1 [cards] \"Breeds\" topic=t_dogs v2 at x=40 y=60 640x400", "looking at: v_1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := RenderTurn(tt.in)
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range tt.want {
				if !strings.Contains(got, w) {
					t.Errorf("missing %q in:\n%s", w, got)
				}
			}
		})
	}
}
