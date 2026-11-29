package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/yoavschneider/discussion-canvas/server/internal/blob"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/geocode"
	"github.com/yoavschneider/discussion-canvas/server/internal/htmlgen"
	"github.com/yoavschneider/discussion-canvas/server/internal/infographic"
	"github.com/yoavschneider/discussion-canvas/server/internal/logo"
	"github.com/yoavschneider/discussion-canvas/server/internal/research"
	"github.com/yoavschneider/discussion-canvas/server/internal/svggen"
)

const maxSnippetChars = 300

// AssetStore persists SVG asset metadata. store.Store satisfies this interface.
type AssetStore interface {
	PutAsset(ctx context.Context, a *canvas.Asset) error
}

// Deps provides the dependencies needed by the standard canvas MCP tools.
type Deps struct {
	Engines  *canvas.Manager
	Searcher research.Searcher
	// Extractor backs read_url (Tavily /extract); the tool is only offered when set.
	Extractor          research.Extractor
	SVGGenerator       svggen.Generator
	HTMLPlanner        htmlgen.Planner
	InfographicPlanner infographic.Planner
	// Geocoder pins map infographic items to their street addresses; nil keeps the planner's coordinates.
	Geocoder geocode.Geocoder
	// Logos supplies real brand marks for infographic icons that name one; nil draws them all.
	Logos          logo.Source
	ImageGenerator svggen.Generator // raw F13 (or mock) generator for individual images; falls back to SVGGenerator
	Blobs          blob.BlobStore
	Assets         AssetStore
	MaxAssetBytes  int64
	// BackgroundContext bounds generation jobs. With it, tools return a pending viz
	// and draw in the background. Without it, generation tools block until done.
	BackgroundContext context.Context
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
		Description: "Search the web (Tavily) for factual information about a topic. Stores findings on the topic and returns condensed findings and source URLs.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["query", "topic_id"],
			"properties": {
				"query": {"type": "string", "description": "Web search query"},
				"topic_id": {"type": "string", "description": "Topic id to attach findings to"},
				"max_results": {"type": "integer", "minimum": 1, "maximum": 20},
				"recency": {"type": "string", "enum": ["day", "week", "month", "year"], "description": "Only results from this recent period. Use for current events, prices, releases, 'latest' questions; omit for timeless facts"},
				"news": {"type": "boolean", "description": "Search news sources instead of the general web (current events)"},
				"deep": {"type": "boolean", "description": "Slower, more thorough search (costs more). Only when a normal search came back thin"}
			}
		}`),
		Handler: func(ctx context.Context, sessionID string, args json.RawMessage) (json.RawMessage, error) {
			var in struct {
				Query      string `json:"query"`
				TopicID    string `json:"topic_id"`
				MaxResults int    `json:"max_results"`
				Recency    string `json:"recency"`
				News       bool   `json:"news"`
				Deep       bool   `json:"deep"`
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
			req := research.SearchRequest{Query: in.Query, MaxResults: in.MaxResults, TimeRange: in.Recency}
			if in.News {
				req.Topic = "news"
			}
			if in.Deep {
				req.SearchDepth = "advanced"
			}
			if !eng.HasTopic(in.TopicID) { // check before paying for the search
				return nil, fmt.Errorf("%w: %q", canvas.ErrTopicNotFound, in.TopicID)
			}
			res, err := d.Searcher.Search(ctx, req)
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

	if d.Extractor != nil {
		registerReadURL(r, d, getEngine)
	}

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
				"kind": {"type": "string", "enum": ["infographic", "svg", "html"], "description": "Only kinds the canvas draws. For charts, comparisons, steps, timelines and maps prefer generate_infographic; infographic data here is InfographicData with icons: []."},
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
			if err := checkDrawableKind(in.Kind); err != nil {
				return nil, err
			}
			if err := d.checkInfographicIcons(ctx, sessionID, in.Kind, in.Data); err != nil {
				return nil, err
			}
			eng, err := getEngine(ctx, sessionID)
			if err != nil {
				return nil, err
			}
			if in.Kind == canvas.KindSVG {
				if in.Data, err = d.bindSVGAsset(ctx, sessionID, in.Data); err != nil {
					return nil, err
				}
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
			if len(bytes.TrimSpace(in.Patch.Data)) > 0 {
				cur, gerr := eng.GetVizVersion(ctx, in.VizID, 0)
				if gerr != nil {
					return nil, gerr
				}
				if cur.Kind == canvas.KindSVG {
					if in.Patch.Data, err = d.bindSVGAsset(ctx, sessionID, in.Patch.Data); err != nil {
						return nil, err
					}
				}
				if err := d.checkInfographicIcons(ctx, sessionID, cur.Kind, in.Patch.Data); err != nil {
					return nil, err
				}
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
				"kind": {"type": "string", "enum": ["infographic", "svg", "html"], "description": "Only kinds the canvas draws. For charts, comparisons, steps, timelines and maps prefer generate_infographic; infographic data here is InfographicData with icons: []."},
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
			if err := checkDrawableKind(in.Kind); err != nil {
				return nil, err
			}
			if err := d.checkInfographicIcons(ctx, sessionID, in.Kind, in.Data); err != nil {
				return nil, err
			}
			eng, err := getEngine(ctx, sessionID)
			if err != nil {
				return nil, err
			}
			if in.Kind == canvas.KindSVG {
				if in.Data, err = d.bindSVGAsset(ctx, sessionID, in.Data); err != nil {
					return nil, err
				}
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
				ID           string `json:"id"`
				TopicID      string `json:"topic_id"`
				Kind         string `json:"kind"`
				Title        string `json:"title"`
				Version      int    `json:"version"`
				Status       string `json:"status,omitempty"`
				StatusDetail string `json:"status_detail,omitempty"`
			}
			topics := make([]compactTopic, len(snap.Topics))
			for i, t := range snap.Topics {
				topics[i] = compactTopic{ID: t.ID, Title: t.Title, Status: t.Status, VizIDs: t.VizIDs}
			}
			vizs := make([]compactViz, len(snap.Visualizations))
			for i, v := range snap.Visualizations {
				vizs[i] = compactViz{ID: v.ID, TopicID: v.TopicID, Kind: v.Kind, Title: v.Title, Version: v.Version, Status: v.Status, StatusDetail: v.StatusDetail}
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
		Description: "Generate one SVG in any of the renderer's four modes — drawing (a real thing as it looks), textbook diagram (labelled science/maths/anatomy/geography), chart or flowchart (laid out from figures, steps, or items), map (a place with named locations marked/highlighted) — or an illustrated comparison. For an illustrated comparison, omit style and supply the subjects and their traits. Pass viz_id to revise an existing visualization in the same slot; when someone asks to add, remove or change something in it, also pass edit with their request, and an illustrated comparison then keeps its other rows and highlights what changed. Draws in the background: returns viz_id, version and status \"generating\" at once, and the picture appears on the canvas when ready. Never call it again for a viz that is generating.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["topic_id", "title", "prompt"],
			"properties": {
				"topic_id": {"type": "string"},
				"viz_id": {"type": "string", "description": "Existing visualization in this topic to revise in place. Omit to create a visualization."},
				"edit": {"type": "string", "description": "With viz_id: the change someone asked for, close to their words, e.g. 'Add the French Bulldog'. The prompt still describes the whole updated visualization."},
				"title": {"type": "string"},
				"prompt": {"type": "string", "description": "Short prompt phrased for the desired mode: drawing (e.g. 'a red bicycle'), textbook diagram (e.g. 'a labelled plant cell'), chart/flowchart (e.g. 'bar chart of votes: Yes 412, No 288'), map (e.g. 'map of Germany with Berlin and Munich marked'), or an illustrated comparison."},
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
				Edit        string `json:"edit"`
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
			var previous *svggen.Comparison
			if in.VizID != "" {
				viz, err := eng.GetVizVersion(ctx, in.VizID, 0)
				if err != nil {
					return nil, err
				}
				if viz.Removed || viz.TopicID != in.TopicID {
					return nil, fmt.Errorf("%w in topic %q: %q", canvas.ErrVizNotFound, in.TopicID, in.VizID)
				}
				previous = storedComparison(viz.Data)
			}

			series := make([]svggen.Point, len(in.Series))
			for i, p := range in.Series {
				series[i] = svggen.Point{Label: p.Label, Value: p.Value}
			}
			job := svgJob{
				eng:    eng,
				prompt: strings.TrimSpace(in.Prompt + "\n\n" + in.DesignBrief),
				req: svggen.Request{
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
					Edit:        in.Edit,
					Previous:    previous,
					Priority:    svggen.PriorityHero, // the drawing is the whole visualization
				},
			}

			if d.BackgroundContext == nil {
				return d.generateSVGNow(ctx, job, in.VizID)
			}

			// Async: hold the slot with a pending viz, draw in the background, and let the
			// canvas events (viz.replaced / viz.updated) tell clients when it is done.
			if in.VizID == "" {
				if dup, ok := pendingVizByTitle(eng, in.TopicID, in.Title); ok {
					return generatingResult(dup, true)
				}
			}
			var pending canvas.Viz
			if in.VizID == "" {
				pending, err = eng.CreatePendingViz(ctx, in.TopicID, canvas.KindSVG, in.Title)
			} else {
				pending, err = eng.MarkVizGenerating(ctx, in.VizID)
				if errors.Is(err, canvas.ErrVizGenerating) {
					current, getErr := eng.GetVizVersion(ctx, in.VizID, 0)
					if getErr != nil {
						return nil, getErr
					}
					return generatingResult(current, true)
				}
			}
			if err != nil {
				return nil, err
			}
			go d.runSVGJob(job, pending)
			return generatingResult(pending, false)
		},
	})

	r.Register(Tool{
		Name:        "start_page",
		Description: "Immediately put a new page on the canvas as soon as you decide what to show, before research finishes, in the same step as research. Returns viz_id to pass to generate_html or generate_infographic once you have the facts. For an infographic, pass kind \"infographic\" and hero_prompt: the lead illustration starts drawing now, while you research, so the page fills in much sooner.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["topic_id", "title"],
			"properties": {
				"topic_id": {"type": "string"},
				"title": {"type": "string", "description": "Short, clear title for the upcoming page/drawing"},
				"subtitle": {"type": "string", "description": "Optional brief subtitle"},
				"kind": {"type": "string", "enum": ["html", "infographic"], "description": "Which generator will fill the page; default html."},
				"hero_prompt": {"type": "string", "description": "Infographic only: art direction for the page's large lead illustration (one wide scene of the topic, its style, plain light background, no text). It starts drawing immediately."}
			}
		}`),
		Handler: func(ctx context.Context, sessionID string, args json.RawMessage) (json.RawMessage, error) {
			var in struct {
				TopicID    string `json:"topic_id"`
				Title      string `json:"title"`
				Subtitle   string `json:"subtitle"`
				Kind       string `json:"kind"`
				HeroPrompt string `json:"hero_prompt"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, fmt.Errorf("invalid arguments: %w", err)
			}
			eng, err := getEngine(ctx, sessionID)
			if err != nil {
				return nil, err
			}
			if in.Kind == canvas.KindInfographic {
				if dup, ok := pendingVizByTitle(eng, in.TopicID, in.Title); ok && dup.Kind == canvas.KindInfographic {
					return json.Marshal(map[string]any{"viz_id": dup.ID, "title": dup.Title, "version": dup.Version, "status": canvas.VizGenerating})
				}
				v, err := d.announceInfographic(ctx, eng, sessionID, in.TopicID, in.Title, in.HeroPrompt)
				if err != nil {
					return nil, err
				}
				return json.Marshal(map[string]any{
					"viz_id":  v.ID,
					"title":   v.Title,
					"version": v.Version,
					"status":  canvas.VizGenerating,
					"note":    "Page is on the canvas and its hero illustration is drawing. Call generate_infographic with this viz_id (same title) once research is in; leave hero_prompt out there.",
				})
			}
			if dup, ok := pendingVizByTitle(eng, in.TopicID, in.Title); ok && dup.Kind == canvas.KindHTML {
				return json.Marshal(map[string]any{
					"viz_id":  dup.ID,
					"title":   dup.Title,
					"version": dup.Version,
					"status":  canvas.VizGenerating,
				})
			}
			v, err := eng.CreatePendingHTMLViz(ctx, in.TopicID, in.Title, in.Subtitle)
			if err != nil {
				return nil, err
			}
			return json.Marshal(map[string]any{
				"viz_id":  v.ID,
				"title":   v.Title,
				"version": v.Version,
				"status":  canvas.VizGenerating,
				"note":    "Page title announced on canvas. Call generate_html with this viz_id once you have the facts to render the page structure and F13 drawings.",
			})
		},
	})

	r.Register(Tool{
		Name:        "generate_html",
		Description: "Generate a rich progressive HTML <div> visualization (comparisons, annotated diagrams/scenes, timelines, process flows, grids, splits, rankings, hierarchies) where every icon, drawing, diagram, chart, or map is generated separately by F13 in parallel. Announces the title immediately (or uses a viz_id from start_page), publishes the <div> structure with pre-allocated image URLs as soon as planned, and fills in each F13 illustration as it completes. Pass viz_id + edit to revise an existing HTML page in place while reusing unchanged F13 drawings.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["topic_id", "title", "prompt"],
			"properties": {
				"topic_id": {"type": "string"},
				"viz_id": {"type": "string", "description": "Existing viz_id from start_page or an earlier HTML page to revise in place."},
				"edit": {"type": "string", "description": "With viz_id: the change requested, close to the user's words."},
				"title": {"type": "string"},
				"subtitle": {"type": "string"},
				"prompt": {"type": "string", "description": "What to visualize: subjects, facts, relationships, layout preference, and visual elements/drawings to include."},
				"design_brief": {"type": "string", "description": "Optional layout or visual structure guidance (e.g. timeline, annotated diagram, comparison, split pros/cons, flow)."}
			}
		}`),
		Handler: func(ctx context.Context, sessionID string, args json.RawMessage) (json.RawMessage, error) {
			var in struct {
				TopicID     string `json:"topic_id"`
				VizID       string `json:"viz_id"`
				Edit        string `json:"edit"`
				Title       string `json:"title"`
				Subtitle    string `json:"subtitle"`
				Prompt      string `json:"prompt"`
				DesignBrief string `json:"design_brief"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, fmt.Errorf("invalid arguments: %w", err)
			}
			if d.HTMLPlanner == nil {
				return nil, fmt.Errorf("mcp: html planner not configured")
			}
			if d.imageGenerator() == nil {
				return nil, fmt.Errorf("mcp: image generator not configured")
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

			var (
				previous *htmlgen.Data
				pending  canvas.Viz
			)
			if in.VizID != "" {
				existing, err := eng.GetVizVersion(ctx, in.VizID, 0)
				if err != nil {
					return nil, err
				}
				if existing.Removed || existing.TopicID != in.TopicID {
					return nil, fmt.Errorf("%w in topic %q: %q", canvas.ErrVizNotFound, in.TopicID, in.VizID)
				}
				previous = storedHTMLData(existing.Data)
				if existing.Pending() && previous == nil && existing.Kind == canvas.KindHTML {
					// Announced via start_page; adopt this pending slot directly.
					pending = existing
				} else {
					pending, err = eng.MarkVizGenerating(ctx, in.VizID)
					if errors.Is(err, canvas.ErrVizGenerating) {
						return generatingResult(existing, true)
					}
					if err != nil {
						return nil, err
					}
				}
			} else {
				if d.BackgroundContext != nil {
					if dup, ok := pendingVizByTitle(eng, in.TopicID, in.Title); ok {
						return generatingResult(dup, true)
					}
				}
				pending, err = eng.CreatePendingHTMLViz(ctx, in.TopicID, in.Title, in.Subtitle)
				if err != nil {
					return nil, err
				}
			}

			job := htmlJob{
				eng: eng,
				req: htmlgen.Request{
					SessionID:   sessionID,
					TopicID:     in.TopicID,
					Title:       in.Title,
					Subtitle:    in.Subtitle,
					Prompt:      in.Prompt,
					DesignBrief: in.DesignBrief,
					Findings:    findings,
					Edit:        in.Edit,
					Previous:    previous,
				},
			}

			if d.BackgroundContext == nil {
				finalViz, err := d.runHTMLJob(ctx, job, pending)
				if err != nil {
					return nil, err
				}
				return json.Marshal(map[string]any{
					"viz_id":  finalViz.ID,
					"version": finalViz.Version,
					"status":  finalViz.Status,
				})
			}

			go func() {
				jobCtx, cancel := context.WithTimeout(d.BackgroundContext, htmlGenerationTimeout)
				defer cancel()
				_, _ = d.runHTMLJob(jobCtx, job, pending)
			}()
			return generatingResult(pending, false)
		},
	})

	if d.InfographicPlanner != nil {
		registerInfographicTool(r, d, getEngine)
	}
	if _, ok := d.Assets.(assetGetter); ok {
		registerShowImageTool(r, d, getEngine)
	}
	acceptTopicTitle(r, getEngine, topicTitleTools...)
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

// bindSVGAsset constrains agent-supplied svg data to a stored asset of this session. The
// model may name the asset (asset_id) but never the URL: every viewer's browser loads
// content_url in an <img>, so a model-chosen URL would make all viewers request an
// arbitrary remote address. content_url is therefore replaced by the URL recorded on the
// session's own asset record, and unknown asset ids are rejected.
func (d Deps) bindSVGAsset(ctx context.Context, sessionID string, data json.RawMessage) (json.RawMessage, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(bytes.TrimSpace(data), &obj); err != nil {
		return nil, fmt.Errorf("data for svg must be a JSON object: %w", err)
	}
	var assetID string
	_ = json.Unmarshal(obj["asset_id"], &assetID)
	assetID = strings.TrimSpace(assetID)
	const hint = "svg data must name a stored session asset by \"asset_id\" (a_…); content_url is set by the server. Use generate_svg to draw a new SVG or show_image for a stored picture"
	if assetID == "" {
		return nil, errors.New(hint)
	}
	g, ok := d.Assets.(assetGetter)
	if !ok {
		return nil, fmt.Errorf("mcp: asset store cannot read assets")
	}
	a, err := g.GetAsset(ctx, sessionID, assetID)
	if err != nil || a == nil || a.ContentURL == "" {
		return nil, fmt.Errorf("unknown asset %q in this session: %s", assetID, hint)
	}
	url, err := json.Marshal(a.ContentURL)
	if err != nil {
		return nil, err
	}
	obj["asset_id"], _ = json.Marshal(a.ID)
	obj["content_url"] = url
	return json.Marshal(obj)
}

// checkDrawableKind rejects visualization kinds the canvas cannot draw. The store still
// accepts older kinds so existing sessions load, but the agent may only create these.
func checkDrawableKind(kind string) error {
	switch kind {
	case canvas.KindInfographic, canvas.KindSVG, canvas.KindHTML:
		return nil
	}
	return fmt.Errorf("kind %q is not drawn by the canvas: use generate_infographic for charts, comparisons, steps, timelines, parts and maps, generate_svg for a single drawing, or kind \"infographic\" with InfographicData", kind)
}
