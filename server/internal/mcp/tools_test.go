package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yoavschneider/discussion-canvas/server/internal/api"
	"github.com/yoavschneider/discussion-canvas/server/internal/blob"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/config"
	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
	"github.com/yoavschneider/discussion-canvas/server/internal/research"
	"github.com/yoavschneider/discussion-canvas/server/internal/store"
	"github.com/yoavschneider/discussion-canvas/server/internal/svggen"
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

	if len(reg.Tools()) != 14 {
		t.Fatalf("got %d tools, want 14", len(reg.Tools()))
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

	// get_topic_context: the research above is now in the topic's context file
	raw, err = reg.Call(ctx, sid, "get_topic_context", json.RawMessage(`{"topic_id":"`+setOut.TopicID+`"}`))
	if err != nil {
		t.Fatalf("get_topic_context: %v", err)
	}
	if !strings.Contains(string(raw), "akc.org") || !strings.Contains(string(raw), `\"dog breed\"`) {
		t.Fatalf("context file missing research: %s", raw)
	}
	if _, err := reg.Call(ctx, sid, "get_topic_context", json.RawMessage(`{"topic_id":"t_nope"}`)); err == nil {
		t.Fatal("expected error for unknown topic")
	}

	// validation errors on create_viz: an undrawable kind, then invalid infographic data
	if _, err := reg.Call(ctx, sid, "create_viz", json.RawMessage(`{"topic_id":"`+setOut.TopicID+`","kind":"cards","title":"Bad","data":{"items":[{"id":"a","title":"A"}]}}`)); err == nil || !strings.Contains(err.Error(), "generate_infographic") {
		t.Fatalf("expected undrawable kind to be rejected with guidance, got %v", err)
	}
	if _, err := reg.Call(ctx, sid, "create_viz", json.RawMessage(`{"topic_id":"`+setOut.TopicID+`","kind":"infographic","title":"Bad","data":{"layout":"bar","items":[{"id":"a","label":"A"}],"icons":[]}}`)); err == nil {
		t.Fatal("expected validation error for a bar without values")
	}

	// create_viz
	raw, err = reg.Call(ctx, sid, "create_viz", json.RawMessage(`{
		"topic_id":"`+setOut.TopicID+`",
		"kind":"infographic",
		"title":"Top Breeds",
		"data":{"layout":"list","items":[{"id":"poodle","label":"Poodle"}],"icons":[]},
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
		"kind":"infographic",
		"title":"Weights",
		"data":{"layout":"bar","unit":"kg","items":[{"id":"poodle","label":"Poodle","value":24}],"icons":[]}
	}`)); err != nil {
		t.Fatalf("replace_viz: %v", err)
	}

	// remove_viz
	if _, err := reg.Call(ctx, sid, "remove_viz", json.RawMessage(`{"viz_id":"`+vizOut.VizID+`","reason":"done"}`)); err != nil {
		t.Fatalf("remove_viz: %v", err)
	}
}

func TestResearchToolPersistsOnlyOnSuccessAndCondensesSnippets(t *testing.T) {
	ctx := context.Background()
	st := store.NewMem()
	mgr := canvas.NewManager(st)
	eng, err := canvas.CreateSession(ctx, st, "Research Test", nil)
	if err != nil {
		t.Fatal(err)
	}
	mgr.Register(eng)
	sid := eng.Session().ID

	topic, err := eng.SetTopic(ctx, "Berlin", "Population stats", "")
	if err != nil {
		t.Fatal(err)
	}

	// Failing searcher must not persist any findings.
	failMock := research.NewMock()
	failMock.Err = research.ErrRateLimited
	regFail := mcp.NewRegistry()
	mcp.RegisterCanvasTools(regFail, mcp.Deps{Engines: mgr, Searcher: failMock})

	if _, err := regFail.Call(ctx, sid, "research", json.RawMessage(`{"query":"berlin","topic_id":"`+topic.ID+`"}`)); !errors.Is(err, research.ErrRateLimited) {
		t.Fatalf("err = %v, want ErrRateLimited", err)
	}
	if got := len(eng.Topics()[0].Research); got != 0 {
		t.Fatalf("failed search persisted %d findings, want 0", got)
	}

	// Offline mock path via research.New(empty config) + snippet condensation.
	longSnippet := strings.Repeat("a", 450)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"query":"berlin","results":[{"title":"Stats","url":"https://berlin.de/stats","content":"` + longSnippet + `","score":0.9}]}`))
	}))
	defer srv.Close()

	regOK := mcp.NewRegistry()
	mcp.RegisterCanvasTools(regOK, mcp.Deps{
		Engines:  mgr,
		Searcher: &research.Tavily{APIKey: "k", BaseURL: srv.URL, HTTP: srv.Client()},
	})

	raw, err := regOK.Call(ctx, sid, "research", json.RawMessage(`{"query":"berlin","topic_id":"`+topic.ID+`"}`))
	if err != nil {
		t.Fatalf("research error = %v", err)
	}
	var out struct {
		TopicID  string `json:"topic_id"`
		Query    string `json:"query"`
		Findings []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Snippet string `json:"snippet"`
		} `json:"findings"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Findings) != 1 || out.Findings[0].URL != "https://berlin.de/stats" {
		t.Fatalf("unexpected findings: %+v", out.Findings)
	}
	if len([]rune(out.Findings[0].Snippet)) != 300 {
		t.Fatalf("snippet len = %d, want 300", len([]rune(out.Findings[0].Snippet)))
	}
	if got := len(eng.Topics()[0].Research); got != 1 {
		t.Fatalf("persisted findings = %d, want 1", got)
	}

	// Verify offline mock path when TAVILY_API_KEY is unset.
	regOffline := mcp.NewRegistry()
	mcp.RegisterCanvasTools(regOffline, mcp.Deps{
		Engines:  mgr,
		Searcher: research.New(config.Config{}),
	})
	if _, err := regOffline.Call(ctx, sid, "research", json.RawMessage(`{"query":"dog breed","topic_id":"`+topic.ID+`"}`)); err != nil {
		t.Fatalf("offline mock research error = %v", err)
	}
}

func TestGenerateSVGToolStoresSafeAssetAndCreatesViz(t *testing.T) {
	ctx := context.Background()
	st := store.NewMem()
	blobs := &blob.Local{Dir: t.TempDir()}
	mgr := canvas.NewManager(st)
	eng, err := canvas.CreateSession(ctx, st, "SVG Test", nil)
	if err != nil {
		t.Fatal(err)
	}
	mgr.Register(eng)
	sid := eng.Session().ID

	topic, err := eng.SetTopic(ctx, "Votes", "Poll results", "")
	if err != nil {
		t.Fatal(err)
	}

	const designBrief = "Emphasize the leading bar in teal and put each count beside its bar."
	providerPrompts := make(chan string, 2)
	// Fake Espresso returning an SVG with an XSS payload that must be sanitized.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode Espresso request: %v", err)
		}
		if len(req.Messages) != 1 {
			t.Errorf("Espresso request missing prompt: %+v", req.Messages)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		providerPrompts <- req.Messages[0].Content
		svg := `<svg xmlns="http://www.w3.org/2000/svg" width="240" height="120" onload="alert(1)"><script>evil()</script><rect width="100" height="20"/></svg>`
		if strings.Contains(req.Messages[0].Content, "Updated survey votes") {
			svg = strings.Replace(svg, `width="100"`, `width="180"`, 1)
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{
					"message": map[string]any{
						"role":    "assistant",
						"content": svg,
					},
				},
			},
		})
	}))
	defer srv.Close()

	reg := mcp.NewRegistry()
	mcp.RegisterCanvasTools(reg, mcp.Deps{
		Engines:      mgr,
		Searcher:     research.New(config.Config{}),
		SVGGenerator: &svggen.F13{APIKey: "esp-key", BaseURL: srv.URL, HTTP: srv.Client()},
		Blobs:        blobs,
		Assets:       st,
	})

	raw, err := reg.Call(ctx, sid, "generate_svg", json.RawMessage(`{
		"topic_id": "`+topic.ID+`",
		"title": "Survey votes",
		"prompt": "horizontal bar chart",
		"design_brief": "`+designBrief+`",
		"style": "chart",
		"series": [{"label": "Yes", "value": 42}, {"label": "No", "value": 18}]
	}`))
	if err != nil {
		t.Fatalf("generate_svg error = %v", err)
	}
	var out struct {
		AssetID string `json:"asset_id"`
		VizID   string `json:"viz_id"`
		Version int    `json:"version"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out.AssetID == "" || out.VizID == "" || out.Version != 1 {
		t.Fatalf("unexpected revision in %s", raw)
	}

	// Verify asset metadata & stored SVG pass CheckSafe.
	asset, err := st.GetAsset(ctx, sid, out.AssetID)
	if err != nil {
		t.Fatalf("GetAsset error = %v", err)
	}
	if asset.Origin != canvas.AssetOriginAgent || asset.ContentType != "image/svg+xml" {
		t.Fatalf("unexpected asset: %+v", asset)
	}
	if asset.GenerationPrompt != <-providerPrompts || !strings.Contains(asset.GenerationPrompt, "\nDesign brief:\n"+designBrief) {
		t.Fatalf("asset should store the exact provider prompt with its design brief")
	}
	if asset.BlobKey != blob.AssetKey(sid, out.AssetID) {
		t.Fatalf("asset blob key = %q", asset.BlobKey)
	}
	rc, ct, err := blobs.Get(ctx, asset.BlobKey)
	if err != nil {
		t.Fatalf("blob Get error = %v", err)
	}
	defer rc.Close()
	svgBytes, _ := io.ReadAll(rc)
	if ct != "image/svg+xml" {
		t.Fatalf("content type = %q", ct)
	}
	if err := svggen.CheckSafe(svgBytes); err != nil {
		t.Fatalf("stored SVG failed CheckSafe: %v", err)
	}
	if strings.Contains(string(svgBytes), "<script") || strings.Contains(string(svgBytes), "onload") {
		t.Fatalf("stored SVG was not sanitized: %s", svgBytes)
	}

	// Verify svg viz was created on the canvas.
	snap := eng.Snapshot()
	if len(snap.Visualizations) != 1 || snap.Visualizations[0].ID != out.VizID || snap.Visualizations[0].Kind != canvas.KindSVG {
		t.Fatalf("unexpected vizs: %+v", snap.Visualizations)
	}

	raw, err = reg.Call(ctx, sid, "generate_svg", json.RawMessage(`{
		"topic_id": "`+topic.ID+`",
		"viz_id": "`+out.VizID+`",
		"title": "Updated survey votes",
		"prompt": "show the revised counts",
		"style": "chart",
		"series": [{"label": "Yes", "value": 90}]
	}`))
	updated := out
	if err != nil || json.Unmarshal(raw, &updated) != nil || updated.VizID != out.VizID || updated.AssetID == out.AssetID || updated.Version != 2 {
		t.Fatalf("generate_svg edit = %s, %v", raw, err)
	}
	revisedAsset, err := st.GetAsset(ctx, sid, updated.AssetID)
	if err != nil {
		t.Fatal(err)
	}
	if revisedAsset.GenerationPrompt != <-providerPrompts || revisedAsset.BlobKey != blob.AssetKey(sid, updated.AssetID) {
		t.Fatal("edited asset has incorrect provenance")
	}

	for _, tt := range []struct {
		name    string
		version string
		want    string
	}{
		{"older", `,"version":1`, out.AssetID},
		{"latest", "", updated.AssetID},
	} {
		t.Run(tt.name, func(t *testing.T) {
			args := json.RawMessage(`{"viz_id":"` + out.VizID + `"` + tt.version + `}`)
			result, err := reg.Call(ctx, sid, "get_viz", args)
			if err != nil || !strings.Contains(string(result), tt.want) {
				t.Fatalf("get_viz(%s) = %s, %v", args, result, err)
			}
		})
	}

	mux := http.NewServeMux()
	api.RegisterVisualizationRoutes(mux, st, blobs)
	vizPath := "/api/sessions/" + sid + "/visualizations/" + out.VizID
	for _, tt := range []struct {
		path   string
		status int
		want   string
	}{
		{vizPath + "/versions", http.StatusOK, `{"versions":[2,1]}`},
		{vizPath + "?version=1", http.StatusOK, asset.ContentURL},
		{vizPath + "?version=3", http.StatusNotFound, `"not_found"`},
		{vizPath + "?version=0", http.StatusBadRequest, `"invalid_request"`},
		{vizPath, http.StatusOK, revisedAsset.ContentURL},
		{asset.ContentURL, http.StatusOK, string(svgBytes)},
		{revisedAsset.ContentURL, http.StatusOK, `width="180"`},
	} {
		t.Run(tt.path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tt.path, nil))
			if rec.Code != tt.status || !strings.Contains(rec.Body.String(), tt.want) {
				t.Fatalf("GET %s = %d %s", tt.path, rec.Code, rec.Body)
			}
		})
	}
}
