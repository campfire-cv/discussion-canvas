package logo

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestNormalizeSlug(t *testing.T) {
	for in, want := range map[string]string{
		" GoogleGemini ": "googlegemini",
		"mongodb":        "mongodb",
		"dotnet_core":    "dotnet_core",
		"":               "",
		"../etc":         "",
		"go lang":        "",
	} {
		if got := NormalizeSlug(in); got != want {
			t.Errorf("NormalizeSlug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSimpleIconsFetchesPadsAndCaches(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/go":
			w.Header().Set("Content-Type", "image/svg+xml")
			_, _ = w.Write([]byte(`<svg fill="#00ADD8" role="img" viewBox="0 0 24 24" xmlns="http://www.w3.org/2000/svg"><title>Go</title><path d="M0 0h24v24H0z"/></svg>`))
		case "/flaky":
			w.WriteHeader(http.StatusBadGateway)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	s := NewSimpleIcons(srv.URL)
	ctx := context.Background()

	svg, err := s.Logo(ctx, "Go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(svg), `viewBox="-6 -6 36 36" width="360" height="360"`) || !strings.Contains(string(svg), `#00ADD8`) {
		t.Fatalf("logo not padded or lost its colour: %s", svg)
	}
	if _, err := s.Logo(ctx, "go"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Logo(ctx, "gradium"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing logo: err = %v, want ErrNotFound", err)
	}
	if _, err := s.Logo(ctx, "gradium"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cached miss: err = %v", err)
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("server hits = %d, want 2 (hits and misses cached)", got)
	}
	// Transient failures are retried next time.
	_, _ = s.Logo(ctx, "flaky")
	_, _ = s.Logo(ctx, "flaky")
	if got := hits.Load(); got != 4 {
		t.Fatalf("server hits = %d, want 4 (server errors not cached)", got)
	}
	if _, err := s.Logo(ctx, "../x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bad slug: err = %v", err)
	}
}
