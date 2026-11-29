package prompts

import (
	"strings"
	"testing"
)

func TestSystemNotEmpty(t *testing.T) {
	if !strings.Contains(System(), "get_canvas_state") {
		t.Fatal("system prompt missing expected content")
	}
	if !strings.Contains(HTMLVisualizer(), "render_html_page") {
		t.Fatal("html-visualizer prompt missing expected content")
	}
	if !strings.Contains(Infographic(), "render_infographic") {
		t.Fatal("infographic prompt missing expected content")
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
		{"with viz status", Turn{
			Visualizations: []VizLine{{ID: "v_2", Kind: "svg", Title: "Sizes", TopicID: "t_dogs", Version: 1, Status: "generating for 12s"}},
		}, []string{"v_2 [svg] \"Sizes\" topic=t_dogs v1 — generating for 12s"}},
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
		name      string
		in        SVGGen
		want      []string
		wantExact string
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
			name: "short drawing prompt",
			in: SVGGen{
				Style:  "card",
				Title:  "Red bicycle",
				Prompt: "A red bicycle in side profile.",
			},
			wantExact: "A red bicycle in side profile.",
		},
		{
			name: "drawing with findings",
			in: SVGGen{
				Style:    "card",
				Title:    "Lighthouse",
				Prompt:   "A lighthouse in side profile.",
				Findings: []SVGGenFinding{{Title: "Signal lights", Snippet: "Maritime navigation"}},
			},
			want: []string{"A lighthouse in side profile.", "Signal lights: Maritime navigation"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := RenderSVGGen(tt.in)
			if err != nil {
				t.Fatal(err)
			}
			if tt.wantExact != "" && got != tt.wantExact {
				t.Errorf("rendered prompt = %q, want %q", got, tt.wantExact)
			}
			for _, w := range tt.want {
				if !strings.Contains(got, w) {
					t.Errorf("missing %q in:\n%s", w, got)
				}
			}
		})
	}
}

func TestRenderDocumentSummary(t *testing.T) {
	text, err := RenderDocumentSummary(Document{Name: "notes.md", MIMEType: "text/markdown", Note: "budget", Text: "Q3: 40k", Truncated: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"notes.md" (text/markdown)`, "budget", "<document>\nQ3: 40k\n</document>", "cut off", "Key points:"} {
		if !strings.Contains(text, want) {
			t.Errorf("summary prompt lacks %q:\n%s", want, text)
		}
	}
	attached, err := RenderDocumentSummary(Document{Name: "r.pdf", MIMEType: "application/pdf"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(attached, "attached to this message") || strings.Contains(attached, "<document>") {
		t.Errorf("attached-file prompt:\n%s", attached)
	}

	turn, err := RenderTurn(Turn{Document: &Document{Name: "r.pdf", MIMEType: "application/pdf", Note: "discuss"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## Document dropped on the canvas", `"r.pdf"`, "Their note: discuss", "2 to 8 slides", "attached to this message"} {
		if !strings.Contains(turn, want) {
			t.Errorf("turn prompt lacks %q:\n%s", want, turn)
		}
	}
}
