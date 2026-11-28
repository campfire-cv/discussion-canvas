package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/research"
)

const maxSnippetChars = 300

// Deps provides the dependencies needed by the standard canvas MCP tools.
type Deps struct {
	Engines  *canvas.Manager
	Searcher research.Searcher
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
