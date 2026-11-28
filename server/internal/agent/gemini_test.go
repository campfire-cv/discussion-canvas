package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
)

func TestGeminiRoundTrip(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	var paths, keys []string
	replies := []string{
		`{"candidates": [{"content": {"role": "model", "parts": [
			{"functionCall": {"id": "c1", "name": "set_topic", "args": {"title": "Dogs", "summary": "x"}}, "thoughtSignature": "c2ln"}]}}]}`,
		`{"candidates": [{"content": {"role": "model", "parts": [{"text": "done"}]}}]}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		raw, _ := io.ReadAll(r.Body)
		var b map[string]any
		if err := json.Unmarshal(raw, &b); err != nil {
			t.Errorf("request body: %v", err)
		}
		bodies = append(bodies, b)
		paths = append(paths, r.URL.Path)
		keys = append(keys, r.Header.Get("x-goog-api-key"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, replies[len(bodies)-1])
	}))
	defer srv.Close()

	ctx := context.Background()
	g, err := NewGemini(ctx, GeminiConfig{APIKey: "k", Model: "gemini-test", BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	tools := mcp.New(mcp.Deps{}).Tools()
	history := []Message{{Role: RoleUser, Text: "turn prompt"}}

	resp, err := g.Generate(ctx, "system prompt", history, tools)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Calls) != 1 || resp.Calls[0].Name != "set_topic" || resp.Calls[0].ID != "c1" || !strings.Contains(string(resp.Calls[0].Args), `"Dogs"`) {
		t.Fatalf("calls = %+v", resp.Calls)
	}
	history = append(history,
		Message{Role: RoleModel, Calls: resp.Calls, Raw: resp.Raw},
		Message{Role: RoleTool, Results: []ToolResult{{CallID: "c1", Name: "set_topic", Output: json.RawMessage(`{"topic_id": "t_1"}`)}}},
	)
	resp, err = g.Generate(ctx, "system prompt", history, tools)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "done" || len(resp.Calls) != 0 {
		t.Errorf("second response = %+v", resp)
	}

	if !strings.HasSuffix(paths[0], "/models/gemini-test:generateContent") || keys[0] != "k" {
		t.Errorf("request path %q, key %q", paths[0], keys[0])
	}
	first := bodies[0]
	if sys := jsonString(first["systemInstruction"]); !strings.Contains(sys, "system prompt") {
		t.Errorf("systemInstruction = %s", sys)
	}
	decls := jsonString(first["tools"])
	for _, name := range []string{"set_topic", "generate_svg", "focus_viz", "parametersJsonSchema"} {
		if !strings.Contains(decls, name) {
			t.Errorf("tools missing %q", name)
		}
	}
	second := jsonString(bodies[1]["contents"])
	for _, want := range []string{`"functionCall"`, `"thoughtSignature":"c2ln"`, `"functionResponse"`, `"t_1"`} {
		if !strings.Contains(second, want) {
			t.Errorf("second request contents missing %s:\n%s", want, second)
		}
	}
}

func TestGeminiRequiresKeyAndModel(t *testing.T) {
	if _, err := NewGemini(context.Background(), GeminiConfig{Model: "m"}); err == nil {
		t.Error("missing key: want error")
	}
	if _, err := NewGemini(context.Background(), GeminiConfig{APIKey: "k"}); err == nil {
		t.Error("missing model: want error")
	}
}

func jsonString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
