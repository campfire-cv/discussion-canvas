package research

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Extractor reads web pages: the readable text of each URL, or with a Query
// only the passages most relevant to it. Backs the agent's `read_url` tool.
type Extractor interface {
	Extract(ctx context.Context, req ExtractRequest) (ExtractResult, error)
}

// ExtractRequest mirrors the subset of Tavily /extract parameters we use.
type ExtractRequest struct {
	URLs []string // 1..MaxExtractURLs, http(s) only
	// Query, when set, makes Tavily return only the ChunksPerSource passages
	// of each page most relevant to it instead of the whole page.
	Query           string
	ChunksPerSource int // 1..5; 0 means DefaultChunksPerSource (used only with Query)
}

// ExtractResult is the pages that could be read plus the ones that couldn't.
type ExtractResult struct {
	Query  string
	Pages  []Page
	Failed []FailedURL
}

// Page is one extracted URL.
type Page struct {
	URL         string
	Title       string
	Content     string // plain text; passages separated by " [...] " when Query was set
	RetrievedAt time.Time
}

// FailedURL is a URL Tavily could not fetch, with its reason.
type FailedURL struct {
	URL   string `json:"url"`
	Error string `json:"error"`
}

const (
	MaxExtractURLs         = 20
	DefaultChunksPerSource = 3
	MaxChunksPerSource     = 5
)

var (
	ErrNoURLs      = errors.New("research: no urls to read")
	ErrTooManyURLs = fmt.Errorf("research: at most %d urls per read", MaxExtractURLs)
	ErrInvalidURL  = errors.New("research: url must be absolute http(s)")
	ErrChunks      = fmt.Errorf("research: chunks_per_source must be between 1 and %d", MaxChunksPerSource)
)

// Validate applies Tavily's constraints so mocks reject what the real API would.
func (r ExtractRequest) Validate() error {
	if len(r.URLs) == 0 {
		return ErrNoURLs
	}
	if len(r.URLs) > MaxExtractURLs {
		return ErrTooManyURLs
	}
	for _, raw := range r.URLs {
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("%w: %q", ErrInvalidURL, raw)
		}
	}
	if r.ChunksPerSource < 0 || r.ChunksPerSource > MaxChunksPerSource {
		return ErrChunks
	}
	return nil
}

// tavilyExtractRequest is the /extract JSON body.
type tavilyExtractRequest struct {
	URLs            []string `json:"urls"`
	Query           string   `json:"query,omitempty"`
	ChunksPerSource int      `json:"chunks_per_source,omitempty"`
	Format          string   `json:"format"`
}

func (r ExtractRequest) toTavily() tavilyExtractRequest {
	out := tavilyExtractRequest{Format: "text"}
	for _, u := range r.URLs {
		out.URLs = append(out.URLs, strings.TrimSpace(u))
	}
	if q := strings.TrimSpace(r.Query); q != "" {
		out.Query = q
		out.ChunksPerSource = r.ChunksPerSource
		if out.ChunksPerSource == 0 {
			out.ChunksPerSource = DefaultChunksPerSource
		}
	}
	return out
}
