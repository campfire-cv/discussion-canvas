package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/agent"
	"github.com/yoavschneider/discussion-canvas/server/internal/api"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/config"
	"github.com/yoavschneider/discussion-canvas/server/internal/ids"
)

// testPage is the browser test page served at / in -serve mode.
//
//go:embed testpage.html
var testPage []byte

// benchStatic holds the infographic renderer bundled from web/ (npm run build:bench),
// so the bench draws infographics with the same D3/React code as the canvas.
//
//go:embed static
var benchStatic embed.FS

// simServer is a dev-only HTTP front for the agent loop: create a session, type
// conversation lines (each becomes a final transcript segment), watch events over SSE.
// It stands in for the mic + WS path until the real server wires sessions (WP8).
type simServer struct {
	ctx    context.Context
	deps   *simDeps
	logger *slog.Logger

	mu       sync.Mutex
	sessions map[string]*simSession
}

type simSession struct {
	eng     *canvas.Engine
	loop    *agent.Loop
	trace   *traceLog
	started time.Time
}

func runServe(ctx context.Context, addr string, logger *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	d, err := newDeps(ctx, cfg, logger)
	if err != nil {
		return err
	}
	defer d.close()

	s := &simServer{ctx: ctx, deps: d, logger: logger, sessions: map[string]*simSession{}}
	defer s.closeAll()

	srv := &http.Server{
		Addr:              addr,
		Handler:           s.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()
	host := addr
	if strings.HasPrefix(host, ":") {
		host = "localhost" + host
	}
	logger.Info("test page ready", "url", "http://"+host+"/")

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}

func (s *simServer) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(testPage)
	})
	mux.Handle("GET /static/", http.FileServerFS(benchStatic))
	mux.HandleFunc("POST /api/sessions", s.createSession)
	mux.HandleFunc("GET /api/sessions/{sessionId}", s.getSession)
	mux.HandleFunc("POST /api/sessions/{sessionId}/lines", s.addLine)
	mux.HandleFunc("POST /api/sessions/{sessionId}/flush", s.flush)
	mux.HandleFunc("POST /api/sessions/{sessionId}/focus", s.focus)
	mux.HandleFunc("GET /api/sessions/{sessionId}/events", s.events)
	mux.HandleFunc("GET /api/sessions/{sessionId}/trace", s.getTrace)
	api.RegisterVisualizationRoutes(mux, s.deps.st, s.deps.blobs) // SVG content_url + viz versions
	return mux
}

func (s *simServer) createSession(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Title   string                 `json:"title"`
		Context *canvas.SessionContext `json:"context"`
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
	}
	eng, err := canvas.CreateSession(s.ctx, s.deps.st, req.Title, req.Context)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.deps.mgr.Register(eng)
	trace := newTraceLog()
	model := &tracingModel{inner: s.deps.model, log: trace}
	loop := agent.NewLoop(s.ctx, eng, model, s.deps.reg, agent.Config{Logger: s.logger})
	sess := &simSession{eng: eng, loop: loop, trace: trace, started: time.Now()}

	s.mu.Lock()
	s.sessions[eng.Session().ID] = sess
	s.mu.Unlock()
	s.logger.Info("session created", "session_id", eng.Session().ID, "title", eng.Session().Title)
	writeJSONResp(w, http.StatusCreated, map[string]any{"session": eng.Session(), "snapshot": eng.Snapshot()})
}

func (s *simServer) getSession(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.session(w, r)
	if !ok {
		return
	}
	writeJSONResp(w, http.StatusOK, map[string]any{"session": sess.eng.Session(), "snapshot": sess.eng.Snapshot()})
}

// addLine appends one typed line as a final transcript segment and hands it to the loop,
// exactly as a final STT segment would be.
func (s *simServer) addLine(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.session(w, r)
	if !ok {
		return
	}
	var req struct {
		Speaker string `json:"speaker"`
		Text    string `json:"text"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Text) == "" {
		writeErr(w, http.StatusBadRequest, "body must be {speaker?, text}")
		return
	}
	startMs := time.Since(sess.started).Milliseconds()
	seg := canvas.TranscriptSegment{
		ID:      ids.NewSegment(),
		Text:    strings.TrimSpace(req.Text),
		StartMs: startMs,
		EndMs:   startMs + 800,
		Final:   true,
	}
	if sp := strings.TrimSpace(req.Speaker); sp != "" {
		seg.Speaker = &sp
	}
	seg, err := sess.eng.AppendTranscript(r.Context(), seg)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	sess.loop.OnSegment(seg)
	writeJSONResp(w, http.StatusAccepted, seg)
}

// flush fires a pending turn now instead of waiting for the debounce. It returns at once;
// progress shows up as events.
func (s *simServer) flush(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.session(w, r)
	if !ok {
		return
	}
	go func() {
		if err := sess.loop.Flush(s.ctx); err != nil && s.ctx.Err() == nil {
			s.logger.Warn("flush", "error", err)
		}
	}()
	w.WriteHeader(http.StatusAccepted)
}

func (s *simServer) focus(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.session(w, r)
	if !ok {
		return
	}
	var req struct {
		VizID *string `json:"viz_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "body must be {viz_id}")
		return
	}
	if err := sess.loop.OnUserFocus(req.VizID); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// getTrace returns every recorded agent step (turn inputs, model outputs, tool calls/results).
func (s *simServer) getTrace(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.session(w, r)
	if !ok {
		return
	}
	writeJSONResp(w, http.StatusOK, map[string]any{"entries": sess.trace.all()})
}

// events streams the session's ServerEvents as Server-Sent Events, replaying from
// ?after_seq=N (default 0 = the whole session) like the WS reconnect path. Agent trace
// entries (see trace.go) go on the same stream as `event: trace`, full backlog first.
func (s *simServer) events(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.session(w, r)
	if !ok {
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	after, _ := strconv.ParseInt(r.URL.Query().Get("after_seq"), 10, 64)
	ch, unsub, err := sess.eng.Subscribe(r.Context(), after)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer unsub()
	backlog, traceCh, untrace := sess.trace.subscribe()
	defer untrace()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	for _, e := range backlog {
		_, _ = fmt.Fprintf(w, "event: trace\ndata: %s\n\n", marshalTrace(e))
	}
	flusher.Flush()

	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ping.C:
			_, _ = fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		case e := <-traceCh:
			_, _ = fmt.Fprintf(w, "event: trace\ndata: %s\n\n", marshalTrace(e))
			flusher.Flush()
		case ev, ok := <-ch:
			if !ok {
				return
			}
			b, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			_, _ = fmt.Fprintf(w, "id: %d\ndata: %s\n\n", ev.Seq, b)
			flusher.Flush()
		}
	}
}

func (s *simServer) session(w http.ResponseWriter, r *http.Request) (*simSession, bool) {
	s.mu.Lock()
	sess, ok := s.sessions[r.PathValue("sessionId")]
	s.mu.Unlock()
	if !ok {
		writeErr(w, http.StatusNotFound, "unknown session (sessions live only as long as this process)")
	}
	return sess, ok
}

func (s *simServer) closeAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sess := range s.sessions {
		sess.loop.Close()
	}
}

func writeJSONResp(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSONResp(w, status, map[string]string{"error": msg})
}
