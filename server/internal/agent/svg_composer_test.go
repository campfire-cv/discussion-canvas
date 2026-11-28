package agent_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/yoavschneider/discussion-canvas/server/internal/agent"
	"github.com/yoavschneider/discussion-canvas/server/internal/blob"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
	"github.com/yoavschneider/discussion-canvas/server/internal/store"
	"github.com/yoavschneider/discussion-canvas/server/internal/svggen"
)

func TestSVGComposerStoresOneIllustratedComparison(t *testing.T) {
	ctx := t.Context()
	plan := agent.Response{ToolCalls: []agent.ToolCall{{
		Name: "compose_comparison",
		Args: json.RawMessage(`{
			"columns": ["Recognizable trait"],
			"rows": [
				{"subject":"Beagle","values":["Floppy ears"],"icon_prompt":"A Beagle in side profile"},
				{"subject":"Corgi","values":["Short legs"],"icon_prompt":"A Corgi in side profile"},
				{"subject":"Poodle","values":["Curly coat"],"icon_prompt":"A Poodle in side profile"}
			]
		}`),
	}}}
	model := agent.NewScripted(plan, plan)
	var prompts []string
	draw := &svggen.F13{APIKey: "test-key", HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var request struct{ Messages []struct{ Content string } }
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			return nil, err
		}
		if len(request.Messages) != 1 {
			return nil, fmt.Errorf("expected one message per drawing")
		}
		prompts = append(prompts, request.Messages[0].Content)
		if len(prompts) == 5 {
			return &http.Response{
				StatusCode: http.StatusBadGateway,
				Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"generation_failed"}}`)),
			}, nil
		}
		const drawing = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 40 20"><style>text{display:none}</style><defs><linearGradient id="paint"><stop offset="0" stop-color="red"/></linearGradient></defs><rect width="40" height="20" fill="url(#paint)"/></svg>`
		data, err := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": drawing}}}})
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(data)))}, nil
	})}}
	st := store.NewMem()
	eng, err := canvas.CreateSession(ctx, st, "Illustrated comparison", nil)
	if err != nil {
		t.Fatal(err)
	}
	topic, err := eng.SetTopic(ctx, "Dog breeds", "Compare visible traits", "")
	if err != nil {
		t.Fatal(err)
	}
	sid := eng.Session().ID
	mgr := canvas.NewManager(st)
	mgr.Register(eng)
	blobs := blob.NewMemStore()
	blobs.BaseURL = "/api/"
	reg := mcp.NewRegistry()
	mcp.RegisterCanvasTools(reg, mcp.Deps{Engines: mgr, SVGGenerator: agent.NewSVGComposer(model, draw), Blobs: blobs, Assets: st})
	args := json.RawMessage(fmt.Sprintf(`{"topic_id":%q,"title":"Three dog breeds","prompt":"Compare the breeds and illustrate each one."}`, topic.ID))
	raw, err := reg.Call(ctx, sid, "generate_svg", args)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"A Beagle in side profile", "A Corgi in side profile", "A Poodle in side profile"}; !slices.Equal(prompts, want) {
		t.Fatalf("Espresso prompts = %v, want %v", prompts, want)
	}
	if calls := model.Calls(); len(calls) != 1 || !strings.Contains(calls[0].System, "Each row needs a short") || strings.Contains(calls[0].History[0].Text, sid) {
		t.Fatal("expected one composition planning call with the planner prompt and no session id")
	}
	var out struct {
		AssetID string `json:"asset_id"`
		VizID   string `json:"viz_id"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	rc, _, err := blobs.Get(ctx, blob.AssetKey(sid, out.AssetID))
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	svg, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	if err := svggen.CheckSafe(svg); err != nil {
		t.Fatal(err)
	}
	markup := string(svg)
	if strings.Count(markup, "<svg ") != 4 || strings.Contains(markup, "<style>") {
		t.Fatal("expected a table with three nested drawings and isolated styles")
	}
	for i, trait := range []string{"Floppy ears", "Short legs", "Curly coat"} {
		id := fmt.Sprintf("comparison-icon-%d-paint", i)
		if !strings.Contains(markup, `id="`+id+`"`) || !strings.Contains(markup, "url(#"+id+")") || !strings.Contains(markup, ">"+trait+"</text>") {
			t.Errorf("missing trait or namespaced drawing for row %d", i)
		}
	}
	if _, err := reg.Call(ctx, sid, "generate_svg", args); err == nil {
		t.Fatal("expected the second comparison to fail when its second drawing fails")
	}
	assets, _, err := st.ListAssets(ctx, sid, "", 10, "")
	vizs := eng.Snapshot().Visualizations
	if err != nil || len(assets) != 1 || len(vizs) != 1 || vizs[0].ID != out.VizID || len(prompts) != 5 {
		t.Fatalf("expected just the completed comparison, got %d drawings, %d assets, %d visualizations, %v", len(prompts), len(assets), len(vizs), err)
	}
}
