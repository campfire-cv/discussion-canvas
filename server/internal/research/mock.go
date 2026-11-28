package research

import (
	"context"
	"fmt"
	"hash/fnv"
	"slices"
	"strings"
	"sync"
	"time"
)

// Mock is an in-memory Searcher with canned fixtures and a deterministic
// fallback, so agent tests and offline dev never hit Tavily.
//
// Lookup order: Err (if set) → exact-query fixture → first fixture whose
// keyword appears in the query → generated findings derived from the query.
type Mock struct {
	// Fixtures maps a lowercase keyword or exact query to findings.
	Fixtures map[string][]Finding
	// Pages maps a URL to what Extract returns for it (otherwise generated).
	Pages map[string]Page
	// Err, when non-nil, is returned from every Search call (e.g. ErrRateLimited).
	Err error
	// Latency simulates network time; Search honours ctx cancellation while waiting.
	Latency time.Duration
	// Now stamps RetrievedAt; defaults to time.Now.
	Now func() time.Time

	mu    sync.Mutex
	calls []SearchRequest
}

var _ Searcher = (*Mock)(nil)

// NewMock returns a Mock preloaded with DefaultFixtures.
func NewMock() *Mock {
	return &Mock{Fixtures: DefaultFixtures()}
}

func (m *Mock) Search(ctx context.Context, req SearchRequest) (SearchResult, error) {
	m.mu.Lock()
	m.calls = append(m.calls, req)
	m.mu.Unlock()

	if err := req.Validate(); err != nil {
		return SearchResult{}, err
	}
	if m.Latency > 0 {
		t := time.NewTimer(m.Latency)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return SearchResult{}, fmt.Errorf("research mock: %w", ctx.Err())
		case <-t.C:
		}
	}
	if err := ctx.Err(); err != nil {
		return SearchResult{}, fmt.Errorf("research mock: %w", err)
	}
	if m.Err != nil {
		return SearchResult{}, m.Err
	}

	now := time.Now
	if m.Now != nil {
		now = m.Now
	}
	at := now().UTC()

	findings := m.lookup(req.Query)
	findings = filterDomains(findings, req.IncludeDomains, req.ExcludeDomains)
	if n := req.limit(); len(findings) > n {
		findings = findings[:n]
	}
	out := SearchResult{Query: req.Query, Findings: make([]Finding, len(findings))}
	for i, f := range findings {
		f.Query, f.RetrievedAt = req.Query, at
		out.Findings[i] = f
	}
	if req.IncludeAnswer && len(out.Findings) > 0 {
		out.Answer = fmt.Sprintf("Mock answer for %q based on %d sources: %s",
			req.Query, len(out.Findings), out.Findings[0].Snippet)
	}
	return out, nil
}

// Calls returns a copy of every request seen, for assertions.
func (m *Mock) Calls() []SearchRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.calls)
}

func (m *Mock) lookup(query string) []Finding {
	q := strings.ToLower(strings.TrimSpace(query))
	if f, ok := m.Fixtures[q]; ok {
		return slices.Clone(f)
	}
	// Longest keyword wins so "dog breed" beats "dog"; ties break alphabetically.
	keys := make([]string, 0, len(m.Fixtures))
	for k := range m.Fixtures {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	for _, k := range keys {
		if strings.Contains(q, k) {
			return slices.Clone(m.Fixtures[k])
		}
	}
	return generated(query, MaxMaxResults)
}

// generated builds stable, plausible-looking findings from the query text.
func generated(query string, n int) []Finding {
	h := fnv.New32a()
	h.Write([]byte(strings.ToLower(query)))
	seed := h.Sum32()
	slug := slugify(query)
	out := make([]Finding, n)
	for i := range n {
		out[i] = Finding{
			Title:   fmt.Sprintf("%s — overview %d", query, i+1),
			URL:     fmt.Sprintf("https://example.org/%s/%d", slug, i+1),
			Snippet: fmt.Sprintf("Mock snippet %d about %s (seed %d).", i+1, query, seed%1000),
			Score:   0.95 - float64(i)*0.04,
		}
	}
	return out
}

func filterDomains(in []Finding, include, exclude []string) []Finding {
	if len(include) == 0 && len(exclude) == 0 {
		return in
	}
	match := func(url string, domains []string) bool {
		for _, d := range domains {
			if strings.Contains(url, "://"+d) || strings.Contains(url, "."+d) {
				return true
			}
		}
		return false
	}
	var out []Finding
	for _, f := range in {
		if len(include) > 0 && !match(f.URL, include) {
			continue
		}
		if match(f.URL, exclude) {
			continue
		}
		out = append(out, f)
	}
	return out
}

func slugify(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		case !dash && b.Len() > 0:
			b.WriteByte('-')
			dash = true
		}
	}
	return strings.TrimSuffix(b.String(), "-")
}

// DefaultFixtures returns canned findings for the topics the demo script uses.
// Facts are approximate and for UI/dev only.
func DefaultFixtures() map[string][]Finding {
	return map[string][]Finding{
		"dog breed": {
			{Title: "Labrador Retriever: size, temperament, care", URL: "https://www.akc.org/dog-breeds/labrador-retriever/",
				Snippet: "Height 55–62 cm, weight 25–36 kg. High energy, moderate shedding, very family friendly.", Score: 0.93},
			{Title: "Border Collie breed profile", URL: "https://www.akc.org/dog-breeds/border-collie/",
				Snippet: "Height 46–56 cm, weight 14–20 kg. Very high energy, needs daily mental work, moderate shedding.", Score: 0.89},
			{Title: "French Bulldog facts", URL: "https://www.akc.org/dog-breeds/french-bulldog/",
				Snippet: "Height 28–33 cm, weight 8–13 kg. Low energy, light shedding, suited to apartments.", Score: 0.86},
			{Title: "Poodle (Standard) overview", URL: "https://en.wikipedia.org/wiki/Poodle",
				Snippet: "Height 45–60 cm, weight 20–32 kg. Low-shedding coat, high intelligence, moderate energy.", Score: 0.81},
			{Title: "Choosing a dog breed for your lifestyle", URL: "https://www.thesprucepets.com/choosing-a-dog-breed",
				Snippet: "Compare size, energy level, grooming and shedding before picking a breed.", Score: 0.72},
		},
		"solar panel": {
			{Title: "Solar panel efficiency by type", URL: "https://www.energy.gov/eere/solar/solar-photovoltaic-cell-basics",
				Snippet: "Monocrystalline 20–23%, polycrystalline 15–18%, thin-film 10–13% typical module efficiency.", Score: 0.91},
			{Title: "Residential solar cost trends", URL: "https://www.nrel.gov/solar/market-research-analysis.html",
				Snippet: "Installed residential system prices have fallen steadily over the past decade.", Score: 0.84},
			{Title: "How long do solar panels last?", URL: "https://en.wikipedia.org/wiki/Solar_panel",
				Snippet: "Most panels carry 25-year performance warranties and degrade about 0.5% per year.", Score: 0.77},
		},
		"coffee": {
			{Title: "Caffeine content of common drinks", URL: "https://www.mayoclinic.org/healthy-lifestyle/nutrition-and-healthy-eating/in-depth/caffeine/art-20049372",
				Snippet: "Brewed coffee ~95 mg per 240 ml, espresso ~63 mg per shot, black tea ~47 mg.", Score: 0.9},
			{Title: "History of coffee", URL: "https://en.wikipedia.org/wiki/History_of_coffee",
				Snippet: "Coffee drinking spread from Yemen in the 15th century to the Ottoman Empire and Europe.", Score: 0.8},
		},
	}
}
