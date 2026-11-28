// Package speech turns audio into transcript segments with Gradium's realtime
// speech-to-text API.
//
// This file is the low-level wire client. gradium.go groups its word events
// into utterance segments (the Transcriber interface the rest of the server uses).
//
// Wire protocol (from the official Python SDK and observed against the live API):
//
//	WS wss://api.gradium.ai/api/speech/asr, header x-api-key
//	→ {"type":"setup","model_name":"default","input_format":"pcm"|"wav",
//	   "json_config":"{\"language\":\"en\"}"}                  (language is required)
//	← {"type":"ready","sample_rate":24000,"frame_size":1920,"delay_in_frames":10,...}
//	→ {"type":"audio","audio":"<base64 bytes>"}             (repeat; ~80 ms chunks)
//	→ {"type":"flush","flush_id":N}                         (optional)
//	→ {"type":"end_of_stream"}                              (server emits the remaining words)
//	← {"type":"text","text":"word","start_s":1.52}          (one word, start time only)
//	← {"type":"end_text","stop_s":2.08}                     (end time of the previous word)
//	← {"type":"step","step_idx":34,"total_duration_s":2.72,
//	   "vad":[{"horizon_s":0.5,"inactivity_prob":0.0005}, ...1.0, 2.0, 3.0]}  (every 80 ms)
//	← {"type":"flushed","flush_id":N}   NOTE: can arrive before the last words' text
//	← {"type":"end_of_stream"} | {"type":"error","message":..,"code":..}
//
// Text lags audio by about delay_in_frames × 80 ms, so steps (audio time) run
// ahead of the words they describe.
package speech

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sync"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

const (
	DefaultURL = "wss://api.gradium.ai/api/speech/asr"
	// SampleRate is what Gradium expects for input_format "pcm" (16-bit mono).
	SampleRate = 24000
	// ChunkBytes is 80 ms of PCM16 at 24 kHz (1920 samples).
	ChunkBytes = 1920 * 2
)

// Config is the STT setup message. Zero values get sensible defaults.
type Config struct {
	ModelName   string `json:"model_name"`
	InputFormat string `json:"input_format"` // "pcm" (24 kHz PCM16 mono) or "wav"
	// Language is required by the API: en, fr, de, es, pt, ar, hi, ko, ja, pl,
	// sv, fi, no, it, nl, "any", or a comma list like "en,fr". Default "en".
	Language   string         `json:"-"`
	JSONConfig map[string]any `json:"-"` // extra model config, sent as json_config
}

// Message is a server → client event. Only fields relevant to Type are set.
type Message struct {
	// ready | text | end_text | step | flushed | end_of_stream | log | error
	Type string `json:"type"`

	Text   string  `json:"text,omitempty"`    // text
	StartS float64 `json:"start_s,omitempty"` // text
	StopS  float64 `json:"stop_s,omitempty"`  // end_text

	StepIdx        int     `json:"step_idx,omitempty"`         // step
	TotalDurationS float64 `json:"total_duration_s,omitempty"` // step: audio time of this step
	VAD            []VAD   `json:"vad,omitempty"`              // step

	FlushID int `json:"flush_id,omitempty"` // flushed

	RequestID     string `json:"request_id,omitempty"`      // ready
	SampleRate    int    `json:"sample_rate,omitempty"`     // ready
	FrameSize     int    `json:"frame_size,omitempty"`      // ready (samples per step)
	DelayInFrames int    `json:"delay_in_frames,omitempty"` // ready (text lag, in steps)

	Message string `json:"message,omitempty"` // error, log
	Code    any    `json:"code,omitempty"`    // error
}

// VAD is one voice-activity prediction: the probability that the speaker
// stays silent for the next HorizonS seconds.
type VAD struct {
	HorizonS       float64 `json:"horizon_s"`
	InactivityProb float64 `json:"inactivity_prob"`
}

// Inactivity returns the inactivity probability for the given horizon, or
// ok=false when the step has no entry for it.
func (m Message) Inactivity(horizonS float64) (p float64, ok bool) {
	for _, v := range m.VAD {
		if v.HorizonS == horizonS {
			return v.InactivityProb, true
		}
	}
	return 0, false
}

// Client holds credentials; it is safe for concurrent use.
type Client struct {
	APIKey string
	URL    string
}

// NewFromEnv reads GRADIUM_API_KEY (and optional GRADIUM_STT_URL).
func NewFromEnv() (*Client, error) {
	key := os.Getenv("GRADIUM_API_KEY")
	if key == "" {
		return nil, errors.New("GRADIUM_API_KEY is not set")
	}
	url := os.Getenv("GRADIUM_STT_URL")
	if url == "" {
		url = DefaultURL
	}
	return &Client{APIKey: key, URL: url}, nil
}

// Conn is one realtime STT connection. Send audio with SendAudio, read
// transcript events from Messages(); the channel closes when the stream ends.
type Conn struct {
	Ready  Message // the server's ready message (sample rate, frame size, delay)
	conn   *websocket.Conn
	ctx    context.Context
	msgs   chan Message
	mu     sync.Mutex // serialises writes
	errMu  sync.Mutex
	err    error
	closed chan struct{} // closed when readLoop exits
	done   chan struct{} // closed by Close
	once   sync.Once
}

// Open dials Gradium, sends setup and waits for "ready".
func (c *Client) Open(ctx context.Context, cfg Config) (*Conn, error) {
	if cfg.ModelName == "" {
		cfg.ModelName = "default"
	}
	if cfg.InputFormat == "" {
		cfg.InputFormat = "pcm"
	}
	if cfg.Language == "" {
		cfg.Language = "en"
	}
	jcfg := map[string]any{"language": cfg.Language}
	for k, v := range cfg.JSONConfig {
		jcfg[k] = v
	}
	jc, err := json.Marshal(jcfg)
	if err != nil {
		return nil, fmt.Errorf("gradium stt json_config: %w", err)
	}

	conn, _, err := websocket.Dial(ctx, c.URL, &websocket.DialOptions{
		HTTPHeader: http.Header{"x-api-key": {c.APIKey}, "x-api-source": {"go-discussion-canvas"}},
	})
	if err != nil {
		return nil, fmt.Errorf("gradium stt dial: %w", err)
	}
	conn.SetReadLimit(1 << 20)

	setup := map[string]any{
		"type":         "setup",
		"model_name":   cfg.ModelName,
		"input_format": cfg.InputFormat,
		"json_config":  string(jc),
	}
	if err := wsjson.Write(ctx, conn, setup); err != nil {
		conn.CloseNow()
		return nil, fmt.Errorf("gradium stt setup: %w", err)
	}

	for {
		var m Message
		if err := wsjson.Read(ctx, conn, &m); err != nil {
			conn.CloseNow()
			return nil, fmt.Errorf("gradium stt await ready: %w", err)
		}
		switch m.Type {
		case "ready":
			s := &Conn{Ready: m, conn: conn, ctx: ctx, msgs: make(chan Message, 64), closed: make(chan struct{}), done: make(chan struct{})}
			go s.readLoop()
			return s, nil
		case "error":
			conn.CloseNow()
			return nil, fmt.Errorf("gradium stt: %s (%v)", m.Message, m.Code)
		case "log":
			continue
		default:
			conn.CloseNow()
			return nil, fmt.Errorf("gradium stt: unexpected %q before ready", m.Type)
		}
	}
}

func (s *Conn) readLoop() {
	defer close(s.msgs)
	defer close(s.closed)
	for {
		var m Message
		if err := wsjson.Read(s.ctx, s.conn, &m); err != nil {
			select {
			case <-s.done: // we closed it ourselves
				return
			default:
			}
			if websocket.CloseStatus(err) != websocket.StatusNormalClosure {
				s.setErr(fmt.Errorf("gradium stt read: %w", err))
			}
			return
		}
		switch m.Type {
		case "log":
			continue
		case "error":
			s.setErr(fmt.Errorf("gradium stt: %s (%v)", m.Message, m.Code))
			return
		}
		select {
		case s.msgs <- m:
		case <-s.ctx.Done():
			return
		case <-s.done:
			return
		}
		if m.Type == "end_of_stream" {
			return
		}
	}
}

// Messages yields server events until the stream ends; then check Err().
func (s *Conn) Messages() <-chan Message { return s.msgs }

// Err returns the error that ended the stream, if any.
func (s *Conn) Err() error {
	s.errMu.Lock()
	defer s.errMu.Unlock()
	return s.err
}

func (s *Conn) setErr(err error) {
	s.errMu.Lock()
	defer s.errMu.Unlock()
	if s.err == nil {
		s.err = err
	}
}

func (s *Conn) write(v any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return wsjson.Write(s.ctx, s.conn, v)
}

// SendAudio sends raw audio bytes (PCM16 mono 24 kHz for "pcm").
func (s *Conn) SendAudio(b []byte) error {
	return s.write(map[string]string{"type": "audio", "audio": base64.StdEncoding.EncodeToString(b)})
}

// Flush asks the server to finalize words for audio sent so far; it answers "flushed".
func (s *Conn) Flush(id int) error {
	return s.write(map[string]any{"type": "flush", "flush_id": id})
}

// EndOfStream signals no more audio; remaining text arrives, then "end_of_stream".
func (s *Conn) EndOfStream() error {
	return s.write(map[string]string{"type": "end_of_stream"})
}

// Close closes the connection immediately.
func (s *Conn) Close() error {
	s.once.Do(func() { close(s.done) })
	err := s.conn.CloseNow()
	<-s.closed
	return err
}
