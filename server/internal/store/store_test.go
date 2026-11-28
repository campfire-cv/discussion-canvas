package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/ids"
	"github.com/yoavschneider/discussion-canvas/server/internal/research"
)

func TestMemConformance(t *testing.T) {
	runConformance(t, func(t *testing.T) Store {
		return NewMem()
	})
}

func TestMongoConformance(t *testing.T) {
	uri := os.Getenv("MONGO_TEST_URI")
	if uri == "" {
		t.Skip("MONGO_TEST_URI not set")
	}
	newStore := func(t *testing.T) Store {
		t.Helper()
		dbName := "dc_test_" + ids.NewSession()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		m, client, err := ConnectMongo(ctx, uri, dbName)
		if err != nil {
			t.Fatalf("ConnectMongo: %v", err)
		}
		t.Cleanup(func() {
			cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cleanCancel()
			_ = client.Database(dbName).Drop(cleanCtx)
			_ = client.Disconnect(cleanCtx)
		})
		return m
	}
	runConformance(t, newStore)

	t.Run("history from existing visualization events", func(t *testing.T) {
		st := newStore(t)
		ctx := context.Background()
		latest := canvas.Viz{
			ID: ids.NewViz(), SessionID: ids.NewSession(), TopicID: ids.NewTopic(),
			Kind: canvas.KindCards, Version: 3, Title: "Current", CreatedSeq: 1,
			Data: json.RawMessage(`{"items":[]}`),
		}
		if err := st.UpsertViz(ctx, &latest); err != nil {
			t.Fatal(err)
		}
		first := latest
		first.Version, first.Title = 1, "First"
		payload, err := json.Marshal(canvas.VizCreatedPayload{Viz: first})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.AppendEvent(ctx, canvas.Event{
			SessionID: latest.SessionID, Seq: 1, Type: canvas.EventVizCreated, Payload: payload,
		}); err != nil {
			t.Fatal(err)
		}
		versions, err := st.ListVizVersions(ctx, latest.SessionID, latest.ID)
		if err != nil || !slices.Equal(versions, []int{3, 1}) {
			t.Fatalf("ListVizVersions = %v, %v", versions, err)
		}
		got, err := st.GetVizVersion(ctx, latest.SessionID, latest.ID, 1)
		if err != nil || got.Title != first.Title || got.Version != 1 {
			t.Fatalf("GetVizVersion(1) = %+v, %v", got, err)
		}
	})
}

func runConformance(t *testing.T, newStore func(t *testing.T) Store) {
	ctx := context.Background()
	base := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

	// What the session rail lists, and what creating a canvas collects: both
	// turn on "has anything on it", which is the stored counts.
	t.Run("empty sessions: listed apart, collectable", func(t *testing.T) {
		st := newStore(t)
		blank := &canvas.Session{ID: ids.NewSession(), Title: canvas.UntitledSession, Status: canvas.SessionIdle, CreatedAt: base, UpdatedAt: base, Context: []canvas.ContextEntry{}}
		untitledWithViz := &canvas.Session{ID: ids.NewSession(), Title: canvas.UntitledSession, Status: canvas.SessionIdle, CreatedAt: base.Add(time.Second), UpdatedAt: base.Add(time.Second), VizCount: 2, Context: []canvas.ContextEntry{}}
		namedButEmpty := &canvas.Session{ID: ids.NewSession(), Title: "Named", Status: canvas.SessionIdle, CreatedAt: base.Add(2 * time.Second), UpdatedAt: base.Add(2 * time.Second), Context: []canvas.ContextEntry{}}
		withTopic := &canvas.Session{ID: ids.NewSession(), Title: canvas.UntitledSession, Status: canvas.SessionIdle, CreatedAt: base.Add(3 * time.Second), UpdatedAt: base.Add(3 * time.Second), TopicCount: 1, Context: []canvas.ContextEntry{}}
		for _, s := range []*canvas.Session{blank, untitledWithViz, namedButEmpty, withTopic} {
			if err := st.CreateSession(ctx, s); err != nil {
				t.Fatalf("CreateSession: %v", err)
			}
		}

		// NonEmpty keeps the two with content, newest first.
		got, _, err := st.ListSessions(ctx, SessionList{Limit: 10, NonEmpty: true})
		if err != nil {
			t.Fatalf("ListSessions: %v", err)
		}
		listed := make([]string, 0, len(got))
		for _, s := range got {
			listed = append(listed, s.ID)
		}
		if !slices.Equal(listed, []string{withTopic.ID, untitledWithViz.ID}) {
			t.Errorf("NonEmpty list = %v, want [%s %s]", listed, withTopic.ID, untitledWithViz.ID)
		}
		if all, _, err := st.ListSessions(ctx, SessionList{Limit: 10}); err != nil || len(all) != 4 {
			t.Errorf("unfiltered list = %d sessions, %v; want 4", len(all), err)
		}

		// Only the untitled, empty one is collectable, and only once it is old
		// enough: a session updated after the cutoff is still in use.
		stale, err := st.EmptySessionIDs(ctx, base.Add(time.Millisecond), 10)
		if err != nil || !slices.Equal(stale, []string{blank.ID}) {
			t.Fatalf("EmptySessionIDs(old cutoff) = %v, %v; want [%s]", stale, err, blank.ID)
		}
		if fresh, err := st.EmptySessionIDs(ctx, base, 10); err != nil || len(fresh) != 0 {
			t.Errorf("EmptySessionIDs(at its updated_at) = %v, %v; want none", fresh, err)
		}

		// And deleting one is what the collector does with the answer.
		if err := st.DeleteSession(ctx, blank.ID); err != nil {
			t.Fatalf("DeleteSession: %v", err)
		}
		if left, err := st.EmptySessionIDs(ctx, base.Add(time.Hour), 10); err != nil || len(left) != 0 {
			t.Errorf("after delete: %v, %v; want none", left, err)
		}
	})

	t.Run("sessions CRUD and cursor pagination", func(t *testing.T) {
		st := newStore(t)
		s1 := &canvas.Session{ID: ids.NewSession(), Title: "First", Status: canvas.SessionIdle, CreatedAt: base, UpdatedAt: base, Context: []canvas.ContextEntry{}, WSURL: "/ws/sessions/1"}
		s2 := &canvas.Session{ID: ids.NewSession(), Title: "Second", Status: canvas.SessionIdle, CreatedAt: base.Add(time.Second), UpdatedAt: base.Add(time.Second), Context: []canvas.ContextEntry{}, WSURL: "/ws/sessions/2"}
		s3 := &canvas.Session{ID: ids.NewSession(), Title: "Third", Status: canvas.SessionIdle, CreatedAt: base.Add(2 * time.Second), UpdatedAt: base.Add(2 * time.Second), Context: []canvas.ContextEntry{}, WSURL: "/ws/sessions/3"}

		for _, s := range []*canvas.Session{s1, s2, s3} {
			if err := st.CreateSession(ctx, s); err != nil {
				t.Fatalf("CreateSession: %v", err)
			}
		}
		if err := st.CreateSession(ctx, s1); !errors.Is(err, ErrAlreadyExists) {
			t.Fatalf("duplicate CreateSession err = %v, want ErrAlreadyExists", err)
		}

		got, err := st.GetSession(ctx, s2.ID)
		if err != nil || got.Title != "Second" {
			t.Fatalf("GetSession = %+v, err=%v", got, err)
		}
		if _, err := st.GetSession(ctx, "s_missing"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing GetSession err = %v, want ErrNotFound", err)
		}

		page1, cur1, err := st.ListSessions(ctx, SessionList{Limit: 2})
		if err != nil || len(page1) != 2 || cur1 == "" {
			t.Fatalf("page1 = %d, cur=%q, err=%v", len(page1), cur1, err)
		}
		if page1[0].ID != s3.ID || page1[1].ID != s2.ID {
			t.Fatalf("unexpected page1 order: %v, %v", page1[0].ID, page1[1].ID)
		}
		page2, cur2, err := st.ListSessions(ctx, SessionList{Limit: 2, Cursor: cur1})
		if err != nil || len(page2) != 1 || cur2 != "" || page2[0].ID != s1.ID {
			t.Fatalf("page2 = %+v, cur=%q, err=%v", page2, cur2, err)
		}

		s2.Title = "Renamed"
		s2.Status = canvas.SessionEnded
		s2.UpdatedAt = base.Add(time.Minute)
		if err := st.UpdateSession(ctx, s2); err != nil {
			t.Fatalf("UpdateSession: %v", err)
		}
		got, _ = st.GetSession(ctx, s2.ID)
		if got.Title != "Renamed" || got.Status != canvas.SessionEnded {
			t.Fatalf("updated session = %+v", got)
		}
	})

	t.Run("topics, viz optimistic locking, segments, assets, events, cascade delete", func(t *testing.T) {
		st := newStore(t)
		sid := ids.NewSession()
		if err := st.CreateSession(ctx, &canvas.Session{
			ID: sid, Title: "Dogs", Status: canvas.SessionIdle,
			CreatedAt: base, UpdatedAt: base, Context: []canvas.ContextEntry{}, WSURL: "/ws/sessions/" + sid,
		}); err != nil {
			t.Fatal(err)
		}

		// Topics
		t1 := &canvas.Topic{
			ID: ids.NewTopic(), SessionID: sid, Title: "Breeds", Summary: "Low shedding",
			Status: canvas.TopicActive, VizIDs: []string{}, CreatedAt: base,
			Research: []research.Finding{{Query: "dog breed", Title: "Poodle", URL: "https://akc.org", Snippet: "Smart"}},
		}
		t2 := &canvas.Topic{
			ID: ids.NewTopic(), SessionID: sid, Title: "Costs", Summary: "Annual cost",
			Status: canvas.TopicActive, VizIDs: []string{}, CreatedAt: base.Add(time.Second),
		}
		if err := st.UpsertTopic(ctx, t2); err != nil {
			t.Fatal(err)
		}
		if err := st.UpsertTopic(ctx, t1); err != nil {
			t.Fatal(err)
		}
		topics, err := st.ListTopics(ctx, sid)
		if err != nil || len(topics) != 2 || topics[0].ID != t1.ID || len(topics[0].Research) != 1 {
			t.Fatalf("ListTopics = %+v, err=%v", topics, err)
		}

		// Viz optimistic version check
		v1 := &canvas.Viz{
			ID: ids.NewViz(), SessionID: sid, TopicID: t1.ID, Kind: canvas.KindCards, Title: "Breeds",
			Version: 1, Sources: []canvas.Source{{URL: "https://akc.org"}},
			Data:     json.RawMessage(`{"items":[{"id":"poodle","title":"Poodle"}]}`),
			Position: 0, CreatedSeq: 5, UpdatedSeq: 5, CreatedAt: base, UpdatedAt: base,
		}
		if err := st.UpsertViz(ctx, v1); err != nil {
			t.Fatal(err)
		}
		v1.Version = 2
		v1.Title = "Updated Breeds"
		if err := st.UpsertViz(ctx, v1); err != nil {
			t.Fatal(err)
		}
		stale := *v1
		stale.Version = 1
		if err := st.UpsertViz(ctx, &stale); !errors.Is(err, ErrConflict) {
			t.Fatalf("stale UpsertViz err = %v, want ErrConflict", err)
		}
		conflict := *v1
		conflict.Title = "Concurrent edit"
		if err := st.UpsertViz(ctx, &conflict); !errors.Is(err, ErrConflict) {
			t.Fatalf("same-version UpsertViz err = %v, want ErrConflict", err)
		}
		previous, err := st.GetVizVersion(ctx, sid, v1.ID, 1)
		if err != nil || previous.Title != "Breeds" || previous.Version != 1 {
			t.Fatalf("GetVizVersion(1) = %+v, err=%v", previous, err)
		}
		latest, err := st.GetVizVersion(ctx, sid, v1.ID, 0)
		if err != nil || latest.Title != v1.Title || latest.Version != 2 {
			t.Fatalf("GetVizVersion(0) = %+v, err=%v", latest, err)
		}
		versions, err := st.ListVizVersions(ctx, sid, v1.ID)
		if err != nil || !slices.Equal(versions, []int{2, 1}) {
			t.Fatalf("ListVizVersions = %+v, err=%v", versions, err)
		}

		vRemoved := &canvas.Viz{
			ID: ids.NewViz(), SessionID: sid, TopicID: t1.ID, Kind: canvas.KindBar, Title: "Removed",
			Version: 1, Sources: []canvas.Source{}, Data: json.RawMessage(`{"series":[]}`),
			Removed: true, Position: 1, CreatedAt: base.Add(time.Second), UpdatedAt: base.Add(time.Second),
		}
		if err := st.UpsertViz(ctx, vRemoved); err != nil {
			t.Fatal(err)
		}
		activeViz, err := st.ListViz(ctx, sid, false)
		if err != nil || len(activeViz) != 1 || activeViz[0].Title != "Updated Breeds" {
			t.Fatalf("ListViz(false) = %+v, err=%v", activeViz, err)
		}
		if activeViz[0].CreatedSeq != 5 || activeViz[0].UpdatedSeq != 5 {
			t.Fatalf("viz seqs not round-tripped: %+v", activeViz[0])
		}
		allViz, err := st.ListViz(ctx, sid, true)
		if err != nil || len(allViz) != 2 {
			t.Fatalf("ListViz(true) = %d, err=%v", len(allViz), err)
		}

		// Layout
		emptyLayout, err := st.GetLayout(ctx, sid)
		if err != nil || emptyLayout.Version != 0 || len(emptyLayout.Placements) != 0 {
			t.Fatalf("GetLayout(empty) = %+v, err=%v", emptyLayout, err)
		}
		if err := st.PutLayout(ctx, sid, &canvas.CanvasLayout{
			Version:    1,
			Placements: []canvas.VizPlacement{{VizID: v1.ID, X: 40, Y: 60, W: 640, H: 400, Z: 1}},
			UpdatedAt:  &base,
		}); err != nil {
			t.Fatal(err)
		}
		gotLayout, err := st.GetLayout(ctx, sid)
		if err != nil || gotLayout.Version != 1 || len(gotLayout.Placements) != 1 || gotLayout.Placements[0].VizID != v1.ID {
			t.Fatalf("GetLayout = %+v, err=%v", gotLayout, err)
		}

		// Segments
		sp := "A"
		if err := st.AppendSegment(ctx, &canvas.TranscriptSegment{ID: "seg_1", SessionID: sid, Seq: 1, Speaker: &sp, Text: "hello", StartMs: 0, EndMs: 500, Final: true}); err != nil {
			t.Fatal(err)
		}
		if err := st.AppendSegment(ctx, &canvas.TranscriptSegment{ID: "seg_2", SessionID: sid, Seq: 2, Speaker: &sp, Text: "dogs", StartMs: 500, EndMs: 1000, Final: true}); err != nil {
			t.Fatal(err)
		}
		segs, err := st.ListSegments(ctx, sid, 1)
		if err != nil || len(segs) != 1 || segs[0].ID != "seg_2" {
			t.Fatalf("ListSegments(1) = %+v, err=%v", segs, err)
		}

		// Assets
		a1 := &canvas.Asset{
			ID: ids.NewAsset(), SessionID: sid, Name: "a.svg", ContentType: "image/svg+xml", SizeBytes: 42,
			Origin: canvas.AssetOriginAgent, ContentURL: "/api/a", CreatedAt: base,
			GenerationPrompt: "Draw two bars.",
		}
		a1.BlobKey = "sessions/" + sid + "/assets/" + a1.ID + ".svg"
		if err := st.PutAsset(ctx, a1); err != nil {
			t.Fatal(err)
		}
		gotA, err := st.GetAsset(ctx, sid, a1.ID)
		if err != nil || gotA.Name != "a.svg" || gotA.BlobKey != a1.BlobKey || gotA.GenerationPrompt != a1.GenerationPrompt {
			t.Fatalf("GetAsset = %+v, err=%v", gotA, err)
		}
		assets, cur, err := st.ListAssets(ctx, sid, canvas.AssetOriginAgent, 10, "")
		if err != nil || len(assets) != 1 || cur != "" {
			t.Fatalf("ListAssets = %+v, err=%v", assets, err)
		}
		if err := st.DeleteAsset(ctx, sid, a1.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := st.GetAsset(ctx, sid, a1.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("deleted GetAsset err = %v", err)
		}

		// NextSeq concurrency & EventsAfter
		var wg sync.WaitGroup
		seqs := make(chan int64, 10)
		for range 10 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				seq, err := st.NextSeq(ctx, sid)
				if err != nil {
					t.Errorf("NextSeq: %v", err)
					return
				}
				seqs <- seq
				_ = st.AppendEvent(ctx, canvas.Event{
					Type: canvas.EventAgentStatus, SessionID: sid, Seq: seq, At: base,
					Payload: json.RawMessage(`{"status":"thinking"}`),
				})
			}()
		}
		wg.Wait()
		close(seqs)
		seen := map[int64]bool{}
		for seq := range seqs {
			if seen[seq] {
				t.Fatalf("duplicate seq %d", seq)
			}
			seen[seq] = true
		}
		if len(seen) != 10 {
			t.Fatalf("got %d seqs, want 10", len(seen))
		}
		evs, err := st.EventsAfter(ctx, sid, 5, 0)
		if err != nil || len(evs) != 5 || evs[0].Seq != 6 {
			t.Fatalf("EventsAfter(5) = %+v, err=%v", evs, err)
		}

		// Cascade delete
		if err := st.DeleteSession(ctx, sid); err != nil {
			t.Fatal(err)
		}
		if _, err := st.GetSession(ctx, sid); !errors.Is(err, ErrNotFound) {
			t.Fatalf("GetSession after delete = %v", err)
		}
		if remTopics, _ := st.ListTopics(ctx, sid); len(remTopics) != 0 {
			t.Fatalf("expected topics cascaded, got %d", len(remTopics))
		}
		if remEvs, _ := st.EventsAfter(ctx, sid, 0, 0); len(remEvs) != 0 {
			t.Fatalf("expected events cascaded, got %d", len(remEvs))
		}
	})
}
