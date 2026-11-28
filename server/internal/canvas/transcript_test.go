package canvas_test

import (
	"context"
	"testing"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/store"
)

func TestPartialTranscriptsAreEphemeral(t *testing.T) {
	ctx := context.Background()
	st := store.NewMem()
	eng, err := canvas.CreateSession(ctx, st, "t", nil)
	if err != nil {
		t.Fatal(err)
	}
	ch, unsub, err := eng.Subscribe(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unsub()
	base := eng.Snapshot().Seq

	if _, err := eng.AppendTranscript(ctx, canvas.TranscriptSegment{ID: "seg_1", Text: "we", Final: false}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.AppendTranscript(ctx, canvas.TranscriptSegment{ID: "seg_1", Text: "we should", Final: false}); err != nil {
		t.Fatal(err)
	}
	final, err := eng.AppendTranscript(ctx, canvas.TranscriptSegment{ID: "seg_1", Text: "we should go", StartMs: 100, EndMs: 900, Final: true})
	if err != nil {
		t.Fatal(err)
	}

	// Subscribers see both partials (ephemeral, at the current seq) then the final.
	for i, want := range []struct {
		ephemeral bool
		seq       int64
	}{{true, base}, {true, base}, {false, base + 1}} {
		select {
		case ev := <-ch:
			if ev.Ephemeral != want.ephemeral || ev.Seq != want.seq {
				t.Errorf("event %d: ephemeral=%v seq=%d, want %v/%d", i, ev.Ephemeral, ev.Seq, want.ephemeral, want.seq)
			}
		case <-time.After(time.Second):
			t.Fatalf("event %d not delivered", i)
		}
	}
	if final.Seq != base+1 || eng.Snapshot().Seq != base+1 {
		t.Errorf("partials must not advance seq: final seq %d, snapshot %d, base %d", final.Seq, eng.Snapshot().Seq, base)
	}

	// Only the final is stored and replayed.
	evs, _ := st.EventsAfter(ctx, eng.Session().ID, base, 0)
	if len(evs) != 1 || evs[0].Type != canvas.EventTranscript {
		t.Errorf("stored events after base = %+v", evs)
	}
	replay, unsub2, _ := eng.Subscribe(ctx, base)
	defer unsub2()
	if ev := <-replay; ev.Ephemeral || ev.Seq != base+1 {
		t.Errorf("replay = %+v", ev)
	}
	segs, _ := st.ListSegments(ctx, eng.Session().ID, 0)
	if len(segs) != 1 {
		t.Errorf("persisted segments = %d, want 1", len(segs))
	}
}

func TestTranscriptEndMs(t *testing.T) {
	ctx := context.Background()
	st := store.NewMem()
	eng, err := canvas.CreateSession(ctx, st, "t", nil)
	if err != nil {
		t.Fatal(err)
	}
	if eng.TranscriptEndMs() != 0 {
		t.Error("empty transcript should end at 0")
	}
	_, _ = eng.AppendTranscript(ctx, canvas.TranscriptSegment{Text: "a", StartMs: 0, EndMs: 4000, Final: true})
	_, _ = eng.AppendTranscript(ctx, canvas.TranscriptSegment{Text: "partial", StartMs: 5000, EndMs: 9000})
	if got := eng.TranscriptEndMs(); got != 4000 {
		t.Errorf("TranscriptEndMs = %d, want 4000 (partials don't count)", got)
	}
	// Survives a reload from the store.
	reloaded, err := canvas.NewEngine(ctx, st, eng.Session().ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.TranscriptEndMs(); got != 4000 {
		t.Errorf("after reload = %d", got)
	}
}
