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
			[]string{"(none — blank canvas)", "Topics: (none)", "(no topic in play yet)", "A: let's pick a dog"}},
		{"with research context", Turn{Research: []TopicContext{{TopicID: "t_dogs", File: "# Dogs (t_dogs)\n- AKC — https://akc.org"}}},
			[]string{`<context_file topic="t_dogs">`, "- AKC — https://akc.org", "get_topic_context"}},
		{"with recent research context", Turn{Research: []TopicContext{{TopicID: "t_old", File: "# Old", Recent: true}}},
			[]string{`<context_file topic="t_old" recent="true">`}},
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

func TestRenderSVGGen(t *testing.T) {
	tests := []struct {
		name string
		in   SVGGen
		want []string
	}{
		{
			name: "chart with series and unit",
			in: SVGGen{
				Style:  "chart",
				Title:  "Survey votes",
				Prompt: "compare poll responses",
				Unit:   "votes",
				Series: []SVGGenPoint{{Label: "Yes", Value: "42"}, {Label: "No", Value: "18"}},
				Width:  640,
				Height: 360,
			},
			want: []string{"horizontal bar chart titled Survey votes", "compare poll responses", "640x360 pixels", "Yes: 42 votes", "No: 18 votes"},
		},
		{
			name: "diagram with steps",
			in: SVGGen{
				Style: "diagram",
				Title: "Adoption process",
				Steps: []string{"Apply", "Home visit", "Adopt"},
			},
			want: []string{"flow diagram titled Adoption process", "1. Apply", "2. Home visit", "3. Adopt"},
		},
		{
			name: "card with findings",
			in: SVGGen{
				Style:    "card",
				Title:    "Choosing a dog",
				Prompt:   "family apartment dog",
				Findings: []SVGGenFinding{{Title: "Poodle", Snippet: "Low shedding"}},
			},
			want: []string{"compact illustration titled Choosing a dog", "family apartment dog", "Poodle: Low shedding"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := RenderSVGGen(tt.in)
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
