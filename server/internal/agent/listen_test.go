package agent_test

import (
	"context"
	"testing"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/agent"
	"github.com/yoavschneider/discussion-canvas/server/internal/speech"
)

// Two audio streams in one session (audio.stop then audio.start) continue a
// single timeline instead of both starting at 0:00.
func TestStartListeningContinuesTimeline(t *testing.T) {
	eng, loop, _, _ := setupHarness(t, agent.NewScripted(), agent.NewFakeClock(time.Time{}))
	ctx := context.Background()
	script := &speech.Script{Speed: 1000, Segments: []speech.Segment{
		{Text: "first", StartMs: 0, EndMs: 1500, Final: true},
		{Text: "second", StartMs: 2000, EndMs: 3000, Final: true},
	}}
	for range 2 {
		stream, done, err := loop.StartListening(ctx, script, speech.StreamOptions{})
		if err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("stream did not end")
		}
		_ = stream.Close()
	}
	segs := eng.RecentSegments(0)
	want := []int64{0, 2000, 3000, 5000} // second stream starts at 3000 ms
	if len(segs) != len(want) {
		t.Fatalf("segments = %+v", segs)
	}
	for i, w := range want {
		if segs[i].StartMs != w {
			t.Errorf("segment %d (%q) starts at %d ms, want %d", i, segs[i].Text, segs[i].StartMs, w)
		}
	}
}
