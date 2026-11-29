package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/yoavschneider/discussion-canvas/server/internal/agent"
	"github.com/yoavschneider/discussion-canvas/server/internal/blob"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
	"github.com/yoavschneider/discussion-canvas/server/internal/store"
)

func newSessionServer(t *testing.T) (*httptest.Server, *store.Mem) {
	t.Helper()
	st := store.NewMem()
	engines := canvas.NewManager(st)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	live := NewLive(ctx, LiveDeps{Engines: engines, Tools: mcp.NewRegistry(), Model: agent.NewScripted()})
	t.Cleanup(live.Close)
	mux := http.NewServeMux()
	RegisterSessionRoutes(mux, st, engines, blob.NewMemStore(), live)
	live.Register(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, st
}

func do(t *testing.T, method, url, body string) (*http.Response, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("%s %s: non-JSON body %q", method, url, raw)
		}
	}
	return resp, out
}

func TestCreateBlankSessionAndConnect(t *testing.T) {
	srv, _ := newSessionServer(t)
	resp, sess := do(t, http.MethodPost, srv.URL+"/api/sessions", "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("status %d: %v", resp.StatusCode, sess)
	}
	id, _ := sess["id"].(string)
	if !strings.HasPrefix(id, "s_") || resp.Header.Get("Location") != "/api/sessions/"+id {
		t.Errorf("id %q, Location %q", id, resp.Header.Get("Location"))
	}
	for _, key := range []string{"title", "status", "created_at", "updated_at", "topic_count", "viz_count", "context", "ws_url"} {
		if _, ok := sess[key]; !ok {
			t.Errorf("session JSON missing %q: %v", key, sess)
		}
	}
	if sess["ws_url"] != "/ws/sessions/"+id || sess["status"] != canvas.SessionIdle || len(sess["context"].([]any)) != 0 {
		t.Errorf("session = %v", sess)
	}

	// The new session is immediately live on the WebSocket.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+sess["ws_url"].(string), nil)
	if err != nil {
		t.Fatalf("dial ws_url: %v", err)
	}
	defer conn.CloseNow()
	_, data, err := conn.Read(ctx)
	if err != nil || !strings.Contains(string(data), `"type":"canvas.snapshot"`) {
		t.Fatalf("first frame %s (%v)", data, err)
	}
}

func TestCreateSessionWithContext(t *testing.T) {
	srv, _ := newSessionServer(t)
	resp, sess := do(t, http.MethodPost, srv.URL+"/api/sessions",
		`{"title":"Choosing a family dog","context":{"text":"two kids, small flat","urls":["https://www.akc.org/dog-breeds/"]}}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("status %d: %v", resp.StatusCode, sess)
	}
	ctxs := sess["context"].([]any)
	if sess["title"] != "Choosing a family dog" || len(ctxs) != 1 || ctxs[0].(map[string]any)["added_at"] == nil {
		t.Errorf("session = %v", sess)
	}

	resp, got := do(t, http.MethodGet, srv.URL+"/api/sessions/"+sess["id"].(string), "")
	if resp.StatusCode != http.StatusOK || got["title"] != "Choosing a family dog" {
		t.Errorf("GET session: %d %v", resp.StatusCode, got)
	}
	resp, snap := do(t, http.MethodGet, srv.URL+"/api/sessions/"+sess["id"].(string)+"/canvas", "")
	if resp.StatusCode != http.StatusOK || snap["session_id"] != sess["id"] {
		t.Errorf("GET canvas: %d %v", resp.StatusCode, snap)
	}
}

func TestCreateSessionValidation(t *testing.T) {
	srv, _ := newSessionServer(t)
	for name, body := range map[string]string{
		"bad json":      `{"title":`,
		"unknown field": `{"titel":"x"}`,
		"long title":    `{"title":"` + strings.Repeat("a", 201) + `"}`,
		"bad url":       `{"context":{"urls":["javascript:alert(1)"]}}`,
		"too many urls": `{"context":{"urls":[` + strings.TrimSuffix(strings.Repeat(`"https://a.example",`, 21), ",") + `]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			resp, out := do(t, http.MethodPost, srv.URL+"/api/sessions", body)
			errObj, _ := out["error"].(map[string]any)
			if resp.StatusCode != http.StatusBadRequest || errObj["code"] != "invalid_request" {
				t.Errorf("status %d, body %v", resp.StatusCode, out)
			}
		})
	}
	if resp, _ := do(t, http.MethodPost, srv.URL+"/api/sessions", `{}`); resp.StatusCode != http.StatusCreated {
		t.Errorf(`"{}" should create a blank canvas, got %d`, resp.StatusCode)
	}
}

func TestGetUnknownSession(t *testing.T) {
	srv, _ := newSessionServer(t)
	for _, path := range []string{"/api/sessions/s_nope", "/api/sessions/s_nope/canvas"} {
		resp, out := do(t, http.MethodGet, srv.URL+path, "")
		if resp.StatusCode != http.StatusNotFound || out["error"].(map[string]any)["code"] != "not_found" {
			t.Errorf("%s: %d %v", path, resp.StatusCode, out)
		}
	}
}

// Deleting takes the session's documents, its asset bytes and its cached
// engine with it. Wired here rather than through newSessionServer so the test
// can look inside the blob store.
func TestDeleteSession(t *testing.T) {
	st := store.NewMem()
	blobs := blob.NewMemStore()
	engines := canvas.NewManager(st)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	live := NewLive(ctx, LiveDeps{Engines: engines, Tools: mcp.NewRegistry(), Model: agent.NewScripted()})
	t.Cleanup(live.Close)
	mux := http.NewServeMux()
	RegisterSessionRoutes(mux, st, engines, blobs, live)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	_, sess := do(t, http.MethodPost, srv.URL+"/api/sessions", `{"title":"to delete"}`)
	id := sess["id"].(string)
	_, keep := do(t, http.MethodPost, srv.URL+"/api/sessions", `{"title":"to keep"}`)

	// One asset, with bytes behind it, as a generated SVG leaves.
	key := blob.AssetKey(id, "a_1")
	if err := blobs.Put(ctx, key, strings.NewReader("<svg/>"), "image/svg+xml"); err != nil {
		t.Fatal(err)
	}
	if err := st.PutAsset(ctx, &canvas.Asset{ID: "a_1", SessionID: id, BlobKey: key}); err != nil {
		t.Fatal(err)
	}

	resp, out := do(t, http.MethodDelete, srv.URL+"/api/sessions/"+id, "")
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete: %d %v", resp.StatusCode, out)
	}
	if n := blobs.Len(); n != 0 {
		t.Errorf("asset bytes left in storage: %d blobs", n)
	}
	if _, err := st.GetSession(ctx, id); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("session still in the store: %v", err)
	}
	// Not just the store: the manager must have dropped its cached engine, or
	// GET would still answer from memory.
	if resp, _ := do(t, http.MethodGet, srv.URL+"/api/sessions/"+id, ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("GET after delete: %d, want 404", resp.StatusCode)
	}
	if resp, _ := do(t, http.MethodDelete, srv.URL+"/api/sessions/"+id, ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("second delete: %d, want 404", resp.StatusCode)
	}

	// The other session is untouched.
	_, page := do(t, http.MethodGet, srv.URL+"/api/sessions", "")
	items := page["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["id"] != keep["id"] {
		t.Errorf("list after delete = %v", page)
	}
}

// Creating a canvas collects the blank ones page loads leave behind — but not
// the ones with something on them, and not one someone is still connected to.
func TestCreateSessionCollectsEmptyOnes(t *testing.T) {
	srv, st := newSessionServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	old := time.Now().Add(-2 * time.Hour)
	blank := func(id string, vizCount int) *canvas.Session {
		return &canvas.Session{
			ID: id, Title: canvas.UntitledSession, Status: canvas.SessionIdle,
			CreatedAt: old, UpdatedAt: old, VizCount: vizCount,
			Context: []canvas.ContextEntry{}, WSURL: "/ws/sessions/" + id, OwnerHash: testOwnerHash,
		}
	}
	stale, inUse, hasContent := blank("s_stale", 0), blank("s_inuse", 0), blank("s_content", 3)
	for _, s := range []*canvas.Session{stale, inUse, hasContent} {
		if err := st.CreateSession(ctx, s); err != nil {
			t.Fatal(err)
		}
	}

	// A client on s_inuse: empty and stale, but someone is looking at it.
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+inUse.WSURL, nil)
	if err != nil {
		t.Fatalf("dial %s: %v", inUse.WSURL, err)
	}
	defer conn.CloseNow()
	if _, _, err := conn.Read(ctx); err != nil { // the snapshot: now it is live
		t.Fatalf("read snapshot: %v", err)
	}

	if resp, out := do(t, http.MethodPost, srv.URL+"/api/sessions", ""); resp.StatusCode != http.StatusCreated {
		t.Fatalf("create: %d %v", resp.StatusCode, out)
	}

	// The sweep runs in the background, so wait for it rather than assume.
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, err := st.GetSession(ctx, stale.ID)
		if errors.Is(err, store.ErrNotFound) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("stale empty session was not collected")
		}
		time.Sleep(10 * time.Millisecond)
	}

	for _, s := range []*canvas.Session{inUse, hasContent} {
		if _, err := st.GetSession(ctx, s.ID); err != nil {
			t.Errorf("%s should have survived the sweep: %v", s.ID, err)
		}
	}
}

func TestListSessionsNonEmpty(t *testing.T) {
	srv, st := newSessionServer(t)
	ctx := context.Background()
	now := time.Now()
	for _, s := range []*canvas.Session{
		{ID: "s_blank", Title: canvas.UntitledSession, Status: canvas.SessionIdle, CreatedAt: now, UpdatedAt: now, Context: []canvas.ContextEntry{}, OwnerHash: testOwnerHash},
		{ID: "s_drawn", Title: canvas.UntitledSession, Status: canvas.SessionIdle, CreatedAt: now.Add(-time.Minute), UpdatedAt: now, VizCount: 2, Context: []canvas.ContextEntry{}, OwnerHash: testOwnerHash},
	} {
		if err := st.CreateSession(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	_, all := do(t, http.MethodGet, srv.URL+"/api/sessions", "")
	if n := len(all["items"].([]any)); n != 2 {
		t.Errorf("unfiltered list = %d items, want 2", n)
	}
	for _, q := range []string{"?nonempty=true", "?nonempty=1"} {
		_, page := do(t, http.MethodGet, srv.URL+"/api/sessions"+q, "")
		items := page["items"].([]any)
		if len(items) != 1 || items[0].(map[string]any)["id"] != "s_drawn" {
			t.Errorf("%s = %v, want only s_drawn", q, page)
		}
	}
}

func TestListSessions(t *testing.T) {
	srv, _ := newSessionServer(t)
	for _, title := range []string{"first", "second", "third"} {
		do(t, http.MethodPost, srv.URL+"/api/sessions", `{"title":"`+title+`"}`)
	}
	resp, page := do(t, http.MethodGet, srv.URL+"/api/sessions?limit=2", "")
	items := page["items"].([]any)
	if resp.StatusCode != http.StatusOK || len(items) != 2 || page["next_cursor"] == nil {
		t.Fatalf("page 1: %d %v", resp.StatusCode, page)
	}
	if _, has := items[0].(map[string]any)["context"]; has {
		t.Error("list items are SessionSummary (no context)")
	}
	_, page2 := do(t, http.MethodGet, srv.URL+"/api/sessions?limit=2&cursor="+page["next_cursor"].(string), "")
	if n := len(page2["items"].([]any)); n != 1 || page2["next_cursor"] != nil {
		t.Errorf("page 2: %v", page2)
	}
	for _, q := range []string{"?limit=0", "?limit=101", "?cursor=@@@"} {
		if resp, _ := do(t, http.MethodGet, srv.URL+"/api/sessions"+q, ""); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", q, resp.StatusCode)
		}
	}
}
