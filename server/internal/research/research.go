// Package research wraps web research for the agent's `research` MCP tool.
//
// The agent depends on the Searcher interface only. Implementations:
//   - Mock (mock.go): canned, deterministic findings for tests and offline dev.
//   - FakeTavilyServer (fake_server.go): an httptest server speaking Tavily's
//     REST shape, for testing the real HTTP client once it exists.
package research

import (
	"context"
	"errors"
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
)

var (
	ErrEmptyQuery   = errors.New("research: empty query")
	ErrInvalidLimit = errors.New("research: max_results must be between 0 and 20")
	ErrUnauthorized = errors.New("research: unauthorized (check TAVILY_API_KEY)")
	ErrRateLimited  = errors.New("research: rate limited")
)

// Validate applies Tavily's constraints so mocks reject what the real API would.
func (r SearchRequest) Validate() error {
	if r.Query == "" {
		return ErrEmptyQuery
	}
	if r.MaxResults < 0 || r.MaxResults > MaxMaxResults {
		return ErrInvalidLimit
	}
	return nil
}

func (r SearchRequest) limit() int {
	if r.MaxResults == 0 {
		return DefaultMaxResults
	}
	return r.MaxResults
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

// ToTavily converts a SearchRequest to the wire body.
func (r SearchRequest) ToTavily() TavilyRequest {
	return TavilyRequest{
		Query:          r.Query,
		SearchDepth:    r.SearchDepth,
		Topic:          r.Topic,
		MaxResults:     r.MaxResults,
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
