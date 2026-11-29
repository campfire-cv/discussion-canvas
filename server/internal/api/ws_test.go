package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/yoavschneider/discussion-canvas/server/internal/agent"
	"github.com/yoavschneider/discussion-canvas/server/internal/blob"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
	"github.com/yoavschneider/discussion-canvas/server/internal/research"
	"github.com/yoavschneider/discussion-canvas/server/internal/speech"
	"github.com/yoavschneider/discussion-canvas/server/internal/store"
	"github.com/yoavschneider/discussion-canvas/server/internal/svggen"
)

// recorder is a fake Transcriber: it counts audio bytes, sends a partial on
// the first frame and, on Close, a final saying how much it heard.
type recorder struct {
	mu      sync.Mutex
	streams []*recStream
}

type recStream struct {
	opts   speech.StreamOptions
	out    chan speech.Segment
	mu     sync.Mutex
	bytes  int
	closed bool
}

func (r *recorder) Start(_ context.Context, opts speech.StreamOptions) (speech.Stream, error) {
	s := &recStream{opts: opts, out: make(chan speech.Segment, 8)}
	r.mu.Lock()
	r.streams = append(r.streams, s)
	r.mu.Unlock()
	return s, nil
}

func (r *recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.streams)
}

func (s *recStream) Write(b []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return speech.ErrStreamClosed
	}
	if s.bytes == 0 {
		s.out <- speech.Segment{ID: "seg_live", Text: "hearing", StartMs: s.opts.OffsetMs}
	}
	s.bytes += len(b)
	return nil
}

func (s *recStream) Results() <-chan speech.Segment { return s.out }

func (s *recStream) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.closed = true
		s.out <- speech.Segment{ID: "seg_live", Text: fmt.Sprintf("heard %d bytes about dog breeds", s.bytes),
			StartMs: s.opts.OffsetMs, EndMs: s.opts.OffsetMs + 1000, Final: true}
		close(s.out)
	}
	return nil
}

type harness struct {
	srv  *httptest.Server
	st   *store.Mem
	eng  *canvas.Engine
	live *Live
	rec  *recorder
}

func newHarness(t *testing.T, model agent.Model, tr speech.Transcriber) *harness {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	st := store.NewMem()
	mgr := canvas.NewManager(st)
	eng, err := canvas.CreateOwnedSession(ctx, st, testOwnerHash, "ws test", nil)
	if err != nil {
		t.Fatal(err)
	}
	mgr.Register(eng)
	tools := mcp.NewRegistry()
	mcp.RegisterCanvasTools(tools, mcp.Deps{Engines: mgr, Searcher: research.NewMock(), SVGGenerator: svggen.NewMock(), Blobs: blob.NewMemStore(), Assets: st})
	if model == nil {
		model = agent.NewScripted()
	}
	h := &harness{st: st, eng: eng}
	if r, ok := tr.(*recorder); ok {
		h.rec = r
	}
	h.live = NewLive(ctx, LiveDeps{
		Engines: mgr, Tools: tools, Model: model, Transcriber: tr,
		LoopConfig: agent.Config{QuietDuration: 30 * time.Millisecond},
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	t.Cleanup(h.live.Close)
	mux := http.NewServeMux()
	h.live.Register(mux)
	h.srv = httptest.NewServer(mux)
	t.Cleanup(h.srv.Close)
	return h
}

// wsClient is a test WebSocket client.
type wsClient struct {
	t    *testing.T
	conn *websocket.Conn
}

func (h *harness) dial(t *testing.T, query string) *wsClient {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(h.srv.URL, "http") + "/ws/sessions/" + h.eng.Session().ID + query
	conn, _, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { conn.CloseNow() })
	return &wsClient{t: t, conn: conn}
}

func (c *wsClient) sendJSON(v string) {
	c.t.Helper()
	if err := c.conn.Write(context.Background(), websocket.MessageText, []byte(v)); err != nil {
		c.t.Fatalf("write: %v", err)
	}
}

func (c *wsClient) sendAudio(b []byte) {
	c.t.Helper()
	if err := c.conn.Write(context.Background(), websocket.MessageBinary, b); err != nil {
		c.t.Fatalf("write audio: %v", err)
	}
}

func (c *wsClient) next() canvas.Event {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, data, err := c.conn.Read(ctx)
	if err != nil {
		c.t.Fatalf("read: %v", err)
	}
	var ev canvas.Event
	if err := json.Unmarshal(data, &ev); err != nil {
		c.t.Fatalf("bad frame %s: %v", data, err)
	}
	return ev
}

// until reads frames until one matches, returning it and everything before.
func (c *wsClient) until(match func(canvas.Event) bool) (canvas.Event, []canvas.Event) {
	c.t.Helper()
	var seen []canvas.Event
	for range 200 {
		ev := c.next()
		if match(ev) {
			return ev, seen
		}
		seen = append(seen, ev)
	}
	c.t.Fatal("no matching event")
	return canvas.Event{}, nil
}

func ofType(typ string) func(canvas.Event) bool {
	return func(ev canvas.Event) bool { return ev.Type == typ }
}

func errorCode(t *testing.T, ev canvas.Event) string {
	t.Helper()
	var p canvas.ErrorPayload
	_ = json.Unmarshal(ev.Payload, &p)
	return p.Code
}

func (c *wsClient) expectError(code string) {
	c.t.Helper()
	ev, _ := c.until(ofType(canvas.EventError))
	if got := errorCode(c.t, ev); got != code || !ev.Ephemeral {
		c.t.Fatalf("error = %q (ephemeral %v), want %q", got, ev.Ephemeral, code)
	}
}

// --- tests ---

func TestRejectsUnknownAndEndedSessions(t *testing.T) {
	h := newHarness(t, nil, nil)
	resp, err := http.Get(h.srv.URL + "/ws/sessions/s_doesnotexist")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown session: status %d, want 404", resp.StatusCode)
	}

	now := time.Now()
	ended := &canvas.Session{ID: "s_endedsess1", Status: canvas.SessionEnded, CreatedAt: now, UpdatedAt: now, OwnerHash: testOwnerHash}
	if err := h.st.CreateSession(context.Background(), ended); err != nil {
		t.Fatal(err)
	}
	resp, err = http.Get(h.srv.URL + "/ws/sessions/" + ended.ID)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("ended session: status %d, want 409", resp.StatusCode)
	}

	resp, err = http.Get(h.srv.URL + "/ws/sessions/" + h.eng.Session().ID + "?after_seq=-3")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("bad after_seq: status %d, want 400", resp.StatusCode)
	}
}

func TestRejectsForeignOrigin(t *testing.T) {
	h := newHarness(t, nil, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(h.srv.URL, "http") + "/ws/sessions/" + h.eng.Session().ID
	_, resp, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {"https://evil.example"}}})
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("foreign origin should get 403, got %v / %v", resp, err)
	}
}

func TestSnapshotThenLiveEvents(t *testing.T) {
	h := newHarness(t, nil, nil)
	ctx := context.Background()
	if _, err := h.eng.SetTopic(ctx, "Before connect", "", ""); err != nil {
		t.Fatal(err)
	}
	c := h.dial(t, "")
	snap := c.next()
	if snap.Type != canvas.EventCanvasSnapshot || snap.Seq != h.eng.Snapshot().Seq {
		t.Fatalf("first frame = %s seq %d", snap.Type, snap.Seq)
	}
	var payload canvas.CanvasSnapshot
	_ = json.Unmarshal(snap.Payload, &payload)
	if len(payload.Topics) != 1 {
		t.Errorf("snapshot topics = %+v", payload.Topics)
	}
	if _, err := h.eng.SetTopic(ctx, "After connect", "", ""); err != nil {
		t.Fatal(err)
	}
	ev := c.next()
	if ev.Type != canvas.EventTopicSet || ev.Seq != snap.Seq+1 {
		t.Errorf("live event = %s seq %d, want topic.set seq %d", ev.Type, ev.Seq, snap.Seq+1)
	}
}

func TestReconnectReplaysAfterSeq(t *testing.T) {
	h := newHarness(t, nil, nil)
	ctx := context.Background()
	_, _ = h.eng.SetTopic(ctx, "One", "", "")
	seen := h.eng.Snapshot().Seq
	_, _ = h.eng.SetTopic(ctx, "Two", "", "")
	_, _ = h.eng.SetTopic(ctx, "Three", "", "")

	c := h.dial(t, fmt.Sprintf("?after_seq=%d", seen))
	for want := seen + 1; want <= seen+2; want++ {
		if ev := c.next(); ev.Type != canvas.EventTopicSet || ev.Seq != want {
			t.Fatalf("replay got %s seq %d, want topic.set seq %d", ev.Type, ev.Seq, want)
		}
	}

	// A client "ahead" of the server (e.g. after a server reset) gets a snapshot.
	c2 := h.dial(t, "?after_seq=9999")
	if ev := c2.next(); ev.Type != canvas.EventCanvasSnapshot {
		t.Errorf("after_seq beyond the log: got %s, want canvas.snapshot", ev.Type)
	}
}

func TestPingAndSnapshotRequest(t *testing.T) {
	h := newHarness(t, nil, nil)
	c := h.dial(t, "")
	snap := c.next()
	c.sendJSON(`{"type":"ping"}`)
	if ev := c.next(); ev.Type != canvas.EventPong || !ev.Ephemeral || ev.Seq != snap.Seq {
		t.Errorf("pong = %+v", ev)
	}
	c.sendJSON(`{"type":"snapshot.request"}`)
	if ev := c.next(); ev.Type != canvas.EventCanvasSnapshot {
		t.Errorf("snapshot.request answered with %s", ev.Type)
	}
}

func TestBadMessages(t *testing.T) {
	h := newHarness(t, nil, &recorder{})
	c := h.dial(t, "")
	c.next() // snapshot
	for _, tc := range []struct{ msg, code string }{
		{`not json`, codeInvalidMessage},
		{`{"type":"teleport"}`, codeInvalidMessage},
		{`{"type":"user.focus","viz_id":"v_missing"}`, codeUnknownViz},
		{`{"type":"layout.update","reason":"user","placements":[{"viz_id":"v_missing","x":0,"y":0,"w":100,"h":100}]}`, codeUnknownViz},
		{`{"type":"layout.update","reason":"vibes","placements":[]}`, codeLayoutRejected},
		{`{"type":"audio.start","sample_rate":16000}`, codeAudioFormat},
		{`{"type":"audio.stop"}`, codeAudioNotStarted},
	} {
		c.sendJSON(tc.msg)
		c.expectError(tc.code)
	}
	// Audio before audio.start: one error, not one per frame.
	c.sendAudio(make([]byte, 3840))
	c.sendAudio(make([]byte, 3840))
	c.expectError(codeAudioNotStarted)
	c.sendJSON(`{"type":"ping"}`)
	if ev := c.next(); ev.Type != canvas.EventPong {
		t.Errorf("second audio frame should not produce another error; got %s", ev.Type)
	}
}

func TestSTTUnavailable(t *testing.T) {
	h := newHarness(t, nil, nil)
	c := h.dial(t, "")
	c.next()
	c.sendJSON(`{"type":"audio.start"}`)
	c.expectError(codeSTTUnavailable)
}

func TestAudioToTranscriptToAgent(t *testing.T) {
	model := agent.NewScripted(
		agent.Response{ToolCalls: []agent.ToolCall{{ID: "c1", Name: "set_topic", Args: json.RawMessage(`{"title":"Dog breeds","summary":"which dog"}`)}}},
		agent.Response{},
	)
	rec := &recorder{}
	h := newHarness(t, model, rec)
	c := h.dial(t, "")
	snap := c.next()

	c.sendJSON(`{"type":"audio.start","sample_rate":24000,"encoding":"pcm16le","channels":1,"language":"en"}`)
	for range 5 {
		c.sendAudio(make([]byte, 3840))
	}
	partial, _ := c.until(ofType(canvas.EventTranscript))
	if !partial.Ephemeral || partial.Seq != snap.Seq {
		t.Errorf("partial transcript should be ephemeral at seq %d: %+v", snap.Seq, partial)
	}
	c.sendJSON(`{"type":"audio.stop"}`)

	final, _ := c.until(ofType(canvas.EventTranscript))
	var seg canvas.TranscriptSegment
	_ = json.Unmarshal(final.Payload, &seg)
	if final.Ephemeral || !seg.Final || seg.Text != "heard 19200 bytes about dog breeds" {
		t.Fatalf("final transcript = %+v (%s)", final, final.Payload)
	}
	topic, _ := c.until(ofType(canvas.EventTopicSet))
	if !strings.Contains(string(topic.Payload), "Dog breeds") {
		t.Errorf("agent should act on the transcript: %s", topic.Payload)
	}

	// Second stream in the same session continues the timeline.
	c.sendJSON(`{"type":"audio.start"}`)
	c.sendAudio(make([]byte, 100))
	c.sendJSON(`{"type":"audio.stop"}`)
	waitFor(t, func() bool { return len(h.eng.RecentSegments(0)) == 2 })
	if got := rec.streams[1].opts.OffsetMs; got != 1000 {
		t.Errorf("second stream offset = %d ms, want 1000 (end of first)", got)
	}
}

func TestOneAudioSourcePerSession(t *testing.T) {
	rec := &recorder{}
	h := newHarness(t, nil, rec)
	a, b := h.dial(t, ""), h.dial(t, "")
	a.next()
	b.next()

	a.sendJSON(`{"type":"audio.start"}`)
	waitFor(t, func() bool { return rec.count() == 1 })
	b.sendJSON(`{"type":"audio.start"}`)
	b.expectError(codeAudioBusy)
	a.sendJSON(`{"type":"audio.start"}`) // repeated start by the owner is harmless
	a.sendJSON(`{"type":"audio.stop"}`)
	a.until(ofType(canvas.EventTranscript)) // final arrives once stopped

	b.sendJSON(`{"type":"audio.start"}`)
	waitFor(t, func() bool { return rec.count() == 2 })
}

func TestDisconnectStopsAudio(t *testing.T) {
	rec := &recorder{}
	h := newHarness(t, nil, rec)
	c := h.dial(t, "")
	c.next()
	c.sendJSON(`{"type":"audio.start"}`)
	c.sendAudio(make([]byte, 480))
	waitFor(t, func() bool { return rec.count() == 1 })
	c.conn.Close(websocket.StatusNormalClosure, "bye")

	waitFor(t, func() bool { return len(h.eng.RecentSegments(0)) == 1 })
	if got := h.eng.RecentSegments(0)[0].Text; got != "heard 480 bytes about dog breeds" {
		t.Errorf("final after disconnect = %q", got)
	}
	// The mic is free again for the next client.
	c2 := h.dial(t, "")
	c2.next()
	c2.sendJSON(`{"type":"audio.start"}`)
	waitFor(t, func() bool { return rec.count() == 2 })
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestMicReconnectTakesOverItsStream(t *testing.T) {
	rec := &recorder{}
	h := newHarness(t, nil, rec)
	old := h.dial(t, "") // stays open, like a socket the server hasn't noticed is dead
	old.next()
	old.sendJSON(`{"type":"audio.start","mic_id":"m_1"}`)
	old.sendAudio(make([]byte, 480))
	waitFor(t, func() bool { return rec.count() == 1 })

	other := h.dial(t, "")
	other.next()
	other.sendJSON(`{"type":"audio.start","mic_id":"m_2"}`) // a different mic is still busy
	other.expectError(codeAudioBusy)

	fresh := h.dial(t, "")
	fresh.next()
	fresh.sendJSON(`{"type":"audio.start","mic_id":"m_1"}`)
	fresh.sendAudio(make([]byte, 960))
	waitFor(t, func() bool { return rec.count() == 2 })
	if segs := h.eng.RecentSegments(0); len(segs) != 1 || segs[0].Text != "heard 480 bytes about dog breeds" {
		t.Fatalf("old stream's final = %+v", segs)
	}
	if off := rec.streams[1].opts.OffsetMs; off != 1000 {
		t.Errorf("new stream offset = %d, want 1000 (continues after the old final)", off)
	}

	old.sendAudio(make([]byte, 480)) // the stale socket no longer owns the mic
	old.expectError(codeAudioNotStarted)
	fresh.sendJSON(`{"type":"audio.stop"}`)
	waitFor(t, func() bool { return len(h.eng.RecentSegments(0)) == 2 })
	if got := h.eng.RecentSegments(0)[1].Text; got != "heard 960 bytes about dog breeds" {
		t.Errorf("new stream final = %q", got)
	}
}
