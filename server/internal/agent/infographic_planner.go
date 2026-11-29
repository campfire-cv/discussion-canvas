package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/infographic"
	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
	"github.com/yoavschneider/discussion-canvas/server/prompts"
)

// InfographicPlanner uses an LLM (Gemini) to plan structured infographic data for D3
// and its separate F13 icon/illustration specifications.
type InfographicPlanner struct {
	model Model
}

var _ infographic.Planner = (*InfographicPlanner)(nil)

func NewInfographicPlanner(model Model) *InfographicPlanner {
	return &InfographicPlanner{model: model}
}

var infographicPlannerTools = []mcp.Tool{
	{
		Name:        "render_infographic",
		Description: "Return a D3 infographic layout, ordered items, and their separate F13 icon specifications.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["layout", "items", "icons"],
			"properties": {
				"layout": {
					"type": "string",
					"enum": ["list", "steps", "comparison", "quadrant", "funnel", "timeline", "hierarchy", "bar", "range", "map"]
				},
				"description": {"type": "string", "description": "Subtitle: one lively line with the takeaway or tension, never a description of the chart (no 'A comparison matrix comparing…')."},
				"unit": {"type": "string", "description": "Shared unit of every value on a bar or range chart, e.g. EUR / year."},
				"route": {"type": "boolean", "description": "Map only: connect the items in order as a walking or travel route."},
				"hero_icon_id": {"type": "string", "description": "Icon slot drawn large in the page header: the page's lead illustration."},
				"series": {
					"type": "array",
					"maxItems": 4,
					"description": "Bar and range only: the subjects measured side by side in every row (e.g. two breeds).",
					"items": {
						"type": "object",
						"required": ["id", "label"],
						"properties": {
							"id": {"type": "string"},
							"label": {"type": "string"}
						}
					}
				},
				"items": {
					"type": "array",
					"minItems": 1,
					"maxItems": 12,
					"items": {
						"type": "object",
						"required": ["id", "label"],
						"properties": {
							"id": {"type": "string", "description": "Unique stable item id using only letters, digits and underscores."},
							"label": {"type": "string"},
							"description": {"type": "string"},
							"value": {"type": "number", "description": "Point value for bar and funnel; typical value inside a range."},
							"low": {"type": "number", "description": "Interval start for bar or range (needs high)."},
							"high": {"type": "number", "description": "Interval end for bar or range (needs low)."},
							"values": {
								"type": "array",
								"description": "With series: one measurement per series id.",
								"items": {
									"type": "object",
									"required": ["series"],
									"properties": {
										"series": {"type": "string"},
										"value": {"type": "number"},
										"low": {"type": "number"},
										"high": {"type": "number"}
									}
								}
							},
							"facts": {
								"type": "array",
								"maxItems": 8,
								"description": "Comparison: short values for the same criteria, in the same order, on every item.",
								"items": {
									"type": "object",
									"required": ["label", "value"],
									"properties": {
										"label": {"type": "string", "description": "Criterion, e.g. Size."},
										"value": {"type": "string", "description": "A few words, e.g. 28–38 cm."}
									}
								}
							},
							"date": {"type": "string", "description": "Date or period for a timeline item."},
							"lat": {"type": "number", "description": "Map only: the place's real latitude (WGS84)."},
							"lon": {"type": "number", "description": "Map only: the place's real longitude (WGS84)."},
							"address": {"type": "string", "description": "Map only: the full street address from the findings, with postcode and city (e.g. Weserstraße 166, 12045 Berlin). The server geocodes it to place the pin exactly."},
							"parent_id": {"type": "string", "description": "Hierarchy only. Omit for the single root."},
							"icon_id": {"type": "string", "description": "Matches a slot in icons, e.g. img_1."}
						}
					}
				},
				"icons": {
					"type": "array",
					"maxItems": 12,
					"description": "Each icon or illustration to be generated separately by F13 in parallel.",
					"items": {
						"type": "object",
						"required": ["id", "prompt", "alt"],
						"properties": {
							"id": {"type": "string", "description": "Unique slot id matching an item icon_id (e.g. img_1)."},
							"prompt": {"type": "string", "description": "Concise, self-contained F13 drawing prompt for one subject with no text baked in."},
							"alt": {"type": "string", "description": "Accessible description of the icon."},
							"format": {"type": "string", "enum": ["vector", "color", "pixel_art"]},
							"logo": {"type": "string", "description": "When the subject is a real product, company, service or technology with a well-known logo: its Simple Icons slug (lowercase brand name, no spaces, e.g. googlegemini, mongodb, go, react, openstreetmap). The real logo is shown instead of a drawing; prompt is drawn only if no logo is found."}
						}
					}
				}
			}
		}`),
	},
}

func (p *InfographicPlanner) Plan(ctx context.Context, req infographic.Request) (infographic.Plan, error) {
	if err := req.Validate(); err != nil {
		return infographic.Plan{}, err
	}
	type finding struct {
		Title   string `json:"title"`
		Snippet string `json:"snippet"`
	}
	type prevIcon struct {
		ID     string `json:"id"`
		Prompt string `json:"prompt"`
		Alt    string `json:"alt,omitempty"`
		Format string `json:"format,omitempty"`
		Logo   string `json:"logo,omitempty"`
	}
	type prevInfographic struct {
		infographic.Spec
		Icons []prevIcon `json:"icons"`
	}
	input := struct {
		Title              string                `json:"title"`
		Prompt             string                `json:"prompt"`
		DesignBrief        string                `json:"design_brief,omitempty"`
		HeroPrompt         string                `json:"hero_prompt,omitempty"`
		Edit               string                `json:"edit,omitempty"`
		CurrentInfographic *prevInfographic      `json:"current_infographic,omitempty"`
		Findings           []finding             `json:"findings,omitempty"`
		DocumentImages     []infographic.Picture `json:"document_images,omitempty"`
	}{
		Title:          strings.TrimSpace(req.Title),
		Prompt:         strings.TrimSpace(req.Prompt),
		DesignBrief:    strings.TrimSpace(req.DesignBrief),
		HeroPrompt:     strings.TrimSpace(req.HeroPrompt),
		Edit:           strings.TrimSpace(req.Edit),
		DocumentImages: req.Pictures,
	}
	if req.Previous != nil {
		ci := &prevInfographic{Spec: req.Previous.Spec, Icons: []prevIcon{}}
		for _, ic := range req.Previous.Icons {
			ci.Icons = append(ci.Icons, prevIcon{
				ID:     ic.ID,
				Prompt: ic.Prompt,
				Alt:    ic.Alt,
				Format: ic.Format,
				Logo:   ic.Logo,
			})
		}
		input.CurrentInfographic = ci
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
		return infographic.Plan{}, fmt.Errorf("encode infographic planning input: %w", err)
	}
	history := []Message{{Role: RoleUser, Text: string(raw)}}
	start := time.Now()
	revision := "" // why a second planning call was needed
	defer func() {
		slog.Info("infographic planned", "session_id", req.SessionID, "ms", time.Since(start).Milliseconds(),
			"revised", revision != "", "revision_reason", revision)
	}()
	plan, call, resp, err := p.attempt(ctx, history)
	if err != nil && call == nil {
		return infographic.Plan{}, err
	}
	// One revision round: an invalid plan, or a valid one that would read as text
	// (comparison without facts, no hero), goes back to the model with the reasons.
	// A hero supplied by the caller counts: it is already being drawn.
	feedback := ""
	if err != nil {
		feedback = err.Error()
	} else {
		plan.SetHero(req.HeroPrompt, req.Title)
		if issues := plan.Critique(); len(issues) > 0 {
			feedback = "Revise the plan and call render_infographic again:\n- " + strings.Join(issues, "\n- ")
		}
	}
	if feedback == "" {
		return plan, nil
	}
	revision = feedback
	history = append(history,
		Message{Role: RoleModel, Text: resp.Text, ToolCalls: resp.ToolCalls, Raw: resp.Raw},
		Message{Role: RoleTool, ToolResults: []ToolResult{{CallID: call.ID, Name: call.Name, Error: feedback}}},
	)
	revised, _, _, rerr := p.attempt(ctx, history)
	if rerr == nil {
		revised.SetHero(req.HeroPrompt, req.Title)
		return revised, nil
	}
	if err != nil {
		return infographic.Plan{}, rerr
	}
	return plan, nil // keep the valid first plan when the revision fails
}

// attempt runs one planning call. call is non-nil when the model answered with a
// render_infographic call, even if its plan did not decode or validate.
func (p *InfographicPlanner) attempt(ctx context.Context, history []Message) (infographic.Plan, *ToolCall, Response, error) {
	resp, err := p.model.Generate(ctx, prompts.Infographic(), history, infographicPlannerTools)
	if err != nil {
		return infographic.Plan{}, nil, resp, fmt.Errorf("plan infographic: %w", err)
	}
	if len(resp.ToolCalls) != 1 {
		return infographic.Plan{}, nil, resp, fmt.Errorf("plan infographic: expected one tool call, got %d", len(resp.ToolCalls))
	}
	call := resp.ToolCalls[0]
	if call.Name != "render_infographic" {
		return infographic.Plan{}, nil, resp, fmt.Errorf("plan infographic: unexpected tool %q", call.Name)
	}
	var plan infographic.Plan
	if err := json.Unmarshal(call.Args, &plan); err != nil {
		return infographic.Plan{}, &call, resp, fmt.Errorf("decode infographic plan: %w", err)
	}
	if err := plan.Validate(); err != nil {
		return infographic.Plan{}, &call, resp, err
	}
	return plan, &call, resp, nil
}
