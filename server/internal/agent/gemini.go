package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"google.golang.org/genai"

	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
)

// Gemini is the production Model (Gemini API, function calling).
type Gemini struct {
	client *genai.Client
	model  string
}

// GeminiConfig configures NewGemini.
type GeminiConfig struct {
	APIKey  string // GEMINI_API_KEY
	Model   string // AGENT_MODEL
	BaseURL string // optional, for tests
}

// NewGemini creates a Gemini model client.
func NewGemini(ctx context.Context, cfg GeminiConfig) (*Gemini, error) {
	if cfg.APIKey == "" {
		return nil, errors.New("gemini: GEMINI_API_KEY is not set")
	}
	if cfg.Model == "" {
		return nil, errors.New("gemini: AGENT_MODEL is not set")
	}
	cc := &genai.ClientConfig{APIKey: cfg.APIKey, Backend: genai.BackendGeminiAPI}
	if cfg.BaseURL != "" {
		cc.HTTPOptions.BaseURL = cfg.BaseURL
	}
	c, err := genai.NewClient(ctx, cc)
	if err != nil {
		return nil, fmt.Errorf("gemini client: %w", err)
	}
	return &Gemini{client: c, model: cfg.Model}, nil
}

// Generate sends the turn to Gemini and returns its text and function calls.
func (g *Gemini) Generate(ctx context.Context, system string, history []Message, tools []mcp.Tool) (Response, error) {
	contents, err := toGenaiContents(history)
	if err != nil {
		return Response{}, err
	}
	decls := make([]*genai.FunctionDeclaration, 0, len(tools))
	for _, t := range tools {
		decls = append(decls, &genai.FunctionDeclaration{
			Name: t.Name, Description: t.Description, ParametersJsonSchema: t.InputSchema,
		})
	}
	cfg := &genai.GenerateContentConfig{
		SystemInstruction: &genai.Content{Parts: []*genai.Part{{Text: system}}},
		Tools:             []*genai.Tool{{FunctionDeclarations: decls}},
	}
	resp, err := g.client.Models.GenerateContent(ctx, g.model, contents, cfg)
	if err != nil {
		return Response{}, fmt.Errorf("gemini generate: %w", err)
	}
	if len(resp.Candidates) == 0 || resp.Candidates[0].Content == nil {
		reason := "no candidates"
		if resp.PromptFeedback != nil && resp.PromptFeedback.BlockReason != "" {
			reason = "blocked: " + string(resp.PromptFeedback.BlockReason)
		}
		return Response{}, fmt.Errorf("gemini generate: %s", reason)
	}
	out := Response{Text: resp.Text(), Raw: resp.Candidates[0].Content}
	for i, fc := range resp.FunctionCalls() {
		args, err := json.Marshal(fc.Args)
		if err != nil {
			return Response{}, fmt.Errorf("gemini function call args: %w", err)
		}
		id := fc.ID
		if id == "" {
			id = fmt.Sprintf("%s_%d", fc.Name, i)
		}
		out.Calls = append(out.Calls, ToolCall{ID: id, Name: fc.Name, Args: args})
	}
	return out, nil
}

func toGenaiContents(history []Message) ([]*genai.Content, error) {
	var out []*genai.Content
	for _, m := range history {
		switch m.Role {
		case RoleUser:
			out = append(out, &genai.Content{Role: genai.RoleUser, Parts: []*genai.Part{{Text: m.Text}}})
		case RoleModel:
			if raw, ok := m.Raw.(*genai.Content); ok { // keeps thought signatures intact
				out = append(out, raw)
				continue
			}
			c := &genai.Content{Role: genai.RoleModel}
			if m.Text != "" {
				c.Parts = append(c.Parts, &genai.Part{Text: m.Text})
			}
			for _, call := range m.Calls {
				var args map[string]any
				if err := json.Unmarshal(call.Args, &args); err != nil {
					return nil, fmt.Errorf("history call %s args: %w", call.Name, err)
				}
				c.Parts = append(c.Parts, &genai.Part{FunctionCall: &genai.FunctionCall{ID: call.ID, Name: call.Name, Args: args}})
			}
			out = append(out, c)
		case RoleTool:
			c := &genai.Content{Role: genai.RoleUser}
			for _, r := range m.Results {
				c.Parts = append(c.Parts, &genai.Part{FunctionResponse: &genai.FunctionResponse{
					ID: r.CallID, Name: r.Name, Response: resultMap(r),
				}})
			}
			out = append(out, c)
		default:
			return nil, fmt.Errorf("unknown message role %q", m.Role)
		}
	}
	return out, nil
}

// resultMap shapes a tool result as Gemini expects: {"output": …} or {"error": …}.
func resultMap(r ToolResult) map[string]any {
	if r.Error != "" {
		return map[string]any{"error": r.Error}
	}
	var v any
	if err := json.Unmarshal(r.Output, &v); err != nil {
		return map[string]any{"output": string(r.Output)}
	}
	return map[string]any{"output": v}
}
