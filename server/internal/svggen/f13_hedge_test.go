package svggen

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// hedgeServer answers key "slow" after delay and key "fast" at once.
func hedgeServer(t *testing.T, delay time.Duration) (*httptest.Server, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	var slow, fast atomic.Int32
	body := `{"choices":[{"message":{"content":"<svg xmlns=\"http://www.w3.org/2000/svg\" viewBox=\"0 0 10 10\"><rect width=\"5\" height=\"5\"/></svg>"}}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer slow":
			slow.Add(1)
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return
			}
		case "Bearer fast":
			fast.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, &slow, &fast
}

func hedgeClient(srv *httptest.Server, hedgeAfter time.Duration) *F13 {
	return &F13{
		BaseURL: srv.URL, HTTP: srv.Client(), HedgeAfter: hedgeAfter, MaxRetries: -1,
		queues: []f13Queue{{apiKey: "slow"}, {apiKey: "fast"}}, // round robin: first request goes to "slow"
	}
}

func TestF13HedgesSlowLeadDrawing(t *testing.T) {
	srv, slow, fast := hedgeServer(t, 5*time.Second)
	f := hedgeClient(srv, 150*time.Millisecond)
	start := time.Now()
	res, err := f.Generate(context.Background(), Request{Title: "Mountains", Priority: PriorityHero})
	if err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("hedged drawing took %v; want ~150 ms (the fast key)", took)
	}
	if slow.Load() != 1 || fast.Load() != 1 || len(res.SVG) == 0 {
		t.Errorf("slow=%d fast=%d svg=%d bytes", slow.Load(), fast.Load(), len(res.SVG))
	}
	// The losing request was cancelled and gave its slot back.
	time.Sleep(50 * time.Millisecond)
	f.startMu.Lock()
	defer f.startMu.Unlock()
	for _, q := range f.queues {
		if q.inFlight != 0 {
			t.Errorf("key %s still has %d in flight", q.apiKey, q.inFlight)
		}
	}
}

func TestF13DoesNotHedgeOrdinaryIllustrations(t *testing.T) {
	srv, slow, fast := hedgeServer(t, 400*time.Millisecond)
	f := hedgeClient(srv, 50*time.Millisecond)
	if _, err := f.Generate(context.Background(), Request{Title: "Icon"}); err != nil { // priority 0
		t.Fatal(err)
	}
	if slow.Load() != 1 || fast.Load() != 0 {
		t.Errorf("ordinary drawing hedged: slow=%d fast=%d", slow.Load(), fast.Load())
	}
}

func TestF13HedgeOff(t *testing.T) {
	srv, _, fast := hedgeServer(t, 300*time.Millisecond)
	f := hedgeClient(srv, -1)
	if _, err := f.Generate(context.Background(), Request{Title: "Mountains", Priority: PriorityHero}); err != nil {
		t.Fatal(err)
	}
	if fast.Load() != 0 {
		t.Error("hedged although HedgeAfter < 0")
	}
}
