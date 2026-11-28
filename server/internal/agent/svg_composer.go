package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
	"github.com/yoavschneider/discussion-canvas/server/internal/svggen"
	"github.com/yoavschneider/discussion-canvas/server/prompts"
)

const DefaultSVGPlannerModel = "gemini-3.6-flash"

// SVGComposer plans illustrated comparisons and delegates individual drawings to the SVG generator.
type SVGComposer struct {
	model Model
	draw  svggen.Generator
}

func NewSVGComposer(model Model, draw svggen.Generator) *SVGComposer {
	return &SVGComposer{model: model, draw: draw}
}

var _ svggen.Generator = (*SVGComposer)(nil)

var svgCompositionTools = []mcp.Tool{
	{
		Name:        "render_single_svg",
		Description: "Render the original request as one drawing, chart, map, or diagram.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
	},
	{
		Name:        "compose_comparison",
		Description: "Arrange an illustrated comparison by its columns and rows. Each row requests one drawing and specifies the text placed beside it.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["columns", "rows"],
			"properties": {
				"columns": {"type": "array", "items": {"type": "string"}, "minItems": 1, "maxItems": 5},
				"rows": {"type": "array", "minItems": 2, "maxItems": 6, "items": {
					"type": "object",
					"required": ["subject", "values", "icon_prompt"],
					"properties": {
						"subject": {"type": "string"},
						"values": {"type": "array", "items": {"type": "string"}, "description": "One value per column in order."},
						"icon_prompt": {"type": "string", "description": "A short drawing prompt for this subject alone."}
					}
				}}
			}
		}`),
	},
}

func (c *SVGComposer) Generate(ctx context.Context, req svggen.Request) (svggen.Result, error) {
	if err := req.Validate(); err != nil {
		return svggen.Result{}, err
	}
	// Explicit chart and diagram data already define what to render.
	if req.Style == svggen.StyleChart || req.Style == svggen.StyleDiagram || len(req.Series) > 0 || len(req.Steps) > 0 {
		return c.draw.Generate(ctx, req)
	}

	type finding struct {
		Title   string `json:"title"`
		Snippet string `json:"snippet"`
	}
	input := struct {
		Title       string    `json:"title"`
		Prompt      string    `json:"prompt"`
		DesignBrief string    `json:"design_brief,omitempty"`
		Findings    []finding `json:"findings,omitempty"`
	}{Title: req.Title, Prompt: req.Prompt, DesignBrief: req.DesignBrief}
	for _, f := range req.Findings[:min(len(req.Findings), 12)] {
		snippet := []rune(f.Snippet)
		input.Findings = append(input.Findings, finding{Title: f.Title, Snippet: string(snippet[:min(len(snippet), 400)])})
	}
	message, err := json.Marshal(input)
	if err != nil {
		return svggen.Result{}, fmt.Errorf("encode SVG planning input: %w", err)
	}
	plan, err := c.model.Generate(ctx, prompts.SVGComposition(), []Message{{Role: RoleUser, Text: string(message)}}, svgCompositionTools)
	if err != nil {
		return svggen.Result{}, fmt.Errorf("plan SVG: %w", err)
	}
	if len(plan.ToolCalls) != 1 {
		return svggen.Result{}, fmt.Errorf("plan SVG: expected one tool call, got %d", len(plan.ToolCalls))
	}
	call := plan.ToolCalls[0]
	switch call.Name {
	case "render_single_svg":
		return c.draw.Generate(ctx, req)
	case "compose_comparison":
		var comparison svggen.Comparison
		if err := json.Unmarshal(call.Args, &comparison); err != nil {
			return svggen.Result{}, fmt.Errorf("decode comparison plan: %w", err)
		}
		if err := comparison.Validate(); err != nil {
			return svggen.Result{}, err
		}
		icons := make([]svggen.Result, len(comparison.Rows))
		for i, row := range comparison.Rows {
			if err := ctx.Err(); err != nil {
				return svggen.Result{}, err
			}
			icon, err := c.draw.Generate(ctx, svggen.Request{Title: strings.TrimSpace(row.Subject), Prompt: strings.TrimSpace(row.IconPrompt), Style: svggen.StyleCard})
			if err != nil {
				return svggen.Result{}, fmt.Errorf("draw comparison icon for %q: %w", row.Subject, err)
			}
			icons[i] = icon
		}
		return svggen.RenderComparison(req, comparison, icons)
	default:
		return svggen.Result{}, fmt.Errorf("plan SVG: unknown tool %q", call.Name)
	}
}
