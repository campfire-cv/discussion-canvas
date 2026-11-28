package canvas_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/ids"
	"github.com/yoavschneider/discussion-canvas/server/internal/research"
	"github.com/yoavschneider/discussion-canvas/server/internal/store"
)

func newSession(t *testing.T) (*store.Mem, string) {
	t.Helper()
	st := store.NewMem()
	id := ids.NewSession()
	now := time.Now()
	if err := st.CreateSession(context.Background(), &canvas.Session{ID: id, Title: "test", Status: canvas.SessionIdle, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	return st, id
}

func newEngine(t *testing.T) (*canvas.Engine, *store.Mem) {
	t.Helper()
	st, id := newSession(t)
	e, err := canvas.Load(context.Background(), st, id)
	if err != nil {
		t.Fatal(err)
	}
	return e, st
}

func addAsset(t *testing.T, e *canvas.Engine) canvas.SvgData {
	t.Helper()
	id := ids.NewAsset()
	url := "/api/sessions/" + e.SessionID() + "/assets/" + id + "/content"
	if err := e.AddAsset(context.Background(), canvas.Asset{ID: id, Name: "x.svg", ContentType: "image/svg+xml", Origin: canvas.AssetOriginAgent, ContentURL: url, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	return canvas.SvgData{AssetID: id, ContentURL: url}
}

func eventTypes(t *testing.T, st *store.Mem, sessionID string) []string {
	t.Helper()
	evs, err := st.EventsAfter(context.Background(), sessionID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for i, ev := range evs {
		if ev.Seq != int64(i+1) {
			t.Fatalf("event %d has seq %d: seqs must be gapless", i, ev.Seq)
		}
		out = append(out, ev.Type)
	}
	return out
}

func TestSetTopicSwitchesAndReuses(t *testing.T) {
	ctx := context.Background()
	e, _ := newEngine(t)
	dogs, err := e.SetTopic(ctx, "Dog breeds", "which dog to get", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.SetTopic(ctx, "Solar panels", "", ""); err != nil {
		t.Fatal(err)
	}
	again, err := e.SetTopic(ctx, "dog BREEDS", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != dogs.ID || again.Summary != "which dog to get" {
		t.Errorf("returning to a topic should reuse it: got %+v", again)
	}
	topics := e.Topics()
	if len(topics) != 2 || topics[0].Status != canvas.TopicActive || topics[1].Status != canvas.TopicDiscussed {
		t.Errorf("topics = %+v", topics)
	}
	if _, err := e.SetTopic(ctx, "  ", "", ""); err == nil {
		t.Error("empty title: want error")
	}
	if _, err := e.SetTopic(ctx, "Sub", "", "t_missing"); !errors.Is(err, canvas.ErrUnknownTopic) {
		t.Errorf("bad parent: got %v", err)
	}
}

func TestVizLifecycle(t *testing.T) {
	ctx := context.Background()
	e, st := newEngine(t)
	topic, _ := e.SetTopic(ctx, "Dogs", "", "")
	first, err := e.CreateViz(ctx, canvas.VizSpec{TopicID: topic.ID, Title: "Weights", Data: addAsset(t, e)})
	if err != nil {
		t.Fatal(err)
	}
	second, err := e.CreateViz(ctx, canvas.VizSpec{TopicID: topic.ID, Title: "Energy", Data: addAsset(t, e)})
	if err != nil {
		t.Fatal(err)
	}

	newData := addAsset(t, e)
	replaced, err := e.ReplaceViz(ctx, first.ID, canvas.VizSpec{TopicID: topic.ID, Title: "Weights (kg)", Data: newData})
	if err != nil {
		t.Fatal(err)
	}
	if replaced.ID != first.ID || replaced.Position != first.Position || replaced.Version != 2 {
		t.Errorf("replace must keep id and slot and bump version: %+v", replaced)
	}
	var d canvas.SvgData
	_ = json.Unmarshal(replaced.Data, &d)
	if d.AssetID != newData.AssetID {
		t.Errorf("replace data = %+v", d)
	}

	title := "Energy levels"
	if v, err := e.UpdateViz(ctx, second.ID, &title, nil); err != nil || v.Title != title || v.Version != 2 {
		t.Errorf("update: %+v, %v", v, err)
	}
	if err := e.FocusViz(ctx, second.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.RemoveViz(ctx, second.ID, "off topic"); err != nil {
		t.Fatal(err)
	}
	if err := e.FocusViz(ctx, second.ID); !errors.Is(err, canvas.ErrVizRemoved) {
		t.Errorf("focus removed viz: got %v", err)
	}

	snap, err := e.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Visualizations) != 1 || snap.Visualizations[0].ID != first.ID || snap.AgentFocus != nil {
		t.Errorf("snapshot = %+v", snap)
	}
	all, _ := st.ListViz(ctx, e.SessionID(), true)
	if len(all) != 2 {
		t.Errorf("removed viz must stay in history, got %d", len(all))
	}
	got := eventTypes(t, st, e.SessionID())
	want := []string{"topic.set", "asset.created", "viz.created", "asset.created", "viz.created", "asset.created", "viz.replaced", "viz.updated", "viz.focus", "viz.removed"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("events:\n got %v\nwant %v", got, want)
	}
}

func TestVizValidation(t *testing.T) {
	ctx := context.Background()
	e, _ := newEngine(t)
	topic, _ := e.SetTopic(ctx, "Dogs", "", "")
	tests := []struct {
		name string
		spec canvas.VizSpec
		want error
	}{
		{"unknown topic", canvas.VizSpec{TopicID: "t_nope", Title: "x", Data: addAsset(t, e)}, canvas.ErrUnknownTopic},
		{"no title", canvas.VizSpec{TopicID: topic.ID, Data: addAsset(t, e)}, canvas.ErrBadViz},
		{"no asset", canvas.VizSpec{TopicID: topic.ID, Title: "x"}, canvas.ErrBadViz},
		{"asset from nowhere", canvas.VizSpec{TopicID: topic.ID, Title: "x", Data: canvas.SvgData{AssetID: "a_missing", ContentURL: "/x"}}, canvas.ErrBadViz},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := e.CreateViz(ctx, tt.spec); !errors.Is(err, tt.want) {
				t.Errorf("got %v, want %v", err, tt.want)
			}
		})
	}
	if _, err := e.UpdateViz(ctx, "v_nope", nil, nil); !errors.Is(err, canvas.ErrUnknownViz) {
		t.Errorf("update unknown: got %v", err)
	}
}

func TestTranscriptSharesEventSeq(t *testing.T) {
	ctx := context.Background()
	e, st := newEngine(t)
	if _, err := e.AppendTranscript(ctx, canvas.TranscriptSegment{ID: "seg_1", Text: "we should", Final: false}); err != nil {
		t.Fatal(err)
	}
	final, err := e.AppendTranscript(ctx, canvas.TranscriptSegment{ID: "seg_1", Text: "we should get a dog", Final: true})
	if err != nil {
		t.Fatal(err)
	}
	if final.Seq != 2 {
		t.Errorf("final seq = %d, want 2 (its event's seq)", final.Seq)
	}
	segs, _ := st.ListSegments(ctx, e.SessionID(), 0)
	if len(segs) != 1 || segs[0].Text != "we should get a dog" {
		t.Errorf("only finals are persisted: %+v", segs)
	}
	if got := e.RecentTranscript(10); len(got) != 1 {
		t.Errorf("recent transcript = %+v", got)
	}
	eventTypes(t, st, e.SessionID()) // asserts gapless seqs
}

func TestConcurrentOpsKeepSeqGapless(t *testing.T) {
	ctx := context.Background()
	e, st := newEngine(t)
	topic, _ := e.SetTopic(ctx, "Dogs", "", "")
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = e.AppendTranscript(ctx, canvas.TranscriptSegment{Text: fmt.Sprint("line ", i), Final: i%2 == 0})
			_, _ = e.AddResearch(ctx, topic.ID, []research.Finding{{URL: fmt.Sprint("https://x/", i)}})
		}()
	}
	wg.Wait()
	if n := len(eventTypes(t, st, e.SessionID())); n != 41 {
		t.Errorf("events = %d, want 41", n)
	}
	if got, _ := e.Topic(topic.ID); got.SourceCount != 20 {
		t.Errorf("source count = %d", got.SourceCount)
	}
}

func TestReloadMatchesState(t *testing.T) {
	ctx := context.Background()
	e, st := newEngine(t)
	topic, _ := e.SetTopic(ctx, "Dogs", "", "")
	v, _ := e.CreateViz(ctx, canvas.VizSpec{TopicID: topic.ID, Title: "Weights", Data: addAsset(t, e)})
	_, _ = e.AppendTranscript(ctx, canvas.TranscriptSegment{Text: "hello", Final: true})

	before, _ := e.Snapshot(ctx)
	reloaded, err := canvas.Load(ctx, st, e.SessionID())
	if err != nil {
		t.Fatal(err)
	}
	after, _ := reloaded.Snapshot(ctx)
	if *after.ActiveTopicID != topic.ID || len(after.Visualizations) != 1 || after.Visualizations[0].ID != v.ID || after.Seq != before.Seq {
		t.Errorf("reloaded snapshot differs:\n before %+v\n after  %+v", before, after)
	}
	if len(reloaded.RecentTranscript(5)) != 1 {
		t.Error("transcript not reloaded")
	}
}

func TestSubscribeReplaysThenStreams(t *testing.T) {
	ctx := context.Background()
	e, _ := newEngine(t)
	_, _ = e.SetTopic(ctx, "A", "", "")
	_, _ = e.SetTopic(ctx, "B", "", "")

	ch, unsub, err := e.Subscribe(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer unsub()
	_, _ = e.SetTopic(ctx, "C", "", "")
	for _, want := range []int64{2, 3} {
		select {
		case ev := <-ch:
			if ev.Seq != want {
				t.Fatalf("got seq %d, want %d", ev.Seq, want)
			}
		case <-time.After(time.Second):
			t.Fatalf("no event %d", want)
		}
	}
	unsub()
	if _, ok := <-ch; ok {
		t.Error("channel should be closed after unsubscribe")
	}
}
