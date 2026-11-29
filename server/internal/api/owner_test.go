package api

import (
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/store"
)

func TestSessionRoutesRequireOwnership(t *testing.T) {
	st := store.NewMem()
	mux := http.NewServeMux()
	RegisterSessionRoutes(mux, st, canvas.NewManager(st), nil, nil)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	newClient := func() *http.Client {
		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		return &http.Client{Jar: jar}
	}
	call := func(c *http.Client, method, path string) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(""))
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	owner, other, anonymous := newClient(), newClient(), &http.Client{}
	code, sess := call(owner, http.MethodPost, "/api/sessions")
	if code != http.StatusCreated {
		t.Fatalf("create = %d", code)
	}
	id := sess["id"].(string)
	if _, leaked := sess["OwnerHash"]; leaked {
		t.Fatal("owner hash serialized to the client")
	}

	if code, _ := call(owner, http.MethodGet, "/api/sessions/"+id); code != http.StatusOK {
		t.Errorf("owner GET = %d, want 200", code)
	}
	if code, _ := call(owner, http.MethodGet, "/api/sessions/"+id+"/canvas"); code != http.StatusOK {
		t.Errorf("owner canvas = %d, want 200", code)
	}
	if _, list := call(owner, http.MethodGet, "/api/sessions"); len(list["items"].([]any)) != 1 {
		t.Errorf("owner list = %v, want its one session", list)
	}

	for name, c := range map[string]*http.Client{"other": other, "anonymous": anonymous} {
		for _, p := range []struct{ method, path string }{
			{http.MethodGet, "/api/sessions/" + id},
			{http.MethodGet, "/api/sessions/" + id + "/canvas"},
			{http.MethodDelete, "/api/sessions/" + id},
		} {
			if code, _ := call(c, p.method, p.path); code != http.StatusNotFound {
				t.Errorf("%s %s %s = %d, want 404", name, p.method, p.path, code)
			}
		}
		if _, list := call(c, http.MethodGet, "/api/sessions"); len(list["items"].([]any)) != 0 {
			t.Errorf("%s list = %v, want empty", name, list)
		}
	}

	if code, _ := call(owner, http.MethodDelete, "/api/sessions/"+id); code != http.StatusNoContent {
		t.Errorf("owner DELETE = %d, want 204", code)
	}
}
