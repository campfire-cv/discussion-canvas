package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/blob"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/ids"
	"github.com/yoavschneider/discussion-canvas/server/internal/research"
	"github.com/yoavschneider/discussion-canvas/server/internal/svggen"
	"github.com/yoavschneider/discussion-canvas/server/internal/svgsafe"
)

const maxSnippetChars = 300

// AssetStore persists SVG asset metadata. store.Store satisfies this interface.
type AssetStore interface {
	PutAsset(ctx context.Context, a *canvas.Asset) error
}

// Deps provides the dependencies needed by the standard canvas MCP tools.
type Deps struct {
	Engines       *canvas.Manager
	Searcher      research.Searcher
	SVGGenerator  svggen.Generator
	Blobs         blob.BlobStore
	Assets        AssetStore
	MaxAssetBytes int64
}

// RegisterCanvasTools registers the core canvas + research tools on r.
func RegisterCanvasTools(r *Registry, d Deps) {
	getEngine := func(ctx context.Context, sessionID string) (*canvas.Engine, error) {
		if d.Engines == nil {
			return nil, fmt.Errorf("mcp: engine manager not configured")
		}
		return d.Engines.Get(ctx, sessionID)
	}

	r.Register(Tool{
		Name:        "set_topic",
		Description: "Create a new discussion topic or switch back to an existing topic by title. Returns topic_id.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["title", "summary"],
			"properties": {
				"title": {"type": "string", "description": "Short topic title"},
				"summary": {"type": "string", "description": "1-2 sentence summary of the topic"},
				"parent_id": {"type": "string", "description": "Optional parent topic id for subtopics"}
			}
		}`),
		Handler: func(ctx context.Context, sessionID string, args json.RawMessage) (json.RawMessage, error) {
			var in struct {
				Title    string `json:"title"`
				Summary  string `json:"summary"`
				ParentID string `json:"parent_id"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, fmt.Errorf("invalid arguments: %w", err)
			}
			eng, err := getEngine(ctx, sessionID)
			if err != nil {
				return nil, err
			}
			t, err := eng.SetTopic(ctx, in.Title, in.Summary, in.ParentID)
			if err != nil {
				return nil, err
			}
			return json.Marshal(map[string]any{
				"topic_id": t.ID,
				"title":    t.Title,
				"status":   t.Status,
			})
		},
	})

	r.Register(Tool{
		Name:        "list_topics",
		Description: "List topics discussed so far in this session, their status, and linked viz ids.",
		InputSchema: json.RawMessage(`{"type": "object", "properties": {}}`),
		Handler: func(ctx context.Context, sessionID string, _ json.RawMessage) (json.RawMessage, error) {
			eng, err := getEngine(ctx, sessionID)
			if err != nil {
				return nil, err
			}
			topics := eng.Topics()
			type item struct {
				ID       string   `json:"id"`
				Title    string   `json:"title"`
				Summary  string   `json:"summary"`
				ParentID *string  `json:"parent_id,omitempty"`
				Status   string   `json:"status"`
				VizIDs   []string `json:"viz_ids"`
			}
			out := make([]item, len(topics))
			for i, t := range topics {
				out[i] = item{
					ID: t.ID, Title: t.Title, Summary: t.Summary,
					ParentID: t.ParentID, Status: t.Status, VizIDs: t.VizIDs,
				}
			}
			return json.Marshal(map[string]any{"topics": out})
		},
	})

	r.Register(Tool{
		Name:        "research",
		Description: "Search the web for factual information about a topic. Stores findings on the topic and returns condensed findings and source URLs.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["query", "topic_id"],
			"properties": {
				"query": {"type": "string", "description": "Web search query"},
				"topic_id": {"type": "string", "description": "Topic id to attach findings to"},
				"max_results": {"type": "integer", "minimum": 1, "maximum": 20}
			}
		}`),
		Handler: func(ctx context.Context, sessionID string, args json.RawMessage) (json.RawMessage, error) {
			var in struct {
				Query      string `json:"query"`
				TopicID    string `json:"topic_id"`
				MaxResults int    `json:"max_results"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, fmt.Errorf("invalid arguments: %w", err)
			}
			if d.Searcher == nil {
				return nil, fmt.Errorf("mcp: searcher not configured")
			}
			eng, err := getEngine(ctx, sessionID)
			if err != nil {
				return nil, err
			}
			res, err := d.Searcher.Search(ctx, research.SearchRequest{
				Query:      in.Query,
				MaxResults: in.MaxResults,
			})
			if err != nil {
				return nil, err
			}
			if _, err := eng.RecordResearch(ctx, in.TopicID, res.Findings); err != nil {
				return nil, err
			}
			type condensed struct {
				Title   string `json:"title"`
				URL     string `json:"url"`
				Snippet string `json:"snippet"`
			}
			findings := make([]condensed, len(res.Findings))
			for i, f := range res.Findings {
				findings[i] = condensed{
					Title:   f.Title,
					URL:     f.URL,
					Snippet: truncateRunes(f.Snippet, maxSnippetChars),
				}
			}
			return json.Marshal(map[string]any{
				"topic_id": in.TopicID,
				"query":    res.Query,
				"findings": findings,
			})
		},
	})

	r.Register(Tool{
		Name:        "get_topic_context",
		Description: "Read a topic's research context file: Markdown with everything researched for that topic so far (queries, sources, snippets). The active topic's file is already in the turn input.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["topic_id"],
			"properties": {
				"topic_id": {"type": "string"}
			}
		}`),
		Handler: func(ctx context.Context, sessionID string, args json.RawMessage) (json.RawMessage, error) {
			var in struct {
				TopicID string `json:"topic_id"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, fmt.Errorf("invalid arguments: %w", err)
			}
			eng, err := getEngine(ctx, sessionID)
			if err != nil {
				return nil, err
			}
			file, err := eng.TopicContext(in.TopicID, 0)
			if err != nil {
				return nil, err
			}
			return json.Marshal(map[string]any{"topic_id": in.TopicID, "context_file": file})
		},
	})

	r.Register(Tool{
		Name:        "create_viz",
		Description: "Create a visualization on the canvas for a topic. Returns viz_id.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["topic_id", "kind", "title", "data"],
			"properties": {
				"topic_id": {"type": "string"},
				"kind": {"type": "string", "enum": ["bar", "comparison_table", "cards", "timeline", "tree", "network", "map", "scatter", "svg"]},
				"title": {"type": "string"},
				"subtitle": {"type": "string"},
				"data": {"type": "object"},
				"options": {"type": "object"},
				"sources": {"type": "array", "items": {"type": "string"}}
			}
		}`),
		Handler: func(ctx context.Context, sessionID string, args json.RawMessage) (json.RawMessage, error) {
			var in struct {
				TopicID  string          `json:"topic_id"`
				Kind     string          `json:"kind"`
				Title    string          `json:"title"`
				Subtitle string          `json:"subtitle"`
				Data     json.RawMessage `json:"data"`
				Options  json.RawMessage `json:"options"`
				Sources  sourceList      `json:"sources"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, fmt.Errorf("invalid arguments: %w", err)
			}
			eng, err := getEngine(ctx, sessionID)
			if err != nil {
				return nil, err
			}
			v, err := eng.CreateViz(ctx, in.TopicID, in.Kind, in.Title, in.Subtitle, in.Data, in.Options, in.Sources)
			if err != nil {
				return nil, err
			}
			return json.Marshal(map[string]any{
				"viz_id":   v.ID,
				"topic_id": v.TopicID,
				"kind":     v.Kind,
				"version":  v.Version,
			})
		},
	})

	r.Register(Tool{
		Name:        "get_viz",
		Description: "Read a visualization by viz_id. Omit version for the latest, or provide an older version number to view that revision without changing the canvas.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["viz_id"],
			"properties": {
				"viz_id": {"type": "string"},
				"version": {"type": "integer", "minimum": 1}
			}
		}`),
		Handler: func(ctx context.Context, sessionID string, args json.RawMessage) (json.RawMessage, error) {
			var in struct {
				VizID   string `json:"viz_id"`
				Version *int   `json:"version"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, fmt.Errorf("invalid arguments: %w", err)
			}
			version := 0
			if in.Version != nil {
				if *in.Version < 1 {
					return nil, fmt.Errorf("version must be positive")
				}
				version = *in.Version
			}
			eng, err := getEngine(ctx, sessionID)
			if err != nil {
				return nil, err
			}
			viz, err := eng.GetVizVersion(ctx, in.VizID, version)
			if err != nil {
				return nil, err
			}
			return json.Marshal(viz)
		},
	})

	r.Register(Tool{
		Name:        "update_viz",
		Description: "Update an existing visualization in place (same viz_id). Pass changed fields inside patch.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["viz_id", "patch"],
			"properties": {
				"viz_id": {"type": "string"},
				"patch": {
					"type": "object",
					"properties": {
						"title": {"type": "string"},
						"subtitle": {"type": "string"},
						"data": {"type": "object"},
						"options": {"type": "object"},
						"sources": {"type": "array", "items": {"type": "string"}}
					}
				}
			}
		}`),
		Handler: func(ctx context.Context, sessionID string, args json.RawMessage) (json.RawMessage, error) {
			var in struct {
				VizID string `json:"viz_id"`
				Patch struct {
					Title    *string         `json:"title"`
					Subtitle *string         `json:"subtitle"`
					Data     json.RawMessage `json:"data"`
					Options  json.RawMessage `json:"options"`
					Sources  sourceList      `json:"sources"`
				} `json:"patch"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, fmt.Errorf("invalid arguments: %w", err)
			}
			eng, err := getEngine(ctx, sessionID)
			if err != nil {
				return nil, err
			}
			v, err := eng.UpdateViz(ctx, in.VizID, in.Patch.Title, in.Patch.Subtitle, in.Patch.Data, in.Patch.Options, in.Patch.Sources)
			if err != nil {
				return nil, err
			}
			return json.Marshal(map[string]any{
				"viz_id":  v.ID,
				"version": v.Version,
			})
		},
	})

	r.Register(Tool{
		Name:        "replace_viz",
		Description: "Replace an existing visualization's kind and content in the same canvas slot (same viz_id).",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["viz_id", "kind", "title", "data"],
			"properties": {
				"viz_id": {"type": "string"},
				"kind": {"type": "string", "enum": ["bar", "comparison_table", "cards", "timeline", "tree", "network", "map", "scatter", "svg"]},
				"title": {"type": "string"},
				"subtitle": {"type": "string"},
				"data": {"type": "object"},
				"options": {"type": "object"},
				"sources": {"type": "array", "items": {"type": "string"}}
			}
		}`),
		Handler: func(ctx context.Context, sessionID string, args json.RawMessage) (json.RawMessage, error) {
			var in struct {
				VizID    string          `json:"viz_id"`
				Kind     string          `json:"kind"`
				Title    string          `json:"title"`
				Subtitle string          `json:"subtitle"`
				Data     json.RawMessage `json:"data"`
				Options  json.RawMessage `json:"options"`
				Sources  sourceList      `json:"sources"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, fmt.Errorf("invalid arguments: %w", err)
			}
			eng, err := getEngine(ctx, sessionID)
			if err != nil {
				return nil, err
			}
			v, err := eng.ReplaceViz(ctx, in.VizID, in.Kind, in.Title, in.Subtitle, in.Data, in.Options, in.Sources)
			if err != nil {
				return nil, err
			}
			return json.Marshal(map[string]any{
				"viz_id":  v.ID,
				"kind":    v.Kind,
				"version": v.Version,
			})
		},
	})

	r.Register(Tool{
		Name:        "remove_viz",
		Description: "Remove a visualization from the canvas (kept in session history).",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["viz_id"],
			"properties": {
				"viz_id": {"type": "string"},
				"reason": {"type": "string"}
			}
		}`),
		Handler: func(ctx context.Context, sessionID string, args json.RawMessage) (json.RawMessage, error) {
			var in struct {
				VizID  string `json:"viz_id"`
				Reason string `json:"reason"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, fmt.Errorf("invalid arguments: %w", err)
			}
			eng, err := getEngine(ctx, sessionID)
			if err != nil {
				return nil, err
			}
			if err := eng.RemoveViz(ctx, in.VizID, in.Reason); err != nil {
				return nil, err
			}
			return json.Marshal(map[string]any{
				"viz_id":  in.VizID,
				"removed": true,
			})
		},
	})

	r.Register(Tool{
		Name:        "focus_viz",
		Description: "Bring an existing visualization into focus on the canvas, optionally highlighting specific item ids.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["viz_id"],
			"properties": {
				"viz_id": {"type": "string"},
				"highlight": {"type": "array", "items": {"type": "string"}}
			}
		}`),
		Handler: func(ctx context.Context, sessionID string, args json.RawMessage) (json.RawMessage, error) {
			var in struct {
				VizID     string   `json:"viz_id"`
				Highlight []string `json:"highlight"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, fmt.Errorf("invalid arguments: %w", err)
			}
			eng, err := getEngine(ctx, sessionID)
			if err != nil {
				return nil, err
			}
			if err := eng.FocusViz(ctx, in.VizID, in.Highlight); err != nil {
				return nil, err
			}
			return json.Marshal(map[string]any{
				"viz_id":  in.VizID,
				"focused": true,
			})
		},
	})

	r.Register(Tool{
		Name:        "get_canvas_state",
		Description: "Return a compact summary of current topics, displayed visualization ids/titles/kinds, and focus.",
		InputSchema: json.RawMessage(`{"type": "object", "properties": {}}`),
		Handler: func(ctx context.Context, sessionID string, _ json.RawMessage) (json.RawMessage, error) {
			eng, err := getEngine(ctx, sessionID)
			if err != nil {
				return nil, err
			}
			snap := eng.Snapshot()
			type compactTopic struct {
				ID     string   `json:"id"`
				Title  string   `json:"title"`
				Status string   `json:"status"`
				VizIDs []string `json:"viz_ids"`
			}
			type compactViz struct {
				ID      string `json:"id"`
				TopicID string `json:"topic_id"`
				Kind    string `json:"kind"`
				Title   string `json:"title"`
				Version int    `json:"version"`
			}
			topics := make([]compactTopic, len(snap.Topics))
			for i, t := range snap.Topics {
				topics[i] = compactTopic{ID: t.ID, Title: t.Title, Status: t.Status, VizIDs: t.VizIDs}
			}
			vizs := make([]compactViz, len(snap.Visualizations))
			for i, v := range snap.Visualizations {
				vizs[i] = compactViz{ID: v.ID, TopicID: v.TopicID, Kind: v.Kind, Title: v.Title, Version: v.Version}
			}
			return json.Marshal(map[string]any{
				"active_topic_id": snap.ActiveTopicID,
				"topics":          topics,
				"visualizations":  vizs,
				"agent_focus":     snap.AgentFocus,
				"user_focus":      snap.UserFocus,
			})
		},
	})

	r.Register(Tool{
		Name:        "generate_svg",
		Description: "Generate one SVG illustration, chart, diagram, or illustrated comparison. For an illustrated comparison, omit style and supply the subjects and their traits. Pass viz_id to revise an existing visualization in the same slot. Returns asset_id, viz_id, and version.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["topic_id", "title", "prompt"],
			"properties": {
				"topic_id": {"type": "string"},
				"viz_id": {"type": "string", "description": "Existing visualization in this topic to revise in place. Omit to create a visualization."},
				"title": {"type": "string"},
				"prompt": {"type": "string", "description": "One short sentence summarizing the subject and takeaway."},
				"design_brief": {"type": "string", "description": "Concrete art direction covering composition, reading order, subject-specific icons or marks paired with labels, palette, typography, and spacing."},
				"style": {"type": "string", "enum": ["chart", "card", "diagram"]},
				"unit": {"type": "string"},
				"series": {
					"type": "array",
					"items": {
						"type": "object",
						"required": ["label", "value"],
						"properties": {
							"label": {"type": "string"},
							"value": {"type": "number"}
						}
					}
				},
				"steps": {"type": "array", "items": {"type": "string"}},
				"width": {"type": "integer", "minimum": 1},
				"height": {"type": "integer", "minimum": 1}
			}
		}`),
		Handler: func(ctx context.Context, sessionID string, args json.RawMessage) (json.RawMessage, error) {
			var in struct {
				TopicID     string `json:"topic_id"`
				VizID       string `json:"viz_id"`
				Title       string `json:"title"`
				Prompt      string `json:"prompt"`
				DesignBrief string `json:"design_brief"`
				Style       string `json:"style"`
				Unit        string `json:"unit"`
				Series      []struct {
					Label string  `json:"label"`
					Value float64 `json:"value"`
				} `json:"series"`
				Steps  []string `json:"steps"`
				Width  int      `json:"width"`
				Height int      `json:"height"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, fmt.Errorf("invalid arguments: %w", err)
			}
			if d.SVGGenerator == nil {
				return nil, fmt.Errorf("mcp: svg generator not configured")
			}
			if d.Blobs == nil {
				return nil, fmt.Errorf("mcp: blob store not configured")
			}
			if d.Assets == nil {
				return nil, fmt.Errorf("mcp: asset store not configured")
			}
			eng, err := getEngine(ctx, sessionID)
			if err != nil {
				return nil, err
			}

			var findings []research.Finding
			foundTopic := false
			for _, t := range eng.Topics() {
				if t.ID == in.TopicID {
					foundTopic = true
					findings = t.Research
					break
				}
			}
			if !foundTopic {
				return nil, fmt.Errorf("%w: %s", canvas.ErrTopicNotFound, in.TopicID)
			}
			if in.VizID != "" {
				viz, err := eng.GetVizVersion(ctx, in.VizID, 0)
				if err != nil {
					return nil, err
				}
				if viz.Removed || viz.TopicID != in.TopicID {
					return nil, fmt.Errorf("%w in topic %q: %q", canvas.ErrVizNotFound, in.TopicID, in.VizID)
				}
			}

			series := make([]svggen.Point, len(in.Series))
			for i, p := range in.Series {
				series[i] = svggen.Point{Label: p.Label, Value: p.Value}
			}

			genRes, err := d.SVGGenerator.Generate(ctx, svggen.Request{
				SessionID:   sessionID,
				TopicID:     in.TopicID,
				Title:       in.Title,
				Prompt:      in.Prompt,
				DesignBrief: in.DesignBrief,
				Style:       svggen.Style(in.Style),
				Unit:        in.Unit,
				Series:      series,
				Steps:       in.Steps,
				Findings:    findings,
				Width:       in.Width,
				Height:      in.Height,
			})
			if err != nil {
				var providerErr *svggen.ProviderError
				if errors.As(err, &providerErr) && providerErr.StatusCode == http.StatusUnprocessableEntity && providerErr.Code == "unsupported_request" {
					return nil, &ToolError{
						Code:    providerErr.Code,
						Message: "Retry generate_svg once with a simpler prompt. Keep the requested subjects, essential data, and steps, and omit optional design details.",
						cause:   err,
					}
				}
				return nil, err
			}

			maxBytes := d.MaxAssetBytes
			if maxBytes <= 0 {
				maxBytes = svgsafe.DefaultMaxBytes
			}
			sanitized, info, err := svgsafe.SanitizeWithLimit(genRes.SVG, maxBytes)
			if err != nil {
				return nil, fmt.Errorf("mcp: sanitize svg: %w", err)
			}
			if err := svggen.CheckSafe(sanitized); err != nil {
				return nil, fmt.Errorf("mcp: unsafe svg: %w", err)
			}

			assetID := ids.NewAsset()
			key := blob.AssetKey(sessionID, assetID)
			if err := d.Blobs.Put(ctx, key, bytes.NewReader(sanitized), "image/svg+xml"); err != nil {
				return nil, fmt.Errorf("mcp: store svg blob: %w", err)
			}
			contentURL, err := d.Blobs.URL(ctx, key)
			if err != nil {
				return nil, fmt.Errorf("mcp: svg asset url: %w", err)
			}

			now := time.Now().UTC()
			tid := in.TopicID
			generationPrompt := genRes.Prompt
			if generationPrompt == "" {
				generationPrompt = strings.TrimSpace(in.Prompt + "\n\n" + in.DesignBrief)
			}
			asset := &canvas.Asset{
				ID:               assetID,
				SessionID:        sessionID,
				Name:             genRes.Name,
				ContentType:      "image/svg+xml",
				SizeBytes:        int64(len(sanitized)),
				SHA256:           info.SHA256,
				Origin:           canvas.AssetOriginAgent,
				TopicID:          &tid,
				ContentURL:       contentURL,
				BlobKey:          key,
				GenerationPrompt: generationPrompt,
				CreatedAt:        now,
				UpdatedAt:        now,
			}
			w := info.Width
			if w <= 0 {
				w = genRes.Width
			}
			h := info.Height
			if h <= 0 {
				h = genRes.Height
			}
			if w > 0 {
				wf := float64(w)
				asset.Width = &wf
			}
			if h > 0 {
				hf := float64(h)
				asset.Height = &hf
			}

			if err := d.Assets.PutAsset(ctx, asset); err != nil {
				return nil, fmt.Errorf("mcp: persist asset: %w", err)
			}

			svgDataPayload := map[string]any{
				"asset_id":    assetID,
				"content_url": contentURL,
				"alt":         genRes.Alt,
			}
			if w > 0 {
				svgDataPayload["width"] = w
			}
			if h > 0 {
				svgDataPayload["height"] = h
			}
			svgDataRaw, err := json.Marshal(svgDataPayload)
			if err != nil {
				return nil, err
			}

			sources := make([]canvas.Source, 0, len(genRes.Sources))
			for _, u := range genRes.Sources {
				if u != "" {
					sources = append(sources, canvas.Source{URL: u})
				}
			}

			var v canvas.Viz
			if in.VizID == "" {
				v, err = eng.CreateViz(ctx, in.TopicID, canvas.KindSVG, in.Title, "", svgDataRaw, nil, sources)
			} else {
				v, err = eng.ReplaceViz(ctx, in.VizID, canvas.KindSVG, in.Title, "", svgDataRaw, nil, sources)
			}
			if err != nil {
				return nil, err
			}

			return json.Marshal(map[string]any{
				"asset_id": assetID,
				"viz_id":   v.ID,
				"version":  v.Version,
			})
		},
	})
}

// sourceList accepts either ["https://..."] or [{"url": "https://...", "title": "..."}].
type sourceList []canvas.Source

func (s *sourceList) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		*s = nil
		return nil
	}
	var rawItems []json.RawMessage
	if err := json.Unmarshal(data, &rawItems); err != nil {
		return err
	}
	out := make([]canvas.Source, 0, len(rawItems))
	for _, raw := range rawItems {
		var str string
		if json.Unmarshal(raw, &str) == nil {
			if strings.TrimSpace(str) != "" {
				out = append(out, canvas.Source{URL: str})
			}
			continue
		}
		var src canvas.Source
		if err := json.Unmarshal(raw, &src); err != nil {
			return err
		}
		out = append(out, src)
	}
	*s = out
	return nil
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}
