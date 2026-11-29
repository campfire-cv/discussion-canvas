package speech

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/ids"
)

// Script is a mock Transcriber that ignores audio and replays a transcript
// (see transcript.go for the format): for each line, at its start time, one
// partial with the first half of the words and then the final. Use it to
// develop and demo without a mic or GRADIUM_API_KEY.
type Script struct {
	Segments []Segment
	// Speed scales playback; 2 = twice as fast. Default 1.
	Speed float64
}

// LoadScript reads a transcript file into a Script.
func LoadScript(path string) (*Script, error) {
	for _, seg := range strings.Split(filepath.ToSlash(path), "/") {
		if seg == ".." {
			return nil, fmt.Errorf("invalid file path")
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open script: %w", err)
	}
	defer f.Close()
	segs, err := ReadTranscript(f)
	if err != nil {
		return nil, fmt.Errorf("script %s: %w", path, err)
	}
	return &Script{Segments: segs}, nil
}

// Start begins playback; the stream ends after the last segment.
func (s *Script) Start(ctx context.Context, opts StreamOptions) (Stream, error) {
	speed := s.Speed
	if speed <= 0 {
		speed = 1
	}
	ctx, cancel := context.WithCancel(ctx)
	st := &scriptStream{out: make(chan Segment, 16), cancel: cancel, done: make(chan struct{})}
	go st.play(ctx, s.Segments, speed, opts.OffsetMs)
	return st, nil
}

type scriptStream struct {
	out    chan Segment
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
}

func (st *scriptStream) play(ctx context.Context, segs []Segment, speed float64, offsetMs int64) {
	defer close(st.done)
	defer close(st.out)
	start := time.Now()
	for _, seg := range segs {
		at := time.Duration(float64(seg.StartMs) * float64(time.Millisecond) / speed)
		select {
		case <-time.After(time.Until(start.Add(at))):
		case <-ctx.Done():
			return
		}
		seg.ID = ids.NewSegment()
		seg.StartMs += offsetMs
		seg.EndMs += offsetMs
		partial := seg
		partial.Final = false
		words := strings.Fields(seg.Text)
		partial.Text = strings.Join(words[:max(1, len(words)/2)], " ")
		for _, out := range []Segment{partial, seg} {
			select {
			case st.out <- out:
			case <-ctx.Done():
				return
			}
		}
	}
}

func (st *scriptStream) Write([]byte) error      { return nil }
func (st *scriptStream) Results() <-chan Segment { return st.out }

// Close stops playback early if it is still running.
func (st *scriptStream) Close() error {
	st.once.Do(st.cancel)
	<-st.done
	return nil
}
