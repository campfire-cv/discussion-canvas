package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/yoavschneider/discussion-canvas/server/internal/blob"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/store"
)

func TestHealthEndpoint(t *testing.T) {
	st := store.NewMem()
	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	rec := httptest.NewRecorder()
	newMux(st, blob.NewMemStore(), canvas.NewManager(st), nil, true).ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q", ct)
	}
	if body := rec.Body.String(); body != `{"status":"ok"}` {
		t.Errorf("body = %q", body)
	}
}
