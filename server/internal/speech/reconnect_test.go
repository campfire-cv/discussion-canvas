package speech

import (
	"bytes"
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// multiFake serves one behaviour per incoming connection, in order.
type multiFake struct {
	t     *testing.T
	mu    sync.Mutex
	n     int
	conns []func(ctx context.Context, c *websocket.Conn) // nil entry: refuse with HTTP 503
}

func (f *multiFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	i := f.n
	f.n++
	f.mu.Unlock()
	if i >= len(f.conns) || f.conns[i] == nil {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		f.t.Errorf("accept: %v", err)
		return
	}
	defer c.CloseNow()
	ctx := r.Context()
	var setup map[string]any
	if err := wsjson.Read(ctx, c, &setup); err != nil || setup["type"] != "setup" {
		f.t.Errorf("conn %d: want setup, got %v (%v)", i, setup, err)
		return
	}
	_ = wsjson.Write(ctx, c, map[string]any{"type": "ready", "sample_rate": 24000, "frame_size": 1920, "delay_in_frames": 10})
	f.conns[i](ctx, c)
}

func (f *multiFake) connections() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.n
}

// readAudio reads client messages until it sees end_of_stream (returning the
// audio chunks) or the connection fails.
func readAudio(ctx context.Context, c *websocket.Conn, onFirst func()) (chunks [][]byte, eos bool) {
	for {
		var m map[string]any
		if err := wsjson.Read(ctx, c, &m); err != nil {
			return chunks, false
		}
		switch m["type"] {
		case "audio":
			b, _ := base64.StdEncoding.DecodeString(m["audio"].(string))
			chunks = append(chunks, b)
			if len(chunks) == 1 && onFirst != nil {
				onFirst()
			}
		case "end_of_stream":
			return chunks, true
		}
	}
}

func send(ctx context.Context, c *websocket.Conn, msgs ...Message) {
	for _, m := range msgs {
		_ = wsjson.Write(ctx, c, m)
	}
}

func chunk(b byte) []byte { return bytes.Repeat([]byte{b}, ChunkBytes) }

func collect(st Stream) <-chan []Segment {
	out := make(chan []Segment, 1)
	go func() {
		var segs []Segment
		for s := range st.Results() {
			if s.Final {
				segs = append(segs, s)
			}
		}
		out <- segs
	}()
	return out
}

func TestGradiumReconnectsAndKeepsTime(t *testing.T) {
	var conn2Audio [][]byte
	f := &multiFake{t: t}
	f.conns = []func(context.Context, *websocket.Conn){
		func(ctx context.Context, c *websocket.Conn) { // hears "hello", then drops
			readAudio(ctx, c, func() {
				send(ctx, c, step(0, 0.01), txt(0, "hello"), end(0.3))
				c.CloseNow()
			})
		},
		func(ctx context.Context, c *websocket.Conn) { // resumes; "again" at 0.5 s of its own audio
			chunks, gotEOS := readAudio(ctx, c, nil)
			conn2Audio = chunks
			if gotEOS {
				send(ctx, c, step(0, 0.01), txt(0.5, "again"), end(0.8), eos())
			}
		},
	}
	srv := httptest.NewServer(f)
	defer srv.Close()
	g := &Gradium{Client: &Client{APIKey: "k", URL: srv.URL}, Backoff: []time.Duration{100 * time.Millisecond}, CloseTimeout: 5 * time.Second}

	st, err := g.Start(context.Background(), StreamOptions{OffsetMs: 10_000})
	if err != nil {
		t.Fatal(err)
	}
	gs := st.(*gradiumStream)
	got := collect(st)

	if err := st.Write(chunk('A')); err != nil { // reaches conn 1, which then drops
		t.Fatal(err)
	}
	waitFor(t, func() bool { gs.mu.Lock(); defer gs.mu.Unlock(); return gs.conn == nil })
	for _, b := range []byte{'B', 'C'} { // written while reconnecting → backlog
		if err := st.Write(chunk(b)); err != nil {
			t.Fatalf("write during reconnect: %v", err)
		}
	}
	waitFor(t, func() bool { return gs.Reconnects() == 1 })
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	segs := <-got

	want := []struct {
		text    string
		startMs int64
	}{
		{"hello", 10_000},            // flushed as final when conn 1 dropped
		{"again", 10_000 + 80 + 500}, // conn 2 starts after chunk A (80 ms)
	}
	if len(segs) != len(want) {
		t.Fatalf("finals = %+v", segs)
	}
	for i, w := range want {
		if segs[i].Text != w.text || segs[i].StartMs != w.startMs {
			t.Errorf("final %d = %q @%d ms, want %q @%d ms", i, segs[i].Text, segs[i].StartMs, w.text, w.startMs)
		}
	}
	if len(conn2Audio) < 2 || !bytes.Equal(conn2Audio[0], chunk('B')) || !bytes.Equal(conn2Audio[1], chunk('C')) {
		t.Errorf("backlog should reach the new connection first, in order (got %d chunks)", len(conn2Audio))
	}
	if f.connections() != 2 {
		t.Errorf("connections = %d, want 2", f.connections())
	}
}

func TestGradiumReconnectGivesUp(t *testing.T) {
	f := &multiFake{t: t}
	f.conns = []func(context.Context, *websocket.Conn){
		func(ctx context.Context, c *websocket.Conn) {
			readAudio(ctx, c, func() {
				send(ctx, c, step(0, 0.01), txt(0, "lost"), end(0.3))
				c.CloseNow()
			})
		},
		nil, nil, // every reconnect is refused
	}
	srv := httptest.NewServer(f)
	defer srv.Close()
	g := &Gradium{Client: &Client{APIKey: "k", URL: srv.URL}, Backoff: []time.Duration{time.Millisecond, time.Millisecond}}
	st, err := g.Start(context.Background(), StreamOptions{})
	if err != nil {
		t.Fatal(err)
	}
	got := collect(st)
	_ = st.Write(chunk('A'))
	segs := <-got // Results closes once reconnecting gives up
	if len(segs) != 1 || segs[0].Text != "lost" {
		t.Errorf("words heard before the drop must still arrive: %+v", segs)
	}
	if err := st.Close(); err == nil || !strings.Contains(err.Error(), "reconnect failed after 2 attempts") {
		t.Errorf("Close error = %v", err)
	}
	if err := st.Write(chunk('B')); err == nil {
		t.Error("Write after Close should fail")
	}
}

func TestGradiumWAVDoesNotReconnect(t *testing.T) {
	f := &multiFake{t: t}
	f.conns = []func(context.Context, *websocket.Conn){
		func(ctx context.Context, c *websocket.Conn) { readAudio(ctx, c, func() { c.CloseNow() }) },
	}
	srv := httptest.NewServer(f)
	defer srv.Close()
	g := &Gradium{Client: &Client{APIKey: "k", URL: srv.URL}, Backoff: []time.Duration{time.Millisecond}}
	st, err := g.Start(context.Background(), StreamOptions{InputFormat: "wav"})
	if err != nil {
		t.Fatal(err)
	}
	got := collect(st)
	_ = st.Write([]byte("RIFF...."))
	<-got
	if err := st.Close(); err == nil || !strings.Contains(err.Error(), "cannot resume wav") {
		t.Errorf("Close error = %v", err)
	}
	if f.connections() != 1 {
		t.Errorf("wav stream reconnected (%d connections)", f.connections())
	}
}

func TestBacklogDropsOldestWhenFull(t *testing.T) {
	s := &gradiumStream{backlogMax: 2 * ChunkBytes}
	for _, b := range []byte{'A', 'B', 'C'} {
		s.buffer(chunk(b))
	}
	if len(s.backlog) != 2 || s.backlog[0][0] != 'B' || s.dropped != int64(ChunkBytes) {
		t.Errorf("backlog = %d chunks starting %q, dropped %d", len(s.backlog), s.backlog[0][0], s.dropped)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(2 * time.Millisecond)
	}
}
