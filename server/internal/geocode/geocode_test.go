package geocode

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestNominatim(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("User-Agent") == "" {
			t.Error("missing User-Agent")
		}
		switch r.URL.Query().Get("q") {
		case "Weserstraße 166, Berlin":
			_, _ = w.Write([]byte(`[{"lat":"52.4834","lon":"13.4412"}]`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	defer srv.Close()
	n := NewNominatim(srv.URL)
	n.Interval = 0
	ctx := context.Background()

	p, err := n.Geocode(ctx, "Weserstraße 166, Berlin")
	if err != nil || p.Lat != 52.4834 || p.Lon != 13.4412 {
		t.Fatalf("Geocode = %+v, %v", p, err)
	}
	if _, err := n.Geocode(ctx, "  weserstraße 166,   berlin "); err != nil || calls.Load() != 1 {
		t.Fatalf("expected a cached answer, calls=%d err=%v", calls.Load(), err)
	}
	if _, err := n.Geocode(ctx, "Nowhere 1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}
