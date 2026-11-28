package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"google.golang.org/genai"

	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
)

const DefaultModelName = "gemini-3.8-flash"

// GeminiOptions configures the Gemini LLM client.
type GeminiOptions struct {
	APIKey     string
	Model      string
	HTTPClient *http.Client
}

// Gemini implements Model using google.golang.org/genai with function calling.
type Gemini struct {
	client *genai.Client
	model  string
}

var _ Model = (*Gemini)(nil)

// NewGemini creates a Gemini Model client.
func NewGemini(ctx context.Context, opts GeminiOptions) (*Gemini, error) {
	if strings.TrimSpace(opts.APIKey) == "" {
		return nil, errors.New("agent gemini: GEMINI_API_KEY is required")
	}
	model := strings.TrimSpace(opts.Model)
	if model == "" {
		model = DefaultModelName
	}
	cc := &genai.ClientConfig{
		APIKey:     opts.APIKey,
		Backend:    genai.BackendGeminiAPI,
		HTTPClient: opts.HTTPClient,
	}
	client, err := genai.NewClient(ctx, cc)
	if err != nil {
		return nil, fmt.Errorf("agent gemini new client: %w", err)
	}
	return &Gemini{
		client: client,
		model:  model,
	}, nil
}

func (g *Gemini) Generate(ctx context.Context, system string, history []Message, tools []mcp.Tool) (Response, error) {
	contents, err := toGenAIContents(history)
	if err != nil {
		return Response{}, fmt.Errorf("agent gemini build contents: %w", err)
	}
	decls, err := toGenAITools(tools)
	if err != nil {
		return Response{}, fmt.Errorf("agent gemini build tools: %w", err)
	}

	cfg := &genai.GenerateContentConfig{}
	if strings.TrimSpace(system) != "" {
		cfg.SystemInstruction = genai.NewContentFromText(system, genai.RoleUser)
	}
	if len(decls) > 0 {
		cfg.Tools = []*genai.Tool{{FunctionDeclarations: decls}}
	}

	resp, err := g.client.Models.GenerateContent(ctx, g.model, contents, cfg)
	if err != nil {
		return Response{}, fmt.Errorf("agent gemini generate (%s): %w", g.model, err)
	}
	if len(resp.Candidates) == 0 || resp.Candidates[0].Content == nil {
		return Response{}, nil
	}

	candContent := resp.Candidates[0].Content
	var textParts []string
	var calls []ToolCall
	for _, p := range candContent.Parts {
		if p == nil {
			continue
		}
		if p.Text != "" && !p.Thought {
			textParts = append(textParts, p.Text)
		}
		if p.FunctionCall != nil {
			argsRaw, err := json.Marshal(p.FunctionCall.Args)
			if err != nil {
				return Response{}, fmt.Errorf("agent gemini marshal function call args: %w", err)
			}
			calls = append(calls, ToolCall{
				ID:   p.FunctionCall.ID,
				Name: p.FunctionCall.Name,
				Args: argsRaw,
			})
		}
	}

	return Response{
		Text:      strings.Join(textParts, ""),
		ToolCalls: calls,
		Raw:       candContent,
	}, nil
}

func toGenAIContents(history []Message) ([]*genai.Content, error) {
	out := make([]*genai.Content, 0, len(history))
	for _, m := range history {
		if rawContent, ok := m.Raw.(*genai.Content); ok && rawContent != nil && m.Role == RoleModel {
			out = append(out, rawContent)
			continue
		}
		switch m.Role {
		case RoleUser:
			out = append(out, genai.NewContentFromText(m.Text, genai.RoleUser))
		case RoleModel:
			var parts []*genai.Part
			if m.Text != "" {
				parts = append(parts, genai.NewPartFromText(m.Text))
			}
			for _, tc := range m.ToolCalls {
				var argsMap map[string]any
				if len(tc.Args) > 0 {
					if err := json.Unmarshal(tc.Args, &argsMap); err != nil {
						return nil, fmt.Errorf("unmarshal tool call %s args: %w", tc.Name, err)
					}
				}
				part := genai.NewPartFromFunctionCall(tc.Name, argsMap)
				if tc.ID != "" && part.FunctionCall != nil {
					part.FunctionCall.ID = tc.ID
				}
				parts = append(parts, part)
			}
			out = append(out, genai.NewContentFromParts(parts, genai.RoleModel))
		case RoleTool:
			parts := make([]*genai.Part, 0, len(m.ToolResults))
			for _, tr := range m.ToolResults {
				respMap := map[string]any{}
				if tr.Error != "" {
					respMap["error"] = tr.Error
					if tr.ErrorCode != "" {
						respMap["error_code"] = tr.ErrorCode
					}
				} else if len(tr.Output) > 0 {
					var parsed any
					if err := json.Unmarshal(tr.Output, &parsed); err == nil {
						if obj, ok := parsed.(map[string]any); ok {
							respMap["output"] = obj
						} else {
							respMap["output"] = parsed
						}
					} else {
						respMap["output"] = string(tr.Output)
					}
				}
				part := genai.NewPartFromFunctionResponse(tr.Name, respMap)
				if tr.CallID != "" && part.FunctionResponse != nil {
					part.FunctionResponse.ID = tr.CallID
				}
				parts = append(parts, part)
			}
			out = append(out, genai.NewContentFromParts(parts, genai.RoleUser))
		default:
			return nil, fmt.Errorf("unsupported message role %q", m.Role)
		}
	}
	return out, nil
}

func toGenAITools(tools []mcp.Tool) ([]*genai.FunctionDeclaration, error) {
	decls := make([]*genai.FunctionDeclaration, 0, len(tools))
	for _, t := range tools {
		var schema any
		if len(t.InputSchema) > 0 {
			if err := json.Unmarshal(t.InputSchema, &schema); err != nil {
				return nil, fmt.Errorf("tool %s invalid input schema: %w", t.Name, err)
			}
		}
		decls = append(decls, &genai.FunctionDeclaration{
			Name:                 t.Name,
			Description:          t.Description,
			ParametersJsonSchema: schema,
		})
	}
	return decls, nil
}
