package agent_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/agent"
)

func okGeminiResponse(text string) *http.Response {
	body := `{"candidates":[{"content":{"role":"model","parts":[{"text":"` + text + `"}]}}]}`
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewBufferString(body)),
	}
}

func errGeminiResponse(status int, statusText string) *http.Response {
	body := `{"error":{"code":` + httpStatusString(status) + `,"message":"upstream failure","status":"` + statusText + `"}}`
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewBufferString(body)),
	}
}

func httpStatusString(code int) string {
	switch code {
	case http.StatusBadRequest:
		return "400"
	case http.StatusUnauthorized:
		return "401"
	case http.StatusForbidden:
		return "403"
	case http.StatusNotFound:
		return "404"
	case http.StatusTooManyRequests:
		return "429"
	case http.StatusInternalServerError:
		return "500"
	case http.StatusServiceUnavailable:
		return "503"
	default:
		return "500"
	}
}

func TestGeminiRetriesTransientErrors(t *testing.T) {
	tests := []struct {
		name      string
		failWith  func() (*http.Response, error)
		wantCalls int32
	}{
		{
			name: "recovers after 429 rate limit",
			failWith: func() (*http.Response, error) {
				return errGeminiResponse(http.StatusTooManyRequests, "RESOURCE_EXHAUSTED"), nil
			},
			wantCalls: 3,
		},
		{
			name: "recovers after 503 unavailable",
			failWith: func() (*http.Response, error) {
				return errGeminiResponse(http.StatusServiceUnavailable, "UNAVAILABLE"), nil
			},
			wantCalls: 3,
		},
		{
			name:      "recovers after transport error",
			failWith:  func() (*http.Response, error) { return nil, io.ErrUnexpectedEOF },
			wantCalls: 3,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			httpClient := &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					if calls.Add(1) < tt.wantCalls {
						return tt.failWith()
					}
					return okGeminiResponse("recovered"), nil
				}),
			}
			gm, err := agent.NewGemini(context.Background(), agent.GeminiOptions{
				APIKey:      "test-key",
				Model:       "gemini-3.8-flash",
				HTTPClient:  httpClient,
				BaseBackoff: time.Millisecond,
			})
			if err != nil {
				t.Fatalf("NewGemini: %v", err)
			}

			resp, err := gm.Generate(context.Background(), "sys", []agent.Message{{Role: agent.RoleUser, Text: "hi"}}, nil)
			if err != nil {
				t.Fatalf("Generate() error = %v", err)
			}
			if resp.Text != "recovered" {
				t.Fatalf("resp.Text = %q, want recovered", resp.Text)
			}
			if calls.Load() != tt.wantCalls {
				t.Fatalf("calls = %d, want %d", calls.Load(), tt.wantCalls)
			}
		})
	}
}

func TestGeminiDoesNotRetryNonRetryableErrors(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound} {
		var calls atomic.Int32
		httpClient := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls.Add(1)
				return errGeminiResponse(status, "INVALID_ARGUMENT"), nil
			}),
		}
		gm, err := agent.NewGemini(context.Background(), agent.GeminiOptions{
			APIKey:      "test-key",
			Model:       "gemini-3.8-flash",
			HTTPClient:  httpClient,
			BaseBackoff: time.Millisecond,
		})
		if err != nil {
			t.Fatalf("NewGemini: %v", err)
		}
		if _, err := gm.Generate(context.Background(), "sys", []agent.Message{{Role: agent.RoleUser, Text: "hi"}}, nil); err == nil {
			t.Fatalf("status %d: expected error, got nil", status)
		}
		if calls.Load() != 1 {
			t.Fatalf("status %d: calls = %d, want 1", status, calls.Load())
		}
	}
}

func TestGeminiExhaustsRetriesAndRespectsCancel(t *testing.T) {
	t.Run("exhausted retries", func(t *testing.T) {
		var calls atomic.Int32
		httpClient := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls.Add(1)
				return errGeminiResponse(http.StatusInternalServerError, "INTERNAL"), nil
			}),
		}
		gm, err := agent.NewGemini(context.Background(), agent.GeminiOptions{
			APIKey:      "test-key",
			HTTPClient:  httpClient,
			MaxRetries:  2,
			BaseBackoff: time.Millisecond,
		})
		if err != nil {
			t.Fatalf("NewGemini: %v", err)
		}
		if _, err := gm.Generate(context.Background(), "sys", []agent.Message{{Role: agent.RoleUser, Text: "hi"}}, nil); err == nil {
			t.Fatal("expected error after exhausting retries")
		}
		if calls.Load() != 3 {
			t.Fatalf("calls = %d, want 3 (1 + 2 retries)", calls.Load())
		}
	})

	t.Run("cancel during backoff", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		var calls atomic.Int32
		httpClient := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls.Add(1)
				go func() {
					time.Sleep(15 * time.Millisecond)
					cancel()
				}()
				return errGeminiResponse(http.StatusServiceUnavailable, "UNAVAILABLE"), nil
			}),
		}
		gm, err := agent.NewGemini(context.Background(), agent.GeminiOptions{
			APIKey:      "test-key",
			HTTPClient:  httpClient,
			MaxRetries:  2,
			BaseBackoff: 5 * time.Second,
		})
		if err != nil {
			t.Fatalf("NewGemini: %v", err)
		}
		_, err = gm.Generate(ctx, "sys", []agent.Message{{Role: agent.RoleUser, Text: "hi"}}, nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if calls.Load() != 1 {
			t.Fatalf("calls = %d, want 1", calls.Load())
		}
	})
}
