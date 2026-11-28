// Package agent runs the canvas agent: it listens to final transcript
// segments, decides when to act (debounced, one turn at a time per session),
// and drives the LLM through the mcp tools.
package agent

import (
	"context"
	"encoding/json"

	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
)

// Role of a message in a turn's history.
const (
	RoleUser  = "user"  // the rendered turn prompt
	RoleModel = "model" // a model response (text and/or tool calls)
	RoleTool  = "tool"  // results of the model's tool calls
)

// Message is one entry in a turn's history. History is per turn only: the
// canvas state, not chat history, is the agent's long-term memory.
type Message struct {
	Role    string
	Text    string
	Calls   []ToolCall   // RoleModel
	Results []ToolResult // RoleTool
	// Raw is the provider's own representation of a model message (e.g.
	// *genai.Content with thought signatures), passed back unchanged.
	Raw any
}

// ToolCall is one function call requested by the model.
type ToolCall struct {
	ID   string
	Name string
	Args json.RawMessage
}

// ToolResult answers a ToolCall. Exactly one of Output and Error is set.
type ToolResult struct {
	CallID string
	Name   string
	Output json.RawMessage
	Error  string
}

// Response is a model's reply. No Calls means the turn is over.
type Response struct {
	Text  string
	Calls []ToolCall
	Raw   any
}

// Model is an LLM with function calling.
type Model interface {
	Generate(ctx context.Context, system string, history []Message, tools []mcp.Tool) (Response, error)
}

// ModelFunc adapts a function to Model.
type ModelFunc func(ctx context.Context, system string, history []Message, tools []mcp.Tool) (Response, error)

func (f ModelFunc) Generate(ctx context.Context, system string, history []Message, tools []mcp.Tool) (Response, error) {
	return f(ctx, system, history, tools)
}
