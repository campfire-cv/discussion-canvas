package agent

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestPageClaimsUnfilled(t *testing.T) {
	out := func(id string) json.RawMessage { return json.RawMessage(`{"viz_id":"` + id + `"}`) }
	var p pageClaims
	p.note(
		[]ToolCall{{Name: "start_page"}, {Name: "start_page"}, {Name: "start_page"}},
		[]ToolResult{{Output: out("v_a")}, {Output: out("v_b")}, {Output: out("v_c")}},
	)
	p.note(
		[]ToolCall{{Name: "generate_infographic"}, {Name: "generate_html"}},
		[]ToolResult{{Output: out("v_a")}, {Output: out("v_b"), Error: "planner failed"}},
	)
	if got, want := p.unfilled(), []string{"v_b", "v_c"}; !slices.Equal(got, want) {
		t.Errorf("unfilled = %v, want %v (a failed fill leaves the page empty)", got, want)
	}
}
