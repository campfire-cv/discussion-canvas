package agent_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/yoavschneider/discussion-canvas/server/internal/agent"
	"github.com/yoavschneider/discussion-canvas/server/internal/svggen"
)

// countingDraw records which icon prompts were actually drawn.
type countingDraw struct {
	mu      sync.Mutex
	prompts []string
	inner   svggen.Generator
}

func (c *countingDraw) Generate(ctx context.Context, req svggen.Request) (svggen.Result, error) {
	c.mu.Lock()
	c.prompts = append(c.prompts, req.Prompt)
	c.mu.Unlock()
	return c.inner.Generate(ctx, req)
}

func TestSVGComposerEditKeepsRowsReusesIconsAndHighlights(t *testing.T) {
	ctx := t.Context()
	first := agent.Response{ToolCalls: []agent.ToolCall{{Name: "compose_comparison", Args: json.RawMessage(`{
		"columns": ["Adult weight"],
		"rows": [
			{"subject":"Labrador","values":["25–36 kg"],"icon_prompt":"A Labrador","highlight":true},
			{"subject":"Border Collie","values":["14–25 kg"],"icon_prompt":"A Border Collie"}
		]}`)}}}
	edited := agent.Response{ToolCalls: []agent.ToolCall{{Name: "compose_comparison", Args: json.RawMessage(`{
		"columns": ["Adult weight"],
		"rows": [
			{"subject":"Labrador","values":["25–36 kg"],"icon_prompt":"A Labrador"},
			{"subject":"Border Collie","values":["14–25 kg"],"icon_prompt":"A Border Collie"},
			{"subject":"French Bulldog","values":["8–13 kg"],"icon_prompt":"A French Bulldog","highlight":true}
		]}`)}}}
	model := agent.NewScripted(first, edited)
	draw := &countingDraw{inner: svggen.NewMock()}
	composer := agent.NewSVGComposer(model, draw)

	req := svggen.Request{Title: "Dog weights", Prompt: "Compare Labrador and Border Collie weights"}
	res, err := composer.Generate(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if res.Comparison == nil || res.Comparison.Rows[0].Highlight {
		t.Fatalf("a fresh comparison is returned with no highlights, got %+v", res.Comparison)
	}
	if strings.Contains(string(res.SVG), "#e8472f") {
		t.Fatal("fresh comparison should not use the highlight colour")
	}

	req.Prompt = "Compare Labrador, Border Collie and French Bulldog weights"
	req.Edit = "Add the French Bulldog, my sister has one."
	req.Previous = res.Comparison
	res, err = composer.Generate(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if got := draw.prompts; len(got) != 3 || got[2] != "A French Bulldog" {
		t.Fatalf("only the added row's icon should be drawn on the edit, drew %q", got)
	}
	calls := model.Calls()
	input := calls[1].History[0].Text
	if !strings.Contains(input, `"edit":"Add the French Bulldog, my sister has one."`) || !strings.Contains(input, `"current_comparison"`) || !strings.Contains(input, "Border Collie") {
		t.Fatalf("planner input should carry the edit and the current comparison: %s", input)
	}
	if rows := res.Comparison.Rows; len(rows) != 3 || rows[0].Highlight || !rows[2].Highlight {
		t.Fatalf("only the added row should be highlighted: %+v", rows)
	}
	if !strings.Contains(string(res.SVG), "#e8472f") {
		t.Fatal("edited comparison should mark the added row in the highlight colour")
	}
}
