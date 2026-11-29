package svggen

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/yoavschneider/discussion-canvas/server/internal/config"
	"github.com/yoavschneider/discussion-canvas/server/internal/retry"
	"github.com/yoavschneider/discussion-canvas/server/internal/svgsafe"
	"github.com/yoavschneider/discussion-canvas/server/prompts"
)

const (
	DefaultF13BaseURL = "https://ls-espresso-openai-yezmxbhcwq-ew.a.run.app/v1"
	DefaultF13Model   = "espresso"
	DefaultF13Timeout = 300 * time.Second
	MaxF13PromptChars = 8000
	f13RequestSpacing = 550 * time.Millisecond // Espresso permits two request starts per second; simultaneous pairs still drew 429s, so starts stay evenly spaced.
	// DefaultF13MaxConcurrent is how many Espresso requests run at once. One drawing alone
	// took 9–10 s, six at once 12–23 s each, a dozen or more 28–99 s each.
	DefaultF13MaxConcurrent = 6
	defaultF13MaxRetries    = 2
	defaultF13BaseBackoff   = 500 * time.Millisecond
	f13MaxBackoff           = 10 * time.Second
)

var (
	// ErrPromptTooLong is returned when the required prompt text exceeds Espresso's 8,000-character limit.
	ErrPromptTooLong = errors.New("svggen: prompt exceeds 8000 character limit")
)

// ProviderError represents a classified HTTP error returned by the F13 Espresso endpoint.
type ProviderError struct {
	StatusCode int
	Code       string
	RetryAfter time.Duration
	Action     string
}

func (e *ProviderError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "svggen: f13 status %d", e.StatusCode)
	if e.Code != "" {
		fmt.Fprintf(&b, " (%s)", e.Code)
	}
	if e.RetryAfter > 0 {
		fmt.Fprintf(&b, " [retry_after=%s]", e.RetryAfter)
	}
	if e.Action != "" {
		fmt.Fprintf(&b, ": %s", e.Action)
	}
	return b.String()
}

// F13 implements Generator against the F13 Espresso OpenAI-compatible chat
// completions endpoint (POST {BaseURL}/chat/completions).
type F13 struct {
	APIKey        string
	BaseURL       string
	HTTP          *http.Client
	Timeout       time.Duration    // ceiling; defaults to DefaultF13Timeout (300s)
	MaxRetries    int              // 0 uses default (2); negative disables retries
	BaseBackoff   time.Duration    // initial retry backoff; defaults to 500ms
	Now           func() time.Time // clock hook for tests; defaults to time.Now
	MaxAssetBytes int64            // defaults to svgsafe.DefaultMaxBytes
	Fallback      Generator        // defaults to NewMock()
	Logger        *slog.Logger

	// MaxConcurrent bounds the requests in flight; 0 = DefaultF13MaxConcurrent.
	MaxConcurrent int

	apiKeys       []string   // overrides APIKey when set
	startMu       sync.Mutex // guards the request scheduler below
	nextKey       int
	nextStart     time.Time
	inFlight      int
	waiting       []*f13Waiter
	waitSeq       uint64
	dispatchArmed bool
}

var _ Generator = (*F13)(nil)

// New selects F13 when credentials are configured, or Mock otherwise.
func New(cfg config.Config) Generator {
	if !cfg.HasF13APIKey() {
		slog.Warn("F13_API_KEYS and F13_API_KEY are unset; svggen will use mock generator")
		return NewMock()
	}
	return &F13{
		APIKey:        strings.TrimSpace(cfg.F13APIKey),
		apiKeys:       slices.Clone(cfg.F13APIKeys),
		BaseURL:       cfg.F13BaseURL,
		MaxAssetBytes: cfg.AssetMaxBytes,
		MaxConcurrent: cfg.F13MaxConcurrent,
	}
}

type f13Request struct {
	Model    string       `json:"model"`
	Messages []f13Message `json:"messages"`
}

type f13Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type f13Response struct {
	Choices []f13Choice `json:"choices"`
}

type f13Choice struct {
	Message f13AssistantMessage `json:"message"`
}

type f13AssistantMessage struct {
	Content string  `json:"content"`
	Refusal *string `json:"refusal"`
}

type f13ErrorEnvelope struct {
	Error struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Param   string `json:"param"`
		Code    string `json:"code"`
	} `json:"error"`
}

// Generate sends a non-streaming completion request to Espresso (retrying
// transient 429/5xx and transport errors within the caller deadline), validates
// and sanitizes the returned SVG, and falls back once to the local mock
// generator only if an HTTP 200 completion produces unusable SVG.
func (f *F13) Generate(ctx context.Context, req Request) (Result, error) {
	if err := req.Validate(); err != nil {
		return Result{}, err
	}
	if err := ctx.Err(); err != nil {
		return Result{}, fmt.Errorf("svggen: %w", err)
	}

	userPrompt, err := buildF13Prompt(req)
	if err != nil {
		return Result{}, err
	}

	bodyBytes, err := json.Marshal(f13Request{
		Model: DefaultF13Model,
		Messages: []f13Message{
			{Role: "user", Content: userPrompt},
		},
	})
	if err != nil {
		return Result{}, fmt.Errorf("svggen: encode request: %w", err)
	}

	timeout := f.Timeout
	if timeout <= 0 {
		timeout = DefaultF13Timeout
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	endpoint := strings.TrimRight(f.baseURL(), "/") + "/chat/completions"
	maxAsset := f.maxAssetBytes()
	maxHTTPBody := maxAsset*2 + 64*1024

	// One ticket for the whole call: it dates the request (and so its slide), and a
	// retry is queued by it.
	place := f13Place{priority: req.Priority, ticket: f.takeTicket()}
	maxRetries := f.maxRetries()
	var (
		rawBody    []byte
		statusCode int
		elapsed    time.Duration
	)
	for attempt := 0; attempt <= maxRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return Result{}, fmt.Errorf("svggen: %w", err)
		}
		place.retry = attempt > 0

		var retryAfterHdr string
		var attemptErr error
		statusCode, retryAfterHdr, rawBody, elapsed, attemptErr = f.doAttempt(reqCtx, place, endpoint, bodyBytes, maxHTTPBody)
		if attemptErr != nil {
			if ctx.Err() != nil {
				return Result{}, fmt.Errorf("svggen: %w", ctx.Err())
			}
			if reqCtx.Err() != nil || attempt == maxRetries {
				return Result{}, attemptErr
			}
			wait := retry.Backoff(attempt, f.baseBackoff(), f13MaxBackoff)
			f.logger().Warn("f13 transient error; retrying",
				"attempt", attempt+1,
				"wait_ms", wait.Milliseconds(),
				"duration_ms", elapsed.Milliseconds(),
			)
			if !retry.Sleep(reqCtx, wait) {
				if ctx.Err() != nil {
					return Result{}, fmt.Errorf("svggen: %w", ctx.Err())
				}
				return Result{}, attemptErr
			}
			continue
		}

		if statusCode == http.StatusOK {
			break
		}

		pe := classifyF13Error(statusCode, retryAfterHdr, rawBody, f.now())
		if retry.IsRetryableStatus(statusCode) && attempt < maxRetries {
			wait := pe.RetryAfter
			if wait <= 0 {
				wait = retry.Backoff(attempt, f.baseBackoff(), f13MaxBackoff)
			}
			f.logger().Warn("f13 provider error; retrying",
				"status", pe.StatusCode,
				"code", pe.Code,
				"attempt", attempt+1,
				"wait_ms", wait.Milliseconds(),
				"duration_ms", elapsed.Milliseconds(),
			)
			if !retry.Sleep(reqCtx, wait) {
				if ctx.Err() != nil {
					return Result{}, fmt.Errorf("svggen: %w", ctx.Err())
				}
				return Result{}, pe
			}
			continue
		}

		f.logger().Warn("f13 provider error",
			"status", pe.StatusCode,
			"code", pe.Code,
			"attempt", attempt+1,
			"duration_ms", elapsed.Milliseconds(),
		)
		return Result{}, pe
	}

	if int64(len(rawBody)) > maxHTTPBody {
		f.logger().Warn("f13 response body too large; falling back to local mock",
			"status", statusCode,
			"duration_ms", elapsed.Milliseconds(),
		)
		return f.fallbackResult(ctx, req, userPrompt, maxAsset)
	}

	var parsed f13Response
	if err := json.Unmarshal(rawBody, &parsed); err != nil {
		f.logger().Warn("f13 malformed completion json; falling back to local mock",
			"status", statusCode,
			"duration_ms", elapsed.Milliseconds(),
		)
		return f.fallbackResult(ctx, req, userPrompt, maxAsset)
	}

	rawSVG, err := extractCompletionSVG(parsed)
	if err != nil {
		f.logger().Warn("f13 unusable completion; falling back to local mock",
			"status", statusCode,
			"reason", err.Error(),
			"duration_ms", elapsed.Milliseconds(),
		)
		return f.fallbackResult(ctx, req, userPrompt, maxAsset)
	}

	sanitized, info, err := validateAndSanitizeSVG(rawSVG, maxAsset)
	if err != nil {
		f.logger().Warn("f13 svg failed safety/size check; falling back to local mock",
			"status", statusCode,
			"reason", err.Error(),
			"duration_ms", elapsed.Milliseconds(),
		)
		return f.fallbackResult(ctx, req, userPrompt, maxAsset)
	}

	f.logger().Info("f13 svg generated",
		"status", statusCode,
		"bytes", len(sanitized),
		"duration_ms", elapsed.Milliseconds(),
	)

	return buildResult(req, userPrompt, sanitized, info), nil
}

func (f *F13) doAttempt(ctx context.Context, place f13Place, endpoint string, bodyBytes []byte, maxHTTPBody int64) (status int, retryAfter string, rawBody []byte, elapsed time.Duration, err error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return 0, "", nil, 0, fmt.Errorf("svggen: build request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")

	apiKey, err := f.acquireSlot(ctx, place)
	if err != nil {
		return 0, "", nil, 0, fmt.Errorf("svggen: wait to start Espresso request: %w", err)
	}
	defer f.releaseSlot()
	httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	start := time.Now()
	resp, err := f.httpClient().Do(httpReq)
	elapsed = time.Since(start)
	if err != nil {
		f.logger().Warn("f13 transport error", "duration_ms", elapsed.Milliseconds())
		return 0, "", nil, elapsed, fmt.Errorf("svggen: f13 transport error: %w", err)
	}
	defer resp.Body.Close()

	rawBody, readErr := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBody+1))
	if readErr != nil {
		f.logger().Warn("f13 read body error", "status", resp.StatusCode, "duration_ms", elapsed.Milliseconds())
		return resp.StatusCode, "", nil, elapsed, fmt.Errorf("svggen: read response: %w", readErr)
	}
	return resp.StatusCode, resp.Header.Get("Retry-After"), rawBody, elapsed, nil
}

// f13Place is a request's standing in the queue for a provider slot.
type f13Place struct {
	priority int    // Request.Priority
	ticket   uint64 // takeTicket, once per Generate call: lower = older request, older slide
	retry    bool   // a later attempt after a failed one
}

// before reports whether p starts ahead of q: retries first, oldest slide first (they
// have waited once already, and their slide is already on the canvas without the
// drawing); then higher priority; then first in, first out.
func (p f13Place) before(q f13Place) bool {
	if p.retry != q.retry {
		return p.retry
	}
	if !p.retry && p.priority != q.priority {
		return p.priority > q.priority
	}
	return p.ticket < q.ticket
}

// f13Waiter is one request waiting for a provider slot.
type f13Waiter struct {
	place   f13Place
	granted chan struct{}
	apiKey  string // assigned before granted is closed
}

// takeTicket returns the caller's place in the request queue, once per Generate call.
func (f *F13) takeTicket() uint64 {
	f.startMu.Lock()
	defer f.startMu.Unlock()
	f.waitSeq++
	return f.waitSeq
}

// acquireSlot waits for a request slot and returns its API key. At most maxConcurrent
// requests are in flight, their starts are f13RequestSpacing apart, and they start in
// f13Place.before order. Espresso slows every drawing down when many run at once, so
// item drawings queue here, a hero jumps the queue, and a retry jumps the hero.
// The caller must releaseSlot once the request has finished.
func (f *F13) acquireSlot(ctx context.Context, place f13Place) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	w := &f13Waiter{place: place, granted: make(chan struct{})}
	f.startMu.Lock()
	f.waiting = append(f.waiting, w)
	f.dispatchLocked()
	f.startMu.Unlock()

	select {
	case <-w.granted:
		return w.apiKey, nil
	case <-ctx.Done():
	}
	f.startMu.Lock()
	defer f.startMu.Unlock()
	if i := slices.Index(f.waiting, w); i >= 0 {
		f.waiting = slices.Delete(f.waiting, i, i+1)
		return "", ctx.Err()
	}
	// Granted just as the context ended: hand the slot back.
	f.inFlight--
	f.dispatchLocked()
	return "", ctx.Err()
}

func (f *F13) releaseSlot() {
	f.startMu.Lock()
	f.inFlight--
	f.dispatchLocked()
	f.startMu.Unlock()
}

// dispatchLocked grants slots to waiting requests while capacity and spacing allow,
// and arms a timer for the next start otherwise. f.startMu must be held.
func (f *F13) dispatchLocked() {
	for len(f.waiting) > 0 && f.inFlight < f.maxConcurrent() {
		if wait := time.Until(f.nextStart); wait > 0 {
			if !f.dispatchArmed {
				f.dispatchArmed = true
				time.AfterFunc(wait, func() {
					f.startMu.Lock()
					f.dispatchArmed = false
					f.dispatchLocked()
					f.startMu.Unlock()
				})
			}
			return
		}
		best := 0
		for i, w := range f.waiting {
			if w.place.before(f.waiting[best].place) {
				best = i
			}
		}
		w := f.waiting[best]
		f.waiting = slices.Delete(f.waiting, best, best+1)
		f.inFlight++
		f.nextStart = time.Now().Add(f13RequestSpacing)
		w.apiKey = f.APIKey
		if len(f.apiKeys) > 0 {
			w.apiKey = f.apiKeys[f.nextKey]
			f.nextKey = (f.nextKey + 1) % len(f.apiKeys)
		}
		close(w.granted)
	}
}

func (f *F13) maxConcurrent() int {
	if f.MaxConcurrent > 0 {
		return f.MaxConcurrent
	}
	return DefaultF13MaxConcurrent
}

func (f *F13) fallbackResult(ctx context.Context, req Request, prompt string, maxAsset int64) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, fmt.Errorf("svggen: %w", err)
	}
	fb := f.Fallback
	if fb == nil {
		fb = NewMock()
	}
	res, err := fb.Generate(ctx, req)
	if err != nil {
		return Result{}, fmt.Errorf("svggen: local fallback failed: %w", err)
	}
	sanitized, info, err := validateAndSanitizeSVG(res.SVG, maxAsset)
	if err != nil {
		return Result{}, fmt.Errorf("svggen: local fallback svg failed checks: %w", err)
	}
	out := buildResult(req, prompt, sanitized, info)
	if res.Alt != "" {
		out.Alt = res.Alt
	}
	if out.Width <= 0 {
		out.Width = res.Width
	}
	if out.Height <= 0 {
		out.Height = res.Height
	}
	return out, nil
}

func validateAndSanitizeSVG(raw []byte, maxAsset int64) ([]byte, svgsafe.Info, error) {
	if int64(len(raw)) > maxAsset {
		return nil, svgsafe.Info{}, fmt.Errorf("%w: %d bytes (limit %d)", svgsafe.ErrTooLarge, len(raw), maxAsset)
	}
	sanitized, info, err := svgsafe.SanitizeWithLimit(raw, maxAsset)
	if err != nil {
		return nil, svgsafe.Info{}, err
	}
	if err := CheckSafe(sanitized); err != nil {
		return nil, svgsafe.Info{}, err
	}
	return sanitized, info, nil
}

func extractCompletionSVG(resp f13Response) ([]byte, error) {
	if len(resp.Choices) == 0 {
		return nil, errors.New("missing choices")
	}
	msg := resp.Choices[0].Message
	if msg.Refusal != nil && strings.TrimSpace(*msg.Refusal) != "" {
		return nil, errors.New("model refusal")
	}
	return extractSingleSVG(msg.Content)
}

// extractSingleSVG accepts either a raw SVG document or a single Markdown
// ```svg ... ``` fence containing only that document, rejecting extra prose
// and multiple documents.
func extractSingleSVG(content string) ([]byte, error) {
	s := strings.TrimSpace(content)
	if s == "" {
		return nil, errors.New("empty content")
	}

	if strings.HasPrefix(s, "```") {
		nl := strings.IndexByte(s, '\n')
		if nl < 0 {
			return nil, errors.New("unclosed markdown fence")
		}
		header := strings.TrimSpace(s[3:nl])
		if !strings.EqualFold(header, "svg") {
			return nil, fmt.Errorf("unexpected markdown fence %q", header)
		}
		rest := s[nl+1:]
		closeIdx := strings.Index(rest, "```")
		if closeIdx < 0 {
			return nil, errors.New("missing closing markdown fence")
		}
		if strings.TrimSpace(rest[closeIdx+3:]) != "" {
			return nil, errors.New("extra content after markdown fence")
		}
		s = strings.TrimSpace(rest[:closeIdx])
	}

	lower := strings.ToLower(s)
	if !strings.HasPrefix(lower, "<svg") || !strings.HasSuffix(lower, "</svg>") {
		return nil, errors.New("content is not a standalone svg document")
	}
	// Reject multiple concatenated <svg> documents.
	if strings.Count(lower, "</svg>") != 1 {
		return nil, errors.New("multiple svg documents")
	}
	return []byte(s), nil
}

func buildF13Prompt(req Request) (string, error) {
	style := resolveStyle(req)

	data := prompts.SVGGen{
		Style:       string(style),
		Title:       strings.TrimSpace(req.Title),
		Prompt:      strings.TrimSpace(req.Prompt),
		DesignBrief: strings.TrimSpace(req.DesignBrief),
		Unit:        strings.TrimSpace(req.Unit),
		Width:       req.Width,
		Height:      req.Height,
	}

	if style == StyleChart || len(req.Series) > 0 {
		data.Series = make([]prompts.SVGGenPoint, len(req.Series))
		for i, p := range req.Series {
			data.Series[i] = prompts.SVGGenPoint{
				Label: strings.TrimSpace(p.Label),
				Value: num(p.Value),
			}
		}
	}

	if style == StyleDiagram {
		if len(req.Steps) > 0 {
			data.Steps = append([]string(nil), req.Steps...)
		} else {
			for _, f := range req.Findings {
				if t := strings.TrimSpace(f.Title); t != "" {
					data.Steps = append(data.Steps, t)
				}
			}
		}
	}

	// Render required text first and ensure it fits the 8,000-char limit.
	baseText, err := prompts.RenderSVGGen(data)
	if err != nil {
		return "", fmt.Errorf("svggen: render prompt: %w", err)
	}
	if utf8.RuneCountInString(baseText) > MaxF13PromptChars {
		return "", fmt.Errorf("%w: required prompt is %d chars", ErrPromptTooLong, utf8.RuneCountInString(baseText))
	}

	if len(req.Findings) == 0 {
		return baseText, nil
	}

	// Progressively add optional finding context while keeping total <= 8,000 chars.
	best := baseText
	for _, fd := range req.Findings {
		title := strings.TrimSpace(fd.Title)
		snippet := strings.TrimSpace(fd.Snippet)
		if title == "" && snippet == "" {
			continue
		}
		candidate := append(data.Findings, prompts.SVGGenFinding{
			Title:   title,
			Snippet: snippet,
		})
		data.Findings = candidate
		rendered, err := prompts.RenderSVGGen(data)
		if err != nil {
			return "", fmt.Errorf("svggen: render prompt: %w", err)
		}
		if utf8.RuneCountInString(rendered) <= MaxF13PromptChars {
			best = rendered
			continue
		}

		// Try shortening only the snippet to fit remaining space.
		over := utf8.RuneCountInString(rendered) - MaxF13PromptChars
		snipRunes := []rune(snippet)
		if len(snipRunes) > over+1 {
			short := strings.TrimSpace(string(snipRunes[:len(snipRunes)-over-1])) + "…"
			data.Findings[len(data.Findings)-1].Snippet = short
			if r2, err := prompts.RenderSVGGen(data); err == nil && utf8.RuneCountInString(r2) <= MaxF13PromptChars {
				best = r2
				break
			}
		}

		// Try title-only finding.
		if title != "" {
			data.Findings[len(data.Findings)-1].Snippet = ""
			if r3, err := prompts.RenderSVGGen(data); err == nil && utf8.RuneCountInString(r3) <= MaxF13PromptChars {
				best = r3
			}
		}
		break
	}

	return best, nil
}

func resolveStyle(req Request) Style {
	if req.Style != StyleAuto {
		return req.Style
	}
	if len(req.Series) > 0 {
		return StyleChart
	}
	return StyleCard
}

func buildResult(req Request, prompt string, sanitized []byte, info svgsafe.Info) Result {
	w, h := info.Width, info.Height
	if w <= 0 && req.Width > 0 {
		w = req.Width
	}
	if h <= 0 && req.Height > 0 {
		h = req.Height
	}
	sources := make([]string, 0, len(req.Findings))
	for _, fd := range req.Findings {
		if fd.URL != "" {
			sources = append(sources, fd.URL)
		}
	}
	return Result{
		SVG:     sanitized,
		Name:    slug(req.Title) + ".svg",
		Width:   w,
		Height:  h,
		Alt:     buildAlt(req),
		Sources: sources,
		Prompt:  prompt,
	}
}

func buildAlt(req Request) string {
	title := strings.TrimSpace(req.Title)
	prompt := strings.TrimSpace(req.Prompt)
	switch resolveStyle(req) {
	case StyleChart:
		labels := make([]string, len(req.Series))
		for i, p := range req.Series {
			labels[i] = p.Label + " " + num(p.Value) + unitSuffix(req.Unit)
		}
		if len(labels) > 0 {
			return fmt.Sprintf("Bar chart of %s: %s.", title, strings.Join(labels, ", "))
		}
		return fmt.Sprintf("Chart of %s.", title)
	case StyleDiagram:
		steps := req.Steps
		if len(steps) == 0 {
			for _, f := range req.Findings {
				if f.Title != "" {
					steps = append(steps, f.Title)
				}
			}
		}
		if len(steps) > 0 {
			return fmt.Sprintf("Diagram of %s: %s.", title, strings.Join(steps, " → "))
		}
		return fmt.Sprintf("Diagram of %s.", title)
	default:
		if prompt != "" {
			return fmt.Sprintf("Illustration of %s: %s.", title, prompt)
		}
		return fmt.Sprintf("Illustration of %s.", title)
	}
}

func classifyF13Error(status int, retryAfterHdr string, body []byte, now time.Time) *ProviderError {
	var env f13ErrorEnvelope
	_ = json.Unmarshal(body, &env)
	code := strings.TrimSpace(env.Error.Code)
	retryAfter := retry.ParseRetryAfter(retryAfterHdr, now)

	action := ""
	switch status {
	case http.StatusBadRequest:
		action = "fix the request or adapter encoding"
	case http.StatusUnauthorized:
		action = "replace the invalid or expired key in F13_API_KEYS or F13_API_KEY"
	case http.StatusNotFound:
		action = "check the espresso model name and F13_BASE_URL"
	case http.StatusRequestEntityTooLarge:
		action = "shorten the SVG generation request"
	case http.StatusUnsupportedMediaType:
		action = "send Content-Type: application/json"
	case http.StatusUnprocessableEntity:
		action = "ask for a drawable subject or rephrase the request"
	case http.StatusTooManyRequests:
		action = "rate limit exceeded; wait before retrying"
	case http.StatusBadGateway, http.StatusGatewayTimeout:
		action = "upstream generation failure; caller may retry"
	default:
		action = "upstream provider error"
	}

	return &ProviderError{
		StatusCode: status,
		Code:       code,
		RetryAfter: retryAfter,
		Action:     action,
	}
}

func (f *F13) maxRetries() int {
	if f.MaxRetries < 0 {
		return 0
	}
	if f.MaxRetries == 0 {
		return defaultF13MaxRetries
	}
	return f.MaxRetries
}

func (f *F13) baseBackoff() time.Duration {
	if f.BaseBackoff > 0 {
		return f.BaseBackoff
	}
	return defaultF13BaseBackoff
}

func (f *F13) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}

func (f *F13) baseURL() string {
	if strings.TrimSpace(f.BaseURL) == "" {
		return DefaultF13BaseURL
	}
	return f.BaseURL
}

func (f *F13) httpClient() *http.Client {
	if f.HTTP != nil {
		return f.HTTP
	}
	return http.DefaultClient
}

func (f *F13) maxAssetBytes() int64 {
	if f.MaxAssetBytes > 0 {
		return f.MaxAssetBytes
	}
	return svgsafe.DefaultMaxBytes
}

func (f *F13) logger() *slog.Logger {
	if f.Logger != nil {
		return f.Logger
	}
	return slog.Default()
}
