package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/blob"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/ids"
	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
	"github.com/yoavschneider/discussion-canvas/server/internal/research"
	"github.com/yoavschneider/discussion-canvas/server/internal/store"
	"github.com/yoavschneider/discussion-canvas/server/internal/svggen"
)

type env struct {
	reg   *mcp.Registry
	sid   string
	st    *store.Mem
	blobs *blob.MemStore
	svg   *svggen.Mock
	eng   *canvas.Manager
}

func setup(t *testing.T) env {
	t.Helper()
	st := store.NewMem()
	sid := ids.NewSession()
	now := time.Now()
	if err := st.CreateSession(context.Background(), &canvas.Session{ID: sid, Status: canvas.SessionIdle, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	e := env{sid: sid, st: st, blobs: blob.NewMemStore(), svg: svggen.NewMock(), eng: canvas.NewManager(st)}
	e.reg = mcp.New(mcp.Deps{Engines: e.eng, Research: research.NewMock(), SVG: e.svg, Blobs: e.blobs})
	return e
}

func (e env) call(t *testing.T, name, args string) map[string]any {
	t.Helper()
	out, err := e.reg.Call(context.Background(), e.sid, name, json.RawMessage(args))
	if err != nil {
		t.Fatalf("%s(%s): %v", name, args, err)
	}
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatalf("%s result not an object: %s", name, out)
	}
	return m
}

func (e env) callErr(t *testing.T, name, args string) error {
	t.Helper()
	_, err := e.reg.Call(context.Background(), e.sid, name, json.RawMessage(args))
	if err == nil {
		t.Fatalf("%s(%s): want error", name, args)
	}
	return err
}

func TestToolSchemasAreValidJSON(t *testing.T) {
	for _, tool := range setup(t).reg.Tools() {
		var schema struct {
			Type     string         `json:"type"`
			Props    map[string]any `json:"properties"`
			Required []string       `json:"required"`
		}
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil || schema.Type != "object" {
			t.Errorf("%s: bad schema (%v): %s", tool.Name, err, tool.InputSchema)
		}
		for _, r := range schema.Required {
			if _, ok := schema.Props[r]; !ok {
				t.Errorf("%s: required %q is not a property", tool.Name, r)
			}
		}
	}
}

func TestToolsEndToEnd(t *testing.T) {
	e := setup(t)
	topic := e.call(t, "set_topic", `{"title": "Dog breeds", "summary": "Picking a family dog"}`)
	tid := topic["topic_id"].(string)

	res := e.call(t, "research", `{"query": "dog breed size and energy", "topic_id": "`+tid+`"}`)
	findings := res["findings"].([]any)
	if len(findings) == 0 {
		t.Fatal("research returned no findings")
	}
	for _, f := range findings {
		if s := f.(map[string]any)["snippet"].(string); len([]rune(s)) > 300 {
			t.Errorf("snippet longer than 300 runes: %d", len(s))
		}
	}

	viz := e.call(t, "generate_svg", `{"topic_id": "`+tid+`", "title": "Breed weights", "prompt": "compare weights", "style": "chart", "unit": "kg",
		"series": [{"label": "Labrador", "value": 30}, {"label": "Beagle", "value": 10}]}`)
	vid, aid := viz["viz_id"].(string), viz["asset_id"].(string)
	if viz["version"].(float64) != 1 || viz["kind"] != "svg" {
		t.Errorf("generate_svg = %v", viz)
	}
	rc, ctype, err := e.blobs.Get(context.Background(), blob.AssetKey(e.sid, aid))
	if err != nil {
		t.Fatalf("svg not stored: %v", err)
	}
	body, _ := io.ReadAll(rc)
	if ctype != "image/svg+xml" || !strings.HasPrefix(string(body), "<svg") {
		t.Errorf("stored %q %q…", ctype, body[:min(20, len(body))])
	}
	if calls := e.svg.Calls(); len(calls[0].Findings) == 0 {
		t.Error("topic research should be passed to the generator")
	}

	re := e.call(t, "replace_viz", `{"viz_id": "`+vid+`", "topic_id": "`+tid+`", "title": "Breed weights", "prompt": "as a card", "style": "card"}`)
	if re["viz_id"] != vid || re["version"].(float64) != 2 || re["asset_id"] == aid {
		t.Errorf("replace_viz = %v", re)
	}
	if up := e.call(t, "update_viz", `{"viz_id": "`+vid+`", "title": "Weights (kg)"}`); up["version"].(float64) != 3 {
		t.Errorf("update_viz = %v", up)
	}
	e.call(t, "focus_viz", `{"viz_id": "`+vid+`"}`)

	state := e.call(t, "get_canvas_state", `{}`)
	if state["active_topic_id"] != tid || state["agent_focus"] != vid || len(state["visualizations"].([]any)) != 1 {
		t.Errorf("get_canvas_state = %v", state)
	}
	if _, has := state["visualizations"].([]any)[0].(map[string]any)["data"]; has {
		t.Error("viz data must not be echoed to the model")
	}
	topics := e.call(t, "list_topics", `{}`)["topics"].([]any)
	if len(topics) != 1 || len(topics[0].(map[string]any)["viz_ids"].([]any)) != 1 {
		t.Errorf("list_topics = %v", topics)
	}

	// create_viz shows an existing (uploaded) asset.
	created := e.call(t, "create_viz", `{"topic_id": "`+tid+`", "title": "Same picture", "asset_id": "`+aid+`"}`)
	e.call(t, "remove_viz", `{"viz_id": "`+created["viz_id"].(string)+`", "reason": "duplicate"}`)
	if n := len(e.call(t, "get_canvas_state", `{}`)["visualizations"].([]any)); n != 1 {
		t.Errorf("after remove: %d visualizations", n)
	}
}

func TestToolErrorsAreReadable(t *testing.T) {
	e := setup(t)
	tid := e.call(t, "set_topic", `{"title": "Dogs", "summary": "x"}`)["topic_id"].(string)
	tests := []struct {
		name, tool, args, want string
	}{
		{"unknown tool", "delete_everything", `{}`, "unknown tool"},
		{"bad json", "set_topic", `{"title": 3}`, "invalid arguments"},
		{"empty title", "set_topic", `{"title": ""}`, "title is required"},
		{"research unknown topic", "research", `{"query": "x", "topic_id": "t_nope"}`, "unknown topic_id"},
		{"chart without data", "generate_svg", `{"topic_id": "` + tid + `", "title": "x", "prompt": "x", "style": "chart"}`, "at least one point"},
		{"replace unknown viz", "replace_viz", `{"viz_id": "v_nope", "topic_id": "` + tid + `", "title": "x", "prompt": "x"}`, "unknown viz_id"},
		{"create_viz missing asset", "create_viz", `{"topic_id": "` + tid + `", "title": "x", "asset_id": "a_nope"}`, "not found"},
		{"focus unknown", "focus_viz", `{"viz_id": "v_nope"}`, "unknown viz_id"},
		{"update nothing", "update_viz", `{"viz_id": "v_nope"}`, "unknown viz_id"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := e.callErr(t, tt.tool, tt.args); !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %q should mention %q", err, tt.want)
			}
		})
	}
}

func TestGeneratorFailureLeavesNoViz(t *testing.T) {
	e := setup(t)
	e.svg.Err = errors.New("f13 down")
	tid := e.call(t, "set_topic", `{"title": "Dogs", "summary": "x"}`)["topic_id"].(string)
	err := e.callErr(t, "generate_svg", `{"topic_id": "`+tid+`", "title": "x", "prompt": "x"}`)
	if !strings.Contains(err.Error(), "svg generation failed") {
		t.Errorf("err = %v", err)
	}
	if e.blobs.Len() != 0 {
		t.Error("no blob should be written when generation fails")
	}
}
