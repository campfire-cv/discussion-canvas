package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/yoavschneider/discussion-canvas/server/internal/htmlgen"
	"github.com/yoavschneider/discussion-canvas/server/internal/infographic"
	"github.com/yoavschneider/discussion-canvas/server/internal/research"
)

func TestInfographicPlanner(t *testing.T) {
	t.Run("plans D3 data with separate F13 icons", func(t *testing.T) {
		var capturedPrompt string
		model := NewScripted()
		model.SetFallback(func(_ context.Context, system string, history []Message) (Response, error) {
			if !strings.Contains(system, "render_infographic") {
				t.Errorf("expected infographic system prompt, got %q", system)
			}
			capturedPrompt = history[0].Text
			return Response{
				ToolCalls: []ToolCall{{
					ID:   "call_1",
					Name: "render_infographic",
					Args: json.RawMessage(`{
						"layout": "steps",
						"items": [
							{"id": "roast", "label": "Roast", "icon_id": "img_1"},
							{"id": "brew", "label": "Brew", "icon_id": "img_2"}
						],
						"icons": [
							{"id": "img_1", "prompt": "roasted coffee beans", "alt": "Coffee beans", "format": "vector"},
							{"id": "img_2", "prompt": "a pour-over coffee dripper", "alt": "Coffee dripper", "format": "color"}
						]
					}`),
				}},
			}, nil
		})

		planner := NewInfographicPlanner(model)
		plan, err := planner.Plan(context.Background(), infographic.Request{
			Title:    "How Coffee Is Made",
			Prompt:   "Show the steps from roasting to brewing",
			Findings: []research.Finding{{Title: "Roasting", Snippet: "Green beans are roasted at 200C."}},
		})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		if plan.Layout != "steps" || len(plan.Items) != 2 || plan.Items[0].IconID != "img_1" {
			t.Errorf("unexpected layout: %+v", plan.Spec)
		}
		if len(plan.Icons) != 2 {
			t.Fatalf("len(icons)=%d, want 2", len(plan.Icons))
		}
		if !strings.Contains(capturedPrompt, "How Coffee Is Made") || !strings.Contains(capturedPrompt, "Green beans are roasted at 200C.") {
			t.Errorf("unexpected planner input: %s", capturedPrompt)
		}
	})

	t.Run("passes current_infographic on edit", func(t *testing.T) {
		var capturedPrompt string
		model := NewScripted()
		model.SetFallback(func(_ context.Context, _ string, history []Message) (Response, error) {
			capturedPrompt = history[0].Text
			return Response{
				ToolCalls: []ToolCall{{
					ID:   "call_1",
					Name: "render_infographic",
					Args: json.RawMessage(`{
						"layout": "comparison",
						"items": [
							{"id": "poodle", "label": "Poodle", "icon_id": "img_1"},
							{"id": "bulldog", "label": "French Bulldog", "icon_id": "img_2"}
						],
						"icons": [
							{"id": "img_1", "prompt": "a miniature poodle", "alt": "Poodle", "format": "vector"},
							{"id": "img_2", "prompt": "a french bulldog", "alt": "French Bulldog", "format": "vector"}
						]
					}`),
				}},
			}, nil
		})

		planner := NewInfographicPlanner(model)
		_, err := planner.Plan(context.Background(), infographic.Request{
			Title:  "Dog Breeds",
			Prompt: "Compare Poodle and French Bulldog",
			Edit:   "Add the French Bulldog",
			Previous: &infographic.Data{
				Spec: infographic.Spec{
					Layout: "list",
					Items:  []infographic.Item{{ID: "poodle", Label: "Poodle", IconID: "img_1"}},
				},
				Icons: []htmlgen.ImageState{{ID: "img_1", Prompt: "a miniature poodle", Alt: "Poodle", Format: "vector", Status: "ready"}},
			},
		})
		if err != nil {
			t.Fatalf("Plan edit: %v", err)
		}
		if !strings.Contains(capturedPrompt, `"edit":"Add the French Bulldog"`) || !strings.Contains(capturedPrompt, `"current_infographic":{"layout":"list","items":[{"id":"poodle"`) {
			t.Errorf("expected edit and current_infographic in input: %s", capturedPrompt)
		}
	})
}
