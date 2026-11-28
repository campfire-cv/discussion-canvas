package blob

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestMemStore(t *testing.T) {
	ctx := context.Background()
	s := NewMemStore()
	key := AssetKey("s_1", "a_1")
	if key != "sessions/s_1/assets/a_1.svg" {
		t.Fatalf("key = %q", key)
	}
	if err := s.Put(ctx, key, strings.NewReader("<svg/>"), "image/svg+xml"); err != nil {
		t.Fatal(err)
	}
	rc, ct, err := s.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	rc.Close()
	if string(b) != "<svg/>" || ct != "image/svg+xml" {
		t.Fatalf("got %q %q", b, ct)
	}
	if u, _ := s.URL(ctx, key); u != "mem://"+key {
		t.Fatalf("url = %q", u)
	}
	if err := s.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Get(ctx, key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after delete: %v", err)
	}
	if err := s.Delete(ctx, key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("double delete: %v", err)
	}
	if s.Len() != 0 {
		t.Fatal("store not empty")
	}
}
