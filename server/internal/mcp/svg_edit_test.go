package mcp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/yoavschneider/discussion-canvas/server/internal/blob"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
	"github.com/yoavschneider/discussion-canvas/server/internal/store"
	"github.com/yoavschneider/discussion-canvas/server/internal/svggen"
)

// An edit hands the generator the comparison plan stored with the visualization.
func TestGenerateSVGEditPassesStoredComparison(t *testing.T) {
	ctx := t.Context()
	st := store.NewMem()
	eng, err := canvas.CreateSession(ctx, st, "Dogs", nil)
	if err != nil {
		t.Fatal(err)
	}
	topic, err := eng.SetTopic(ctx, "Dog breeds", "Weights", "")
	if err != nil {
		t.Fatal(err)
	}
	mgr := canvas.NewManager(st)
	mgr.Register(eng)

	var seen []svggen.Request
	gen := svgGeneratorFunc(func(_ context.Context, req svggen.Request) (svggen.Result, error) {
		seen = append(seen, req)
		rows := []svggen.ComparisonRow{
			{Subject: "Labrador", Values: []string{"25–36 kg"}, IconPrompt: "A Labrador"},
			{Subject: "Border Collie", Values: []string{"14–25 kg"}, IconPrompt: "A Border Collie"},
		}
		plan := &svggen.Comparison{Columns: []string{"Adult weight"}, Rows: rows}
		return svggen.Result{SVG: []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="10" height="10"/>`), Comparison: plan}, nil
	})
	reg := mcp.NewRegistry()
	mcp.RegisterCanvasTools(reg, mcp.Deps{Engines: mgr, Blobs: blob.NewMemStore(), Assets: st, SVGGenerator: gen})
	sid := eng.Session().ID

	raw, err := reg.Call(ctx, sid, "generate_svg", json.RawMessage(fmt.Sprintf(`{"topic_id":%q,"title":"Dog weights","prompt":"Compare weights"}`, topic.ID)))
	if err != nil {
		t.Fatal(err)
	}
	var created struct {
		VizID string `json:"viz_id"`
	}
	if err := json.Unmarshal(raw, &created); err != nil {
		t.Fatal(err)
	}
	if seen[0].Previous != nil || seen[0].Edit != "" {
		t.Fatalf("a new visualization has no previous plan or edit: %+v", seen[0])
	}

	args := fmt.Sprintf(`{"topic_id":%q,"viz_id":%q,"title":"Dog weights","prompt":"Compare weights incl. French Bulldog","edit":"Add the French Bulldog"}`, topic.ID, created.VizID)
	if _, err := reg.Call(ctx, sid, "generate_svg", json.RawMessage(args)); err != nil {
		t.Fatal(err)
	}
	edit := seen[1]
	if edit.Edit != "Add the French Bulldog" || edit.Previous == nil || len(edit.Previous.Rows) != 2 || edit.Previous.Rows[1].Subject != "Border Collie" {
		t.Fatalf("edit should carry the request and the stored plan: edit=%q previous=%+v", edit.Edit, edit.Previous)
	}
}
