package canvas

import (
	"strings"
	"testing"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/research"
)

func TestTopicContextFile(t *testing.T) {
	f := func(q, title, url, snip string) research.Finding {
		return research.Finding{Query: q, Title: title, URL: url, Snippet: snip}
	}
	tests := []struct {
		name     string
		topic    Topic
		maxBytes int
		want     []string
		wantNot  []string
		order    []string // must appear in this order
	}{
		{
			name:  "no research",
			topic: Topic{ID: "t_1", Title: "Dogs", Summary: "Which breed"},
			want:  []string{"# Dogs (t_1)", "Which breed", "No research yet."},
		},
		{
			name: "grouped by query, newest first",
			topic: Topic{ID: "t_1", Title: "Dogs", Research: []research.Finding{
				f("dog breeds", "AKC", "https://akc.org", "Labrador  is\n popular"),
				f("dog size", "Sizes", "https://sizes.example", "small dogs"),
				f("dog breeds", "Wiki", "https://wiki.example", "list"),
			}},
			want:  []string{`## "dog breeds"`, "- AKC — https://akc.org", "  Labrador is popular", "- Wiki — https://wiki.example"},
			order: []string{`## "dog size"`, `## "dog breeds"`},
		},
		{
			name: "budget drops oldest queries",
			topic: Topic{ID: "t_1", Title: "Dogs", Research: []research.Finding{
				f("old", "Old", "https://old.example", strings.Repeat("x", 300)),
				f("new", "New", "https://new.example", "fresh"),
			}},
			maxBytes: 150,
			want:     []string{`## "new"`, "(1 older findings omitted"},
			wantNot:  []string{"old.example"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.topic.ContextFile(tt.maxBytes)
			for _, w := range tt.want {
				if !strings.Contains(got, w) {
					t.Errorf("missing %q in:\n%s", w, got)
				}
			}
			for _, w := range tt.wantNot {
				if strings.Contains(got, w) {
					t.Errorf("unexpected %q in:\n%s", w, got)
				}
			}
			last := -1
			for _, w := range tt.order {
				i := strings.Index(got, w)
				if i <= last {
					t.Errorf("%q out of order in:\n%s", w, got)
				}
				last = i
			}
		})
	}
}

func TestMergeFindingsDedupesByURL(t *testing.T) {
	old := []research.Finding{{URL: "a", Snippet: "old a"}, {URL: "b"}, {URL: ""}}
	got := mergeFindings(old, []research.Finding{{URL: "a", Snippet: "new a"}, {URL: ""}})
	var urls []string
	for _, f := range got {
		urls = append(urls, f.URL)
	}
	if strings.Join(urls, ",") != "b,,a," {
		t.Fatalf("urls = %v", urls)
	}
	if got[2].Snippet != "new a" {
		t.Fatalf("expected newer finding to win, got %q", got[2].Snippet)
	}
}

func TestLastResearchedAt(t *testing.T) {
	t1 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Hour)
	tp := Topic{Research: []research.Finding{{RetrievedAt: t2}, {RetrievedAt: t1}}}
	if got := tp.LastResearchedAt(); !got.Equal(t2) {
		t.Fatalf("got %v, want %v", got, t2)
	}
	if got := (Topic{}).LastResearchedAt(); !got.IsZero() {
		t.Fatalf("got %v, want zero", got)
	}
}
