package mcp_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/blob"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
	"github.com/yoavschneider/discussion-canvas/server/internal/store"
	"github.com/yoavschneider/discussion-canvas/server/internal/svggen"
)

type svgGeneratorFunc func(context.Context, svggen.Request) (svggen.Result, error)

func (f svgGeneratorFunc) Generate(ctx context.Context, req svggen.Request) (svggen.Result, error) {
	return f(ctx, req)
}

type svgFixture struct {
	ctx    context.Context
	st     *store.Mem
	eng    *canvas.Engine
	reg    *mcp.Registry
	topic  canvas.Topic
	events <-chan canvas.Event
}

func newSVGFixture(t *testing.T, gen svggen.Generator) svgFixture {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	st := store.NewMem()
	eng, err := canvas.CreateSession(ctx, st, "Parts", nil)
	if err != nil {
		t.Fatal(err)
	}
	topic, err := eng.SetTopic(ctx, "Car parts", "Brake components", "")
	if err != nil {
		t.Fatal(err)
	}
	mgr := canvas.NewManager(st)
	mgr.Register(eng)
	blobs := blob.NewMemStore()
	blobs.BaseURL = "/api/"
	reg := mcp.NewRegistry()
	mcp.RegisterCanvasTools(reg, mcp.Deps{Engines: mgr, Blobs: blobs, Assets: st, BackgroundContext: ctx, SVGGenerator: gen})
	events, unsubscribe, err := eng.Subscribe(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(unsubscribe)
	return svgFixture{ctx: ctx, st: st, eng: eng, reg: reg, topic: topic, events: events}
}

type generateResponse struct {
	ID      string `json:"viz_id"`
	Version int    `json:"version"`
	Status  string `json:"status"`
	Note    string `json:"note"`
}

func (f svgFixture) generate(t *testing.T, extra string) generateResponse {
	t.Helper()
	args := json.RawMessage(fmt.Sprintf(`{"topic_id":%q,"title":"Brake components","prompt":"Show a brake rotor."%s}`, f.topic.ID, extra))
	raw, err := f.reg.Call(f.ctx, f.eng.Session().ID, "generate_svg", args)
	if err != nil {
		t.Fatal(err)
	}
	var out generateResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// nextVizEvent waits for the next viz.updated/viz.replaced event.
func (f svgFixture) nextVizEvent(t *testing.T) (string, canvas.Viz) {
	t.Helper()
	for {
		select {
		case <-f.ctx.Done():
			t.Fatal("timed out waiting for a viz event")
		case ev, ok := <-f.events:
			if !ok {
				t.Fatal("event stream closed")
			}
			if ev.Type != canvas.EventVizReplaced && ev.Type != canvas.EventVizUpdated {
				continue
			}
			var payload struct {
				Viz canvas.Viz `json:"viz"`
			}
			if err := json.Unmarshal(ev.Payload, &payload); err != nil {
				t.Fatal(err)
			}
			return ev.Type, payload.Viz
		}
	}
}

const testSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 40 20"><rect width="40" height="20"/></svg>`

func TestGenerateSVGReturnsPendingVizAndPublishesWhenReady(t *testing.T) {
	release := make(chan struct{})
	f := newSVGFixture(t, svgGeneratorFunc(func(ctx context.Context, _ svggen.Request) (svggen.Result, error) {
		select {
		case <-release:
			return svggen.Result{Name: "brake.svg", SVG: []byte(testSVG)}, nil
		case <-ctx.Done():
			return svggen.Result{}, ctx.Err()
		}
	}))

	// The call returns before the generator finishes.
	got := f.generate(t, "")
	if got.Status != canvas.VizGenerating || got.ID == "" || got.Version != 1 {
		t.Fatalf("want a pending v1 viz, got %+v", got)
	}
	pending, err := f.eng.GetVizVersion(f.ctx, got.ID, 0)
	if err != nil || !pending.Pending() {
		t.Fatalf("viz should be generating on the canvas: %+v, %v", pending, err)
	}
	rawState, err := f.reg.Call(f.ctx, f.eng.Session().ID, "get_canvas_state", json.RawMessage(`{}`))
	if err != nil || !strings.Contains(string(rawState), `"status":"generating"`) {
		t.Fatalf("get_canvas_state should report generating status: %s, %v", rawState, err)
	}

	// A repeated call for the same title doesn't start a second job.
	again := f.generate(t, "")
	if again.ID != got.ID || again.Status != canvas.VizGenerating {
		t.Fatalf("duplicate call should return the pending viz, got %+v", again)
	}
	if n := len(f.eng.Snapshot().Visualizations); n != 1 {
		t.Fatalf("want 1 viz, got %d", n)
	}

	close(release)
	typ, v := f.nextVizEvent(t)
	if typ != canvas.EventVizReplaced || v.ID != got.ID || v.Status != canvas.VizReady || v.Version != 2 {
		t.Fatalf("want viz.replaced ready v2, got %s %+v", typ, v)
	}
	var data struct {
		AssetID string `json:"asset_id"`
		URL     string `json:"content_url"`
	}
	if err := json.Unmarshal(v.Data, &data); err != nil || data.AssetID == "" || data.URL == "" {
		t.Fatalf("ready viz must carry the asset: %s", v.Data)
	}
}

func TestGenerateSVGStartsDistinctVisualizationsInParallel(t *testing.T) {
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	f := newSVGFixture(t, svgGeneratorFunc(func(ctx context.Context, _ svggen.Request) (svggen.Result, error) {
		started <- struct{}{}
		select {
		case <-release:
			return svggen.Result{Name: "diagram.svg", SVG: []byte(testSVG)}, nil
		case <-ctx.Done():
			return svggen.Result{}, ctx.Err()
		}
	}))

	first := f.generate(t, "")
	args := json.RawMessage(fmt.Sprintf(`{"topic_id":%q,"title":"Assembly sequence","prompt":"Diagram the order of assembly."}`, f.topic.ID))
	raw, err := f.reg.Call(f.ctx, f.eng.Session().ID, "generate_svg", args)
	if err != nil {
		t.Fatal(err)
	}
	var second generateResponse
	if err := json.Unmarshal(raw, &second); err != nil {
		t.Fatal(err)
	}
	if first.Status != canvas.VizGenerating || second.Status != canvas.VizGenerating || second.ID == "" || second.ID == first.ID {
		t.Fatalf("want two distinct generating visualizations, got %+v and %+v", first, second)
	}

	for range 2 {
		select {
		case <-started:
		case <-f.ctx.Done():
			t.Fatal("both visualizations should start before either finishes")
		}
	}
	close(release)

	waiting := map[string]bool{first.ID: true, second.ID: true}
	for range 2 {
		typ, v := f.nextVizEvent(t)
		if typ != canvas.EventVizReplaced || !waiting[v.ID] || v.Status != canvas.VizReady {
			t.Fatalf("want one ready event per visualization, got %s %+v", typ, v)
		}
		delete(waiting, v.ID)
	}
}

func TestGenerateSVGFailureMarksVizFailed(t *testing.T) {
	f := newSVGFixture(t, svgGeneratorFunc(func(context.Context, svggen.Request) (svggen.Result, error) {
		return svggen.Result{}, &svggen.ProviderError{StatusCode: http.StatusUnprocessableEntity, Code: "unsupported_request"}
	}))
	got := f.generate(t, "")
	typ, v := f.nextVizEvent(t)
	if typ != canvas.EventVizUpdated || v.ID != got.ID || v.Status != canvas.VizFailed || !strings.Contains(v.StatusDetail, "unsupported_request") {
		t.Fatalf("want viz.updated failed with the reason, got %s %+v", typ, v)
	}
}

func TestGenerateSVGRevisionKeepsPictureWhileGenerating(t *testing.T) {
	release := make(chan struct{}, 1)
	f := newSVGFixture(t, svgGeneratorFunc(func(ctx context.Context, _ svggen.Request) (svggen.Result, error) {
		select {
		case <-release:
			return svggen.Result{Name: "brake.svg", SVG: []byte(testSVG)}, nil
		case <-ctx.Done():
			return svggen.Result{}, ctx.Err()
		}
	}))
	release <- struct{}{}
	created := f.generate(t, "")
	_, ready := f.nextVizEvent(t)

	revising := f.generate(t, fmt.Sprintf(`,"viz_id":%q`, created.ID))
	typ, v := f.nextVizEvent(t)
	if typ != canvas.EventVizUpdated || v.Status != canvas.VizGenerating || string(v.Data) != string(ready.Data) || revising.Version != v.Version {
		t.Fatalf("revision should flag generating and keep the old picture, got %s %+v", typ, v)
	}
	if again := f.generate(t, fmt.Sprintf(`,"viz_id":%q`, created.ID)); again.Status != canvas.VizGenerating || again.Note == revising.Note {
		t.Fatalf("second revision call should report the running job, got %+v", again)
	}

	release <- struct{}{}
	typ, v = f.nextVizEvent(t)
	if typ != canvas.EventVizReplaced || v.Status != canvas.VizReady || v.Version != revising.Version+1 {
		t.Fatalf("want the revision published, got %s %+v", typ, v)
	}
}

func TestGenerateSVGPublishesPictureAsSameVizRevision(t *testing.T) {
	var pngBytes bytes.Buffer
	if err := png.Encode(&pngBytes, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	photo := base64.StdEncoding.EncodeToString(pngBytes.Bytes())
	release := make(chan struct{})
	f := newSVGFixture(t, svgGeneratorFunc(func(context.Context, svggen.Request) (svggen.Result, error) {
		return svggen.Result{
			Name: "brake.svg",
			SVG:  []byte(testSVG),
			Upgrade: func(ctx context.Context) (svggen.Result, error) {
				select {
				case <-release:
					return svggen.Result{Name: "brake.svg", SVG: fmt.Appendf(nil, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 40 20"><image href="data:image/png;base64,%s" width="20" height="20"/></svg>`, photo)}, nil
				case <-ctx.Done():
					return svggen.Result{}, ctx.Err()
				}
			},
		}, nil
	}))
	got := f.generate(t, "")
	_, preview := f.nextVizEvent(t)
	if preview.Status != canvas.VizReady {
		t.Fatalf("want the preview published first, got %+v", preview)
	}
	close(release)
	typ, v := f.nextVizEvent(t)
	if typ != canvas.EventVizReplaced || v.ID != got.ID || v.Version != preview.Version+1 || string(v.Data) == string(preview.Data) {
		t.Fatalf("picture revision must be a new version with a new asset: %s %+v", typ, v)
	}
	prev, err := f.st.GetVizVersion(f.ctx, f.eng.Session().ID, got.ID, preview.Version)
	if err != nil || prev.Version != preview.Version {
		t.Fatalf("preview revision no longer available: %+v, %v", prev, err)
	}
}
