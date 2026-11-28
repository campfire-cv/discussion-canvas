package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/yoavschneider/discussion-canvas/server/internal/agent"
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
	RegisterSessionRoutes(mux, st, engines)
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
