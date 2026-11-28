package speech

import (
	"io"
	"log/slog"
	"testing"
	"time"
)

func TestFinalLatencyFromAudioArrival(t *testing.T) {
	now := time.Now()
	s := &gradiumStream{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	// Audio up to 1000 ms arrived 1.5 s ago, up to 2000 ms 0.5 s ago.
	s.marks = []audioMark{{ms: 1000, at: now.Add(-1500 * time.Millisecond)}, {ms: 2000, at: now.Add(-500 * time.Millisecond)}}

	seg := Segment{EndMs: 900, Final: true}
	s.measure(&seg)
	if seg.LatencyMs < 1450 || seg.LatencyMs > 1700 {
		t.Errorf("latency for audio ending at 900 ms = %d, want ~1500", seg.LatencyMs)
	}
	seg = Segment{EndMs: 1500, Final: true} // first mark covering 1500 ms is the 2000 ms one
	s.measure(&seg)
	if seg.LatencyMs < 450 || seg.LatencyMs > 700 {
		t.Errorf("latency for audio ending at 1500 ms = %d, want ~500", seg.LatencyMs)
	}
	seg = Segment{EndMs: 2600, Final: true} // only in the silence padded after Close
	s.measure(&seg)
	if seg.LatencyMs != 0 || len(s.latencies) != 2 {
		t.Errorf("padding final got latency %d (recorded %d)", seg.LatencyMs, len(s.latencies))
	}
}
