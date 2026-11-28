package canvas

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/yoavschneider/discussion-canvas/server/internal/research"
)

// DefaultContextFileBytes caps a rendered topic context file. Large enough for a few
// queries' worth of findings, small enough to include in every agent turn.
const DefaultContextFileBytes = 6000

// contextSnippetRunes caps each finding's snippet inside a context file.
const contextSnippetRunes = 400

// ContextFile renders the topic's research context file: a Markdown document,
// scoped to one session and one topic, holding everything research has found so far.
// It is derived from Topic.Research (the stored source of truth), grouped by query,
// newest query first. Rendering stops before maxBytes (<= 0 means
// DefaultContextFileBytes) and notes how many findings were left out.
func (t Topic) ContextFile(maxBytes int) string {
	if maxBytes <= 0 {
		maxBytes = DefaultContextFileBytes
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# %s (%s)\n", t.Title, t.ID)
	if s := strings.TrimSpace(t.Summary); s != "" {
		b.WriteString(s + "\n")
	}
	if len(t.Research) == 0 {
		b.WriteString("\nNo research yet.\n")
		return b.String()
	}

	groups := groupByQuery(t.Research)
	omitted := 0
	for gi, g := range groups {
		var sec strings.Builder
		fmt.Fprintf(&sec, "\n## %q\n", g.query)
		for _, f := range g.findings {
			title := strings.TrimSpace(f.Title)
			if title == "" {
				title = f.URL
			}
			fmt.Fprintf(&sec, "- %s — %s\n", title, f.URL)
			if s := oneLine(f.Snippet); s != "" {
				fmt.Fprintf(&sec, "  %s\n", truncate(s, contextSnippetRunes))
			}
		}
		if b.Len()+sec.Len() > maxBytes {
			for _, rest := range groups[gi:] {
				omitted += len(rest.findings)
			}
			break
		}
		b.WriteString(sec.String())
	}
	if omitted > 0 {
		fmt.Fprintf(&b, "\n(%d older findings omitted; re-run research if you need them)\n", omitted)
	}
	return b.String()
}

// LastResearchedAt is the newest RetrievedAt among the topic's findings (zero if none).
func (t Topic) LastResearchedAt() time.Time {
	var last time.Time
	for _, f := range t.Research {
		if f.RetrievedAt.After(last) {
			last = f.RetrievedAt
		}
	}
	return last
}

type queryGroup struct {
	query    string
	findings []research.Finding
}

// groupByQuery groups findings by query, newest query (last recorded) first,
// keeping recorded order within a query.
func groupByQuery(findings []research.Finding) []queryGroup {
	var groups []queryGroup
	idx := map[string]int{}
	for _, f := range findings {
		q := strings.TrimSpace(f.Query)
		if q == "" {
			q = "(no query)"
		}
		i, ok := idx[q]
		if !ok {
			i = len(groups)
			idx[q] = i
			groups = append(groups, queryGroup{query: q})
		}
		groups[i].findings = append(groups[i].findings, f)
	}
	slices.Reverse(groups)
	return groups
}

// mergeFindings appends incoming findings to existing ones; a finding whose URL is
// already present replaces the older one, so the context file never repeats a source.
func mergeFindings(existing, incoming []research.Finding) []research.Finding {
	seen := make(map[string]struct{}, len(incoming))
	for _, f := range incoming {
		if f.URL != "" {
			seen[f.URL] = struct{}{}
		}
	}
	out := make([]research.Finding, 0, len(existing)+len(incoming))
	for _, f := range existing {
		if _, dup := seen[f.URL]; dup && f.URL != "" {
			continue
		}
		out = append(out, f)
	}
	return append(out, incoming...)
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func truncate(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	r := []rune(s)
	return string(r[:maxRunes]) + "…"
}
