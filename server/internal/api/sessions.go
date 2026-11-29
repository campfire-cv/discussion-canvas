package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/yoavschneider/discussion-canvas/server/internal/blob"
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

const (
	// How long a delete may spend on the store and the blobs once it has
	// started, independent of the client's request.
	deleteTimeout = 30 * time.Second

	// How long an untitled, empty canvas is kept before it is collected. Long
	// enough that a canvas opened and left alone for a while is still there,
	// short enough that the leftovers of a day's page loads do not pile up.
	emptySessionTTL = 30 * time.Minute
	// Work per created session, so one page load never pays for a long sweep.
	maxCollectPerCreate = 25
	collectTimeout      = 2 * time.Minute
)

// LiveSessions is the part of *Live that the session routes need: stop the
// runtime (agent loop, audio) of a session that is going away, and tell
// whether a session is in use, so collecting leftovers leaves it alone.
type LiveSessions interface {
	Drop(sessionID string)
	IsLive(sessionID string) bool
}

// RegisterSessionRoutes mounts the session endpoints. engines must be the
// manager the WebSocket handler uses, so a new session is live at once.
// blobs and live are only used by DELETE, and may be nil: without blobs the
// session's asset bytes are left in storage, without live its agent loop keeps
// running until it goes idle.
func RegisterSessionRoutes(mux *http.ServeMux, st store.Store, engines *canvas.Manager, blobs blob.BlobStore, live LiveSessions) {
	h := &sessionHandlers{st: st, engines: engines, blobs: blobs, live: live}
	mux.HandleFunc("POST /api/sessions", h.create)
	mux.HandleFunc("GET /api/sessions", h.list)
	mux.HandleFunc("GET /api/sessions/{sessionId}", h.get)
	mux.HandleFunc("GET /api/sessions/{sessionId}/canvas", h.canvas)
	mux.HandleFunc("DELETE /api/sessions/{sessionId}", h.delete)
}

type sessionHandlers struct {
	st      store.Store
	engines *canvas.Manager
	blobs   blob.BlobStore
	live    LiveSessions
}

type createSessionRequest struct {
	Title   string                 `json:"title"`
	Context *canvas.SessionContext `json:"context"`
}

// Whole-body read deadlines. http.MaxBytesReader caps size only, so a client
// sending one byte at a time could hold a connection indefinitely; these
// bound the elapsed time for reading a request body.
const (
	sessionBodyTimeout  = 10 * time.Second
	documentBodyTimeout = 3 * time.Minute // maxDocumentBytes at roughly 0.7 Mbit/s
)

// limitBodyReadTime sets an absolute deadline for reading the rest of the
// request from its connection. The server resets it when the next request on
// the connection starts. Writers that do not support deadlines are ignored.
func limitBodyReadTime(w http.ResponseWriter, d time.Duration) {
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(d))
}

func (h *sessionHandlers) create(w http.ResponseWriter, r *http.Request) {
	var req createSessionRequest
	limitBodyReadTime(w, sessionBodyTimeout)
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSessionBody))
	if err != nil {
		var tooBig *http.MaxBytesError
		if !errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestTimeout, "invalid_request", "could not read the request body in time")
			return
		}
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
	owner, err := ensureOwner(w, r)
	if err != nil {
		slog.ErrorContext(r.Context(), "issue session owner", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "could not create the session")
		return
	}
	eng, err := canvas.CreateOwnedSession(r.Context(), h.st, owner, strings.TrimSpace(req.Title), req.Context)
	if err != nil {
		writeReadError(w, r, err)
		return
	}
	h.engines.Register(eng)
	sess := withCounts(eng)
	// A new canvas is also when the old blank ones are worth collecting.
	h.collectEmpty(r.Context(), sess.ID)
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
	owner := requestOwner(r)
	if owner == "" { // no identity, so no sessions to list
		writeJSON(w, http.StatusOK, map[string]any{"items": []canvas.SessionSummary{}, "next_cursor": (*string)(nil)})
		return
	}
	limit := 20
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 100 {
			writeError(w, http.StatusBadRequest, "invalid_request", "limit must be between 1 and 100")
			return
		}
		limit = n
	}
	sessions, next, err := h.st.ListSessions(r.Context(), store.SessionList{
		Limit:  limit,
		Cursor: r.URL.Query().Get("cursor"),
		// Only the caller's own canvases are listed.
		OwnerHash: owner,
		// Every load of a blank canvas leaves a session behind, so a picker
		// asks for the ones with something on them.
		NonEmpty: r.URL.Query().Get("nonempty") == "true" || r.URL.Query().Get("nonempty") == "1",
	})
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
	if !ownsSession(r, eng.Session()) {
		writeSessionNotFound(w)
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
	if !ownsSession(r, eng.Session()) {
		writeSessionNotFound(w)
		return
	}
	writeJSON(w, http.StatusOK, eng.Snapshot())
}

// delete removes a session and everything scoped to it: topics,
// visualizations and their versions, layout, transcript, events, asset
// metadata (`Store.DeleteSession`) and the asset bytes behind it.
//
// The live runtime goes first, so an agent turn in flight cannot write new
// documents for a session that is being deleted.
//
// The deleting itself runs on a context detached from the request: a client
// that navigates away or reloads the moment it clicks delete cancels its
// request context, and a cascade cut off halfway leaves a session's documents
// behind. The client may miss the answer; the deletion still finishes.
func (h *sessionHandlers) delete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("sessionId")
	if sess, err := h.st.GetSession(r.Context(), id); err != nil {
		writeReadError(w, r, err)
		return
	} else if !ownsSession(r, *sess) {
		writeSessionNotFound(w)
		return
	}

	if h.live != nil {
		h.live.Drop(id) // stops the agent loop and any audio stream
	}
	h.engines.Forget(id) // drop the cached engine, so nothing writes it back

	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), deleteTimeout)
	defer cancel()

	h.deleteAssetBlobs(ctx, id)

	err := h.st.DeleteSession(ctx, id)
	// Forget again now the documents are gone: an Engine loaded between the
	// first Forget and the cascade would otherwise stay cached.
	h.engines.Forget(id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		slog.ErrorContext(ctx, "delete session", "session_id", id, "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "could not delete the session")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// collectEmpty deletes the blank canvases left behind by page loads: untitled,
// no topics, no visualizations, untouched for emptySessionTTL, and not live
// here. Triggered by creating a session — the moment one more leftover is
// about to be made — and run in the background, so a page load never waits
// for it. Nothing is reported to the caller: it is housekeeping, and the
// canvas it just created is unaffected.
//
// `except` is the session that this request created: it is untitled and empty
// too, and only its timestamp keeps it out of the sweep.
func (h *sessionHandlers) collectEmpty(reqCtx context.Context, except string) {
	// Detached from the request: the client has its answer and goes away.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(reqCtx), collectTimeout)

	go func() {
		defer cancel()
		started := time.Now()
		ids, err := h.st.EmptySessionIDs(ctx, started.Add(-emptySessionTTL), maxCollectPerCreate)
		if err != nil {
			slog.WarnContext(ctx, "find empty sessions", "error", err)
			return
		}
		deleted, skipped := 0, 0
		for _, id := range ids {
			if id == except || (h.live != nil && h.live.IsLive(id)) {
				skipped++
				continue
			}
			h.engines.Forget(id)
			h.deleteAssetBlobs(ctx, id)
			err := h.st.DeleteSession(ctx, id)
			h.engines.Forget(id)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				slog.WarnContext(ctx, "collect empty session", "session_id", id, "error", err)
				continue
			}
			deleted++
		}
		if deleted > 0 || skipped > 0 {
			slog.InfoContext(ctx, "collected empty sessions",
				"deleted", deleted, "skipped_live", skipped, "ms", time.Since(started).Milliseconds())
		}
	}()
}

// deleteAssetBlobs removes the stored bytes of a session's assets. Errors are
// logged, not returned: an orphaned blob is better than a session that cannot
// be deleted, and the metadata that pointed at it is about to go.
func (h *sessionHandlers) deleteAssetBlobs(ctx context.Context, sessionID string) {
	if h.blobs == nil {
		return
	}
	cursor := ""
	for page := 0; page < 100; page++ { // bounded: ~5k assets, then give up
		assets, next, err := h.st.ListAssets(ctx, sessionID, "", 50, cursor)
		if err != nil {
			slog.ErrorContext(ctx, "list session assets for delete", "session_id", sessionID, "error", err)
			return
		}
		for _, a := range assets {
			key := a.BlobKey
			if key == "" { // older assets stored no key; derive the canonical one
				key = blob.AssetKey(sessionID, a.ID)
			}
			if err := h.blobs.Delete(ctx, key); err != nil && !errors.Is(err, blob.ErrNotFound) {
				slog.WarnContext(ctx, "delete asset bytes", "session_id", sessionID, "key", key, "error", err)
			}
		}
		if next == "" {
			return
		}
		cursor = next
	}
	slog.WarnContext(ctx, "stopped deleting asset bytes after 100 pages", "session_id", sessionID)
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
