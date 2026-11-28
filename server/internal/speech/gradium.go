package speech

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/ids"
)

// Gradium is the live Transcriber backed by Gradium realtime STT.
//
// A stream survives a dropped Gradium connection (network loss, or the server
// ending the session): words heard so far are flushed as finals, audio written
// meanwhile is buffered (up to MaxBacklog), and a new connection is opened
// with Backoff between attempts. Segment times keep counting from the start
// of the stream. Reconnecting needs input_format "pcm"; a "wav" stream ends
// on a drop, because a WAV file cannot be resumed mid-way.
type Gradium struct {
	Client *Client
	// CloseTimeout bounds how long Close waits for the last finals. Default 15 s.
	CloseTimeout time.Duration
	// Backoff is the wait before each reconnect attempt; its length is the
	// number of attempts. Default 0.25, 0.5, 1, 2, 4, 8 s.
	Backoff []time.Duration
	// MaxBacklog is the most audio buffered while reconnecting. Default 30 s.
	MaxBacklog time.Duration
	Logger     *slog.Logger
}

// NewGradiumFromEnv builds a Gradium transcriber from GRADIUM_API_KEY.
func NewGradiumFromEnv() (*Gradium, error) {
	c, err := NewFromEnv()
	if err != nil {
		return nil, err
	}
	return &Gradium{Client: c}, nil
}

var defaultBackoff = []time.Duration{
	250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second,
}

// ErrStreamClosed is returned by Write after Close.
var ErrStreamClosed = errors.New("speech: stream closed")

// Start opens a Gradium session; segments arrive on Results().
func (g *Gradium) Start(ctx context.Context, opts StreamOptions) (Stream, error) {
	opts = opts.withDefaults()
	cfg := Config{InputFormat: opts.InputFormat, Language: opts.Language}
	conn, err := g.Client.Open(ctx, cfg)
	if err != nil {
		return nil, err
	}
	s := &gradiumStream{
		g: g, ctx: ctx, opts: opts, cfg: cfg,
		conn:     conn,
		seg:      newSegmenter(opts, conn.Ready, ids.NewSegment, opts.OffsetMs),
		out:      make(chan Segment, 64),
		finished: make(chan struct{}),
		stop:     make(chan struct{}),
		timeout:  cmpOr(g.CloseTimeout, 15*time.Second),
		backoff:  g.Backoff,
		backlogMax: int(int64(cmpOr(g.MaxBacklog, 30*time.Second)) *
			int64(SampleRate*2) / int64(time.Second)),
		log: g.Logger,
	}
	if s.backoff == nil {
		s.backoff = defaultBackoff
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	go s.run()
	return s, nil
}

func cmpOr(d, def time.Duration) time.Duration {
	if d == 0 {
		return def
	}
	return d
}

// trailingSilenceBytes is 1.2 s of PCM16 silence at 24 kHz: the model's
// ~0.8 s text delay plus margin.
const trailingSilenceBytes = SampleRate * 2 * 12 / 10

type gradiumStream struct {
	g    *Gradium
	ctx  context.Context
	opts StreamOptions
	cfg  Config
	log  *slog.Logger

	out      chan Segment
	finished chan struct{} // closed when run exits
	stop     chan struct{} // closed by Close to abandon a stuck consumer
	timeout  time.Duration
	backoff  []time.Duration

	// mu guards everything below and serialises audio sends, so audio
	// reaches Gradium in Write order even across a reconnect.
	mu           sync.Mutex
	conn         *Conn // nil while reconnecting
	seg          *segmenter
	written      int64    // audio bytes accepted by Write since Start
	backlog      [][]byte // audio waiting for the next connection
	backlogBytes int
	backlogMax   int
	dropped      int64 // backlog bytes discarded because it was full
	closing      bool
	reconnects   int
	err          error
	marks        []audioMark // when audio arrived, for final-line latency
	latencies    []int64     // LatencyMs of every final, for the summary log

	once sync.Once
}

// audioMark records that stream audio up to ms had been written by at.
type audioMark struct {
	ms int64
	at time.Time
}

// maxMarks bounds the arrival history (~4 min of 80 ms writes); a final whose
// audio is older than that simply gets no latency.
const maxMarks = 3000

func (s *gradiumStream) run() {
	defer close(s.finished)
	defer close(s.out)
	defer s.logLatency()
	for {
		s.mu.Lock()
		conn, seg := s.conn, s.seg
		s.mu.Unlock()

		ended := false
		for m := range conn.Messages() {
			if m.Type == "end_of_stream" {
				ended = true
			}
			if !s.emit(seg.on(m)) {
				return
			}
		}
		if ended {
			return
		}
		// The connection dropped without end_of_stream: keep what was heard.
		conn.Close()
		if !s.emit(seg.flush()) {
			return
		}
		s.mu.Lock()
		s.conn = nil
		closing := s.closing
		s.mu.Unlock()
		if closing {
			s.setErr(conn.Err())
			return
		}
		if s.opts.InputFormat != "pcm" {
			s.setErr(fmt.Errorf("gradium connection lost (cannot resume %s input): %w", s.opts.InputFormat, connErr(conn)))
			return
		}
		s.log.Warn("gradium connection lost; reconnecting", "error", connErr(conn))
		if !s.reconnect() {
			return
		}
	}
}

func connErr(c *Conn) error {
	if err := c.Err(); err != nil {
		return err
	}
	return errors.New("closed by server without end_of_stream")
}

// reconnect opens a new connection, replays the backlog and installs it.
func (s *gradiumStream) reconnect() bool {
	var lastErr error
	for i, wait := range s.backoff {
		select {
		case <-time.After(wait):
		case <-s.stop:
			return false
		case <-s.ctx.Done():
			s.setErr(s.ctx.Err())
			return false
		}
		s.mu.Lock()
		closing := s.closing
		s.mu.Unlock()
		if closing {
			s.setErr(errors.New("gradium connection lost while closing"))
			return false
		}
		conn, err := s.g.Client.Open(s.ctx, s.cfg)
		if err != nil {
			lastErr = err
			s.log.Warn("gradium reconnect failed", "attempt", i+1, "error", err)
			continue
		}

		s.mu.Lock()
		// The new connection's audio starts after everything already sent.
		startMs := s.opts.OffsetMs + bytesToMs(s.written-int64(s.backlogBytes))
		s.seg = newSegmenter(s.opts, conn.Ready, ids.NewSegment, startMs)
		sendErr := error(nil)
		for len(s.backlog) > 0 && sendErr == nil {
			if sendErr = conn.SendAudio(s.backlog[0]); sendErr == nil {
				s.backlogBytes -= len(s.backlog[0])
				s.backlog = s.backlog[1:]
			}
		}
		if sendErr != nil {
			s.mu.Unlock()
			conn.Close()
			lastErr = sendErr
			continue
		}
		s.conn = conn
		s.reconnects++
		n, dropped := s.reconnects, s.dropped
		s.mu.Unlock()
		s.log.Info("gradium reconnected", "reconnects", n, "resume_at_ms", startMs, "dropped_audio_ms", bytesToMs(dropped))
		return true
	}
	s.setErr(fmt.Errorf("gradium reconnect failed after %d attempts: %w", len(s.backoff), lastErr))
	return false
}

func bytesToMs(b int64) int64 { return b * 1000 / (SampleRate * 2) }

func (s *gradiumStream) emit(segs []Segment) bool {
	for _, seg := range segs {
		if seg.Final {
			s.measure(&seg)
		}
		select {
		case s.out <- seg:
		case <-s.stop:
			return false
		}
	}
	return true
}

func (s *gradiumStream) setErr(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err == nil && err != nil {
		s.err = err
	}
}

// Write sends audio, or buffers it while the stream is reconnecting.
func (s *gradiumStream) Write(audio []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return ErrStreamClosed
	}
	if s.err != nil {
		return s.err
	}
	s.written += int64(len(audio))
	s.marks = append(s.marks, audioMark{ms: s.opts.OffsetMs + bytesToMs(s.written), at: time.Now()})
	if len(s.marks) > maxMarks {
		s.marks = append(s.marks[:0], s.marks[len(s.marks)-maxMarks/2:]...)
	}
	if s.conn != nil {
		if err := s.conn.SendAudio(audio); err == nil {
			return nil
		}
		// The read side will notice the drop and reconnect; keep this chunk.
	}
	s.buffer(audio)
	return nil
}

// buffer appends to the backlog, discarding the oldest audio when full.
// Callers hold s.mu.
func (s *gradiumStream) buffer(audio []byte) {
	s.backlog = append(s.backlog, append([]byte(nil), audio...))
	s.backlogBytes += len(audio)
	for s.backlogBytes > s.backlogMax && len(s.backlog) > 1 {
		s.backlogBytes -= len(s.backlog[0])
		s.dropped += int64(len(s.backlog[0]))
		s.backlog = s.backlog[1:]
	}
}

// measure sets seg.LatencyMs from when the audio at seg.EndMs arrived.
func (s *gradiumStream) measure(seg *Segment) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := sort.Search(len(s.marks), func(i int) bool { return s.marks[i].ms >= seg.EndMs })
	if i == len(s.marks) || (i == 0 && s.marks[0].ms-seg.EndMs > 200) {
		return // not in the window (too old, or silence padding after Close)
	}
	seg.LatencyMs = time.Since(s.marks[i].at).Milliseconds()
	s.latencies = append(s.latencies, seg.LatencyMs)
	s.log.Debug("transcript final", "segment_id", seg.ID, "latency_ms", seg.LatencyMs, "end_ms", seg.EndMs)
}

// logLatency logs speech-to-final-line latency for the whole stream.
func (s *gradiumStream) logLatency() {
	s.mu.Lock()
	l := slices.Clone(s.latencies)
	reconnects := s.reconnects
	s.mu.Unlock()
	if len(l) == 0 {
		return
	}
	slices.Sort(l)
	pct := func(p float64) int64 { return l[int(p*float64(len(l)-1))] }
	s.log.Info("transcript latency (end of speech audio → final line)",
		"finals", len(l), "p50_ms", pct(0.5), "p90_ms", pct(0.9), "max_ms", l[len(l)-1], "reconnects", reconnects)
}

func (s *gradiumStream) Results() <-chan Segment { return s.out }

// Reconnects reports how many times the stream reconnected (for logs/tests).
func (s *gradiumStream) Reconnects() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reconnects
}

func (s *gradiumStream) Close() error {
	s.once.Do(func() {
		s.mu.Lock()
		s.closing = true
		if c := s.conn; c != nil {
			// The model needs audio after the last word to finish it (otherwise
			// "beagle" comes out as "be"), so pad with silence. Errors mean the
			// connection is already gone; run still flushes what it has.
			if s.opts.InputFormat == "pcm" {
				silence := make([]byte, ChunkBytes)
				for sent := 0; sent < trailingSilenceBytes; sent += ChunkBytes {
					if c.SendAudio(silence) != nil {
						break
					}
				}
			}
			_ = c.EndOfStream()
		}
		s.mu.Unlock()

		select {
		case <-s.finished:
		case <-time.After(s.timeout):
		}
		close(s.stop)
		s.mu.Lock()
		c := s.conn
		s.mu.Unlock()
		if c != nil {
			c.Close()
			s.setErr(c.Err())
		}
		<-s.finished
	})
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}
