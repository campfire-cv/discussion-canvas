package research

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

var fixedNow = func() time.Time { return time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC) }

func TestMockSearch(t *testing.T) {
	tests := []struct {
		name      string
		req       SearchRequest
		wantErr   error
		wantN     int
		wantHost  string // substring of first URL
		wantAnswr bool
	}{
		{name: "keyword fixture", req: SearchRequest{Query: "Which dog breed is best for families?"}, wantN: 5, wantHost: "akc.org"},
		{name: "limit applied", req: SearchRequest{Query: "dog breed sizes", MaxResults: 2}, wantN: 2, wantHost: "akc.org"},
		{name: "include domain", req: SearchRequest{Query: "dog breed", IncludeDomains: []string{"wikipedia.org"}}, wantN: 1, wantHost: "wikipedia.org"},
		{name: "exclude domain", req: SearchRequest{Query: "dog breed", ExcludeDomains: []string{"akc.org"}}, wantN: 2, wantHost: "wikipedia.org"},
		{name: "generated fallback", req: SearchRequest{Query: "Mars rovers"}, wantN: DefaultMaxResults, wantHost: "example.org/mars-rovers"},
		{name: "answer", req: SearchRequest{Query: "coffee caffeine", IncludeAnswer: true}, wantN: 2, wantHost: "mayoclinic.org", wantAnswr: true},
		{name: "empty query", req: SearchRequest{}, wantErr: ErrEmptyQuery},
		{name: "limit too high", req: SearchRequest{Query: "x", MaxResults: 21}, wantErr: ErrInvalidLimit},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := NewMock()
			m.Now = fixedNow
			res, err := m.Search(context.Background(), tt.req)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr != nil {
				return
			}
			if len(res.Findings) != tt.wantN {
				t.Fatalf("got %d findings, want %d", len(res.Findings), tt.wantN)
			}
			if !strings.Contains(res.Findings[0].URL, tt.wantHost) {
				t.Errorf("first URL %q, want it to contain %q", res.Findings[0].URL, tt.wantHost)
			}
			for _, f := range res.Findings {
				if f.Query != tt.req.Query || !f.RetrievedAt.Equal(fixedNow()) {
					t.Errorf("finding not stamped: %+v", f)
				}
			}
			if (res.Answer != "") != tt.wantAnswr {
				t.Errorf("answer = %q, wantAnswer %v", res.Answer, tt.wantAnswr)
			}
			if got := len(res.Sources()); got != tt.wantN {
				t.Errorf("Sources() len %d", got)
			}
		})
	}
}

func TestMockDeterministicAndRecorded(t *testing.T) {
	m := NewMock()
	m.Now = fixedNow
	a, _ := m.Search(context.Background(), SearchRequest{Query: "quantum dots"})
	b, _ := m.Search(context.Background(), SearchRequest{Query: "quantum dots"})
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	if !bytes.Equal(ja, jb) {
		t.Fatal("same query produced different results")
	}
	if n := len(m.Calls()); n != 2 {
		t.Fatalf("Calls() = %d, want 2", n)
	}
}

func TestMockErrAndCancel(t *testing.T) {
	m := NewMock()
	m.Err = ErrRateLimited
	if _, err := m.Search(context.Background(), SearchRequest{Query: "x"}); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %v", err)
	}

	m = NewMock()
	m.Latency = time.Second
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := m.Search(ctx, SearchRequest{Query: "x"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestFakeTavilyServer(t *testing.T) {
	srv := NewFakeTavilyServer("tvly-test", NewMock())
	defer srv.Close()

	post := func(key string, body any) *http.Response {
		t.Helper()
		buf, _ := json.Marshal(body)
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/search", bytes.NewReader(buf))
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	tests := []struct {
		name string
		key  string
		body any
		code int
	}{
		{"ok", "tvly-test", SearchRequest{Query: "dog breed", MaxResults: 3}.ToTavily(), http.StatusOK},
		{"no auth", "", TavilyRequest{Query: "dog breed"}, http.StatusUnauthorized},
		{"wrong key", "tvly-nope", TavilyRequest{Query: "dog breed"}, http.StatusUnauthorized},
		{"empty query", "tvly-test", TavilyRequest{}, http.StatusBadRequest},
		{"bad depth", "tvly-test", TavilyRequest{Query: "x", SearchDepth: "deep"}, http.StatusBadRequest},
		{"too many", "tvly-test", TavilyRequest{Query: "x", MaxResults: 50}, http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := post(tt.key, tt.body)
			defer resp.Body.Close()
			if resp.StatusCode != tt.code {
				t.Fatalf("status %d, want %d", resp.StatusCode, tt.code)
			}
			if tt.code != http.StatusOK {
				return
			}
			var tr TavilyResponse
			if err := json.NewDecoder(resp.Body).Decode(&tr); err != nil {
				t.Fatal(err)
			}
			res := FromTavily(tr, fixedNow())
			if len(res.Findings) != 3 || res.Findings[0].Snippet == "" || res.Findings[0].Score <= 0 {
				t.Fatalf("unexpected findings: %+v", res.Findings)
			}
		})
	}

	t.Run("rate limited", func(t *testing.T) {
		m := NewMock()
		m.Err = ErrRateLimited
		srv := NewFakeTavilyServer("k", m)
		defer srv.Close()
		buf, _ := json.Marshal(TavilyRequest{Query: "x"})
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/search", bytes.NewReader(buf))
		req.Header.Set("Authorization", "Bearer k")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("status %d", resp.StatusCode)
		}
	})
}
