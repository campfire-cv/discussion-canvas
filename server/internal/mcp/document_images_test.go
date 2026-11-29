package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/blob"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/htmlgen"
	"github.com/yoavschneider/discussion-canvas/server/internal/infographic"
	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
	"github.com/yoavschneider/discussion-canvas/server/internal/store"
	"github.com/yoavschneider/discussion-canvas/server/internal/svggen"
)

func putPicture(t *testing.T, st *store.Mem, sid, id, origin string) {
	t.Helper()
	w, h := 640.0, 480.0
	if err := st.PutAsset(context.Background(), &canvas.Asset{
		ID: id, SessionID: sid, Name: "chart.png", ContentType: "image/png", SizeBytes: 10, Origin: origin,
		ContentURL: "/api/sessions/" + sid + "/assets/" + id + "/content", Width: &w, Height: &h,
		CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
}

// recordingPlanner returns a plan that uses one offered picture, one picture
// it was not given, and one drawing.
type recordingPlanner struct {
	mu   sync.Mutex
	reqs []infographic.Request
}

func (p *recordingPlanner) Plan(_ context.Context, req infographic.Request) (infographic.Plan, error) {
	p.mu.Lock()
	p.reqs = append(p.reqs, req)
	p.mu.Unlock()
	plan := infographic.Plan{Spec: infographic.Spec{Layout: "list", Items: []infographic.Item{
		{ID: "i1", Label: "Revenue", IconID: "pic"},
		{ID: "i2", Label: "Costs", IconID: "ghost"},
		{ID: "i3", Label: "Team", IconID: "drawn"},
	}}}
	plan.Icons = []htmlgen.ImageSpec{
		{ID: "pic", Prompt: "asset:a_chart", Alt: "Revenue chart"},
		{ID: "ghost", Prompt: "asset:a_notgiven", Alt: "?"},
		{ID: "drawn", Prompt: "a small team at a desk", Alt: "Team"},
	}
	return plan, nil
}

func TestDocumentPicturesOnInfographicAndShowImage(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	st := store.NewMem()
	eng, err := canvas.CreateSession(ctx, st, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	sid := eng.Session().ID
	mgr := canvas.NewManager(st)
	mgr.Register(eng)
	topic, err := eng.SetTopic(ctx, "Q3 review", "", "")
	if err != nil {
		t.Fatal(err)
	}
	putPicture(t, st, sid, "a_chart", canvas.AssetOriginDocument)
	putPicture(t, st, sid, "a_photo", canvas.AssetOriginDocument)
	putPicture(t, st, sid, "a_drawn", canvas.AssetOriginAgent)

	var mu sync.Mutex
	var drawn []string
	gen := stubSVG{fn: func(_ context.Context, req svggen.Request) (svggen.Result, error) {
		mu.Lock()
		drawn = append(drawn, req.Prompt)
		mu.Unlock()
		return validTestSVG(req.Title), nil
	}}
	planner := &recordingPlanner{}
	reg := mcp.NewRegistry()
	mcp.RegisterCanvasTools(reg, mcp.Deps{
		Engines: mgr, InfographicPlanner: planner, ImageGenerator: gen,
		Blobs: blob.NewMemStore(), Assets: st,
	})

	call := func(name string, args map[string]any) (map[string]any, error) {
		raw, _ := json.Marshal(args)
		out, err := reg.Call(ctx, sid, name, raw)
		if err != nil {
			return nil, err
		}
		var m map[string]any
		_ = json.Unmarshal(out, &m)
		return m, nil
	}

	// Infographic led by a document picture, with another on an item.
	out, err := call("generate_infographic", map[string]any{
		"topic_id": topic.ID, "title": "Q3 at a glance", "prompt": "revenue, costs, team",
		"hero_asset_id": "a_photo",
		"images":        []map[string]string{{"asset_id": "a_chart", "caption": "Revenue by month"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	v, err := eng.GetVizVersion(ctx, out["viz_id"].(string), 0)
	if err != nil {
		t.Fatal(err)
	}
	var data infographic.Data
	if err := json.Unmarshal(v.Data, &data); err != nil {
		t.Fatal(err)
	}
	byAsset := map[string]htmlgen.ImageState{}
	for _, ic := range data.Icons {
		byAsset[ic.AssetID] = ic
		if strings.Contains(ic.Prompt, "a_notgiven") {
			t.Errorf("icon for a picture the page wasn't given survived: %+v", ic)
		}
	}
	if hero := byAsset["a_photo"]; hero.ID == "" || hero.ID != data.HeroIconID || hero.Status != htmlgen.ImageStatusReady || hero.Width != 640 {
		t.Errorf("hero = %+v, hero_icon_id %q", hero, data.HeroIconID)
	}
	if pic := byAsset["a_chart"]; pic.Status != htmlgen.ImageStatusReady || !strings.HasSuffix(pic.ContentURL, "/a_chart/content") {
		t.Errorf("item picture = %+v", pic)
	}
	for _, p := range drawn {
		if strings.Contains(p, "asset:") {
			t.Errorf("a stored picture was sent to F13: %q", p)
		}
	}
	if len(drawn) != 1 {
		t.Errorf("drawings = %q, want only the team drawing", drawn)
	}
	if pics := planner.reqs[0].Pictures; len(pics) != 1 || pics[0].Prompt != "asset:a_chart" || pics[0].Caption != "Revenue by month" {
		t.Errorf("planner pictures = %+v", pics)
	}

	// show_image: a picture as its own slide.
	out, err = call("show_image", map[string]any{"topic": "Q3 review", "title": "Revenue", "asset_id": "a_chart", "caption": "Up 12% in August"})
	if err != nil {
		t.Fatal(err)
	}
	slide, err := eng.GetVizVersion(ctx, out["viz_id"].(string), 0)
	if err != nil {
		t.Fatal(err)
	}
	if slide.Kind != canvas.KindSVG || slide.Status == canvas.VizGenerating || !strings.Contains(string(slide.Data), `"content_url":"/api/sessions/`+sid+`/assets/a_chart/content"`) {
		t.Errorf("show_image viz = %s %s %s", slide.Kind, slide.Status, slide.Data)
	}

	// Rejected: unknown ids and the agent's own drawings.
	for _, id := range []string{"a_missing", "a_drawn"} {
		if _, err := call("show_image", map[string]any{"topic_id": topic.ID, "title": "x", "asset_id": id}); !errors.Is(err, mcp.ErrNotPicture) {
			t.Errorf("show_image %s: err = %v, want ErrNotPicture", id, err)
		}
	}
	if _, err := call("generate_infographic", map[string]any{"topic_id": topic.ID, "title": "y", "prompt": "p", "hero_asset_id": "a_missing"}); !errors.Is(err, mcp.ErrNotPicture) {
		t.Errorf("generate_infographic hero_asset_id unknown: err = %v", err)
	}
}
