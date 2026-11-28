package research

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/config"
)

func TestNewSelectsMockOrTavily(t *testing.T) {
	if _, ok := New(config.Config{}).(*Mock); !ok {
		t.Fatal("expected *Mock when TAVILY_API_KEY is empty")
	}
	s := New(config.Config{TavilyAPIKey: "tvly-key"})
	tv, ok := s.(*Tavily)
	if !ok {
		t.Fatalf("expected *Tavily, got %T", s)
	}
	if tv.APIKey != "tvly-key" || tv.BaseURL != DefaultTavilyBaseURL {
		t.Fatalf("unexpected Tavily config: %+v", tv)
	}
}

func TestTavilyWithFakeServer(t *testing.T) {
	mock := NewMock()
	srv := NewFakeTavilyServer("tvly-secret", mock)
	defer srv.Close()

	client := &Tavily{
		APIKey:      "tvly-secret",
		BaseURL:     srv.URL,
		HTTP:        srv.Client(),
		Now:         fixedNow,
		BaseBackoff: time.Millisecond,
	}

	t.Run("default max_results and order", func(t *testing.T) {
		res, err := client.Search(context.Background(), SearchRequest{Query: "dog breed"})
		if err != nil {
			t.Fatalf("Search error = %v", err)
		}
		if len(res.Findings) != DefaultMaxResults {
			t.Fatalf("got %d findings, want %d", len(res.Findings), DefaultMaxResults)
		}
		for _, f := range res.Findings {
			if !f.RetrievedAt.Equal(fixedNow()) || f.RetrievedAt.Location() != time.UTC {
				t.Errorf("unexpected RetrievedAt: %v", f.RetrievedAt)
			}
		}
		if len(res.Sources()) != DefaultMaxResults || res.Sources()[0] != res.Findings[0].URL {
			t.Errorf("Sources() mismatch: %v", res.Sources())
		}
		if res.Answer != "" {
			t.Errorf("expected empty answer when not requested, got %q", res.Answer)
		}
	})

	t.Run("explicit max_results and domain filters", func(t *testing.T) {
		res, err := client.Search(context.Background(), SearchRequest{
			Query:          "dog breed",
			MaxResults:     2,
			IncludeDomains: []string{"wikipedia.org"},
		})
		if err != nil {
			t.Fatalf("Search error = %v", err)
		}
		if len(res.Findings) != 1 || res.Findings[0].URL == "" {
			t.Fatalf("unexpected findings: %+v", res.Findings)
		}
	})

	t.Run("unauthorized", func(t *testing.T) {
		bad := &Tavily{APIKey: "wrong", BaseURL: srv.URL, HTTP: srv.Client()}
		_, err := bad.Search(context.Background(), SearchRequest{Query: "dog breed"})
		if !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("err = %v, want ErrUnauthorized", err)
		}
	})

	t.Run("client-side validation before network", func(t *testing.T) {
		tooManyInc := make([]string, MaxIncludeDomains+1)
		tooManyExc := make([]string, MaxExcludeDomains+1)
		tests := []struct {
			name    string
			req     SearchRequest
			wantErr error
		}{
			{"blank query", SearchRequest{Query: "   "}, ErrEmptyQuery},
			{"negative max", SearchRequest{Query: "x", MaxResults: -1}, ErrInvalidLimit},
			{"over max", SearchRequest{Query: "x", MaxResults: 21}, ErrInvalidLimit},
			{"bad depth", SearchRequest{Query: "x", SearchDepth: "deep"}, ErrInvalidDepth},
			{"bad topic", SearchRequest{Query: "x", Topic: "finance"}, ErrInvalidTopic},
			{"too many include domains", SearchRequest{Query: "x", IncludeDomains: tooManyInc}, ErrTooManyDomains},
			{"too many exclude domains", SearchRequest{Query: "x", ExcludeDomains: tooManyExc}, ErrTooManyDomains},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				_, err := client.Search(context.Background(), tt.req)
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
				}
			})
		}
	})
}

func TestTavilyWireVariantsAndErrors(t *testing.T) {
	t.Run("explicit max_results on zero and tolerant response decoder", func(t *testing.T) {
		var gotBody map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/search" || r.Header.Get("Authorization") != "Bearer k" {
				t.Errorf("unexpected req: %s auth=%q", r.URL.Path, r.Header.Get("Authorization"))
			}
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"query": "berlin",
				"answer": null,
				"images": [{"url": "https://img.example/1.png", "description": "map"}],
				"results": [{"title": "Berlin", "url": "https://berlin.de", "content": "Capital", "score": 0.9}],
				"response_time": "0.42",
				"request_id": "req-1"
			}`))
		}))
		defer srv.Close()

		c := &Tavily{APIKey: "k", BaseURL: srv.URL, HTTP: srv.Client(), Now: fixedNow}
		res, err := c.Search(context.Background(), SearchRequest{Query: "berlin"})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if gotBody["max_results"] != float64(5) || gotBody["search_depth"] != "basic" || gotBody["topic"] != "general" {
			t.Fatalf("wire body defaults not sent explicitly: %+v", gotBody)
		}
		if len(res.Findings) != 1 || res.Findings[0].Snippet != "Capital" {
			t.Fatalf("unexpected result: %+v", res)
		}
	})

	t.Run("empty results is success", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"query":"obscure","results":[],"response_time":0.12}`))
		}))
		defer srv.Close()

		c := &Tavily{APIKey: "k", BaseURL: srv.URL, HTTP: srv.Client()}
		res, err := c.Search(context.Background(), SearchRequest{Query: "obscure"})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if len(res.Findings) != 0 {
			t.Fatalf("got %d findings, want 0", len(res.Findings))
		}
	})

	t.Run("malformed json returns error without partial findings", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"query":"x","results":[{`))
		}))
		defer srv.Close()

		c := &Tavily{APIKey: "k", BaseURL: srv.URL, HTTP: srv.Client()}
		res, err := c.Search(context.Background(), SearchRequest{Query: "x"})
		if err == nil || len(res.Findings) != 0 {
			t.Fatalf("res=%+v err=%v, want decode error and no findings", res, err)
		}
	})

	t.Run("non-retryable statuses", func(t *testing.T) {
		for _, code := range []int{400, 422, 432, 433, 434} {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(code)
			}))
			c := &Tavily{APIKey: "k", BaseURL: srv.URL, HTTP: srv.Client(), BaseBackoff: time.Millisecond}
			_, err := c.Search(context.Background(), SearchRequest{Query: "x"})
			srv.Close()
			if !IsUpstreamStatus(err, code) {
				t.Errorf("status %d: err = %v", code, err)
			}
			if calls.Load() != 1 {
				t.Errorf("status %d: calls = %d, want 1", code, calls.Load())
			}
		}
	})

	t.Run("5xx recovers on retry", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) < 3 {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"query":"ok","results":[{"title":"T","url":"https://e.org","content":"C","score":0.8}]}`))
		}))
		defer srv.Close()

		c := &Tavily{APIKey: "k", BaseURL: srv.URL, HTTP: srv.Client(), BaseBackoff: time.Millisecond}
		res, err := c.Search(context.Background(), SearchRequest{Query: "ok"})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if calls.Load() != 3 || len(res.Findings) != 1 {
			t.Fatalf("calls=%d findings=%d", calls.Load(), len(res.Findings))
		}
	})

	t.Run("429 exhausted retries returns ErrRateLimited", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer srv.Close()

		c := &Tavily{APIKey: "k", BaseURL: srv.URL, HTTP: srv.Client(), BaseBackoff: time.Millisecond}
		_, err := c.Search(context.Background(), SearchRequest{Query: "x"})
		if !errors.Is(err, ErrRateLimited) {
			t.Fatalf("err = %v, want ErrRateLimited", err)
		}
		if calls.Load() != 3 {
			t.Fatalf("calls = %d, want 3 (1 + 2 retries)", calls.Load())
		}
	})

	t.Run("429 Retry-After exceeds budget returns immediately", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer srv.Close()

		start := time.Now()
		c := &Tavily{APIKey: "k", BaseURL: srv.URL, HTTP: srv.Client(), Timeout: 200 * time.Millisecond}
		_, err := c.Search(context.Background(), SearchRequest{Query: "x"})
		if !errors.Is(err, ErrRateLimited) {
			t.Fatalf("err = %v, want ErrRateLimited", err)
		}
		if calls.Load() != 1 {
			t.Fatalf("calls = %d, want 1", calls.Load())
		}
		if time.Since(start) > 150*time.Millisecond {
			t.Fatalf("waited too long when Retry-After exceeded budget: %v", time.Since(start))
		}
	})

	t.Run("cancel during HTTP request", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}))
		defer srv.Close()
		defer close(release)

		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			<-started
			cancel()
		}()

		c := &Tavily{APIKey: "k", BaseURL: srv.URL, HTTP: srv.Client()}
		_, err := c.Search(ctx, SearchRequest{Query: "x"})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	})

	t.Run("cancel during backoff", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "5")
			w.WriteHeader(http.StatusTooManyRequests)
			go func() {
				time.Sleep(15 * time.Millisecond)
				cancel()
			}()
		}))
		defer srv.Close()

		c := &Tavily{APIKey: "k", BaseURL: srv.URL, HTTP: srv.Client(), Timeout: 10 * time.Second}
		_, err := c.Search(ctx, SearchRequest{Query: "x"})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	})

	t.Run("transport error recovers on retry", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				if hj, ok := w.(http.Hijacker); ok {
					if conn, _, err := hj.Hijack(); err == nil {
						conn.Close()
						return
					}
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"query":"ok","results":[{"title":"T","url":"https://e.org","content":"C","score":0.8}]}`))
		}))
		defer srv.Close()

		c := &Tavily{APIKey: "k", BaseURL: srv.URL, HTTP: srv.Client(), BaseBackoff: time.Millisecond}
		res, err := c.Search(context.Background(), SearchRequest{Query: "ok"})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if calls.Load() != 2 || len(res.Findings) != 1 {
			t.Fatalf("calls=%d findings=%d", calls.Load(), len(res.Findings))
		}
	})
}

func TestTavilyExtractRetriesAndDecodes(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if r.URL.Path != "/extract" || body["query"] != nil || body["chunks_per_source"] != nil {
			t.Errorf("path %s body %v (no query → whole page, no chunks)", r.URL.Path, body)
		}
		_, _ = w.Write([]byte(`{"results":[{"url":"https://a.org","title":"A","raw_content":"  text  "}],"failed_results":[]}`))
	}))
	defer srv.Close()
	c := &Tavily{APIKey: "k", BaseURL: srv.URL, HTTP: srv.Client(), Now: fixedNow, BaseBackoff: time.Millisecond}
	res, err := c.Extract(context.Background(), ExtractRequest{URLs: []string{"https://a.org"}})
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 || len(res.Pages) != 1 || res.Pages[0].Content != "text" || !res.Pages[0].RetrievedAt.Equal(fixedNow().UTC()) {
		t.Fatalf("calls %d, res %+v", calls.Load(), res)
	}
	if _, err := c.Extract(context.Background(), ExtractRequest{URLs: []string{"/relative"}}); !errors.Is(err, ErrInvalidURL) {
		t.Errorf("relative url err = %v", err)
	}
}

func TestMockExtract(t *testing.T) {
	m := NewMock()
	res, err := m.Extract(context.Background(), ExtractRequest{URLs: []string{"https://a.org/x", "https://down.invalid/"}, Query: "dogs"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Pages) != 1 || !strings.Contains(res.Pages[0].Content, "dogs") || len(res.Failed) != 1 {
		t.Fatalf("res = %+v", res)
	}
}
