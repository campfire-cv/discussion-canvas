package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/yoavschneider/discussion-canvas/server/internal/htmlgen"
	"github.com/yoavschneider/discussion-canvas/server/internal/research"
)

func TestHTMLPlanner(t *testing.T) {
	t.Run("plans complex scene with separate F13 elements", func(t *testing.T) {
		var capturedPrompt string
		model := NewScripted()
		model.SetFallback(func(_ context.Context, system string, history []Message) (Response, error) {
			if !strings.Contains(system, "render_html_page") {
				t.Errorf("expected html-visualizer system prompt, got %q", system)
			}
			capturedPrompt = history[0].Text
			return Response{
				ToolCalls: []ToolCall{{
					ID:   "call_1",
					Name: "render_html_page",
					Args: json.RawMessage(`{
						"layout": "scene",
						"html": "<div class=\"dc-page dc-layout-scene\"><figure class=\"dc-figure dc-figure--hero\"><img class=\"dc-img\" data-image-id=\"img_hero\" alt=\"Plant cell\"></figure><div class=\"dc-callouts\"><article class=\"dc-callout\"><img class=\"dc-img\" data-image-id=\"img_mito\" alt=\"Mitochondria\"><p>Powerhouse</p></article></div></div>",
						"images": [
							{"id": "img_hero", "prompt": "a labelled plant cell", "alt": "Plant cell", "format": "color"},
							{"id": "img_mito", "prompt": "a mitochondrion cutaway icon", "alt": "Mitochondria", "format": "vector"}
						]
					}`),
				}},
			}, nil
		})

		planner := NewHTMLPlanner(model)
		plan, err := planner.Plan(context.Background(), htmlgen.Request{
			Title:    "How a Plant Cell Works",
			Prompt:   "Show a plant cell with callouts for mitochondria and chloroplasts",
			Findings: []research.Finding{{Title: "Mitochondria", Snippet: "Produces ATP energy."}},
		})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		if plan.Layout != "scene" {
			t.Errorf("layout=%q, want scene", plan.Layout)
		}
		if len(plan.Images) != 2 {
			t.Fatalf("len(images)=%d, want 2", len(plan.Images))
		}
		if !strings.Contains(capturedPrompt, "How a Plant Cell Works") || !strings.Contains(capturedPrompt, "Produces ATP energy.") {
			t.Errorf("unexpected planner input: %s", capturedPrompt)
		}
	})

	t.Run("passes current_page on edit", func(t *testing.T) {
		var capturedPrompt string
		model := NewScripted()
		model.SetFallback(func(_ context.Context, _ string, history []Message) (Response, error) {
			capturedPrompt = history[0].Text
			return Response{
				ToolCalls: []ToolCall{{
					ID:   "call_1",
					Name: "render_html_page",
					Args: json.RawMessage(`{
						"layout": "grid",
						"html": "<div class=\"dc-page dc-layout-grid\"><img data-image-id=\"img_1\"><img data-image-id=\"img_2\"></div>",
						"images": [
							{"id": "img_1", "prompt": "a miniature poodle", "alt": "Poodle", "format": "vector"},
							{"id": "img_2", "prompt": "a french bulldog", "alt": "French Bulldog", "format": "vector"}
						]
					}`),
				}},
			}, nil
		})

		planner := NewHTMLPlanner(model)
		_, err := planner.Plan(context.Background(), htmlgen.Request{
			Title:  "Dog Breeds",
			Prompt: "Compare Poodle and French Bulldog",
			Edit:   "Add the French Bulldog",
			Previous: &htmlgen.Data{
				Layout: "grid",
				HTML:   `<div class="dc-page dc-layout-grid"><img data-image-id="img_1"></div>`,
				Images: []htmlgen.ImageState{{ID: "img_1", Prompt: "a miniature poodle", Alt: "Poodle", Format: "vector", Status: "ready"}},
			},
		})
		if err != nil {
			t.Fatalf("Plan edit: %v", err)
		}
		if !strings.Contains(capturedPrompt, `"edit":"Add the French Bulldog"`) || !strings.Contains(capturedPrompt, `"current_page"`) {
			t.Errorf("expected edit and current_page in input: %s", capturedPrompt)
		}
	})
}
