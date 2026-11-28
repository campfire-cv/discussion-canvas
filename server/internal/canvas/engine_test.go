package canvas_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/store"
)

func TestValidateVizData(t *testing.T) {
	tests := []struct {
		name    string
		kind    string
		data    string
		wantErr bool
	}{
		{"valid bar", canvas.KindBar, `{"series":[{"name":"Weights","points":[{"label":"Lab","value":30},{"label":"Frenchie","value":0}]}]}`, false},
		{"bar empty series", canvas.KindBar, `{"series":[]}`, true},
		{"bar missing value", canvas.KindBar, `{"series":[{"name":"W","points":[{"label":"Lab"}]}]}`, true},
		{"valid cards", canvas.KindCards, `{"items":[{"id":"poodle","title":"Poodle","attributes":[{"label":"Shedding","value":"Low"}]}]}`, false},
		{"cards missing title", canvas.KindCards, `{"items":[{"id":"poodle"}]}`, true},
		{"valid table", canvas.KindComparisonTable, `{"columns":[{"key":"size","label":"Size","type":"text"}],"rows":[{"id":"r1","cells":{"size":"Medium"}}]}`, false},
		{"table bad col type", canvas.KindComparisonTable, `{"columns":[{"key":"size","label":"Size","type":"bad"}],"rows":[{"id":"r1","cells":{"size":"M"}}]}`, true},
		{"other kind non-empty obj", canvas.KindTimeline, `{"events":[{"id":"e1","label":"Start","start":"2020"}]}`, false},
		{"other kind empty obj", canvas.KindTimeline, `{}`, true},
		{"unknown kind", "pie", `{"x":1}`, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := canvas.ValidateVizData(tt.kind, json.RawMessage(tt.data))
			if (err != nil) != tt.wantErr {
				t.Fatalf("ValidateVizData err = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestEngineLifecycleAndReplay(t *testing.T) {
	ctx := context.Background()
	st := store.NewMem()
	eng, err := canvas.CreateSession(ctx, st, "Test Session", nil)
	if err != nil {
		t.Fatal(err)
	}

	ch, unsub, err := eng.Subscribe(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unsub()

	topic, err := eng.SetTopic(ctx, "Dog breeds", "Comparing apartment dogs", "")
	if err != nil {
		t.Fatal(err)
	}
	v, err := eng.CreateViz(ctx, topic.ID, canvas.KindCards, "Breeds", "", json.RawMessage(`{"items":[{"id":"poodle","title":"Poodle"}]}`), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	vUpd, err := eng.UpdateViz(ctx, v.ID, strPtr("Top Breeds"), nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if vUpd.ID != v.ID || vUpd.Version != 2 {
		t.Fatalf("unexpected updated viz: %+v", vUpd)
	}
	vRep, err := eng.ReplaceViz(ctx, v.ID, canvas.KindBar, "Breed Weights", "", json.RawMessage(`{"series":[{"name":"kg","points":[{"label":"Poodle","value":25}]}]}`), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if vRep.ID != v.ID || vRep.Position != 0 || vRep.Version != 3 || vRep.Kind != canvas.KindBar {
		t.Fatalf("replace did not keep id/slot: %+v", vRep)
	}
	if err := eng.FocusViz(ctx, v.ID, []string{"Poodle"}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.UpdateLayout(ctx, canvas.LayoutUpdate{
		Placements: []canvas.VizPlacement{{VizID: v.ID, X: 40, Y: 60, W: 640, H: 400}},
		Reason:     canvas.LayoutAuto,
		ClientID:   "tab_1",
	}); err != nil {
		t.Fatal(err)
	}
	if err := eng.RemoveViz(ctx, v.ID, "no longer needed"); err != nil {
		t.Fatal(err)
	}

	snap := eng.Snapshot()
	if len(snap.Visualizations) != 0 || len(snap.Layout.Placements) != 0 || snap.Layout.Version != 2 || snap.AgentFocus != nil {
		t.Fatalf("expected empty canvas and dropped placement after remove: %+v", snap)
	}
	// History preserved in store
	allViz, err := st.ListViz(ctx, eng.Session().ID, true)
	if err != nil || len(allViz) != 1 || !allViz[0].Removed {
		t.Fatalf("expected removed viz kept in history: %+v, err=%v", allViz, err)
	}

	// Reload from store and confirm snapshot matches
	reloaded, err := canvas.NewEngine(ctx, st, eng.Session().ID)
	if err != nil {
		t.Fatal(err)
	}
	reSnap := reloaded.Snapshot()
	if reSnap.Seq != snap.Seq || len(reSnap.Topics) != 1 || len(reSnap.Visualizations) != 0 {
		t.Fatalf("reloaded snapshot mismatch: got %+v, want %+v", reSnap, snap)
	}

	// Verify monotonic seq on subscriber
	var prevSeq int64
	for range 6 {
		ev := <-ch
		if ev.Seq <= prevSeq {
			t.Fatalf("non-monotonic seq %d after %d", ev.Seq, prevSeq)
		}
		prevSeq = ev.Seq
	}
}

func TestEngineConcurrentSeqMonotonic(t *testing.T) {
	ctx := context.Background()
	st := store.NewMem()
	eng, err := canvas.CreateSession(ctx, st, "Concurrent", nil)
	if err != nil {
		t.Fatal(err)
	}
	topic, err := eng.SetTopic(ctx, "Topic", "", "")
	if err != nil {
		t.Fatal(err)
	}

	ch, unsub, err := eng.Subscribe(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer unsub()

	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := eng.CreateViz(ctx, topic.ID, canvas.KindBar, "Bar", "", json.RawMessage(`{"series":[{"name":"s","points":[{"label":"a","value":1}]}]}`), nil, nil)
			if err != nil {
				t.Errorf("CreateViz: %v", err)
			}
		}()
	}
	wg.Wait()

	var prev int64 = 1
	for range 12 {
		ev := <-ch
		if ev.Seq != prev+1 {
			t.Fatalf("seq = %d, want %d", ev.Seq, prev+1)
		}
		prev = ev.Seq
	}
	if errors.Is(context.Canceled, nil) {
		t.Fatal("unreachable")
	}
}

func strPtr(s string) *string { return &s }

func TestUntitledSessionTakesFirstTopicTitle(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ given, want string }{
		{"", "Dog breeds"},
		{"My canvas", "My canvas"},
	} {
		st := store.NewMem()
		eng, err := canvas.CreateSession(ctx, st, tc.given, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, title := range []string{"Dog breeds", "Cat breeds"} {
			if _, err := eng.SetTopic(ctx, title, "", ""); err != nil {
				t.Fatal(err)
			}
		}
		stored, err := st.GetSession(ctx, eng.Session().ID)
		if err != nil {
			t.Fatal(err)
		}
		if eng.Session().Title != tc.want || stored.Title != tc.want {
			t.Errorf("given %q: engine %q, stored %q, want %q", tc.given, eng.Session().Title, stored.Title, tc.want)
		}
	}
}
