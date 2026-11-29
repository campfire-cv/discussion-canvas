package svggen

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/yoavschneider/discussion-canvas/server/internal/config"
	"github.com/yoavschneider/discussion-canvas/server/internal/research"
)

const sampleEspressoSVG = `<svg xmlns="http://www.w3.org/2000/svg" width="120" height="80" viewBox="0 0 120 80"><rect x="10" y="10" width="84" height="12"/><rect x="10" y="30" width="36" height="12"/></svg>`

func TestNewSelectsMockOrF13(t *testing.T) {
	if _, ok := New(config.Config{}).(*Mock); !ok {
		t.Fatal("expected *Mock when F13_API_KEY is empty")
	}
	g := New(config.Config{
		F13APIKey:     "esp-key",
		F13BaseURL:    DefaultF13BaseURL,
		AssetMaxBytes: 1024 * 1024,
	})
	f, ok := g.(*F13)
	if !ok {
		t.Fatalf("expected *F13, got %T", g)
	}
	if f.APIKey != "esp-key" || f.MaxAssetBytes != 1024*1024 {
		t.Fatalf("unexpected F13 config: %+v", f)
	}
}

func TestF13RequestEncodingAndRawOrFencedSVG(t *testing.T) {
	tests := []struct {
		name            string
		req             Request
		content         string
		wantPromptParts []string
		wantW, wantH    int
	}{
		{
			name: "raw svg for chart keeps values and excludes ids",
			req: Request{
				SessionID: "s_secret_local",
				TopicID:   "t_secret_local",
				Title:     "Survey votes",
				Prompt:    "show poll results",
				Style:     StyleChart,
				Unit:      "votes",
				Series:    []Point{{Label: "Yes", Value: 42}, {Label: "No", Value: 18}},
				Findings: []research.Finding{
					{Title: "Poll", URL: "https://poll.example/1", Snippet: "Sample size 60."},
				},
			},
			content:         sampleEspressoSVG,
			wantPromptParts: []string{"Survey votes", "Yes: 42 votes", "No: 18 votes", "Sample size 60."},
			wantW:           120,
			wantH:           80,
		},
		{
			name: "fenced svg for diagram keeps ordered steps",
			req: Request{
				Title: "Adoption process",
				Style: StyleDiagram,
				Steps: []string{"Apply", "Home visit", "Adopt"},
			},
			content:         "```svg\n" + sampleEspressoSVG + "\n```",
			wantPromptParts: []string{"Adoption process", "1. Apply", "2. Home visit", "3. Adopt"},
			wantW:           120,
			wantH:           80,
		},
		{
			name: "unsafe svg gets sanitized before returning",
			req: Request{
				Title: "Unsafe reply",
			},
			content: `<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)" viewBox="0 0 200 100"><script>alert(2)</script><rect width="50" height="50"/></svg>`,
			wantW:   200,
			wantH:   100,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
					t.Errorf("unexpected endpoint: %s %s", r.Method, r.URL.Path)
				}
				if r.Header.Get("Authorization") != "Bearer esp-test" {
					t.Errorf("unexpected auth header: %q", r.Header.Get("Authorization"))
				}
				if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
					t.Errorf("unexpected content-type: %q", r.Header.Get("Content-Type"))
				}

				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Fatalf("decode body: %v", err)
				}
				if body["model"] != "espresso" {
					t.Errorf("model = %v, want espresso", body["model"])
				}
				for _, omitted := range []string{"labels", "language", "photo", "temperature", "max_tokens", "stream"} {
					if _, exists := body[omitted]; exists {
						t.Errorf("unexpected field %q in request", omitted)
					}
				}
				msgs := body["messages"].([]any)
				if len(msgs) != 1 {
					t.Fatalf("messages len = %d, want 1", len(msgs))
				}
				msg := msgs[0].(map[string]any)
				if msg["role"] != "user" {
					t.Errorf("role = %v, want user", msg["role"])
				}
				prompt := msg["content"].(string)
				if utf8.RuneCountInString(prompt) > MaxF13PromptChars {
					t.Errorf("prompt exceeds limit: %d chars", utf8.RuneCountInString(prompt))
				}
				if strings.Contains(prompt, "s_secret_local") || strings.Contains(prompt, "t_secret_local") {
					t.Errorf("prompt leaked local session/topic IDs: %s", prompt)
				}
				for _, part := range tt.wantPromptParts {
					if !strings.Contains(prompt, part) {
						t.Errorf("prompt missing %q:\n%s", part, prompt)
					}
				}

				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"object": "chat.completion",
					"model":  "espresso",
					"choices": []map[string]any{
						{
							"index": 0,
							"message": map[string]any{
								"role":            "assistant",
								"content":         tt.content,
								"refusal":         nil,
								"generated_image": "ignored-field",
							},
							"finish_reason": "stop",
						},
					},
				})
			}))
			defer srv.Close()

			gen := &F13{APIKey: "esp-test", BaseURL: srv.URL + "/v1", HTTP: srv.Client()}
			res, err := gen.Generate(context.Background(), tt.req)
			if err != nil {
				t.Fatalf("Generate error = %v", err)
			}
			if calls.Load() != 1 {
				t.Fatalf("calls = %d, want 1", calls.Load())
			}
			if err := CheckSafe(res.SVG); err != nil {
				t.Fatalf("returned SVG failed CheckSafe: %v", err)
			}
			if res.Width != tt.wantW || res.Height != tt.wantH {
				t.Errorf("dims = %dx%d, want %dx%d", res.Width, res.Height, tt.wantW, tt.wantH)
			}
			if !strings.HasSuffix(res.Name, ".svg") || res.Alt == "" {
				t.Errorf("bad metadata: name=%q alt=%q", res.Name, res.Alt)
			}
			if len(res.Sources) != len(tt.req.Findings) {
				t.Errorf("sources = %v, want %d", res.Sources, len(tt.req.Findings))
			}
		})
	}
}

func TestF13PromptCondensationAndLimit(t *testing.T) {
	// Long optional findings are condensed to stay <= 8000 chars while keeping chart data intact.
	req := Request{
		Title:  "Big context chart",
		Style:  StyleChart,
		Series: []Point{{Label: "Alpha", Value: 99}},
		Findings: []research.Finding{
			{Title: "Huge finding", URL: "https://example.org/huge", Snippet: strings.Repeat("word ", 3000)},
		},
	}
	prompt, err := buildF13Prompt(req)
	if err != nil {
		t.Fatalf("buildF13Prompt error = %v", err)
	}
	if utf8.RuneCountInString(prompt) > MaxF13PromptChars {
		t.Fatalf("prompt length = %d, want <= %d", utf8.RuneCountInString(prompt), MaxF13PromptChars)
	}
	if !strings.Contains(prompt, "Alpha: 99") {
		t.Fatalf("required chart point lost during condensation")
	}

	// Required text alone exceeding 8000 chars returns ErrPromptTooLong.
	tooLong := Request{
		Title:  "Oversized prompt",
		Prompt: strings.Repeat("x", MaxF13PromptChars+100),
	}
	if _, err := buildF13Prompt(tooLong); !errors.Is(err, ErrPromptTooLong) {
		t.Fatalf("err = %v, want ErrPromptTooLong", err)
	}
}

func TestF13FallbackOnUnusable200Completion(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		maxSize int64
	}{
		{
			name: "extra prose around svg",
			body: `{"choices":[{"message":{"content":"Here is your chart:\n<svg xmlns=\"http://www.w3.org/2000/svg\"></svg>"}}]}`,
		},
		{
			name: "multiple svg documents",
			body: `{"choices":[{"message":{"content":"<svg xmlns=\"http://www.w3.org/2000/svg\"></svg><svg xmlns=\"http://www.w3.org/2000/svg\"></svg>"}}]}`,
		},
		{
			name: "refusal",
			body: `{"choices":[{"message":{"content":"","refusal":"cannot draw"}}]}`,
		},
		{
			name: "malformed xml",
			body: `{"choices":[{"message":{"content":"<svg><rect></svg>"}}]}`,
		},
		{
			name:    "oversized svg",
			body:    `{"choices":[{"message":{"content":"<svg xmlns=\"http://www.w3.org/2000/svg\" width=\"10\" height=\"10\"><text>` + strings.Repeat("a", 2000) + `</text></svg>"}}]}`,
			maxSize: 1500,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tt.body))
			}))
			defer srv.Close()

			fb := NewMock()
			gen := &F13{
				APIKey:        "esp-test",
				BaseURL:       srv.URL,
				HTTP:          srv.Client(),
				MaxAssetBytes: tt.maxSize,
				Fallback:      fb,
			}
			res, err := gen.Generate(context.Background(), Request{Title: "Fallback test"})
			if err != nil {
				t.Fatalf("expected fallback to succeed, got err = %v", err)
			}
			if calls.Load() != 1 {
				t.Fatalf("provider calls = %d, want 1", calls.Load())
			}
			if len(fb.Calls()) != 1 {
				t.Fatalf("fallback calls = %d, want 1", len(fb.Calls()))
			}
			if err := CheckSafe(res.SVG); err != nil {
				t.Fatalf("fallback SVG failed CheckSafe: %v", err)
			}
		})
	}
}

func TestF13ProviderErrorsAndRetries(t *testing.T) {
	t.Run("non-retryable errors do not retry", func(t *testing.T) {
		tests := []struct {
			name   string
			status int
			code   string
		}{
			{"401 invalid key", http.StatusUnauthorized, "invalid_api_key"},
			{"422 unsupported", http.StatusUnprocessableEntity, "unsupported_request"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				var calls atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tt.status)
					_ = json.NewEncoder(w).Encode(map[string]any{
						"error": map[string]any{
							"message": "provider detail",
							"type":    "api_error",
							"code":    tt.code,
						},
					})
				}))
				defer srv.Close()

				fb := NewMock()
				gen := &F13{APIKey: "esp-test", BaseURL: srv.URL, HTTP: srv.Client(), BaseBackoff: time.Millisecond, Fallback: fb}
				_, err := gen.Generate(context.Background(), Request{Title: "Error case"})
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				var pe *ProviderError
				if !errors.As(err, &pe) {
					t.Fatalf("err = %T (%v), want *ProviderError", err, err)
				}
				if pe.StatusCode != tt.status || pe.Code != tt.code {
					t.Errorf("ProviderError = %+v, want status=%d code=%q", pe, tt.status, tt.code)
				}
				if calls.Load() != 1 {
					t.Errorf("calls = %d, want 1", calls.Load())
				}
				if len(fb.Calls()) != 0 {
					t.Errorf("fallback should not run on provider HTTP errors, got %d calls", len(fb.Calls()))
				}
			})
		}
	})

	t.Run("retryable errors recover on retry", func(t *testing.T) {
		tests := []struct {
			name   string
			status int
			code   string
		}{
			{"429 rate limit", http.StatusTooManyRequests, "rate_limit_exceeded"},
			{"502 generation failed", http.StatusBadGateway, "generation_failed"},
			{"504 timeout", http.StatusGatewayTimeout, "timeout"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				var calls atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if calls.Add(1) < 3 {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(tt.status)
						_ = json.NewEncoder(w).Encode(map[string]any{
							"error": map[string]any{"message": "transient", "code": tt.code},
						})
						return
					}
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"choices": []map[string]any{
							{"message": map[string]any{"content": sampleEspressoSVG}},
						},
					})
				}))
				defer srv.Close()

				gen := &F13{APIKey: "esp-test", BaseURL: srv.URL, HTTP: srv.Client(), BaseBackoff: time.Millisecond}
				res, err := gen.Generate(context.Background(), Request{Title: "Retry ok"})
				if err != nil {
					t.Fatalf("Generate() error = %v", err)
				}
				if calls.Load() != 3 {
					t.Fatalf("calls = %d, want 3", calls.Load())
				}
				if err := CheckSafe(res.SVG); err != nil {
					t.Fatalf("returned SVG failed CheckSafe: %v", err)
				}
			})
		}
	})

	t.Run("exhausted retries return ProviderError without fallback", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": map[string]any{"message": "still failing", "code": "generation_failed"},
			})
		}))
		defer srv.Close()

		fb := NewMock()
		gen := &F13{APIKey: "esp-test", BaseURL: srv.URL, HTTP: srv.Client(), BaseBackoff: time.Millisecond, Fallback: fb}
		_, err := gen.Generate(context.Background(), Request{Title: "Exhausted"})
		var pe *ProviderError
		if !errors.As(err, &pe) || pe.StatusCode != http.StatusBadGateway || pe.Code != "generation_failed" {
			t.Fatalf("err = %v, want 502 generation_failed ProviderError", err)
		}
		if calls.Load() != 3 {
			t.Fatalf("calls = %d, want 3 (1 + 2 retries)", calls.Load())
		}
		if len(fb.Calls()) != 0 {
			t.Fatalf("fallback should not run on provider HTTP errors, got %d calls", len(fb.Calls()))
		}
	})

	t.Run("429 Retry-After exceeding timeout returns immediately", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Retry-After", "12")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": map[string]any{"message": "rate limited", "code": "rate_limit_exceeded"},
			})
		}))
		defer srv.Close()

		start := time.Now()
		gen := &F13{APIKey: "esp-test", BaseURL: srv.URL, HTTP: srv.Client(), Timeout: 200 * time.Millisecond}
		_, err := gen.Generate(context.Background(), Request{Title: "Rate limited"})
		var pe *ProviderError
		if !errors.As(err, &pe) || pe.StatusCode != http.StatusTooManyRequests || pe.RetryAfter != 12*time.Second {
			t.Fatalf("err = %v, want 429 ProviderError with RetryAfter=12s", err)
		}
		if calls.Load() != 1 {
			t.Fatalf("calls = %d, want 1", calls.Load())
		}
		if time.Since(start) > 150*time.Millisecond {
			t.Fatalf("waited too long when Retry-After exceeded timeout: %v", time.Since(start))
		}
	})

	t.Run("transport error recovers on retry", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				hj, ok := w.(http.Hijacker)
				if ok {
					conn, _, err := hj.Hijack()
					if err == nil {
						conn.Close()
						return
					}
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"message": map[string]any{"content": sampleEspressoSVG}},
				},
			})
		}))
		defer srv.Close()

		gen := &F13{APIKey: "esp-test", BaseURL: srv.URL, HTTP: srv.Client(), BaseBackoff: time.Millisecond}
		if _, err := gen.Generate(context.Background(), Request{Title: "Transport retry"}); err != nil {
			t.Fatalf("Generate() error = %v", err)
		}
		if calls.Load() != 2 {
			t.Fatalf("calls = %d, want 2", calls.Load())
		}
	})
}

func TestF13CallerCancellation(t *testing.T) {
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

	fb := NewMock()
	gen := &F13{APIKey: "esp-test", BaseURL: srv.URL, HTTP: srv.Client(), Fallback: fb}
	_, err := gen.Generate(ctx, Request{Title: "Cancelled"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if len(fb.Calls()) != 0 {
		t.Fatalf("fallback should not run after cancellation")
	}
}

func TestF13LimitsConcurrencyAndStartsHeroFirst(t *testing.T) {
	var (
		mu       sync.Mutex
		order    []string
		inFlight int
		peak     int
	)
	arrived := make(chan struct{}, 8)
	release := make(chan struct{}, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body f13Request
		_ = json.NewDecoder(r.Body).Decode(&body)
		name := "?"
		for _, n := range []string{"first", "second", "itemA", "itemB", "hero"} {
			if strings.Contains(body.Messages[0].Content, n) {
				name = n
			}
		}
		mu.Lock()
		order = append(order, name)
		inFlight++
		peak = max(peak, inFlight)
		mu.Unlock()
		arrived <- struct{}{}
		<-release
		mu.Lock()
		inFlight--
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": sampleEspressoSVG}}}})
	}))
	defer srv.Close()

	f := &F13{APIKey: "k", BaseURL: srv.URL, MaxConcurrent: 2}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	start := func(name string, priority int) {
		wg.Go(func() {
			if _, err := f.Generate(ctx, Request{Title: name, Prompt: name, Priority: priority}); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		})
	}
	waiting := func(n int) {
		t.Helper()
		for ctx.Err() == nil {
			f.startMu.Lock()
			got := len(f.queues[0].waiting)
			f.startMu.Unlock()
			if got == n {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("never saw %d waiting requests", n)
	}

	// Two requests fill both slots; two item drawings and then a hero queue behind them.
	start("first", 0)
	start("second", 0)
	<-arrived
	<-arrived
	start("itemA", 0)
	waiting(1)
	start("itemB", 0)
	waiting(2)
	start("hero", PriorityHero)
	waiting(3)

	for range 5 {
		release <- struct{}{}
	}
	wg.Wait()

	mu.Lock()
	defer mu.Unlock()
	if peak != 2 {
		t.Errorf("peak requests in flight = %d, want 2", peak)
	}
	if got := strings.Join(order[2:], ","); got != "hero,itemA,itemB" {
		t.Errorf("queued requests started in order %s, want hero,itemA,itemB", got)
	}
}

func TestF13RetryKeepsItsPlaceInQueue(t *testing.T) {
	var (
		mu    sync.Mutex
		order []string
		failA = true
	)
	arrived := make(chan string, 8)
	release := make(chan struct{}, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body f13Request
		_ = json.NewDecoder(r.Body).Decode(&body)
		name := "?"
		for _, n := range []string{"reqA", "reqB", "reqC"} {
			if strings.Contains(body.Messages[0].Content, n) {
				name = n
			}
		}
		mu.Lock()
		order = append(order, name)
		fail := name == "reqA" && failA
		if fail {
			failA = false
		}
		mu.Unlock()
		arrived <- name
		<-release
		if fail {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": sampleEspressoSVG}}}})
	}))
	defer srv.Close()

	f := &F13{APIKey: "k", BaseURL: srv.URL, MaxConcurrent: 1, BaseBackoff: 50 * time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	start := func(name string) {
		wg.Go(func() {
			if _, err := f.Generate(ctx, Request{Title: name, Prompt: name}); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		})
	}
	waiting := func(n int) {
		t.Helper()
		for ctx.Err() == nil {
			f.startMu.Lock()
			got := len(f.queues[0].waiting)
			f.startMu.Unlock()
			if got == n {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("never saw %d waiting requests", n)
	}

	// A holds the only slot; B and C queue behind it. A fails once: its retry (back
	// within the 550 ms start spacing) goes ahead of B and C instead of behind them.
	start("reqA")
	<-arrived
	start("reqB")
	waiting(1)
	start("reqC")
	waiting(2)
	release <- struct{}{} // A's first attempt fails
	if got := <-arrived; got != "reqA" {
		t.Errorf("after A failed, %s started; want A's retry", got)
	}
	for range 3 {
		release <- struct{}{}
	}
	wg.Wait()

	mu.Lock()
	defer mu.Unlock()
	if got := strings.Join(order, ","); got != "reqA,reqA,reqB,reqC" {
		t.Errorf("requests started in order %s, want reqA,reqA,reqB,reqC", got)
	}
}

func TestF13KeysHaveIndependentQueues(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := New(config.Config{F13APIKey: "first,second", F13MaxConcurrent: 1}).(*F13)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		acquire := func() *f13Queue {
			queue, err := f.acquireSlot(ctx, f13Place{ticket: f.takeTicket()})
			if err != nil {
				t.Error(err)
			}
			return queue
		}
		first := acquire()
		time.Sleep(f13RequestSpacing / 2)
		secondStart := time.Now()
		second := acquire()
		if first == nil || second == nil || first.apiKey != "first" || second.apiKey != "second" {
			t.Fatal("expected the first two attempts to acquire distinct keys")
		}
		if time.Now() != secondStart {
			t.Fatal("the second key waited for the first key's spacing or slot")
		}

		// The next two attempts queue on their respective keys in rotation order.
		enqueue := func() <-chan *f13Queue {
			granted := make(chan *f13Queue, 1)
			go func() { granted <- acquire() }()
			synctest.Wait()
			return granted
		}
		firstWaiting := enqueue()
		secondWaiting := enqueue()
		f.releaseSlot(second)
		time.Sleep(f13RequestSpacing - time.Nanosecond)
		synctest.Wait()
		if len(firstWaiting) != 0 || len(secondWaiting) != 0 {
			t.Fatal("an attempt started before its key had a free slot and its spacing had elapsed")
		}

		time.Sleep(time.Nanosecond)
		synctest.Wait()
		select {
		case queue := <-secondWaiting:
			if queue != second {
				t.Fatal("expected the second key's queued attempt to start")
			}
			f.releaseSlot(queue)
		default:
			t.Fatal("the second key's queue did not start at its own spacing deadline")
		}
		if len(firstWaiting) != 0 {
			t.Fatal("the first key's queued attempt started while its slot was held")
		}
		f.releaseSlot(first)
		if queue := <-firstWaiting; queue == first {
			f.releaseSlot(queue)
		} else {
			t.Fatal("expected the first key's queued attempt to start on release")
		}
	})
}

func TestF13PlaceOrder(t *testing.T) {
	item := func(ticket uint64) f13Place { return f13Place{ticket: ticket} }
	hero := func(ticket uint64) f13Place { return f13Place{priority: PriorityHero, ticket: ticket} }
	retry := func(p f13Place) f13Place { p.retry = true; return p }
	tests := []struct {
		name string
		p, q f13Place
		want bool
	}{
		{"older item before newer item", item(1), item(2), true},
		{"newer item after older item", item(2), item(1), false},
		{"hero before older item", hero(5), item(1), true},
		{"older hero before newer hero", hero(1), hero(2), true},
		{"retry before hero", retry(item(9)), hero(1), true},
		{"retry before older fresh item", retry(item(9)), item(1), true},
		{"older slide's retry before newer slide's retry", retry(item(1)), retry(item(2)), true},
		{"hero retry does not beat older item retry", retry(hero(2)), retry(item(1)), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.p.before(tt.q); got != tt.want {
				t.Errorf("before = %v, want %v", got, tt.want)
			}
		})
	}
}
