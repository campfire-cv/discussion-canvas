package mcp_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
	"github.com/yoavschneider/discussion-canvas/server/internal/research"
	"github.com/yoavschneider/discussion-canvas/server/internal/store"
)

func TestCanvasToolsEndToEndAndValidation(t *testing.T) {
	ctx := context.Background()
	st := store.NewMem()
	mgr := canvas.NewManager(st)
	eng, err := canvas.CreateSession(ctx, st, "Dogs", nil)
	if err != nil {
		t.Fatal(err)
	}
	mgr.Register(eng)
	sid := eng.Session().ID

	reg := mcp.NewRegistry()
	mcp.RegisterCanvasTools(reg, mcp.Deps{
		Engines:  mgr,
		Searcher: research.NewMock(),
	})

	if len(reg.Tools()) != 9 {
		t.Fatalf("got %d tools, want 9", len(reg.Tools()))
	}

	// set_topic
	raw, err := reg.Call(ctx, sid, "set_topic", json.RawMessage(`{"title":"Dog breeds","summary":"Comparing breeds"}`))
	if err != nil {
		t.Fatalf("set_topic: %v", err)
	}
	var setOut struct {
		TopicID string `json:"topic_id"`
	}
	_ = json.Unmarshal(raw, &setOut)
	if setOut.TopicID == "" {
		t.Fatal("missing topic_id")
	}

	// list_topics
	raw, err = reg.Call(ctx, sid, "list_topics", nil)
	if err != nil || !strings.Contains(string(raw), setOut.TopicID) {
		t.Fatalf("list_topics = %s, err=%v", raw, err)
	}

	// research
	raw, err = reg.Call(ctx, sid, "research", json.RawMessage(`{"query":"dog breed","topic_id":"`+setOut.TopicID+`","max_results":2}`))
	if err != nil {
		t.Fatalf("research: %v", err)
	}
	if !strings.Contains(string(raw), "akc.org") {
		t.Fatalf("expected mock dog breed findings in %s", raw)
	}

	// validation error on create_viz
	if _, err := reg.Call(ctx, sid, "create_viz", json.RawMessage(`{"topic_id":"`+setOut.TopicID+`","kind":"bar","title":"Bad","data":{"series":[]}}`)); err == nil {
		t.Fatal("expected validation error for empty bar series")
	}

	// create_viz
	raw, err = reg.Call(ctx, sid, "create_viz", json.RawMessage(`{
		"topic_id":"`+setOut.TopicID+`",
		"kind":"cards",
		"title":"Top Breeds",
		"data":{"items":[{"id":"poodle","title":"Poodle"}]},
		"sources":["https://akc.org"]
	}`))
	if err != nil {
		t.Fatalf("create_viz: %v", err)
	}
	var vizOut struct {
		VizID string `json:"viz_id"`
	}
	_ = json.Unmarshal(raw, &vizOut)
	if vizOut.VizID == "" {
		t.Fatal("missing viz_id")
	}

	// update_viz
	if _, err := reg.Call(ctx, sid, "update_viz", json.RawMessage(`{"viz_id":"`+vizOut.VizID+`","patch":{"title":"Apartment Breeds"}}`)); err != nil {
		t.Fatalf("update_viz: %v", err)
	}

	// focus_viz
	if _, err := reg.Call(ctx, sid, "focus_viz", json.RawMessage(`{"viz_id":"`+vizOut.VizID+`","highlight":["poodle"]}`)); err != nil {
		t.Fatalf("focus_viz: %v", err)
	}

	// get_canvas_state must not include full data payload
	raw, err = reg.Call(ctx, sid, "get_canvas_state", nil)
	if err != nil {
		t.Fatalf("get_canvas_state: %v", err)
	}
	if strings.Contains(string(raw), "Poodle") {
		t.Fatalf("get_canvas_state should be compact, not contain viz data: %s", raw)
	}
	if !strings.Contains(string(raw), "Apartment Breeds") {
		t.Fatalf("get_canvas_state missing updated title: %s", raw)
	}

	// replace_viz
	if _, err := reg.Call(ctx, sid, "replace_viz", json.RawMessage(`{
		"viz_id":"`+vizOut.VizID+`",
		"kind":"bar",
		"title":"Weights",
		"data":{"series":[{"name":"kg","points":[{"label":"Poodle","value":24}]}]}
	}`)); err != nil {
		t.Fatalf("replace_viz: %v", err)
	}

	// remove_viz
	if _, err := reg.Call(ctx, sid, "remove_viz", json.RawMessage(`{"viz_id":"`+vizOut.VizID+`","reason":"done"}`)); err != nil {
		t.Fatalf("remove_viz: %v", err)
	}
}
