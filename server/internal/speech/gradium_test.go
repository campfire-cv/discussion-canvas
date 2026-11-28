package speech

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// fakeGradium is an httptest WebSocket server speaking the message shapes
// recorded from the live API. After end_of_stream it plays `script`, then
// sends end_of_stream itself.
type fakeGradium struct {
	t      *testing.T
	setup  map[string]any
	audio  [][]byte
	apiKey string
	script []Message
	reject string // if set, answer setup with this error
}

func (f *fakeGradium) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.apiKey = r.Header.Get("x-api-key")
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		f.t.Errorf("accept: %v", err)
		return
	}
	defer c.CloseNow()
	ctx := r.Context()
	if err := wsjson.Read(ctx, c, &f.setup); err != nil {
		f.t.Errorf("read setup: %v", err)
		return
	}
	if f.reject != "" {
		_ = wsjson.Write(ctx, c, map[string]any{"type": "error", "message": f.reject, "code": 1011})
		return
	}
	_ = wsjson.Write(ctx, c, map[string]any{"type": "ready", "request_id": "r1", "sample_rate": 24000, "frame_size": 1920, "delay_in_frames": 10})
	for {
		var m map[string]any
		if err := wsjson.Read(ctx, c, &m); err != nil {
			return
		}
		switch m["type"] {
		case "audio":
			b, err := base64.StdEncoding.DecodeString(m["audio"].(string))
			if err != nil {
				f.t.Errorf("audio not base64: %v", err)
			}
			f.audio = append(f.audio, b)
		case "end_of_stream":
			for _, msg := range f.script {
				_ = wsjson.Write(ctx, c, msg)
			}
			_ = wsjson.Write(ctx, c, map[string]any{"type": "end_of_stream"})
			c.Close(websocket.StatusNormalClosure, "")
			return
		}
	}
}

func startFake(t *testing.T, f *fakeGradium) *Gradium {
	t.Helper()
	f.t = t
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return &Gradium{Client: &Client{APIKey: "test-key", URL: srv.URL}, CloseTimeout: 5 * time.Second}
}

func TestGradiumStream(t *testing.T) {
	f := &fakeGradium{script: cat(
		steps(0, 0.64, 0.01),
		[]Message{txt(0, "we"), end(0.3), txt(0.3, "should"), end(0.6)},
		steps(0.72, 2.0, 0.95), // pause at 0.72 → final at ≥ 1.92
		steps(2.08, 2.4, 0.01),
		[]Message{txt(0.6, "go"), end(2.2)},
	)}
	g := startFake(t, f)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	st, err := g.Start(ctx, StreamOptions{Language: "fr"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := st.Write([]byte{1, 2, 3, 4}); err != nil {
		t.Fatalf("Write: %v", err)
	}
	got := make(chan []Segment)
	go func() {
		var segs []Segment
		for s := range st.Results() {
			segs = append(segs, s)
		}
		got <- segs
	}()
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	segs := finals(<-got)

	if f.apiKey != "test-key" {
		t.Errorf("x-api-key = %q", f.apiKey)
	}
	if f.setup["type"] != "setup" || f.setup["input_format"] != "pcm" || f.setup["model_name"] != "default" {
		t.Errorf("setup = %v", f.setup)
	}
	var jc map[string]any
	if err := json.Unmarshal([]byte(f.setup["json_config"].(string)), &jc); err != nil || jc["language"] != "fr" {
		t.Errorf("json_config = %v (%v), want language fr", f.setup["json_config"], err)
	}
	if len(f.audio) < 2 || string(f.audio[0]) != "\x01\x02\x03\x04" {
		t.Fatalf("audio frames: want our 4 bytes then silence, got %d frames", len(f.audio))
	}
	silence := 0
	for _, a := range f.audio[1:] {
		if len(a) > ChunkBytes || strings.Trim(string(a), "\x00") != "" {
			t.Errorf("padding frame of %d bytes is not an 80 ms silent chunk", len(a))
		}
		silence += len(a)
	}
	if silence < trailingSilenceBytes {
		t.Errorf("trailing silence = %d bytes, want ≥ %d", silence, trailingSilenceBytes)
	}
	var texts []string
	for _, s := range segs {
		texts = append(texts, s.Text)
	}
	if strings.Join(texts, "|") != "we should|go" {
		t.Errorf("finals = %q, want [we should, go]", texts)
	}
}

func TestGradiumStartError(t *testing.T) {
	g := startFake(t, &fakeGradium{reject: "A language is required"})
	_, err := g.Start(context.Background(), StreamOptions{})
	if err == nil || !strings.Contains(err.Error(), "A language is required") {
		t.Fatalf("want setup error, got %v", err)
	}
}

func TestGradiumWAVNotPadded(t *testing.T) {
	f := &fakeGradium{}
	g := startFake(t, f)
	st, err := g.Start(context.Background(), StreamOptions{InputFormat: "wav"})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for range st.Results() {
		}
	}()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if len(f.audio) != 0 {
		t.Errorf("wav stream sent %d padding frames, want none", len(f.audio))
	}
}
