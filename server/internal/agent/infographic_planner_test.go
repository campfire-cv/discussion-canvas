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

func TestInfographicPlannerRevisesTextOnlyComparison(t *testing.T) {
	sparse := `{"layout": "comparison", "items": [
		{"id": "barolo", "label": "Barolo", "description": "The King of Wines: firmer, highly structured"},
		{"id": "barbaresco", "label": "Barbaresco", "description": "The Queen of Wines: aromatic, softer"}
	], "icons": []}`
	rich := `{"layout": "comparison", "hero_icon_id": "hero", "items": [
		{"id": "barolo", "label": "Barolo", "icon_id": "img_1", "facts": [
			{"label": "Style", "value": "Firm, structured"}, {"label": "Aging", "value": "38 months"}, {"label": "Area", "value": "SW of Alba"}]},
		{"id": "barbaresco", "label": "Barbaresco", "icon_id": "img_2", "facts": [
			{"label": "Style", "value": "Aromatic, softer"}, {"label": "Aging", "value": "26 months"}, {"label": "Area", "value": "Near the Tanaro"}]}
	], "icons": [
		{"id": "hero", "prompt": "Piedmont vineyard hills", "alt": "Vineyards"},
		{"id": "img_1", "prompt": "a Barolo bottle", "alt": "Barolo"},
		{"id": "img_2", "prompt": "a Barbaresco bottle", "alt": "Barbaresco"}
	]}`
	var feedback string
	calls := 0
	model := NewScripted()
	model.SetFallback(func(_ context.Context, _ string, history []Message) (Response, error) {
		calls++
		args := sparse
		if calls > 1 {
			last := history[len(history)-1]
			if len(last.ToolResults) == 1 {
				feedback = last.ToolResults[0].Error
			}
			args = rich
		}
		return Response{ToolCalls: []ToolCall{{ID: "c", Name: "render_infographic", Args: json.RawMessage(args)}}}, nil
	})
	plan, err := NewInfographicPlanner(model).Plan(context.Background(), infographic.Request{Title: "Barolo vs Barbaresco"})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 || !strings.Contains(feedback, "facts") || !strings.Contains(feedback, "hero_icon_id") {
		t.Fatalf("calls=%d feedback=%q", calls, feedback)
	}
	if plan.HeroIconID != "hero" || len(plan.Items[0].Facts) != 3 || len(plan.Icons) != 3 {
		t.Fatalf("revised plan not used: %+v", plan)
	}
}

func TestInfographicPlannerAcceptsSuppliedHero(t *testing.T) {
	const args = `{"layout": "bar", "items": [
		{"id": "a", "label": "A", "value": 3}, {"id": "b", "label": "B", "value": 1}
	], "icons": []}`
	calls := 0
	var input string
	model := NewScripted()
	model.SetFallback(func(_ context.Context, _ string, history []Message) (Response, error) {
		calls++
		input = history[0].Text
		return Response{ToolCalls: []ToolCall{{ID: "c", Name: "render_infographic", Args: json.RawMessage(args)}}}, nil
	})
	plan, err := NewInfographicPlanner(model).Plan(context.Background(), infographic.Request{Title: "Ranking", HeroPrompt: "a podium scene"})
	if err != nil {
		t.Fatal(err)
	}
	// The supplied hero satisfies the critique: no revision round for a missing hero.
	if calls != 1 || !strings.Contains(input, `"hero_prompt":"a podium scene"`) {
		t.Fatalf("calls=%d input=%s", calls, input)
	}
	if plan.HeroIconID != "hero" || len(plan.Icons) != 1 || plan.Icons[0].Prompt != "a podium scene" {
		t.Fatalf("hero not in plan: %+v", plan)
	}
}
