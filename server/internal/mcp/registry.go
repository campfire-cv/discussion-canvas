// Package mcp defines the tool registry and handlers through which the agent
// inspects and mutates canvas state.
package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
)

// Handler executes a tool call for a given session and returns compact JSON.
type Handler func(ctx context.Context, sessionID string, args json.RawMessage) (json.RawMessage, error)

// ToolError carries a stable code and a recovery message for the caller.
type ToolError struct {
	Code    string
	Message string
	cause   error
}

func (e *ToolError) Error() string { return e.Code + ": " + e.Message }
func (e *ToolError) Unwrap() error { return e.cause }

// Tool describes one callable tool in the agent's schema.
type Tool struct {
	Name        string
	Description string
	InputSchema json.RawMessage
	Handler     Handler
}

// Registry stores the set of available tools.
type Registry struct {
	mu    sync.RWMutex
	order []string
	tools map[string]Tool
}

// NewRegistry creates an empty tool Registry.
func NewRegistry() *Registry {
	return &Registry{
		tools: make(map[string]Tool),
	}
}

// Register adds or replaces a tool in the registry.
func (r *Registry) Register(t Tool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.tools[t.Name]; !exists {
		r.order = append(r.order, t.Name)
	}
	r.tools[t.Name] = t
}

// Tools returns all registered tools in registration order.
func (r *Registry) Tools() []Tool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Tool, 0, len(r.order))
	for _, name := range r.order {
		out = append(out, r.tools[name])
	}
	return slices.Clone(out)
}

// Call invokes a registered tool by name.
func (r *Registry) Call(ctx context.Context, sessionID, name string, args json.RawMessage) (json.RawMessage, error) {
	r.mu.RLock()
	t, ok := r.tools[name]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("mcp: unknown tool %q", name)
	}
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	return t.Handler(ctx, sessionID, args)
}
