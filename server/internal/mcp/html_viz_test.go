package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/blob"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/htmlgen"
	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
	"github.com/yoavschneider/discussion-canvas/server/internal/store"
	"github.com/yoavschneider/discussion-canvas/server/internal/svggen"
)

type stubPlanner struct {
	fn func(ctx context.Context, req htmlgen.Request) (htmlgen.Plan, error)
}

func (s stubPlanner) Plan(ctx context.Context, req htmlgen.Request) (htmlgen.Plan, error) {
	return s.fn(ctx, req)
}

type stubSVG struct {
	fn func(ctx context.Context, req svggen.Request) (svggen.Result, error)
}

func (s stubSVG) Generate(ctx context.Context, req svggen.Request) (svggen.Result, error) {
	return s.fn(ctx, req)
}

func validTestSVG(label string) svggen.Result {
	return svggen.Result{
		SVG:    []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 120 80"><rect width="120" height="80" fill="#eee"/><text x="10" y="40">` + label + `</text></svg>`),
		Name:   label + ".svg",
		Width:  120,
		Height: 80,
		Alt:    label,
	}
}

func TestStartPageAndGenerateHTMLProgressiveParallel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	st := store.NewMem()
	blobs := blob.NewMemStore()
	mgr := canvas.NewManager(st)
	eng, err := canvas.CreateSession(ctx, st, "HTML Viz Test", nil)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	mgr.Register(eng)
	topic, err := eng.SetTopic(ctx, "Cell Biology", "Plant cell parts", "")
	if err != nil {
		t.Fatalf("SetTopic: %v", err)
	}

	evCh, unsub, err := eng.Subscribe(ctx, 0)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer unsub()

	// Gate F13 calls so we can verify:
	// 1. The <div> structure arrives BEFORE any F13 image finishes.
	// 2. Both F13 calls run in parallel (barrier of 2).
	var inFlight atomic.Int32
	bothStarted := make(chan struct{})
	releaseF13 := make(chan struct{})
	var once sync.Once

	planner := stubPlanner{fn: func(_ context.Context, req htmlgen.Request) (htmlgen.Plan, error) {
		return htmlgen.Plan{
			Layout: "scene",
			HTML: `<div class="dc-page dc-layout-scene">
				<figure class="dc-figure dc-figure--hero"><img class="dc-img" data-image-id="img_cell" alt="Plant cell"></figure>
				<article class="dc-callout"><img class="dc-img" data-image-id="img_mito" alt="Mitochondrion"><p>ATP</p></article>
			</div>`,
			Images: []htmlgen.ImageSpec{
				{ID: "img_cell", Prompt: "a labelled plant cell", Alt: "Plant cell", Format: "color"},
				{ID: "img_mito", Prompt: "a mitochondrion icon", Alt: "Mitochondrion", Format: "vector"},
			},
		}, nil
	}}

	imgGen := stubSVG{fn: func(ctx context.Context, req svggen.Request) (svggen.Result, error) {
		if inFlight.Add(1) == 2 {
			once.Do(func() { close(bothStarted) })
		}
		select {
		case <-releaseF13:
		case <-ctx.Done():
			return svggen.Result{}, ctx.Err()
		}
		return validTestSVG(req.Title), nil
	}}

	reg := mcp.NewRegistry()
	mcp.RegisterCanvasTools(reg, mcp.Deps{
		Engines:           mgr,
		HTMLPlanner:       planner,
		ImageGenerator:    imgGen,
		Blobs:             blobs,
		Assets:            st,
		BackgroundContext: ctx,
	})

	// Step 1: start_page announces the title immediately.
	startArgs, _ := json.Marshal(map[string]any{
		"topic_id": topic.ID,
		"title":    "Inside a Plant Cell",
		"subtitle": "Key organelles",
	})
	startOut, err := reg.Call(ctx, eng.Session().ID, "start_page", startArgs)
	if err != nil {
		t.Fatalf("start_page: %v", err)
	}
	var started struct {
		VizID  string `json:"viz_id"`
		Title  string `json:"title"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(startOut, &started); err != nil {
		t.Fatalf("unmarshal start_page: %v", err)
	}
	if started.VizID == "" || started.Status != canvas.VizGenerating {
		t.Fatalf("unexpected start_page output: %s", startOut)
	}

	// Step 2: generate_html adopts the viz_id and starts background planning + parallel F13.
	genArgs, _ := json.Marshal(map[string]any{
		"topic_id": topic.ID,
		"viz_id":   started.VizID,
		"title":    "Inside a Plant Cell",
		"prompt":   "Show a plant cell with mitochondria callout",
	})
	if _, err := reg.Call(ctx, eng.Session().ID, "generate_html", genArgs); err != nil {
		t.Fatalf("generate_html: %v", err)
	}

	// Wait until both F13 goroutines are running concurrently — this proves parallelism!
	select {
	case <-bothStarted:
	case <-time.After(3 * time.Second):
		t.Fatalf("expected both F13 image calls to start in parallel, only %d started", inFlight.Load())
	}

	// Before releasing F13, the canvas must ALREADY have the sanitized <div> with pre-allocated asset URLs!
	midViz, err := eng.GetVizVersion(ctx, started.VizID, 0)
	if err != nil {
		t.Fatalf("GetVizVersion mid-flight: %v", err)
	}
	if midViz.Status != canvas.VizGenerating {
		t.Fatalf("expected mid-flight status generating, got %q", midViz.Status)
	}
	var midData htmlgen.Data
	if err := json.Unmarshal(midViz.Data, &midData); err != nil {
		t.Fatalf("unmarshal midData: %v", err)
	}
	if !strings.HasPrefix(midData.HTML, "<div") || !strings.Contains(midData.HTML, `data-status="generating"`) {
		t.Fatalf("expected <div> with generating images mid-flight, got: %s", midData.HTML)
	}
	if len(midData.Images) != 2 {
		t.Fatalf("expected 2 pre-allocated images, got %d", len(midData.Images))
	}
	for _, im := range midData.Images {
		if im.AssetID == "" || !strings.Contains(midData.HTML, im.ContentURL) || im.Status != htmlgen.ImageStatusGenerating {
			t.Errorf("unexpected mid-flight image: %+v", im)
		}
	}

	// Release F13 calls and wait for the viz to become ready.
	close(releaseF13)

	var (
		sawPageTitle    bool
		sawAssetCreated int
		sawFinalReady   bool
	)
	deadline := time.After(4 * time.Second)
	for !sawFinalReady {
		select {
		case ev := <-evCh:
			switch ev.Type {
			case canvas.EventPageTitle:
				var p canvas.PageTitlePayload
				_ = json.Unmarshal(ev.Payload, &p)
				if p.VizID == started.VizID && p.Title == "Inside a Plant Cell" {
					sawPageTitle = true
				}
			case canvas.EventAssetCreated:
				sawAssetCreated++
			case canvas.EventVizUpdated:
				var p canvas.VizUpdatedPayload
				_ = json.Unmarshal(ev.Payload, &p)
				if p.Viz.ID == started.VizID && p.Viz.Status == canvas.VizReady {
					sawFinalReady = true
					var finalData htmlgen.Data
					if err := json.Unmarshal(p.Viz.Data, &finalData); err != nil {
						t.Fatalf("unmarshal finalData: %v", err)
					}
					for _, im := range finalData.Images {
						if im.Status != htmlgen.ImageStatusReady || im.Width != 120 || im.Height != 80 {
							t.Errorf("expected ready 120x80 image, got %+v", im)
						}
					}
					if strings.Contains(finalData.HTML, `data-status="generating"`) {
						t.Errorf("expected all img data-status updated to ready: %s", finalData.HTML)
					}
				}
			}
		case <-deadline:
			t.Fatalf("timed out waiting for HTML viz ready (pageTitle=%v assets=%d)", sawPageTitle, sawAssetCreated)
		}
	}
	if !sawPageTitle {
		t.Errorf("expected page.title event")
	}
	if sawAssetCreated != 2 {
		t.Errorf("expected 2 asset.created events, got %d", sawAssetCreated)
	}
}

func TestGenerateHTMLEditReusesUnchangedImagesAndHandlesPartialFailure(t *testing.T) {
	ctx := context.Background()
	st := store.NewMem()
	blobs := blob.NewMemStore()
	mgr := canvas.NewManager(st)
	eng, err := canvas.CreateSession(ctx, st, "Edit Test", nil)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	mgr.Register(eng)
	topic, err := eng.SetTopic(ctx, "Dogs", "Breeds", "")
	if err != nil {
		t.Fatalf("SetTopic: %v", err)
	}

	var calls []string
	var callsMu sync.Mutex
	var step int

	planner := stubPlanner{fn: func(_ context.Context, req htmlgen.Request) (htmlgen.Plan, error) {
		step++
		if step == 1 {
			return htmlgen.Plan{
				Layout: "grid",
				HTML:   `<div class="dc-page"><img data-image-id="img_1"><img data-image-id="img_bad"></div>`,
				Images: []htmlgen.ImageSpec{
					{ID: "img_1", Prompt: "a miniature poodle", Alt: "Poodle", Format: "vector"},
					{ID: "img_bad", Prompt: "fail me", Alt: "Broken", Format: "vector"},
				},
			}, nil
		}
		return htmlgen.Plan{
			Layout: "grid",
			HTML:   `<div class="dc-page"><img data-image-id="img_1"><img data-image-id="img_2"></div>`,
			Images: []htmlgen.ImageSpec{
				{ID: "img_1", Prompt: "a miniature poodle", Alt: "Poodle", Format: "vector"},
				{ID: "img_2", Prompt: "a french bulldog", Alt: "French Bulldog", Format: "vector"},
			},
		}, nil
	}}

	imgGen := stubSVG{fn: func(_ context.Context, req svggen.Request) (svggen.Result, error) {
		callsMu.Lock()
		calls = append(calls, req.Prompt)
		callsMu.Unlock()
		if strings.Contains(req.Prompt, "fail me") {
			return svggen.Result{}, errors.New("provider error")
		}
		return validTestSVG(req.Title), nil
	}}

	reg := mcp.NewRegistry()
	mcp.RegisterCanvasTools(reg, mcp.Deps{
		Engines:        mgr,
		HTMLPlanner:    planner,
		ImageGenerator: imgGen,
		Blobs:          blobs,
		Assets:         st,
		// nil BackgroundContext => synchronous for deterministic assertions
	})

	// First generation: 1 succeeds, 1 fails -> viz still finishes ready with partial failure.
	out1, err := reg.Call(ctx, eng.Session().ID, "generate_html", json.RawMessage(`{"topic_id":"`+topic.ID+`","title":"Dogs","prompt":"Poodle"}`))
	if err != nil {
		t.Fatalf("first generate_html: %v", err)
	}
	var r1 struct {
		VizID  string `json:"viz_id"`
		Status string `json:"status"`
	}
	_ = json.Unmarshal(out1, &r1)
	if r1.Status != canvas.VizReady {
		t.Fatalf("expected ready despite 1 failed image, got %q", r1.Status)
	}
	v1, _ := eng.GetVizVersion(ctx, r1.VizID, 0)
	var d1 htmlgen.Data
	_ = json.Unmarshal(v1.Data, &d1)
	if len(d1.Images) != 2 || d1.Images[0].Status != htmlgen.ImageStatusReady || d1.Images[1].Status != htmlgen.ImageStatusFailed {
		t.Fatalf("unexpected first images: %+v", d1.Images)
	}
	poodleAssetID := d1.Images[0].AssetID

	// Edit: keeps img_1 ("a miniature poodle") and adds img_2 ("a french bulldog").
	calls = nil
	_, err = reg.Call(ctx, eng.Session().ID, "generate_html", json.RawMessage(`{"topic_id":"`+topic.ID+`","viz_id":"`+r1.VizID+`","edit":"Add French Bulldog","title":"Dogs","prompt":"Poodle and French Bulldog"}`))
	if err != nil {
		t.Fatalf("edit generate_html: %v", err)
	}
	if len(calls) != 1 || calls[0] != "a french bulldog" {
		t.Fatalf("expected only new image to call F13, got calls=%v", calls)
	}
	v2, _ := eng.GetVizVersion(ctx, r1.VizID, 0)
	var d2 htmlgen.Data
	_ = json.Unmarshal(v2.Data, &d2)
	if d2.Images[0].AssetID != poodleAssetID || d2.Images[0].Status != htmlgen.ImageStatusReady {
		t.Errorf("expected img_1 to reuse asset %q, got %+v", poodleAssetID, d2.Images[0])
	}
	if d2.Images[1].Status != htmlgen.ImageStatusReady {
		t.Errorf("expected img_2 ready, got %+v", d2.Images[1])
	}
}

func TestGenerateSVGAsyncAssignsUniquePendingAssetID(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	st := store.NewMem()
	blobs := blob.NewMemStore()
	mgr := canvas.NewManager(st)
	eng, err := canvas.CreateSession(ctx, st, "Pending SVG ID", nil)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	mgr.Register(eng)
	topic, err := eng.SetTopic(ctx, "Bikes", "Bicycles", "")
	if err != nil {
		t.Fatalf("SetTopic: %v", err)
	}

	evCh, unsub, err := eng.Subscribe(ctx, 0)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer unsub()

	release := make(chan struct{})
	reg := mcp.NewRegistry()
	mcp.RegisterCanvasTools(reg, mcp.Deps{
		Engines: mgr,
		SVGGenerator: stubSVG{fn: func(ctx context.Context, req svggen.Request) (svggen.Result, error) {
			<-release
			return validTestSVG(req.Title), nil
		}},
		Blobs:             blobs,
		Assets:            st,
		BackgroundContext: ctx,
	})

	out, err := reg.Call(ctx, eng.Session().ID, "generate_svg", json.RawMessage(`{"topic_id":"`+topic.ID+`","title":"Red Bike","prompt":"a red bicycle"}`))
	if err != nil {
		t.Fatalf("generate_svg: %v", err)
	}
	var started struct {
		VizID   string `json:"viz_id"`
		AssetID string `json:"asset_id"`
		Status  string `json:"status"`
	}
	if err := json.Unmarshal(out, &started); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !strings.HasPrefix(started.AssetID, "a_") {
		t.Fatalf("expected pre-allocated asset_id starting with a_, got %q", started.AssetID)
	}

	pending, err := eng.GetVizVersion(ctx, started.VizID, 0)
	if err != nil {
		t.Fatalf("GetVizVersion: %v", err)
	}
	if pending.PendingAssetID != started.AssetID {
		t.Fatalf("pending.PendingAssetID=%q, want %q", pending.PendingAssetID, started.AssetID)
	}

	close(release)

	var sawReplaced, sawAssetCreated bool
	deadline := time.After(3 * time.Second)
	for !(sawReplaced && sawAssetCreated) {
		select {
		case ev := <-evCh:
			switch ev.Type {
			case canvas.EventVizReplaced:
				var p canvas.VizReplacedPayload
				_ = json.Unmarshal(ev.Payload, &p)
				if p.Viz.ID == started.VizID {
					sawReplaced = true
					if p.Viz.PendingAssetID != "" {
						t.Errorf("expected PendingAssetID cleared when ready, got %q", p.Viz.PendingAssetID)
					}
					var data struct {
						AssetID string `json:"asset_id"`
					}
					_ = json.Unmarshal(p.Viz.Data, &data)
					if data.AssetID != started.AssetID {
						t.Errorf("final data.asset_id=%q, want pre-allocated %q", data.AssetID, started.AssetID)
					}
				}
			case canvas.EventAssetCreated:
				var p canvas.AssetCreatedPayload
				_ = json.Unmarshal(ev.Payload, &p)
				if p.Asset.ID == started.AssetID {
					sawAssetCreated = true
				}
			}
		case <-deadline:
			t.Fatalf("timed out (replaced=%v assetCreated=%v)", sawReplaced, sawAssetCreated)
		}
	}
}
