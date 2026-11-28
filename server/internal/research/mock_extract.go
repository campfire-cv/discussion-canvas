package research

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"
)

var _ Extractor = (*Mock)(nil)

// Extract returns m.Pages[url] when present, otherwise generated text naming
// the URL (and the query). Hosts ending in ".invalid" fail like an
// unreachable site does on Tavily.
func (m *Mock) Extract(ctx context.Context, req ExtractRequest) (ExtractResult, error) {
	if err := req.Validate(); err != nil {
		return ExtractResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return ExtractResult{}, fmt.Errorf("research mock: %w", err)
	}
	if m.Err != nil {
		return ExtractResult{}, m.Err
	}
	now := time.Now
	if m.Now != nil {
		now = m.Now
	}
	at := now().UTC()
	out := ExtractResult{Query: req.Query}
	for _, raw := range req.URLs {
		u, _ := url.Parse(strings.TrimSpace(raw))
		if strings.HasSuffix(u.Hostname(), ".invalid") {
			out.Failed = append(out.Failed, FailedURL{URL: raw, Error: "Failed to fetch url"})
			continue
		}
		if p, ok := m.Pages[raw]; ok {
			p.RetrievedAt = at
			out.Pages = append(out.Pages, p)
			continue
		}
		content := fmt.Sprintf("Mock content of %s.", raw)
		if q := strings.TrimSpace(req.Query); q != "" {
			content = fmt.Sprintf("Mock passage of %s about %s.", raw, q)
		}
		out.Pages = append(out.Pages, Page{URL: raw, Title: "Mock page " + u.Hostname(), Content: content, RetrievedAt: at})
	}
	return out, nil
}
