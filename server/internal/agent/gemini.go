package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"google.golang.org/genai"

	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
	"github.com/yoavschneider/discussion-canvas/server/internal/retry"
)

const (
	DefaultModelName = "gemini-3.8-flash"
	// DefaultThinkingLevel is the agent loop's AGENT_THINKING default: ~40% less
	// model time per turn than the model's own default, same tool use in tests.
	DefaultThinkingLevel     = "low"
	defaultGeminiMaxRetries  = 2
	defaultGeminiBaseBackoff = 500 * time.Millisecond
	geminiMaxBackoff         = 8 * time.Second
)

// GeminiOptions configures the Gemini LLM client.
type GeminiOptions struct {
	APIKey      string
	Model       string
	HTTPClient  *http.Client
	MaxRetries  int           // 0 uses default (2); negative disables retries
	BaseBackoff time.Duration // 0 uses default (500ms)
	Logger      *slog.Logger
	// ThinkingLevel is "minimal", "low", "medium" or "high"; "" keeps the
	// model's default. Lower = faster steps (each agent step waits on it).
	// gemini-3.8-flash rejects "minimal" (400); "low" is its fastest.
	ThinkingLevel string
}

// Gemini implements Model using google.golang.org/genai with function calling.
type Gemini struct {
	client      *genai.Client
	model       string
	maxRetries  int
	baseBackoff time.Duration
	logger      *slog.Logger
	thinking    genai.ThinkingLevel // "" = model default
	files       geminiFiles         // uploaded attachments (gemini_files.go)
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
	maxRetries := opts.MaxRetries
	if maxRetries == 0 {
		maxRetries = defaultGeminiMaxRetries
	} else if maxRetries < 0 {
		maxRetries = 0
	}
	baseBackoff := opts.BaseBackoff
	if baseBackoff <= 0 {
		baseBackoff = defaultGeminiBaseBackoff
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	thinking, err := parseThinkingLevel(opts.ThinkingLevel)
	if err != nil {
		return nil, err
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
		client:      client,
		model:       model,
		maxRetries:  maxRetries,
		baseBackoff: baseBackoff,
		logger:      logger,
		thinking:    thinking,
	}, nil
}

func (g *Gemini) Generate(ctx context.Context, system string, history []Message, tools []mcp.Tool) (Response, error) {
	contents, err := toGenAIContents(history, func(a Attachment) (*genai.Part, error) { return g.attachmentPart(ctx, a) })
	if err != nil {
		return Response{}, fmt.Errorf("agent gemini build contents: %w", err)
	}
	decls, err := toGenAITools(tools)
	if err != nil {
		return Response{}, fmt.Errorf("agent gemini build tools: %w", err)
	}

	cfg := &genai.GenerateContentConfig{}
	if g.thinking != "" {
		cfg.ThinkingConfig = &genai.ThinkingConfig{ThinkingLevel: g.thinking}
	}
	if strings.TrimSpace(system) != "" {
		cfg.SystemInstruction = genai.NewContentFromText(system, genai.RoleUser)
	}
	if len(decls) > 0 {
		cfg.Tools = []*genai.Tool{{FunctionDeclarations: decls}}
	}

	var resp *genai.GenerateContentResponse
	for attempt := 0; attempt <= g.maxRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return Response{}, fmt.Errorf("agent gemini generate (%s): %w", g.model, err)
		}
		resp, err = g.client.Models.GenerateContent(ctx, g.model, contents, cfg)
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return Response{}, fmt.Errorf("agent gemini generate (%s): %w", g.model, ctx.Err())
		}
		if !isRetryableGeminiError(err) || attempt == g.maxRetries {
			return Response{}, fmt.Errorf("agent gemini generate (%s): %w", g.model, err)
		}
		wait := retry.Backoff(attempt, g.baseBackoff, geminiMaxBackoff)
		g.logger.Warn("gemini request failed; retrying",
			"model", g.model,
			"attempt", attempt+1,
			"wait_ms", wait.Milliseconds(),
			"error", err,
		)
		if !retry.Sleep(ctx, wait) {
			if ctx.Err() != nil {
				return Response{}, fmt.Errorf("agent gemini generate (%s): %w", g.model, ctx.Err())
			}
			return Response{}, fmt.Errorf("agent gemini generate (%s): %w", g.model, err)
		}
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

// toGenAIContents converts the turn history; attach turns an attachment into a
// part (nil: inline bytes).
func toGenAIContents(history []Message, attach func(Attachment) (*genai.Part, error)) ([]*genai.Content, error) {
	if attach == nil {
		attach = func(a Attachment) (*genai.Part, error) { return genai.NewPartFromBytes(a.Data, a.MIMEType), nil }
	}
	out := make([]*genai.Content, 0, len(history))
	for _, m := range history {
		if rawContent, ok := m.Raw.(*genai.Content); ok && rawContent != nil && m.Role == RoleModel {
			out = append(out, rawContent)
			continue
		}
		switch m.Role {
		case RoleUser:
			if len(m.Attachments) == 0 {
				out = append(out, genai.NewContentFromText(m.Text, genai.RoleUser))
				break
			}
			parts := make([]*genai.Part, 0, len(m.Attachments)+1)
			for _, a := range m.Attachments {
				part, err := attach(a)
				if err != nil {
					return nil, err
				}
				parts = append(parts, part)
			}
			parts = append(parts, genai.NewPartFromText(m.Text))
			out = append(out, genai.NewContentFromParts(parts, genai.RoleUser))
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

func isRetryableGeminiError(err error) bool {
	var apiErr genai.APIError
	if errors.As(err, &apiErr) {
		return retry.IsRetryableStatus(apiErr.Code)
	}
	var apiErrPtr *genai.APIError
	if errors.As(err, &apiErrPtr) && apiErrPtr != nil {
		return retry.IsRetryableStatus(apiErrPtr.Code)
	}
	// Non-API errors (connection reset, EOF, transient DNS/TLS issues) are
	// retryable as long as the caller's context is still active.
	return true
}

// parseThinkingLevel maps AGENT_THINKING values to genai levels.
func parseThinkingLevel(v string) (genai.ThinkingLevel, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "default":
		return "", nil
	case "minimal":
		return genai.ThinkingLevelMinimal, nil
	case "low":
		return genai.ThinkingLevelLow, nil
	case "medium":
		return genai.ThinkingLevelMedium, nil
	case "high":
		return genai.ThinkingLevelHigh, nil
	}
	return "", fmt.Errorf("agent gemini: unknown thinking level %q (minimal, low, medium, high)", v)
}
