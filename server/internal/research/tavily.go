package research

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/config"
)

const (
	DefaultTavilyBaseURL = "https://api.tavily.com"
	DefaultTavilyTimeout = 15 * time.Second

	tavilyMaxRetries     = 2
	tavilyDefaultBackoff = 250 * time.Millisecond
	tavilyMaxRespBytes   = 4 << 20 // 4 MiB
)

// UpstreamError represents a non-200 HTTP response from Tavily other than
// ErrUnauthorized and ErrRateLimited.
type UpstreamError struct {
	StatusCode int
	RequestID  string
}

func (e *UpstreamError) Error() string {
	if e.RequestID != "" {
		return fmt.Sprintf("research: tavily upstream status %d (request_id=%s)", e.StatusCode, e.RequestID)
	}
	return fmt.Sprintf("research: tavily upstream status %d", e.StatusCode)
}

// Tavily is the real HTTP client for POST {BaseURL}/search.
type Tavily struct {
	APIKey      string
	BaseURL     string
	HTTP        *http.Client
	Timeout     time.Duration    // total budget including retries; defaults to DefaultTavilyTimeout
	BaseBackoff time.Duration    // initial retry backoff; defaults to 250ms
	Now         func() time.Time // clock hook for tests; defaults to time.Now
	Logger      *slog.Logger
}

var _ Searcher = (*Tavily)(nil)

// New selects Tavily when TAVILY_API_KEY is configured, or Mock otherwise.
func New(cfg config.Config) Searcher {
	if strings.TrimSpace(cfg.TavilyAPIKey) == "" {
		slog.Warn("TAVILY_API_KEY is unset; research will use mock fixtures")
		return NewMock()
	}
	return &Tavily{
		APIKey:  cfg.TavilyAPIKey,
		BaseURL: DefaultTavilyBaseURL,
	}
}

// Search executes POST {BaseURL}/search with validation, retry on 429/5xx,
// Retry-After handling, and a bounded total budget.
func (t *Tavily) Search(ctx context.Context, req SearchRequest) (SearchResult, error) {
	if err := req.Validate(); err != nil {
		return SearchResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return SearchResult{}, fmt.Errorf("research: %w", err)
	}

	wireReq := req.ToTavily()
	bodyBytes, err := json.Marshal(wireReq)
	if err != nil {
		return SearchResult{}, fmt.Errorf("research: encode request: %w", err)
	}

	budget := t.Timeout
	if budget <= 0 {
		budget = DefaultTavilyTimeout
	}
	budgetCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()

	endpoint := strings.TrimRight(t.baseURL(), "/") + "/search"
	client := t.httpClient()
	logger := t.logger()

	var lastErr error
	for attempt := 0; attempt <= tavilyMaxRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return SearchResult{}, fmt.Errorf("research: %w", err)
		}

		httpReq, err := http.NewRequestWithContext(budgetCtx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
		if err != nil {
			return SearchResult{}, fmt.Errorf("research: build request: %w", err)
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Authorization", "Bearer "+t.APIKey)

		resp, err := client.Do(httpReq)
		if err != nil {
			if ctx.Err() != nil {
				return SearchResult{}, fmt.Errorf("research: %w", ctx.Err())
			}
			return SearchResult{}, fmt.Errorf("research: transport error: %w", err)
		}

		res, retryable, retryAfter, statusErr := t.handleResponse(resp, req.IncludeAnswer, logger, attempt)
		if statusErr == nil {
			return res, nil
		}
		lastErr = statusErr

		if !retryable || attempt == tavilyMaxRetries {
			return SearchResult{}, lastErr
		}

		wait := retryAfter
		if wait <= 0 {
			wait = t.jitteredBackoff(attempt)
		}

		if deadline, ok := budgetCtx.Deadline(); ok {
			if remaining := time.Until(deadline); remaining <= wait {
				return SearchResult{}, lastErr
			}
		}

		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return SearchResult{}, fmt.Errorf("research: %w", ctx.Err())
		case <-budgetCtx.Done():
			timer.Stop()
			return SearchResult{}, lastErr
		}
	}

	return SearchResult{}, lastErr
}

// tavilyWireResponse tolerates absent/null answer, numeric or string
// response_time, and images arrays containing strings or objects.
type tavilyWireResponse struct {
	Query        string          `json:"query"`
	Answer       *string         `json:"answer"`
	Images       json.RawMessage `json:"images"`
	Results      []TavilyResult  `json:"results"`
	ResponseTime json.RawMessage `json:"response_time"`
	RequestID    string          `json:"request_id"`
}

func (t *Tavily) handleResponse(resp *http.Response, includeAnswer bool, logger *slog.Logger, attempt int) (SearchResult, bool, time.Duration, error) {
	defer resp.Body.Close()

	limited := io.LimitReader(resp.Body, tavilyMaxRespBytes+1)
	raw, err := io.ReadAll(limited)
	if err != nil {
		return SearchResult{}, false, 0, fmt.Errorf("research: read response: %w", err)
	}
	if int64(len(raw)) > tavilyMaxRespBytes {
		return SearchResult{}, false, 0, fmt.Errorf("research: response exceeds %d bytes", tavilyMaxRespBytes)
	}

	reqID := resp.Header.Get("X-Request-Id")

	if resp.StatusCode == http.StatusOK {
		var wire tavilyWireResponse
		if err := json.Unmarshal(raw, &wire); err != nil {
			logger.Warn("tavily invalid response body", "status", resp.StatusCode, "request_id", reqID)
			return SearchResult{}, false, 0, fmt.Errorf("research: decode response: %w", err)
		}
		tr := TavilyResponse{
			Query:     wire.Query,
			Results:   wire.Results,
			RequestID: wire.RequestID,
		}
		if includeAnswer && wire.Answer != nil {
			tr.Answer = *wire.Answer
		}
		res := FromTavily(tr, t.now().UTC())
		if !includeAnswer {
			res.Answer = ""
		}
		return res, false, 0, nil
	}

	retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"), t.now())

	logger.Warn("tavily non-200 response",
		"status", resp.StatusCode,
		"request_id", reqID,
		"attempt", attempt+1,
	)

	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return SearchResult{}, false, 0, ErrUnauthorized
	case resp.StatusCode == http.StatusTooManyRequests:
		return SearchResult{}, true, retryAfter, ErrRateLimited
	case resp.StatusCode >= 500 && resp.StatusCode <= 599:
		return SearchResult{}, true, retryAfter, &UpstreamError{StatusCode: resp.StatusCode, RequestID: reqID}
	default:
		return SearchResult{}, false, 0, &UpstreamError{StatusCode: resp.StatusCode, RequestID: reqID}
	}
}

func (t *Tavily) baseURL() string {
	if strings.TrimSpace(t.BaseURL) == "" {
		return DefaultTavilyBaseURL
	}
	return t.BaseURL
}

func (t *Tavily) httpClient() *http.Client {
	if t.HTTP != nil {
		return t.HTTP
	}
	return http.DefaultClient
}

func (t *Tavily) now() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now()
}

func (t *Tavily) logger() *slog.Logger {
	if t.Logger != nil {
		return t.Logger
	}
	return slog.Default()
}

func (t *Tavily) jitteredBackoff(attempt int) time.Duration {
	base := t.BaseBackoff
	if base <= 0 {
		base = tavilyDefaultBackoff
	}
	d := base << attempt
	// +/- 25% jitter.
	factor := 0.75 + rand.Float64()*0.5
	return time.Duration(float64(d) * factor)
}

func parseRetryAfter(val string, now time.Time) time.Duration {
	val = strings.TrimSpace(val)
	if val == "" {
		return 0
	}
	if secs, err := strconv.Atoi(val); err == nil {
		if secs <= 0 {
			return 0
		}
		return time.Duration(secs) * time.Second
	}
	if when, err := http.ParseTime(val); err == nil {
		d := when.Sub(now)
		if d <= 0 {
			return 0
		}
		return d
	}
	return 0
}

// IsUpstreamStatus reports whether err wraps an UpstreamError with the given HTTP status.
func IsUpstreamStatus(err error, status int) bool {
	var ue *UpstreamError
	return errors.As(err, &ue) && ue.StatusCode == status
}
