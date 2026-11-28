// Package research wraps web research for the agent's `research` and
// `read_url` MCP tools.
//
// The agent depends on the Searcher and Extractor interfaces only. Implementations:
//   - Tavily (tavily.go): the real client (POST /search, POST /extract).
//   - Mock (mock.go): canned, deterministic findings for tests and offline dev.
//   - FakeTavilyServer (fake_server.go): an httptest server speaking Tavily's
//     REST shape, for testing the real HTTP client once it exists.
package research

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Searcher runs a web search and returns condensed findings.
type Searcher interface {
	Search(ctx context.Context, req SearchRequest) (SearchResult, error)
}

// SearchRequest mirrors the subset of Tavily /search parameters we use.
type SearchRequest struct {
	Query          string
	MaxResults     int    // 0 means DefaultMaxResults; Tavily allows 0..20
	SearchDepth    string // "basic" | "advanced"; empty means "basic"
	Topic          string // "general" | "news"; empty means "general"
	TimeRange      string // "" | "day" | "week" | "month" | "year": only results from that period
	IncludeAnswer  bool
	IncludeDomains []string
	ExcludeDomains []string
}

// SearchResult is what the research tool hands back to the agent.
type SearchResult struct {
	Query    string
	Answer   string // only set when IncludeAnswer was requested
	Findings []Finding
}

// Finding matches components.schemas.Finding in api/openapi.yaml.
type Finding struct {
	Query       string    `json:"query"`
	Title       string    `json:"title"`
	URL         string    `json:"url"`
	Snippet     string    `json:"snippet"`
	Score       float64   `json:"score,omitempty"`
	RetrievedAt time.Time `json:"retrieved_at,omitzero"`
}

const (
	DefaultMaxResults = 5
	MaxMaxResults     = 20
	MaxIncludeDomains = 300
	MaxExcludeDomains = 150
)

var (
	ErrEmptyQuery     = errors.New("research: empty query")
	ErrInvalidLimit   = errors.New("research: max_results must be between 0 and 20")
	ErrInvalidDepth   = errors.New("research: search_depth must be basic or advanced")
	ErrInvalidTopic   = errors.New("research: topic must be general or news")
	ErrInvalidRange   = errors.New("research: time_range must be day, week, month or year")
	ErrTooManyDomains = errors.New("research: too many domain filters")
	ErrUnauthorized   = errors.New("research: unauthorized (check TAVILY_API_KEY)")
	ErrRateLimited    = errors.New("research: rate limited")
)

// Validate applies Tavily's constraints so mocks reject what the real API would.
func (r SearchRequest) Validate() error {
	if strings.TrimSpace(r.Query) == "" {
		return ErrEmptyQuery
	}
	if r.MaxResults < 0 || r.MaxResults > MaxMaxResults {
		return ErrInvalidLimit
	}
	switch r.SearchDepth {
	case "", "basic", "advanced":
	default:
		return fmt.Errorf("%w: %q", ErrInvalidDepth, r.SearchDepth)
	}
	switch r.Topic {
	case "", "general", "news":
	default:
		return fmt.Errorf("%w: %q", ErrInvalidTopic, r.Topic)
	}
	switch r.TimeRange {
	case "", "day", "week", "month", "year":
	default:
		return fmt.Errorf("%w: %q", ErrInvalidRange, r.TimeRange)
	}
	if len(r.IncludeDomains) > MaxIncludeDomains {
		return fmt.Errorf("%w: include_domains has %d (max %d)", ErrTooManyDomains, len(r.IncludeDomains), MaxIncludeDomains)
	}
	if len(r.ExcludeDomains) > MaxExcludeDomains {
		return fmt.Errorf("%w: exclude_domains has %d (max %d)", ErrTooManyDomains, len(r.ExcludeDomains), MaxExcludeDomains)
	}
	return nil
}

func (r SearchRequest) limit() int {
	if r.MaxResults == 0 {
		return DefaultMaxResults
	}
	return r.MaxResults
}

func (r SearchRequest) searchDepth() string {
	if r.SearchDepth == "" {
		return "basic"
	}
	return r.SearchDepth
}

func (r SearchRequest) topic() string {
	if r.Topic == "" {
		return "general"
	}
	return r.Topic
}

// Sources returns the finding URLs in order, for Viz.Sources.
func (r SearchResult) Sources() []string {
	out := make([]string, 0, len(r.Findings))
	for _, f := range r.Findings {
		out = append(out, f.URL)
	}
	return out
}

// --- Tavily wire format (POST https://api.tavily.com/search) ---

// TavilyRequest is the JSON body Tavily expects (snake_case, Bearer auth).
type TavilyRequest struct {
	Query          string   `json:"query"`
	SearchDepth    string   `json:"search_depth,omitempty"`
	Topic          string   `json:"topic,omitempty"`
	MaxResults     int      `json:"max_results,omitempty"`
	TimeRange      string   `json:"time_range,omitempty"`
	IncludeAnswer  bool     `json:"include_answer,omitempty"`
	IncludeDomains []string `json:"include_domains,omitempty"`
	ExcludeDomains []string `json:"exclude_domains,omitempty"`
}

// TavilyResponse is Tavily's /search response.
type TavilyResponse struct {
	Query        string         `json:"query"`
	Answer       string         `json:"answer,omitempty"`
	Images       []string       `json:"images"`
	Results      []TavilyResult `json:"results"`
	ResponseTime float64        `json:"response_time"`
	RequestID    string         `json:"request_id,omitempty"`
}

// TavilyResult is one ranked hit; Content is the relevant snippet.
type TavilyResult struct {
	Title   string  `json:"title"`
	URL     string  `json:"url"`
	Content string  `json:"content"`
	Score   float64 `json:"score"`
}

// ToTavily converts a SearchRequest to the wire body with defaults resolved
// explicitly (max_results=5, search_depth="basic", topic="general").
func (r SearchRequest) ToTavily() TavilyRequest {
	return TavilyRequest{
		Query:          strings.TrimSpace(r.Query),
		SearchDepth:    r.searchDepth(),
		Topic:          r.topic(),
		MaxResults:     r.limit(),
		TimeRange:      r.TimeRange,
		IncludeAnswer:  r.IncludeAnswer,
		IncludeDomains: r.IncludeDomains,
		ExcludeDomains: r.ExcludeDomains,
	}
}

// FromTavily condenses a wire response into a SearchResult.
func FromTavily(resp TavilyResponse, at time.Time) SearchResult {
	out := SearchResult{Query: resp.Query, Answer: resp.Answer}
	for _, r := range resp.Results {
		out.Findings = append(out.Findings, Finding{
			Query: resp.Query, Title: r.Title, URL: r.URL, Snippet: r.Content,
			Score: r.Score, RetrievedAt: at,
		})
	}
	return out
}
