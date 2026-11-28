package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
)

// Scripted is a test Model that replays canned responses in order, one per
// Generate call. A response without Calls ends the turn; once the script is
// used up every call returns an empty response.
//
// String arguments of the form "$path" are replaced with the value at path in
// the most recent tool result that has it (in this turn), so a script can use
// ids the tools assign: {"topic_id": "$topic_id"}, {"viz_id": "$viz_ids.0"}.
type Scripted struct {
	mu        sync.Mutex
	responses []Response
	prompts   []string // the user prompt of each Generate call
}

// NewScripted returns a Scripted model with the given responses.
func NewScripted(responses ...Response) *Scripted { return &Scripted{responses: responses} }

// Call is a helper for building scripted tool calls.
func Call(name, argsJSON string) ToolCall {
	return ToolCall{Name: name, Args: json.RawMessage(argsJSON)}
}

// Calls builds a response that makes the given tool calls.
func Calls(calls ...ToolCall) Response { return Response{Calls: calls} }

// Done is a response that ends the turn.
var Done = Response{}

// Prompts returns the turn prompt seen by each Generate call.
func (s *Scripted) Prompts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.prompts...)
}

// Remaining reports how many responses have not been played yet.
func (s *Scripted) Remaining() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.responses)
}

func (s *Scripted) Generate(ctx context.Context, _ string, history []Message, _ []mcp.Tool) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(history) > 0 {
		s.prompts = append(s.prompts, history[0].Text)
	}
	if len(s.responses) == 0 {
		return Response{}, nil
	}
	r := s.responses[0]
	s.responses = s.responses[1:]
	out := Response{Text: r.Text}
	for i, c := range r.Calls {
		args, err := substitute(c.Args, history)
		if err != nil {
			return Response{}, fmt.Errorf("scripted call %s: %w", c.Name, err)
		}
		id := c.ID
		if id == "" {
			id = fmt.Sprintf("call_%d_%d", len(history), i)
		}
		out.Calls = append(out.Calls, ToolCall{ID: id, Name: c.Name, Args: args})
	}
	return out, nil
}

func substitute(args json.RawMessage, history []Message) (json.RawMessage, error) {
	if len(args) == 0 {
		return json.RawMessage(`{}`), nil
	}
	var m map[string]any
	if err := json.Unmarshal(args, &m); err != nil {
		return nil, err
	}
	for k, v := range m {
		ref, ok := v.(string)
		if !ok || !strings.HasPrefix(ref, "$") {
			continue
		}
		val, found := lookupResult(history, ref[1:])
		if !found {
			return nil, fmt.Errorf("no earlier tool result has %q", ref[1:])
		}
		m[k] = val
	}
	return json.Marshal(m)
}

func lookupResult(history []Message, path string) (any, bool) {
	for i := len(history) - 1; i >= 0; i-- {
		for j := len(history[i].Results) - 1; j >= 0; j-- {
			var out any
			if json.Unmarshal(history[i].Results[j].Output, &out) == nil {
				if v, ok := walk(out, strings.Split(path, ".")); ok {
					return v, true
				}
			}
		}
	}
	return nil, false
}

// walk follows a dotted path of object keys and list indexes.
func walk(v any, path []string) (any, bool) {
	for _, p := range path {
		switch c := v.(type) {
		case map[string]any:
			var ok bool
			if v, ok = c[p]; !ok {
				return nil, false
			}
		case []any:
			i, err := strconv.Atoi(p)
			if err != nil || i < 0 || i >= len(c) {
				return nil, false
			}
			v = c[i]
		default:
			return nil, false
		}
	}
	return v, true
}
