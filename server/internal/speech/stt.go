// Package speech is a minimal client for Gradium's realtime speech-to-text API.
//
// Wire protocol (mirrors the official Python SDK, gradium-ai/examples):
//
//	WS wss://api.gradium.ai/api/speech/asr, header x-api-key
//	→ {"type":"setup","model_name":"default","input_format":"pcm"}
//	← {"type":"ready", ...}
//	→ {"type":"audio","audio":"<base64 PCM16 mono 24 kHz>"}   (repeat; ~80 ms chunks)
//	→ {"type":"flush","flush_id":N}                            (optional: finalize pending words)
//	→ {"type":"end_of_stream"}
//	← {"type":"text","text":"...","start_s":..,"stop_s":..}
//	← {"type":"step","vad":[{"inactivity_prob":..}, ...]}      (every 80 ms)
//	← {"type":"flushed","flush_id":N}
//	← {"type":"end_of_stream"} | {"type":"error","message":..,"code":..}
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
	Type    string  `json:"type"` // ready | text | step | flushed | end_of_stream | log | error
	Text    string  `json:"text,omitempty"`
	StartS  float64 `json:"start_s,omitempty"`
	StopS   float64 `json:"stop_s,omitempty"`
	FlushID int     `json:"flush_id,omitempty"`
	VAD     []struct {
		InactivityProb float64 `json:"inactivity_prob"`
		HorizonS       float64 `json:"horizon_s,omitempty"`
	} `json:"vad,omitempty"`
	Message   string `json:"message,omitempty"`
	Code      any    `json:"code,omitempty"`
	RequestID string `json:"request_id,omitempty"`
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

// Stream is one realtime STT session. Send audio with SendAudio, read
// transcript events from Messages(); the channel closes when the stream ends.
type Stream struct {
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
func (c *Client) Open(ctx context.Context, cfg Config) (*Stream, error) {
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
			s := &Stream{conn: conn, ctx: ctx, msgs: make(chan Message, 64), closed: make(chan struct{}), done: make(chan struct{})}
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

func (s *Stream) readLoop() {
	defer close(s.msgs)
	defer close(s.closed)
	for {
		var m Message
		if err := wsjson.Read(s.ctx, s.conn, &m); err != nil {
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
func (s *Stream) Messages() <-chan Message { return s.msgs }

// Err returns the error that ended the stream, if any.
func (s *Stream) Err() error {
	s.errMu.Lock()
	defer s.errMu.Unlock()
	return s.err
}

func (s *Stream) setErr(err error) {
	s.errMu.Lock()
	defer s.errMu.Unlock()
	if s.err == nil {
		s.err = err
	}
}

func (s *Stream) write(v any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return wsjson.Write(s.ctx, s.conn, v)
}

// SendAudio sends raw audio bytes (PCM16 mono 24 kHz for "pcm").
func (s *Stream) SendAudio(b []byte) error {
	return s.write(map[string]string{"type": "audio", "audio": base64.StdEncoding.EncodeToString(b)})
}

// Flush asks the server to finalize words for audio sent so far; it answers "flushed".
func (s *Stream) Flush(id int) error {
	return s.write(map[string]any{"type": "flush", "flush_id": id})
}

// EndOfStream signals no more audio; remaining text arrives, then "end_of_stream".
func (s *Stream) EndOfStream() error {
	return s.write(map[string]string{"type": "end_of_stream"})
}

// Close closes the connection immediately.
func (s *Stream) Close() error {
	s.once.Do(func() { close(s.done) })
	err := s.conn.CloseNow()
	<-s.closed
	return err
}
