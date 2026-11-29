package agent

import (
	"context"
	"encoding/json"
	"slices"
	"sync"

	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
)

// Message roles in a single turn's conversation history.
const (
	RoleUser  = "user"
	RoleModel = "model"
	RoleTool  = "tool"
)

// ToolCall represents a single tool invocation requested by the model.
type ToolCall struct {
	ID   string          `json:"id,omitempty"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

// ToolResult represents the output (or error) of executing a ToolCall.
type ToolResult struct {
	CallID    string          `json:"call_id,omitempty"`
	Name      string          `json:"name"`
	Output    json.RawMessage `json:"output,omitempty"`
	Error     string          `json:"error,omitempty"`
	ErrorCode string          `json:"error_code,omitempty"`
	// DurationMs is how long the tool handler ran (for traces; not sent to the model).
	DurationMs int64 `json:"duration_ms,omitempty"`
}

// Message is one entry in the current turn's message history.
type Message struct {
	Role        string
	Text        string
	ToolCalls   []ToolCall
	ToolResults []ToolResult
	// Attachments are files sent with a user message (e.g. a dropped PDF).
	Attachments []Attachment
	// Raw preserves provider-specific model parts (e.g. Gemini thought signatures)
	// within a multi-step turn.
	Raw any
}

// Attachment is a file the model reads natively, sent inline with a message.
type Attachment struct {
	MIMEType string
	Data     []byte
}

// Response is returned by Model.Generate.
type Response struct {
	Text      string
	ToolCalls []ToolCall
	Raw       any
}

// Model generates text and/or tool calls from a system prompt, turn history, and tool definitions.
type Model interface {
	Generate(ctx context.Context, system string, history []Message, tools []mcp.Tool) (Response, error)
}

// ScriptedCall records one invocation of Scripted.Generate.
type ScriptedCall struct {
	System  string
	History []Message
	Tools   []mcp.Tool
}

// StepFunc computes a scripted Response from the current Generate arguments.
type StepFunc func(ctx context.Context, system string, history []Message) (Response, error)

// Scripted is a deterministic Model test double that replays queued steps or callbacks.
type Scripted struct {
	mu       sync.Mutex
	steps    []StepFunc
	fallback StepFunc
	calls    []ScriptedCall
}

var _ Model = (*Scripted)(nil)

// NewScripted creates a Scripted model preloaded with static responses.
func NewScripted(responses ...Response) *Scripted {
	s := &Scripted{}
	for _, r := range responses {
		resp := cloneResponse(r)
		s.steps = append(s.steps, func(context.Context, string, []Message) (Response, error) {
			return cloneResponse(resp), nil
		})
	}
	return s
}

// Enqueue appends static responses to the scripted queue.
func (s *Scripted) Enqueue(responses ...Response) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range responses {
		resp := cloneResponse(r)
		s.steps = append(s.steps, func(context.Context, string, []Message) (Response, error) {
			return cloneResponse(resp), nil
		})
	}
}

// EnqueueFunc appends a dynamic step callback to the scripted queue.
func (s *Scripted) EnqueueFunc(fn StepFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.steps = append(s.steps, fn)
}

// SetFallback sets a handler used when the step queue is empty.
func (s *Scripted) SetFallback(fn StepFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fallback = fn
}

func (s *Scripted) Generate(ctx context.Context, system string, history []Message, tools []mcp.Tool) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	s.mu.Lock()
	s.calls = append(s.calls, ScriptedCall{
		System:  system,
		History: cloneHistory(history),
		Tools:   slices.Clone(tools),
	})
	var fn StepFunc
	if len(s.steps) > 0 {
		fn = s.steps[0]
		s.steps = s.steps[1:]
	} else {
		fn = s.fallback
	}
	s.mu.Unlock()

	if fn == nil {
		return Response{}, nil
	}
	return fn(ctx, system, history)
}

// Calls returns a snapshot of all recorded Generate invocations.
func (s *Scripted) Calls() []ScriptedCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ScriptedCall, len(s.calls))
	for i, c := range s.calls {
		out[i] = ScriptedCall{
			System:  c.System,
			History: cloneHistory(c.History),
			Tools:   slices.Clone(c.Tools),
		}
	}
	return out
}

func cloneResponse(r Response) Response {
	cp := Response{Text: r.Text, Raw: r.Raw}
	if len(r.ToolCalls) > 0 {
		cp.ToolCalls = make([]ToolCall, len(r.ToolCalls))
		for i, tc := range r.ToolCalls {
			cp.ToolCalls[i] = ToolCall{
				ID:   tc.ID,
				Name: tc.Name,
				Args: slices.Clone(tc.Args),
			}
		}
	}
	return cp
}

func cloneHistory(h []Message) []Message {
	out := make([]Message, len(h))
	for i, m := range h {
		cp := Message{
			Role:        m.Role,
			Text:        m.Text,
			Raw:         m.Raw,
			Attachments: slices.Clone(m.Attachments),
		}
		if len(m.ToolCalls) > 0 {
			cp.ToolCalls = make([]ToolCall, len(m.ToolCalls))
			for j, tc := range m.ToolCalls {
				cp.ToolCalls[j] = ToolCall{ID: tc.ID, Name: tc.Name, Args: slices.Clone(tc.Args)}
			}
		}
		if len(m.ToolResults) > 0 {
			cp.ToolResults = make([]ToolResult, len(m.ToolResults))
			for j, tr := range m.ToolResults {
				tr.Output = slices.Clone(tr.Output)
				cp.ToolResults[j] = tr
			}
		}
		out[i] = cp
	}
	return out
}
