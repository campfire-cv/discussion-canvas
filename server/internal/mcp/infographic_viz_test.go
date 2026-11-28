package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"io"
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
	"github.com/yoavschneider/discussion-canvas/server/internal/infographic"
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
	var raster bytes.Buffer
	if err := png.Encode(&raster, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatal(err)
	}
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
			if !req.Photo {
				return svggen.Result{}, io.ErrUnexpectedEOF
			}
			res := validTestSVG(req.Title)
			if req.Title == "Roasting" {
				res.RasterPNG = raster.Bytes()
			}
			return res, nil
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
	select {
	case title := <-started:
		if title != "Roasting" {
			t.Fatalf("first drawing = %q, want Roasting", title)
		}
	case <-ctx.Done():
		t.Fatal("lead drawing never started")
	}
	for _, icon := range planned.Icons {
		if icon.Status != "generating" {
			t.Fatalf("premature icon status: %+v", icon)
		}
	}

	unblock()
	progress := nextData(canvas.VizGenerating)
	if progress.Icons[0].Status != "ready" || progress.Icons[1].Status != "generating" {
		t.Fatalf("expected the lead icon first: %+v", progress.Icons)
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
		if i == 0 {
			if asset.ContentType != "image/png" || !strings.HasSuffix(asset.BlobKey, ".png") || !bytes.Equal(resp.Body.Bytes(), raster.Bytes()) || icon.Width != 2 || icon.Height != 3 {
				t.Fatalf("unexpected raster asset: %+v, icon: %+v", asset, icon)
			}
		} else if asset.ContentType != "image/svg+xml" || !strings.Contains(resp.Body.String(), "<svg") {
			t.Fatalf("expected SVG fallback, got %+v", asset)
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
