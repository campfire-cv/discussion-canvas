package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/yoavschneider/discussion-canvas/server/internal/htmlgen"
	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
	"github.com/yoavschneider/discussion-canvas/server/prompts"
)

// HTMLPlanner uses an LLM (Gemini) to plan a semantic HTML <div> page and its
// separate F13 image specifications.
type HTMLPlanner struct {
	model Model
}

var _ htmlgen.Planner = (*HTMLPlanner)(nil)

func NewHTMLPlanner(model Model) *HTMLPlanner {
	return &HTMLPlanner{model: model}
}

var htmlPlannerTools = []mcp.Tool{
	{
		Name:        "render_html_page",
		Description: "Return a semantic HTML <div> page fragment and the list of separate F13 drawings/icons referenced by data-image-id inside it.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["layout", "html", "images"],
			"properties": {
				"layout": {
					"type": "string",
					"enum": ["comparison", "diagram", "scene", "timeline", "flow", "grid", "split", "ranking", "hierarchy"],
					"description": "Primary visual layout of the page."
				},
				"html": {
					"type": "string",
					"description": "A single root <div class=\"dc-page dc-layout-...\">...</div> fragment using semantic dc-* classes and <img class=\"dc-img\" data-image-id=\"...\" alt=\"...\"> placeholders. No <style>, <script>, inline style attributes, or inline <svg>."
				},
				"images": {
					"type": "array",
					"maxItems": 12,
					"description": "Each visual element, icon, drawing, diagram, chart, or map to be generated separately by F13 in parallel.",
					"items": {
						"type": "object",
						"required": ["id", "prompt", "alt"],
						"properties": {
							"id": {"type": "string", "description": "Unique slot id matching data-image-id in html (e.g. img_1)."},
							"prompt": {"type": "string", "description": "Concise, self-contained F13 drawing prompt for this single element."},
							"alt": {"type": "string", "description": "Accessible description of the element."},
							"format": {"type": "string", "enum": ["vector", "color", "pixel_art", "photo"]}
						}
					}
				}
			}
		}`),
	},
}

func (p *HTMLPlanner) Plan(ctx context.Context, req htmlgen.Request) (htmlgen.Plan, error) {
	if err := req.Validate(); err != nil {
		return htmlgen.Plan{}, err
	}
	type finding struct {
		Title   string `json:"title"`
		Snippet string `json:"snippet"`
	}
	type prevImage struct {
		ID     string `json:"id"`
		Prompt string `json:"prompt"`
		Alt    string `json:"alt,omitempty"`
		Format string `json:"format,omitempty"`
	}
	type prevPage struct {
		Layout string      `json:"layout,omitempty"`
		HTML   string      `json:"html"`
		Images []prevImage `json:"images"`
	}
	input := struct {
		Title       string    `json:"title"`
		Subtitle    string    `json:"subtitle,omitempty"`
		Prompt      string    `json:"prompt"`
		DesignBrief string    `json:"design_brief,omitempty"`
		Edit        string    `json:"edit,omitempty"`
		CurrentPage *prevPage `json:"current_page,omitempty"`
		Findings    []finding `json:"findings,omitempty"`
	}{
		Title:       strings.TrimSpace(req.Title),
		Subtitle:    strings.TrimSpace(req.Subtitle),
		Prompt:      strings.TrimSpace(req.Prompt),
		DesignBrief: strings.TrimSpace(req.DesignBrief),
		Edit:        strings.TrimSpace(req.Edit),
	}
	if req.Previous != nil && strings.TrimSpace(req.Previous.HTML) != "" {
		cp := &prevPage{
			Layout: req.Previous.Layout,
			HTML:   req.Previous.HTML,
		}
		for _, img := range req.Previous.Images {
			cp.Images = append(cp.Images, prevImage{
				ID:     img.ID,
				Prompt: img.Prompt,
				Alt:    img.Alt,
				Format: img.Format,
			})
		}
		input.CurrentPage = cp
	}
	for _, f := range req.Findings[:min(len(req.Findings), 12)] {
		snippet := []rune(f.Snippet)
		input.Findings = append(input.Findings, finding{
			Title:   f.Title,
			Snippet: string(snippet[:min(len(snippet), 400)]),
		})
	}

	raw, err := json.Marshal(input)
	if err != nil {
		return htmlgen.Plan{}, fmt.Errorf("encode HTML planning input: %w", err)
	}
	resp, err := p.model.Generate(ctx, prompts.HTMLVisualizer(), []Message{{Role: RoleUser, Text: string(raw)}}, htmlPlannerTools)
	if err != nil {
		return htmlgen.Plan{}, fmt.Errorf("plan HTML page: %w", err)
	}
	if len(resp.ToolCalls) != 1 {
		return htmlgen.Plan{}, fmt.Errorf("plan HTML page: expected one tool call, got %d", len(resp.ToolCalls))
	}
	call := resp.ToolCalls[0]
	if call.Name != "render_html_page" {
		return htmlgen.Plan{}, fmt.Errorf("plan HTML page: unexpected tool %q", call.Name)
	}
	var plan htmlgen.Plan
	if err := json.Unmarshal(call.Args, &plan); err != nil {
		return htmlgen.Plan{}, fmt.Errorf("decode HTML page plan: %w", err)
	}
	if err := plan.Validate(); err != nil {
		return htmlgen.Plan{}, err
	}
	return plan, nil
}
