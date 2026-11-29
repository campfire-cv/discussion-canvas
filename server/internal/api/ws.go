package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/yoavschneider/discussion-canvas/server/internal/agent"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/ids"
	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
	"github.com/yoavschneider/discussion-canvas/server/internal/speech"
	"github.com/yoavschneider/discussion-canvas/server/internal/store"
)

// LiveDeps are the services behind WS /ws/sessions/{sessionId}.
type LiveDeps struct {
	Engines     *canvas.Manager
	Tools       *mcp.Registry
	Model       agent.Model
	Transcriber speech.Transcriber // nil: audio.start answers stt_unavailable
	LoopConfig  agent.Config
	// OriginPatterns are the browser origins allowed to connect besides the
	// server's own host (e.g. "localhost:5173" for the Vite dev server).
	OriginPatterns []string
	// IdleTimeout keeps a session's agent loop running after its last client
	// leaves, so a reload doesn't cancel a turn. Default 60 s.
	IdleTimeout time.Duration
	Logger      *slog.Logger
}

// Live serves the session WebSocket: canvas events out; audio and client
// messages in. One agent loop runs per session, shared by all its clients;
// one client at a time may stream audio or replay a transcript.
type Live struct {
	deps LiveDeps
	ctx  context.Context // server lifetime; loops and streams outlive requests

	mu       sync.Mutex
	sessions map[string]*liveSession
}

// NewLive creates the handler. ctx bounds every loop and audio stream it starts.
func NewLive(ctx context.Context, d LiveDeps) *Live {
	if d.IdleTimeout == 0 {
		d.IdleTimeout = time.Minute
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	return &Live{deps: d, ctx: ctx, sessions: map[string]*liveSession{}}
}

// Register mounts the WebSocket route.
func (l *Live) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /ws/sessions/{sessionId}", l.ServeHTTP)
}

// Close stops every session loop and audio stream.
func (l *Live) Close() {
	l.mu.Lock()
	sessions := l.sessions
	l.sessions = map[string]*liveSession{}
	l.mu.Unlock()
	for _, s := range sessions {
		s.shutdown()
	}
}

// Drop stops the live runtime of one session — its agent loop, audio stream
// and timed replay — and forgets it, as deleting the session does. A nil
// receiver is a no-op, so a server without the WebSocket can pass one.
//
// Clients still connected are disconnected: the session is marked gone, which
// ends each client's read and write loops and closes its socket, and no
// further message from them is served.
func (l *Live) Drop(sessionID string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	s := l.sessions[sessionID]
	delete(l.sessions, sessionID)
	l.mu.Unlock()
	if s != nil {
		s.markGone()
		s.shutdown()
	}
}

// IsLive reports whether a session has a runtime here: a client connected, or
// one that left less than IdleTimeout ago. Collecting empty sessions skips
// those, so a canvas someone is sitting on is never deleted under them.
func (l *Live) IsLive(sessionID string) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.sessions[sessionID]
	return ok
}

// liveSession is the shared runtime of one session.
type liveSession struct {
	id   string
	eng  *canvas.Engine
	loop *agent.Loop
	log  *slog.Logger

	mu        sync.Mutex
	clients   int
	idleTimer *time.Timer
	audio     *audioStream // nil when nobody is streaming
	replay    *transcriptReplay

	gone     chan struct{} // closed when the session is deleted; clients must disconnect
	goneOnce sync.Once
}

// markGone flags the session as deleted and wakes every connected client.
func (s *liveSession) markGone() { s.goneOnce.Do(func() { close(s.gone) }) }

// isGone reports whether the session has been deleted.
func (s *liveSession) isGone() bool {
	select {
	case <-s.gone:
		return true
	default:
		return false
	}
}

// errSessionDeleted ends a client connection whose session was deleted.
var errSessionDeleted = errors.New("session deleted")

type audioStream struct {
	owner   string // client id
	micID   string // client-chosen mic id from audio.start ("" = none)
	stream  speech.Stream
	closing bool          // audio.stop/disconnect seen; waiting for the last finals
	done    chan struct{} // closed once the stream is fully closed
	heard   chan struct{} // closed once the listener has published the stream's last result
	once    sync.Once
}

func (a *audioStream) finish() { a.once.Do(func() { close(a.done) }) }

func (l *Live) acquire(eng *canvas.Engine) *liveSession {
	l.mu.Lock()
	defer l.mu.Unlock()
	id := eng.Session().ID
	s := l.sessions[id]
	if s == nil {
		s = &liveSession{
			id: id, eng: eng, gone: make(chan struct{}),
			loop: agent.NewLoop(l.ctx, eng, l.deps.Model, l.deps.Tools, l.deps.LoopConfig),
			log:  l.deps.Logger.With("session_id", id),
		}
		l.sessions[id] = s
	}
	s.mu.Lock()
	s.clients++
	if s.idleTimer != nil {
		s.idleTimer.Stop()
		s.idleTimer = nil
	}
	s.mu.Unlock()
	return s
}

func (l *Live) release(s *liveSession) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clients--
	if s.clients > 0 {
		return
	}
	s.idleTimer = time.AfterFunc(l.deps.IdleTimeout, func() {
		l.mu.Lock()
		s.mu.Lock()
		idle := s.clients == 0
		if idle && l.sessions[s.id] == s {
			delete(l.sessions, s.id)
		}
		s.mu.Unlock()
		l.mu.Unlock()
		if idle {
			s.shutdown()
		}
	})
}

func (s *liveSession) shutdown() {
	s.stopReplay("")
	s.stopAudio("")
	s.loop.Close()
}

// Errors sent to one client as ephemeral error events.
const (
	codeInvalidMessage   = "invalid_message"
	codeAudioBusy        = "audio_busy"
	codeAudioNotStarted  = "audio_not_started"
	codeAudioFormat      = "audio_format"
	codeSTTUnavailable   = "stt_unavailable"
	codeUnknownViz       = "unknown_viz"
	codeLayoutRejected   = "layout_rejected"
	codeSnapshotFailed   = "snapshot_failed"
	maxClientFrameBytes  = 1 << 20
	writeTimeout         = 10 * time.Second
	keepaliveEvery       = 30 * time.Second
	audioStopWaitTimeout = 20 * time.Second
)

func (l *Live) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	sid := r.PathValue("sessionId")
	eng, err := l.deps.Engines.Get(r.Context(), sid)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "session not found")
		return
	}
	if err != nil {
		l.deps.Logger.Error("load session for websocket", "session_id", sid, "error", err)
		writeError(w, http.StatusInternalServerError, "internal", "could not load session")
		return
	}
	if !ownsSession(r, eng.Session()) {
		writeSessionNotFound(w)
		return
	}
	if eng.Session().Status == canvas.SessionEnded {
		writeError(w, http.StatusConflict, "session_ended", "session has ended")
		return
	}
	var afterSeq int64 = -1
	if raw := r.URL.Query().Get("after_seq"); raw != "" {
		if afterSeq, err = strconv.ParseInt(raw, 10, 64); err != nil || afterSeq < 0 {
			writeError(w, http.StatusBadRequest, "bad_request", "after_seq must be a non-negative integer")
			return
		}
	}

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: l.deps.OriginPatterns})
	if err != nil {
		return // Accept already wrote the HTTP error
	}
	conn.SetReadLimit(maxClientFrameBytes)

	sess := l.acquire(eng)
	defer l.release(sess)
	c := &client{
		id: "c_" + strings.TrimPrefix(ids.NewSegment(), "seg_"), sess: sess, conn: conn, live: l,
		out: make(chan canvas.Event, 16),
		log: sess.log,
	}
	c.log = c.log.With("client_id", c.id)
	err = c.serve(r.Context(), afterSeq)
	sess.stopAudio(c.id)
	switch {
	case errors.Is(err, errSessionDeleted):
		conn.Close(websocket.StatusPolicyViolation, "session deleted")
	case websocket.CloseStatus(err) == websocket.StatusNormalClosure, websocket.CloseStatus(err) == websocket.StatusGoingAway:
		conn.Close(websocket.StatusNormalClosure, "")
	default:
		if err != nil && !errors.Is(err, context.Canceled) {
			c.log.Info("websocket closed", "error", err)
		}
		conn.CloseNow()
	}
}

// client is one WebSocket connection.
type client struct {
	id   string
	sess *liveSession
	conn *websocket.Conn
	live *Live
	out  chan canvas.Event // per-client frames (snapshots, pongs, errors)
	log  *slog.Logger

	warnedAudio bool
}

func (c *client) serve(ctx context.Context, afterSeq int64) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	eng := c.sess.eng

	// Initial state: a snapshot, or a replay when the client already has one.
	from := afterSeq
	if afterSeq < 0 || afterSeq > eng.Snapshot().Seq {
		snap := eng.Snapshot()
		if err := c.write(ctx, snapshotEvent(snap)); err != nil {
			return err
		}
		from = snap.Seq
	}
	events, unsub, err := eng.Subscribe(ctx, from)
	if err != nil {
		return fmt.Errorf("subscribe: %w", err)
	}
	defer unsub()

	writeErr := make(chan error, 1)
	go func() { writeErr <- c.writeLoop(ctx, events) }()
	readErr := make(chan error, 1)
	go func() { readErr <- c.readLoop(ctx) }()
	select {
	case err := <-readErr:
		return err
	case err := <-writeErr:
		if c.sess.isGone() {
			return errSessionDeleted
		}
		return err
	case <-c.sess.gone:
		return errSessionDeleted
	}
}

// writeLoop is the connection's only writer: session events, per-client
// frames and keepalive pings.
func (c *client) writeLoop(ctx context.Context, events <-chan canvas.Event) error {
	ping := time.NewTicker(keepaliveEvery)
	defer ping.Stop()
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				return errors.New("event subscription closed")
			}
			if err := c.write(ctx, ev); err != nil {
				return err
			}
		case ev := <-c.out:
			if err := c.write(ctx, ev); err != nil {
				return err
			}
		case <-ping.C:
			pctx, cancel := context.WithTimeout(ctx, writeTimeout)
			err := c.conn.Ping(pctx)
			cancel()
			if err != nil {
				return fmt.Errorf("keepalive: %w", err)
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (c *client) write(ctx context.Context, ev canvas.Event) error {
	b, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	wctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	return c.conn.Write(wctx, websocket.MessageText, b)
}

// send queues a frame for this client only.
func (c *client) send(ctx context.Context, ev canvas.Event) {
	select {
	case c.out <- ev:
	case <-ctx.Done():
	}
}

// reply builds a per-client ephemeral event at the session's current seq.
func (c *client) reply(typ string, payload any) canvas.Event {
	ev := canvas.Event{Type: typ, SessionID: c.sess.id, Seq: c.sess.eng.Snapshot().Seq, At: time.Now().UTC(), Ephemeral: true}
	if payload != nil {
		ev.Payload, _ = json.Marshal(payload)
	}
	return ev
}

func (c *client) fail(ctx context.Context, code, msg string) {
	c.send(ctx, c.reply(canvas.EventError, canvas.ErrorPayload{Code: code, Message: msg}))
}

func snapshotEvent(snap canvas.CanvasSnapshot) canvas.Event {
	raw, _ := json.Marshal(snap)
	return canvas.Event{Type: canvas.EventCanvasSnapshot, SessionID: snap.SessionID, Seq: snap.Seq, At: time.Now().UTC(), Payload: raw}
}

func (c *client) readLoop(ctx context.Context) error {
	for {
		typ, data, err := c.conn.Read(ctx)
		if c.sess.isGone() {
			return errSessionDeleted // serve nothing to a client of a deleted session
		}
		if err != nil {
			return err
		}
		if typ == websocket.MessageBinary {
			c.onAudio(ctx, data)
			continue
		}
		c.onMessage(ctx, data)
	}
}

func (c *client) onAudio(ctx context.Context, frame []byte) {
	st := c.sess.audioFor(c.id)
	if st == nil {
		if !c.warnedAudio { // once per connection, not per frame
			c.warnedAudio = true
			c.fail(ctx, codeAudioNotStarted, "send audio.start before audio frames")
		}
		return
	}
	// Blocking here is the backpressure: a slow STT connection slows this
	// reader, and the browser sees it as a growing bufferedAmount.
	if err := st.Write(frame); err != nil {
		c.log.Warn("forward audio", "error", err)
		c.fail(ctx, codeSTTUnavailable, "speech recognition stopped; send audio.start to retry")
		c.sess.stopAudio(c.id)
	}
}

// clientMessage is every ClientMessage field we read.
type clientMessage struct {
	canvas.ClientMessage
	canvas.LayoutUpdate
}

func (c *client) onMessage(ctx context.Context, data []byte) {
	if c.sess.isGone() {
		return
	}
	var m clientMessage
	if err := json.Unmarshal(data, &m); err != nil {
		c.fail(ctx, codeInvalidMessage, "message is not valid JSON: "+err.Error())
		return
	}
	switch m.Type {
	case canvas.MsgPing:
		c.send(ctx, c.reply(canvas.EventPong, nil))
	case canvas.MsgSnapshotRequest:
		c.send(ctx, snapshotEvent(c.sess.eng.Snapshot()))
	case canvas.MsgAudioStart:
		c.onAudioStart(ctx, m.ClientMessage)
	case canvas.MsgAudioStop:
		if c.sess.audioFor(c.id) == nil {
			c.fail(ctx, codeAudioNotStarted, "no audio stream to stop")
			return
		}
		go c.sess.stopAudio(c.id) // waits for the last finals; keep reading meanwhile
	case canvas.MsgReplayStart:
		c.startReplay(ctx, m.Script)
	case canvas.MsgReplayStop:
		c.sess.stopReplay(c.id)
	case canvas.MsgUserFocus:
		if err := c.sess.loop.OnUserFocus(m.VizID); err != nil {
			c.fail(ctx, codeUnknownViz, err.Error())
		}
	case canvas.MsgLayoutUpdate:
		upd := m.LayoutUpdate
		if upd.ClientID == "" {
			upd.ClientID = c.id
		}
		if _, err := c.sess.eng.UpdateLayout(ctx, upd); err != nil {
			code := codeLayoutRejected
			if errors.Is(err, canvas.ErrVizNotFound) {
				code = codeUnknownViz
			}
			c.fail(ctx, code, err.Error())
			return
		}
		c.sess.loop.OnLayoutUpdated(upd.Reason)
	default:
		c.fail(ctx, codeInvalidMessage, fmt.Sprintf("unknown message type %q", m.Type))
	}
}

func (c *client) onAudioStart(ctx context.Context, m canvas.ClientMessage) {
	switch {
	case m.SampleRate != 0 && m.SampleRate != speech.SampleRate,
		m.Encoding != "" && m.Encoding != "pcm16le",
		m.Channels != 0 && m.Channels != 1:
		c.fail(ctx, codeAudioFormat, fmt.Sprintf("audio must be pcm16le, mono, %d Hz", speech.SampleRate))
		return
	case c.live.deps.Transcriber == nil:
		c.fail(ctx, codeSTTUnavailable, "speech recognition is not configured on the server")
		return
	}
	if err := c.sess.startAudio(c.live.ctx, c.id, m.MicID, c.live.deps.Transcriber, m.Language); err != nil {
		code := codeSTTUnavailable
		if errors.Is(err, errAudioBusy) {
			code = codeAudioBusy
		}
		c.fail(ctx, code, err.Error())
	}
}

var errAudioBusy = errors.New("this session is already receiving audio or replaying a transcript")

func (s *liveSession) audioFor(clientID string) speech.Stream {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.audio == nil || s.audio.owner != clientID || s.audio.closing {
		return nil
	}
	return s.audio.stream
}

// startAudio opens an STT stream owned by clientID. A repeated audio.start
// from the owner is a no-op. If the session's previous stream is still
// finishing, it waits so the new stream's times start after its finals.
//
// A start with the same non-empty micID as the current stream, from another
// connection, is the same mic reconnecting (the old socket may not have timed
// out yet): the old stream is closed, its finals published, and this
// connection takes over.
func (s *liveSession) startAudio(ctx context.Context, clientID, micID string, tr speech.Transcriber, lang string) error {
	s.mu.Lock()
	for {
		if s.replay != nil {
			s.mu.Unlock()
			return errAudioBusy
		}
		a := s.audio
		if a == nil {
			break
		}
		if !a.closing {
			s.mu.Unlock()
			switch {
			case a.owner == clientID:
				return nil // already streaming
			case micID != "" && a.micID == micID:
				s.log.Info("mic reconnected; taking over its stream", "old_client_id", a.owner, "client_id", clientID)
				s.stopAudio(a.owner)
				s.mu.Lock()
				continue
			default:
				return errAudioBusy
			}
		}
		// The previous stream is finishing: wait, so this one's times start
		// after its last finals.
		s.mu.Unlock()
		select {
		case <-a.done:
		case <-time.After(audioStopWaitTimeout):
			return errors.New("previous audio stream is still closing; try again")
		case <-ctx.Done():
			return ctx.Err()
		}
		s.mu.Lock()
	}
	// Reserve the slot before the (slow) STT connect.
	a := &audioStream{owner: clientID, micID: micID, done: make(chan struct{}), heard: make(chan struct{})}
	s.audio = a
	s.mu.Unlock()

	stream, listened, err := s.loop.StartListening(ctx, tr, speech.StreamOptions{Language: lang})
	if err != nil {
		s.mu.Lock()
		s.audio = nil
		s.mu.Unlock()
		close(a.heard)
		a.finish()
		return err
	}
	s.mu.Lock()
	a.stream = stream
	stale := a.closing // stopped (disconnect or takeover) while connecting
	s.mu.Unlock()
	go func() {
		defer close(a.heard)
		if err := <-listened; err != nil {
			s.log.Warn("transcript stream ended with error", "error", err)
		}
	}()
	if stale {
		if err := stream.Close(); err != nil {
			s.log.Warn("close transcript stream", "error", err)
		}
		return errors.New("audio stream was stopped while starting")
	}
	s.log.Info("audio started", "client_id", clientID, "language", lang)
	return nil
}

// stopAudio closes the stream if clientID owns it ("" = whoever owns it) and
// waits until its last finals have been published.
func (s *liveSession) stopAudio(clientID string) {
	s.mu.Lock()
	a := s.audio
	if a == nil || (clientID != "" && a.owner != clientID) {
		s.mu.Unlock()
		return
	}
	if a.closing { // someone else is already closing it
		s.mu.Unlock()
		<-a.done
		return
	}
	a.closing = true
	stream := a.stream
	s.mu.Unlock()
	if stream != nil {
		if err := stream.Close(); err != nil {
			s.log.Warn("close transcript stream", "error", err)
		}
		// Close returns once STT is done; the listener may still be appending
		// the last finals. Wait for it so a following stream's offset
		// (TranscriptEndMs) comes after them.
		select {
		case <-a.heard:
		case <-time.After(audioStopWaitTimeout):
			s.log.Warn("transcript listener did not finish after close")
		}
	}
	s.mu.Lock()
	if s.audio == a {
		s.audio = nil
	}
	s.mu.Unlock()
	a.finish()
	s.log.Info("audio stopped", "client_id", a.owner)
}

// ReadDocument hands a dropped document to the session's agent loop, starting
// the loop if no client is connected. The session counts as live until the
// document's turn has finished, so the loop isn't stopped under it.
func (l *Live) ReadDocument(eng *canvas.Engine, doc agent.Document) {
	s := l.acquire(eng)
	done := s.loop.ReadDocument(doc)
	go func() {
		select {
		case <-done:
		case <-l.ctx.Done():
		}
		l.release(s)
	}()
}
