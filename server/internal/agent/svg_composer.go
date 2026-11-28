package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
	"github.com/yoavschneider/discussion-canvas/server/internal/svggen"
	"github.com/yoavschneider/discussion-canvas/server/prompts"
)

const DefaultSVGPlannerModel = "gemini-3.6-flash"

// SVGComposer plans illustrated comparisons and delegates individual drawings to the SVG generator.
// It keeps the icons it drew, so an edit that adds one row redraws only that row.
type SVGComposer struct {
	model Model
	draw  svggen.Generator

	mu    sync.Mutex
	icons map[string]svggen.Result // by iconKey
}

// maxCachedIcons bounds the icon cache; when full it starts over.
const maxCachedIcons = 256

func NewSVGComposer(model Model, draw svggen.Generator) *SVGComposer {
	return &SVGComposer{model: model, draw: draw, icons: map[string]svggen.Result{}}
}

func iconKey(prompt string, photo bool) string {
	return fmt.Sprintf("%t\x00%s", photo, prompt)
}

func (c *SVGComposer) cachedIcon(key string) (svggen.Result, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	icon, ok := c.icons[key]
	return icon, ok
}

func (c *SVGComposer) cacheIcon(key string, icon svggen.Result) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.icons) >= maxCachedIcons {
		clear(c.icons)
	}
	c.icons[key] = icon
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
				"layout": {"type": "string", "enum": ["table", "row", "grid", "circle", "triangle"]},
				"show_title": {"type": "boolean", "description": "Show the canvas title as a visible heading when explicitly requested."},
				"columns": {"type": "array", "items": {"type": "string"}, "minItems": 1, "maxItems": 5},
				"rows": {"type": "array", "minItems": 2, "maxItems": 6, "items": {
					"type": "object",
					"required": ["subject", "values", "icon_prompt"],
					"properties": {
						"subject": {"type": "string"},
						"values": {"type": "array", "items": {"type": "string"}, "description": "One value per column in order."},
						"icon_prompt": {"type": "string", "description": "A short drawing prompt for this subject alone."},
						"icon_format": {"type": "string", "enum": ["vector", "color", "pixel_art", "photo"]},
						"highlight": {"type": "boolean", "description": "When applying an edit: true for rows the edit added or changed."}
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
		Title       string             `json:"title"`
		Prompt      string             `json:"prompt"`
		DesignBrief string             `json:"design_brief,omitempty"`
		Edit        string             `json:"edit,omitempty"`
		Current     *svggen.Comparison `json:"current_comparison,omitempty"`
		Findings    []finding          `json:"findings,omitempty"`
	}{Title: req.Title, Prompt: req.Prompt, DesignBrief: req.DesignBrief, Edit: strings.TrimSpace(req.Edit)}
	if input.Edit != "" && req.Previous != nil {
		current := *req.Previous
		current.Rows = slices.Clone(current.Rows)
		for i := range current.Rows {
			current.Rows[i].Highlight = false // highlights mark the latest edit only
		}
		input.Current = &current
	}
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
		if input.Current == nil {
			// Highlights mark what an edit changed; a fresh comparison has none.
			for i := range comparison.Rows {
				comparison.Rows[i].Highlight = false
			}
		}
		comparison.FitLayout()
		if err := comparison.Validate(); err != nil {
			return svggen.Result{}, err
		}
		icons, err := c.drawIcons(ctx, comparison.Rows, false)
		if err != nil {
			return svggen.Result{}, err
		}
		result, err := svggen.RenderComparison(req, comparison, icons)
		if err == nil && slices.ContainsFunc(comparison.Rows, func(row svggen.ComparisonRow) bool { return row.IconFormat == "photo" }) {
			result.Upgrade = func(ctx context.Context) (svggen.Result, error) {
				pictures, err := c.drawIcons(ctx, comparison.Rows, true)
				if err != nil {
					return svggen.Result{}, err
				}
				updated := slices.Clone(icons)
				available := false
				for i, picture := range pictures {
					if len(picture.RasterPNG) > 0 {
						updated[i].RasterPNG = picture.RasterPNG
						available = true
					}
				}
				if !available {
					return svggen.Result{}, fmt.Errorf("Espresso did not return any requested pictures")
				}
				return svggen.RenderComparison(req, comparison, updated)
			}
		}
		return result, err
	default:
		return svggen.Result{}, fmt.Errorf("plan SVG: unknown tool %q", call.Name)
	}
}

func (c *SVGComposer) drawIcons(ctx context.Context, rows []svggen.ComparisonRow, photos bool) ([]svggen.Result, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	icons := make([]svggen.Result, len(rows))
	var drawings sync.WaitGroup
	for i, row := range rows {
		if photos && row.IconFormat != "photo" {
			continue
		}
		drawings.Go(func() {
			if ctx.Err() != nil {
				return
			}
			prompt := strings.TrimSpace(row.IconPrompt)
			switch row.IconFormat {
			case "color":
				prompt += " Full-color illustration."
			case "pixel_art":
				prompt += " Full-color pixel art icon."
			}
			key := iconKey(prompt, photos)
			if icon, ok := c.cachedIcon(key); ok {
				icons[i] = icon
				return
			}
			icon, err := c.draw.Generate(ctx, svggen.Request{Title: strings.TrimSpace(row.Subject), Prompt: prompt, Style: svggen.StyleCard, Photo: photos})
			if err != nil {
				cancel(fmt.Errorf("draw comparison icon for %q: %w", row.Subject, err))
				return
			}
			c.cacheIcon(key, icon)
			icons[i] = icon
		})
	}
	drawings.Wait()
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}
	return icons, nil
}
