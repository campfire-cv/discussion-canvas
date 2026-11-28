package speech

import (
	"context"
	"sync"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/ids"
)

// Gradium is the live Transcriber backed by Gradium realtime STT.
type Gradium struct {
	Client *Client
	// CloseTimeout bounds how long Close waits for the last finals. Default 15 s.
	CloseTimeout time.Duration
}

// NewGradiumFromEnv builds a Gradium transcriber from GRADIUM_API_KEY.
func NewGradiumFromEnv() (*Gradium, error) {
	c, err := NewFromEnv()
	if err != nil {
		return nil, err
	}
	return &Gradium{Client: c}, nil
}

// Start opens a Gradium session; segments arrive on Results().
func (g *Gradium) Start(ctx context.Context, opts StreamOptions) (Stream, error) {
	opts = opts.withDefaults()
	conn, err := g.Client.Open(ctx, Config{InputFormat: opts.InputFormat, Language: opts.Language})
	if err != nil {
		return nil, err
	}
	timeout := g.CloseTimeout
	if timeout == 0 {
		timeout = 15 * time.Second
	}
	s := &gradiumStream{
		conn:     conn,
		seg:      newSegmenter(opts, conn.Ready, ids.NewSegment),
		out:      make(chan Segment, 64),
		finished: make(chan struct{}),
		stop:     make(chan struct{}),
		timeout:  timeout,
		pad:      opts.InputFormat == "pcm",
	}
	go s.run()
	return s, nil
}

// trailingSilenceBytes is 1.2 s of PCM16 silence at 24 kHz: the model's
// ~0.8 s text delay plus margin.
const trailingSilenceBytes = SampleRate * 2 * 12 / 10

type gradiumStream struct {
	conn     *Conn
	seg      *segmenter
	out      chan Segment
	finished chan struct{} // closed when run exits
	stop     chan struct{} // closed by Close to abandon a stuck consumer
	timeout  time.Duration
	pad      bool // send trailing silence before end_of_stream (pcm only)
	once     sync.Once
	err      error
}

func (s *gradiumStream) run() {
	defer close(s.finished)
	defer close(s.out)
	ended := false
	for m := range s.conn.Messages() {
		if m.Type == "end_of_stream" {
			ended = true
		}
		if !s.emit(s.seg.on(m)) {
			return
		}
	}
	if !ended { // connection dropped: don't lose words already heard
		s.emit(s.seg.flush())
	}
}

func (s *gradiumStream) emit(segs []Segment) bool {
	for _, seg := range segs {
		select {
		case s.out <- seg:
		case <-s.stop:
			return false
		}
	}
	return true
}

func (s *gradiumStream) Write(audio []byte) error { return s.conn.SendAudio(audio) }

func (s *gradiumStream) Results() <-chan Segment { return s.out }

func (s *gradiumStream) Close() error {
	s.once.Do(func() {
		// The model needs audio after the last word to finish it (otherwise
		// "beagle" comes out as "be"), so pad with silence. Errors here mean
		// the connection is already gone; run still flushes what it has.
		if s.pad {
			silence := make([]byte, ChunkBytes)
			for sent := 0; sent < trailingSilenceBytes; sent += ChunkBytes {
				if s.conn.SendAudio(silence) != nil {
					break
				}
			}
		}
		_ = s.conn.EndOfStream()
		select {
		case <-s.finished:
		case <-time.After(s.timeout):
		}
		close(s.stop)
		s.conn.Close()
		<-s.finished
		s.err = s.conn.Err()
	})
	return s.err
}
