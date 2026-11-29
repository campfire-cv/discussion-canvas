package mcp_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/api"
	"github.com/yoavschneider/discussion-canvas/server/internal/blob"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/htmlgen"
	"github.com/yoavschneider/discussion-canvas/server/internal/infographic"
	"github.com/yoavschneider/discussion-canvas/server/internal/logo"
	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
	"github.com/yoavschneider/discussion-canvas/server/internal/research"
	"github.com/yoavschneider/discussion-canvas/server/internal/store"
	"github.com/yoavschneider/discussion-canvas/server/internal/svggen"
)

func TestInfographicPublishesD3DataThenSVGsAndReusesIcons(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	st := store.NewMem()
	eng, err := canvas.CreateSession(ctx, st, "Infographic test", nil)
	if err != nil {
		t.Fatal(err)
	}
	mgr := canvas.NewManager(st)
	mgr.Register(eng)
	blobs := &blob.Local{Dir: t.TempDir()}
	topic, err := eng.SetTopic(ctx, "Coffee", "From bean to cup", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.RecordResearch(ctx, topic.ID, []research.Finding{
		{Title: "Roasting", URL: "https://example.test/roasting"},
		{Title: "Brewing", URL: "https://example.test/brewing"},
	}); err != nil {
		t.Fatal(err)
	}
	events, unsubscribe, err := eng.Subscribe(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()

	started := make(chan string, 2)
	release := make(chan struct{})
	var calls atomic.Int32
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	gen := stubSVG{fn: func(ctx context.Context, req svggen.Request) (svggen.Result, error) {
		calls.Add(1)
		started <- req.Title
		select {
		case <-release:
			return validTestSVG(req.Title), nil
		case <-ctx.Done():
			return svggen.Result{}, ctx.Err()
		}
	}}
	reg := mcp.NewRegistry()
	mcp.RegisterCanvasTools(reg, mcp.Deps{
		Engines: mgr, InfographicPlanner: infographic.MockPlanner{}, ImageGenerator: gen,
		Blobs: blobs, Assets: st, BackgroundContext: ctx,
	})

	args := map[string]string{"topic_id": topic.ID, "title": "Coffee", "prompt": "From bean to cup"}
	generate := func() string {
		t.Helper()
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		out, err := reg.Call(ctx, eng.Session().ID, "generate_infographic", raw)
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			ID     string `json:"viz_id"`
			Status string `json:"status"`
		}
		if err := json.Unmarshal(out, &result); err != nil || result.ID == "" || result.Status != canvas.VizGenerating {
			t.Fatalf("generate_infographic: %s, %v", out, err)
		}
		return result.ID
	}
	vizID := generate()
	nextData := func(status string) infographic.Data {
		t.Helper()
		for {
			select {
			case event, ok := <-events:
				if !ok {
					t.Fatal("event subscription ended before infographic update")
				}
				if event.Type != canvas.EventVizUpdated {
					continue
				}
				var payload canvas.VizUpdatedPayload
				if err := json.Unmarshal(event.Payload, &payload); err != nil {
					t.Fatal(err)
				}
				if payload.Viz.ID != vizID || payload.Viz.Status != status {
					continue
				}
				var data infographic.Data
				if err := json.Unmarshal(payload.Viz.Data, &data); err != nil {
					t.Fatal(err)
				}
				if len(data.Items) != 0 {
					if payload.Viz.Kind != canvas.KindInfographic || data.Layout != "list" || len(data.Icons) != 2 {
						t.Fatalf("unexpected D3 payload: %s", payload.Viz.Data)
					}
					return data
				}
			case <-ctx.Done():
				t.Fatalf("no infographic update with status %s", status)
			}
		}
	}
	planned := nextData(canvas.VizGenerating)
	// Every drawing starts before any finishes: the lead doesn't hold the others back.
	drawing := map[string]bool{}
	for range 2 {
		select {
		case title := <-started:
			drawing[title] = true
		case <-ctx.Done():
			t.Fatalf("drawings did not all start while blocked, started: %v", drawing)
		}
	}
	if !drawing["Roasting"] || !drawing["Brewing"] {
		t.Fatalf("started drawings = %v, want Roasting and Brewing", drawing)
	}
	for _, icon := range planned.Icons {
		if icon.Status != "generating" {
			t.Fatalf("premature icon status: %+v", icon)
		}
	}

	unblock()
	progress := nextData(canvas.VizGenerating)
	if (progress.Icons[0].Status == "ready") == (progress.Icons[1].Status == "ready") {
		t.Fatalf("expected exactly one icon ready after the first drawing lands: %+v", progress.Icons)
	}
	ready := nextData(canvas.VizReady)
	mux := http.NewServeMux()
	api.RegisterVisualizationRoutes(mux, st, blobs)
	for i, icon := range ready.Icons {
		if icon.Status != "ready" || icon.AssetID != planned.Icons[i].AssetID || icon.ID != ready.Items[i].IconID {
			t.Fatalf("unexpected completed icon: %+v", icon)
		}
		asset, err := st.GetAsset(ctx, eng.Session().ID, icon.AssetID)
		if err != nil {
			t.Fatal(err)
		}
		resp := httptest.NewRecorder()
		mux.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, icon.ContentURL, nil))
		if resp.Code != http.StatusOK || resp.Header().Get("Content-Type") != asset.ContentType {
			t.Fatalf("image response = %d %s", resp.Code, resp.Header().Get("Content-Type"))
		}
		if asset.ContentType != "image/svg+xml" || !strings.Contains(resp.Body.String(), "<svg") {
			t.Fatalf("expected an SVG asset, got %+v", asset)
		}
	}

	args["viz_id"] = vizID
	args["edit"] = "Update the caption"
	args["prompt"] = "Two ways to prepare coffee"
	if id := generate(); id != vizID {
		t.Fatalf("edit returned a new id: %s", id)
	}
	edited := nextData(canvas.VizReady)
	if edited.Description != args["prompt"] || calls.Load() != int32(len(ready.Icons)) {
		t.Fatalf("unexpected edit or redraw: %+v, %d SVG calls", edited, calls.Load())
	}
	for i, icon := range edited.Icons {
		if icon.AssetID != ready.Icons[i].AssetID {
			t.Fatalf("edit replaced unchanged icon %q", icon.ID)
		}
	}
}

type blockingInfographicPlanner struct {
	entered chan struct{}
	release chan struct{}
}

func (p blockingInfographicPlanner) Plan(ctx context.Context, req infographic.Request) (infographic.Plan, error) {
	close(p.entered)
	select {
	case <-p.release:
	case <-ctx.Done():
		return infographic.Plan{}, ctx.Err()
	}
	// A planner that ignores the supplied hero and picks its own: the job overrides it.
	plan, err := infographic.MockPlanner{}.Plan(ctx, req)
	plan.HeroIconID = "own_hero"
	plan.Icons = append(plan.Icons, htmlgen.ImageSpec{ID: "own_hero", Prompt: "planner hero", Alt: "Planner hero"})
	return plan, err
}

func TestInfographicHeroPromptDrawsWhileLayoutIsPlanned(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	st := store.NewMem()
	eng, err := canvas.CreateSession(ctx, st, "Hero test", nil)
	if err != nil {
		t.Fatal(err)
	}
	mgr := canvas.NewManager(st)
	mgr.Register(eng)
	topic, err := eng.SetTopic(ctx, "Coffee", "From bean to cup", "")
	if err != nil {
		t.Fatal(err)
	}

	const heroPrompt = "A steaming cup beside a sack of beans, warm editorial illustration"
	started := make(chan string, 4)
	var mu sync.Mutex
	prompts := map[string]int{}
	gen := stubSVG{fn: func(_ context.Context, req svggen.Request) (svggen.Result, error) {
		mu.Lock()
		prompts[req.Prompt]++
		mu.Unlock()
		started <- req.Prompt
		return promptTestSVG(req), nil
	}}
	planner := blockingInfographicPlanner{entered: make(chan struct{}), release: make(chan struct{})}
	reg := mcp.NewRegistry()
	mcp.RegisterCanvasTools(reg, mcp.Deps{
		Engines: mgr, InfographicPlanner: planner, ImageGenerator: gen,
		Blobs: &blob.Local{Dir: t.TempDir()}, Assets: st, // no BackgroundContext: the tool blocks
	})

	raw, _ := json.Marshal(map[string]string{
		"topic_id": topic.ID, "title": "Coffee", "prompt": "From bean to cup", "hero_prompt": heroPrompt,
	})
	type result struct {
		out json.RawMessage
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := reg.Call(ctx, eng.Session().ID, "generate_infographic", raw)
		done <- result{out, err}
	}()

	// The hero is requested from F13 while the planner is still working.
	select {
	case <-planner.entered:
	case <-ctx.Done():
		t.Fatal("planner was not called")
	}
	select {
	case p := <-started:
		if !strings.HasPrefix(p, heroPrompt) {
			t.Fatalf("first drawing = %q, want the hero prompt", p)
		}
	case <-ctx.Done():
		t.Fatal("hero drawing did not start before the plan was ready")
	}
	close(planner.release)

	var res result
	select {
	case res = <-done:
	case <-ctx.Done():
		t.Fatal("generate_infographic did not finish")
	}
	if res.err != nil {
		t.Fatal(res.err)
	}
	var out struct {
		ID     string `json:"viz_id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(res.out, &out); err != nil || out.Status != canvas.VizReady {
		t.Fatalf("result: %s, %v", res.out, err)
	}
	viz, err := eng.GetVizVersion(ctx, out.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var data infographic.Data
	if err := json.Unmarshal(viz.Data, &data); err != nil {
		t.Fatal(err)
	}
	// The supplied hero replaces the planner's own; it was drawn once, from the early request.
	if data.HeroIconID != "hero" || len(data.Icons) != 2 || data.Icons[0].ID != "hero" ||
		data.Icons[0].Prompt != heroPrompt || data.Icons[0].Status != "ready" || data.Icons[1].Status != "ready" {
		t.Fatalf("unexpected infographic data: %s", viz.Data)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(prompts) != 2 {
		t.Fatalf("drawings = %v, want the hero and one item drawing", prompts)
	}
	for p, n := range prompts {
		if n != 1 || strings.Contains(p, "planner hero") {
			t.Fatalf("drawing %q requested %d times", p, n)
		}
	}
}

func TestStartPageInfographicDrawsHeroDuringResearch(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	st := store.NewMem()
	eng, err := canvas.CreateSession(ctx, st, "Announce test", nil)
	if err != nil {
		t.Fatal(err)
	}
	mgr := canvas.NewManager(st)
	mgr.Register(eng)
	topic, err := eng.SetTopic(ctx, "Coffee", "From bean to cup", "")
	if err != nil {
		t.Fatal(err)
	}

	const heroPrompt = "A roaster's counter with sacks of green beans, warm editorial illustration"
	started := make(chan string, 8)
	var mu sync.Mutex
	prompts := map[string]int{}
	gen := stubSVG{fn: func(_ context.Context, req svggen.Request) (svggen.Result, error) {
		mu.Lock()
		prompts[req.Prompt]++
		mu.Unlock()
		started <- req.Prompt
		return promptTestSVG(req), nil
	}}
	reg := mcp.NewRegistry()
	mcp.RegisterCanvasTools(reg, mcp.Deps{
		Engines: mgr, InfographicPlanner: infographic.MockPlanner{}, ImageGenerator: gen,
		Blobs: &blob.Local{Dir: t.TempDir()}, Assets: st, BackgroundContext: ctx,
	})
	sid := eng.Session().ID

	raw, _ := json.Marshal(map[string]string{"topic_id": topic.ID, "title": "Coffee", "kind": "infographic", "hero_prompt": heroPrompt})
	out, err := reg.Call(ctx, sid, "start_page", raw)
	if err != nil {
		t.Fatal(err)
	}
	var announced struct {
		ID string `json:"viz_id"`
	}
	if err := json.Unmarshal(out, &announced); err != nil || announced.ID == "" {
		t.Fatalf("start_page: %s, %v", out, err)
	}
	if v, err := eng.GetVizVersion(ctx, announced.ID, 0); err != nil || v.Kind != canvas.KindInfographic || v.Status != canvas.VizGenerating {
		t.Fatalf("announced viz = %+v, %v", v, err)
	}
	// The hero starts drawing before any layout is requested.
	select {
	case p := <-started:
		if !strings.HasPrefix(p, heroPrompt) {
			t.Fatalf("first drawing = %q, want the hero", p)
		}
	case <-ctx.Done():
		t.Fatal("hero did not start at announcement")
	}

	// Research done: the agent fills the announced page (here by title, without viz_id).
	raw, _ = json.Marshal(map[string]string{"topic_id": topic.ID, "title": "Coffee", "prompt": "From bean to cup"})
	if out, err = reg.Call(ctx, sid, "generate_infographic", raw); err != nil {
		t.Fatal(err)
	}
	var filled struct {
		ID string `json:"viz_id"`
	}
	if err := json.Unmarshal(out, &filled); err != nil || filled.ID != announced.ID {
		t.Fatalf("generate_infographic used %s, want the announced %s", out, announced.ID)
	}
	var viz canvas.Viz
	for {
		if viz, err = eng.GetVizVersion(ctx, announced.ID, 0); err != nil {
			t.Fatal(err)
		}
		if viz.Status == canvas.VizReady {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("infographic never finished: %+v", viz)
		case <-time.After(10 * time.Millisecond):
		}
	}
	var data infographic.Data
	if err := json.Unmarshal(viz.Data, &data); err != nil {
		t.Fatal(err)
	}
	hero := slicesIndex(data.Icons, data.HeroIconID)
	if hero < 0 || data.Icons[hero].Prompt != heroPrompt || data.Icons[hero].Status != "ready" {
		t.Fatalf("announced hero not used: %s", viz.Data)
	}
	mu.Lock()
	defer mu.Unlock()
	for p, n := range prompts {
		if strings.HasPrefix(p, heroPrompt) && n != 1 {
			t.Fatalf("hero drawn %d times, want once", n)
		}
	}
}

func slicesIndex(icons []htmlgen.ImageState, id string) int {
	for i, icon := range icons {
		if icon.ID == id {
			return i
		}
	}
	return -1
}

// logoPlanner names a logo on every icon of the mock plan, in order.
type logoPlanner struct{ logos []string }

func (p logoPlanner) Plan(ctx context.Context, req infographic.Request) (infographic.Plan, error) {
	plan, err := infographic.MockPlanner{}.Plan(ctx, req)
	for i := range plan.Icons {
		if i < len(p.logos) {
			plan.Icons[i].Logo = p.logos[i]
		}
	}
	return plan, err
}

type stubLogos map[string]string

func (s stubLogos) Logo(_ context.Context, slug string) ([]byte, error) {
	if svg, ok := s[slug]; ok {
		return logo.Pad([]byte(svg)), nil
	}
	return nil, logo.ErrNotFound
}

func TestInfographicShowsRealLogosAndDrawsTheRest(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	st := store.NewMem()
	eng, err := canvas.CreateSession(ctx, st, "Logo test", nil)
	if err != nil {
		t.Fatal(err)
	}
	mgr := canvas.NewManager(st)
	mgr.Register(eng)
	topic, err := eng.SetTopic(ctx, "Stack", "What runs the app", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.RecordResearch(ctx, topic.ID, []research.Finding{
		{Title: "Go", URL: "https://example.test/go"},
		{Title: "Gradium", URL: "https://example.test/gradium"},
	}); err != nil {
		t.Fatal(err)
	}
	var drawn []string
	var mu sync.Mutex
	gen := stubSVG{fn: func(_ context.Context, req svggen.Request) (svggen.Result, error) {
		mu.Lock()
		drawn = append(drawn, req.Title)
		mu.Unlock()
		return validTestSVG(req.Title), nil
	}}
	reg := mcp.NewRegistry()
	mcp.RegisterCanvasTools(reg, mcp.Deps{
		Engines: mgr, InfographicPlanner: logoPlanner{logos: []string{"Go", "gradium"}}, ImageGenerator: gen,
		Logos: stubLogos{"go": `<svg fill="#00ADD8" role="img" viewBox="0 0 24 24" xmlns="http://www.w3.org/2000/svg"><title>Go</title><path d="M0 0h24v24H0z"/></svg>`},
		Blobs: &blob.Local{Dir: t.TempDir()}, Assets: st,
	})
	raw, _ := json.Marshal(map[string]string{"topic_id": topic.ID, "title": "Stack", "prompt": "The services"})
	if _, err := reg.Call(ctx, eng.Session().ID, "generate_infographic", raw); err != nil {
		t.Fatal(err)
	}
	vizs := eng.VizHistory()
	if len(vizs) != 1 {
		t.Fatalf("visualizations = %+v", vizs)
	}
	viz, err := eng.GetVizVersion(ctx, vizs[0].ID, 0)
	if err != nil || viz.Status != canvas.VizReady {
		t.Fatalf("viz = %+v, %v", viz, err)
	}
	var data infographic.Data
	if err := json.Unmarshal(viz.Data, &data); err != nil {
		t.Fatal(err)
	}
	if len(data.Icons) != 2 || data.Icons[0].Logo != "go" || data.Icons[1].Logo != "gradium" {
		t.Fatalf("icons = %+v", data.Icons)
	}
	for _, icon := range data.Icons {
		if icon.Status != htmlgen.ImageStatusReady {
			t.Fatalf("icon not ready: %+v", icon)
		}
	}
	logoAsset, err := st.GetAsset(ctx, eng.Session().ID, data.Icons[0].AssetID)
	if err != nil {
		t.Fatal(err)
	}
	if logoAsset.GenerationPrompt != "logo:go" || data.Icons[0].Width != 360 || data.Icons[0].Height != 360 {
		t.Fatalf("logo asset prompt = %q, icon = %+v", logoAsset.GenerationPrompt, data.Icons[0])
	}
	// Only the icon whose brand has no logo went to F13.
	if len(drawn) != 1 || drawn[0] != data.Icons[1].Alt {
		t.Fatalf("drawn = %v, want only %q", drawn, data.Icons[1].Alt)
	}
}

func TestInfographicRedrawsDuplicateDrawings(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	st := store.NewMem()
	eng, err := canvas.CreateSession(ctx, st, "Duplicate test", nil)
	if err != nil {
		t.Fatal(err)
	}
	mgr := canvas.NewManager(st)
	mgr.Register(eng)
	topic, err := eng.SetTopic(ctx, "Pipeline", "How it works", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.RecordResearch(ctx, topic.ID, []research.Finding{
		{Title: "Alpha", URL: "https://example.test/a"},
		{Title: "Beta", URL: "https://example.test/b"},
		{Title: "Gamma", URL: "https://example.test/c"},
	}); err != nil {
		t.Fatal(err)
	}
	// Every first drawing is the same stock car; a redraw is right, except
	// Gamma's, which is the car again.
	var mu sync.Mutex
	calls := map[string]int{}
	gen := stubSVG{fn: func(_ context.Context, req svggen.Request) (svggen.Result, error) {
		mu.Lock()
		calls[req.Title]++
		n := calls[req.Title]
		mu.Unlock()
		if n == 1 || strings.Contains(req.Title, "Gamma") {
			return validTestSVG("car"), nil
		}
		return validTestSVG(req.Title), nil
	}}
	reg := mcp.NewRegistry()
	mcp.RegisterCanvasTools(reg, mcp.Deps{
		Engines: mgr, InfographicPlanner: infographic.MockPlanner{}, ImageGenerator: gen,
		Blobs: &blob.Local{Dir: t.TempDir()}, Assets: st,
	})
	raw, _ := json.Marshal(map[string]string{"topic_id": topic.ID, "title": "Pipeline", "prompt": "The steps"})
	if _, err := reg.Call(ctx, eng.Session().ID, "generate_infographic", raw); err != nil {
		t.Fatal(err)
	}
	viz, err := eng.GetVizVersion(ctx, eng.VizHistory()[0].ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var data infographic.Data
	if err := json.Unmarshal(viz.Data, &data); err != nil {
		t.Fatal(err)
	}
	if len(data.Icons) != 3 {
		t.Fatalf("icons = %+v", data.Icons)
	}
	shas := map[string]string{}
	ready := 0
	for _, icon := range data.Icons {
		if icon.Status != htmlgen.ImageStatusReady {
			if icon.Status != htmlgen.ImageStatusFailed || !strings.Contains(icon.Error, "same picture") {
				t.Fatalf("icon %s: status %s, error %q", icon.ID, icon.Status, icon.Error)
			}
			continue
		}
		ready++
		a, err := st.GetAsset(ctx, eng.Session().ID, icon.AssetID)
		if err != nil {
			t.Fatal(err)
		}
		if other, dup := shas[a.SHA256]; dup {
			t.Fatalf("icons %s and %s show the same picture", other, icon.ID)
		}
		shas[a.SHA256] = icon.ID
	}
	total := 0
	for _, n := range calls {
		total += n
	}
	if ready < 2 || total != 5 {
		t.Fatalf("ready = %d, F13 calls = %v; want ≥ 2 ready after 2 redraws", ready, calls)
	}
}

// promptTestSVG is validTestSVG titled like the request but drawn from its prompt,
// so two slots with the same alt text still get different pictures.
func promptTestSVG(req svggen.Request) svggen.Result {
	res := validTestSVG(req.Title)
	res.SVG = validTestSVG(req.Prompt).SVG
	return res
}
