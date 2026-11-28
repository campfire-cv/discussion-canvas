package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/research"
)

const (
	maxReadURLs        = 5    // per call; Tavily allows 20 but each page costs context
	maxPageCharsResult = 4000 // page text returned to the model
	maxPageCharsStored = 2000 // page text kept on the topic (context file)
)

// registerReadURL adds read_url: Tavily /extract for links the user mentioned
// or the seed context lists. Results are stored on the topic like research
// findings (one per URL), so later turns see them in the context file.
func registerReadURL(r *Registry, d Deps, getEngine func(context.Context, string) (*canvas.Engine, error)) {
	r.Register(Tool{
		Name: "read_url",
		Description: "Read specific web pages (Tavily extract): links the user mentioned or the session context lists. " +
			"With `focus`, returns only the passages relevant to it (preferred; much shorter). " +
			"Stores the text on the topic like research findings. Use `research` to search; use this to read a known URL.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["urls", "topic_id"],
			"properties": {
				"urls": {"type": "array", "items": {"type": "string"}, "minItems": 1, "maxItems": 5, "description": "Absolute http(s) URLs"},
				"topic_id": {"type": "string", "description": "Topic id to attach the page text to"},
				"focus": {"type": "string", "description": "What you need from the pages, e.g. 'lifespan and health issues'; returns only matching passages"}
			}
		}`),
		Handler: func(ctx context.Context, sessionID string, args json.RawMessage) (json.RawMessage, error) {
			var in struct {
				URLs    []string `json:"urls"`
				TopicID string   `json:"topic_id"`
				Focus   string   `json:"focus"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, fmt.Errorf("invalid arguments: %w", err)
			}
			if len(in.URLs) > maxReadURLs {
				return nil, fmt.Errorf("read_url: at most %d urls per call", maxReadURLs)
			}
			eng, err := getEngine(ctx, sessionID)
			if err != nil {
				return nil, err
			}
			if !eng.HasTopic(in.TopicID) { // check before paying for the read
				return nil, fmt.Errorf("%w: %q", canvas.ErrTopicNotFound, in.TopicID)
			}
			res, err := d.Extractor.Extract(ctx, research.ExtractRequest{URLs: in.URLs, Query: in.Focus})
			if err != nil {
				return nil, err
			}

			label := "read_url"
			if f := strings.TrimSpace(in.Focus); f != "" {
				label = "read_url: " + f
			}
			type page struct {
				Title     string `json:"title"`
				URL       string `json:"url"`
				Content   string `json:"content"`
				Truncated bool   `json:"truncated,omitempty"`
			}
			pages := make([]page, 0, len(res.Pages))
			findings := make([]research.Finding, 0, len(res.Pages))
			for _, p := range res.Pages {
				content := truncateRunes(p.Content, maxPageCharsResult)
				pages = append(pages, page{Title: p.Title, URL: p.URL, Content: content, Truncated: content != p.Content})
				findings = append(findings, research.Finding{
					Query: label, Title: p.Title, URL: p.URL,
					Snippet: truncateRunes(p.Content, maxPageCharsStored), RetrievedAt: p.RetrievedAt,
				})
			}
			if len(findings) > 0 {
				if _, err := eng.RecordResearch(ctx, in.TopicID, findings); err != nil {
					return nil, err
				}
			}
			out := map[string]any{"topic_id": in.TopicID, "pages": pages}
			if len(res.Failed) > 0 {
				out["failed"] = res.Failed
			}
			return json.Marshal(out)
		},
	})
}
