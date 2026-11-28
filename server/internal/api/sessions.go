package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/store"
)

// Limits from CreateSessionRequest / SessionContext in api/openapi.yaml.
const (
	maxTitleRunes   = 200
	maxContextRunes = 20000
	maxContextURLs  = 20
	maxSessionBody  = 64 << 10
)

// RegisterSessionRoutes mounts the session endpoints. engines must be the
// manager the WebSocket handler uses, so a new session is live at once.
func RegisterSessionRoutes(mux *http.ServeMux, st store.Store, engines *canvas.Manager) {
	h := &sessionHandlers{st: st, engines: engines}
	mux.HandleFunc("POST /api/sessions", h.create)
	mux.HandleFunc("GET /api/sessions", h.list)
	mux.HandleFunc("GET /api/sessions/{sessionId}", h.get)
	mux.HandleFunc("GET /api/sessions/{sessionId}/canvas", h.canvas)
}

type sessionHandlers struct {
	st      store.Store
	engines *canvas.Manager
}

type createSessionRequest struct {
	Title   string                 `json:"title"`
	Context *canvas.SessionContext `json:"context"`
}

func (h *sessionHandlers) create(w http.ResponseWriter, r *http.Request) {
	var req createSessionRequest
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSessionBody))
	if err != nil {
		writeError(w, http.StatusRequestEntityTooLarge, "invalid_request", "request body too large")
		return
	}
	if len(strings.TrimSpace(string(body))) > 0 { // no body = blank canvas
		dec := json.NewDecoder(strings.NewReader(string(body)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "invalid JSON body: "+err.Error())
			return
		}
	}
	if msg := validateCreate(req); msg != "" {
		writeError(w, http.StatusBadRequest, "invalid_request", msg)
		return
	}
	eng, err := canvas.CreateSession(r.Context(), h.st, strings.TrimSpace(req.Title), req.Context)
	if err != nil {
		writeReadError(w, r, err)
		return
	}
	h.engines.Register(eng)
	sess := withCounts(eng)
	w.Header().Set("Location", "/api/sessions/"+sess.ID)
	writeJSON(w, http.StatusCreated, sess)
}

func validateCreate(req createSessionRequest) string {
	if utf8.RuneCountInString(req.Title) > maxTitleRunes {
		return fmt.Sprintf("title is longer than %d characters", maxTitleRunes)
	}
	if req.Context == nil {
		return ""
	}
	if utf8.RuneCountInString(req.Context.Text) > maxContextRunes {
		return fmt.Sprintf("context.text is longer than %d characters", maxContextRunes)
	}
	if len(req.Context.URLs) > maxContextURLs {
		return fmt.Sprintf("context.urls has more than %d entries", maxContextURLs)
	}
	for _, raw := range req.Context.URLs {
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Sprintf("context.urls: %q is not an http(s) URL", raw)
		}
	}
	return ""
}

func (h *sessionHandlers) list(w http.ResponseWriter, r *http.Request) {
	limit := 20
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 100 {
			writeError(w, http.StatusBadRequest, "invalid_request", "limit must be between 1 and 100")
			return
		}
		limit = n
	}
	sessions, next, err := h.st.ListSessions(r.Context(), limit, r.URL.Query().Get("cursor"))
	if errors.Is(err, store.ErrInvalidCursor) {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid cursor")
		return
	}
	if err != nil {
		writeReadError(w, r, err)
		return
	}
	items := make([]canvas.SessionSummary, 0, len(sessions))
	for _, s := range sessions {
		items = append(items, s.Summary())
	}
	var nextCursor *string
	if next != "" {
		nextCursor = &next
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "next_cursor": nextCursor})
}

func (h *sessionHandlers) get(w http.ResponseWriter, r *http.Request) {
	eng, err := h.engines.Get(r.Context(), r.PathValue("sessionId"))
	if err != nil {
		writeReadError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, withCounts(eng))
}

func (h *sessionHandlers) canvas(w http.ResponseWriter, r *http.Request) {
	eng, err := h.engines.Get(r.Context(), r.PathValue("sessionId"))
	if err != nil {
		writeReadError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, eng.Snapshot())
}

// withCounts returns the session with live topic/viz counts from the engine.
func withCounts(eng *canvas.Engine) canvas.Session {
	sess := eng.Session()
	snap := eng.Snapshot()
	sess.TopicCount = len(snap.Topics)
	sess.VizCount = len(snap.Visualizations)
	if sess.Context == nil {
		sess.Context = []canvas.ContextEntry{}
	}
	return sess
}
