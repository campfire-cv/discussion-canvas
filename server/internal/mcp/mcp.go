// Package mcp is the agent's tool registry: the only way the agent changes
// the canvas. Each tool has a JSON Schema for its input and a handler that
// runs against a session's canvas.Engine. Results are compact JSON; full viz
// data is never echoed back to the model.
package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/blob"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/ids"
	"github.com/yoavschneider/discussion-canvas/server/internal/research"
	"github.com/yoavschneider/discussion-canvas/server/internal/svggen"
)

// Tool is one agent tool.
type Tool struct {
	Name        string
	Description string
	InputSchema json.RawMessage // JSON Schema (object)
	// Status is the agent.status shown while the tool runs ("" = thinking).
	Status  string
	handler func(ctx context.Context, e *canvas.Engine, args json.RawMessage) (any, error)
}

// Deps are the services tools use.
type Deps struct {
	Engines   *canvas.Manager
	Research  research.Searcher
	SVG       svggen.Generator
	Blobs     blob.BlobStore
	AssetURL  func(sessionID, assetID string) string // default: the API content path
	MaxSearch int                                    // default research.DefaultMaxResults
}

// Registry holds the tools.
type Registry struct {
	deps  Deps
	tools []Tool
	byKey map[string]int
}

// New builds the registry with every canvas tool.
func New(d Deps) *Registry {
	if d.AssetURL == nil {
		d.AssetURL = func(sid, aid string) string { return fmt.Sprintf("/api/sessions/%s/assets/%s/content", sid, aid) }
	}
	r := &Registry{deps: d, byKey: map[string]int{}}
	for _, t := range r.defs() {
		r.byKey[t.Name] = len(r.tools)
		r.tools = append(r.tools, t)
	}
	return r
}

// Tools returns the tool definitions (for the model).
func (r *Registry) Tools() []Tool { return r.tools }

// Lookup returns a tool by name.
func (r *Registry) Lookup(name string) (Tool, bool) {
	i, ok := r.byKey[name]
	if !ok {
		return Tool{}, false
	}
	return r.tools[i], true
}

// ErrUnknownTool is returned for a tool name the registry does not have.
var ErrUnknownTool = errors.New("unknown tool")

// Call runs a tool for a session and returns its JSON result. Errors are
// meant to be shown to the model so it can correct its call.
func (r *Registry) Call(ctx context.Context, sessionID, name string, args json.RawMessage) (json.RawMessage, error) {
	t, ok := r.Lookup(name)
	if !ok {
		return nil, fmt.Errorf("%w %q", ErrUnknownTool, name)
	}
	e, err := r.deps.Engines.Get(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(args)) == 0 {
		args = json.RawMessage(`{}`)
	}
	out, err := t.handler(ctx, e, args)
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

func decode[T any](args json.RawMessage) (T, error) {
	var v T
	if err := json.Unmarshal(args, &v); err != nil {
		return v, fmt.Errorf("invalid arguments: %w", err)
	}
	return v, nil
}

// handler adapts a typed handler.
func handler[T any](f func(ctx context.Context, e *canvas.Engine, in T) (any, error)) func(context.Context, *canvas.Engine, json.RawMessage) (any, error) {
	return func(ctx context.Context, e *canvas.Engine, raw json.RawMessage) (any, error) {
		in, err := decode[T](raw)
		if err != nil {
			return nil, err
		}
		return f(ctx, e, in)
	}
}

// --- inputs ---

type setTopicIn struct {
	Title    string `json:"title"`
	Summary  string `json:"summary"`
	ParentID string `json:"parent_id"`
}

type researchIn struct {
	Query      string `json:"query"`
	TopicID    string `json:"topic_id"`
	MaxResults int    `json:"max_results"`
}

type svgIn struct {
	VizID   string   `json:"viz_id"` // replace_viz only
	TopicID string   `json:"topic_id"`
	Title   string   `json:"title"`
	Prompt  string   `json:"prompt"`
	Style   string   `json:"style"`
	Unit    string   `json:"unit"`
	Series  []point  `json:"series"`
	Steps   []string `json:"steps"`
}

type point struct {
	Label string  `json:"label"`
	Value float64 `json:"value"`
}

type createVizIn struct {
	TopicID string `json:"topic_id"`
	Title   string `json:"title"`
	AssetID string `json:"asset_id"`
	Caption string `json:"caption"`
}

type updateVizIn struct {
	VizID    string  `json:"viz_id"`
	Title    *string `json:"title"`
	Subtitle *string `json:"subtitle"`
}

type vizIDIn struct {
	VizID  string `json:"viz_id"`
	Reason string `json:"reason"`
}

// --- definitions ---

const svgProps = `
  "topic_id": {"type": "string", "description": "Topic the viz belongs to (from set_topic)."},
  "title": {"type": "string", "description": "Short, specific title."},
  "prompt": {"type": "string", "description": "What the picture should show, in one sentence."},
  "style": {"type": "string", "enum": ["chart", "card", "diagram"], "description": "chart = bar chart from series; card = summary with key findings and sources; diagram = boxes-and-arrows from steps. Omit to choose automatically."},
  "unit": {"type": "string", "description": "Unit suffix for chart values, e.g. kg."},
  "series": {"type": "array", "maxItems": 12, "description": "Data points for a chart. Only values supported by research.", "items": {"type": "object", "properties": {"label": {"type": "string"}, "value": {"type": "number"}}, "required": ["label", "value"]}},
  "steps": {"type": "array", "maxItems": 12, "items": {"type": "string"}, "description": "Nodes for a diagram, in order."}`

func (r *Registry) defs() []Tool {
	return []Tool{
		{
			Name:        "set_topic",
			Description: "Create or switch to the active discussion topic. Reuses an existing topic with the same title. Returns topic_id.",
			InputSchema: json.RawMessage(`{"type": "object", "properties": {
  "title": {"type": "string", "description": "Short topic title, e.g. \"Family dog breeds\"."},
  "summary": {"type": "string", "description": "One sentence on what is being discussed."},
  "parent_id": {"type": "string", "description": "Optional parent topic_id for a subtopic."}},
  "required": ["title", "summary"]}`),
			handler: handler(func(ctx context.Context, e *canvas.Engine, in setTopicIn) (any, error) {
				t, err := e.SetTopic(ctx, in.Title, in.Summary, in.ParentID)
				if err != nil {
					return nil, err
				}
				return map[string]any{"topic_id": t.ID, "title": t.Title, "viz_ids": t.VizIDs, "source_count": t.SourceCount}, nil
			}),
		},
		{
			Name:        "list_topics",
			Description: "List topics discussed so far with their status and visualization ids.",
			InputSchema: json.RawMessage(`{"type": "object", "properties": {}}`),
			handler: handler(func(ctx context.Context, e *canvas.Engine, _ struct{}) (any, error) {
				out := []map[string]any{}
				for _, t := range e.Topics() {
					out = append(out, map[string]any{"topic_id": t.ID, "title": t.Title, "status": t.Status, "viz_ids": t.VizIDs, "source_count": t.SourceCount})
				}
				return map[string]any{"topics": out}, nil
			}),
		},
		{
			Name:        "research",
			Status:      canvas.AgentResearching,
			Description: "Search the web and store the findings on a topic. Returns condensed findings with source URLs. Do this before visualizing factual content.",
			InputSchema: json.RawMessage(`{"type": "object", "properties": {
  "query": {"type": "string"},
  "topic_id": {"type": "string"},
  "max_results": {"type": "integer", "minimum": 1, "maximum": 10}},
  "required": ["query", "topic_id"]}`),
			handler: handler(r.research),
		},
		{
			Name:        "generate_svg",
			Status:      canvas.AgentVisualizing,
			Description: "Draw a new visualization (an SVG) for a topic and put it on the canvas. The topic's research findings and sources are included automatically. Returns viz_id.",
			InputSchema: json.RawMessage(`{"type": "object", "properties": {` + svgProps + `},
  "required": ["topic_id", "title", "prompt"]}`),
			handler: handler(func(ctx context.Context, e *canvas.Engine, in svgIn) (any, error) {
				return r.drawSVG(ctx, e, in, false)
			}),
		},
		{
			Name:        "replace_viz",
			Status:      canvas.AgentVisualizing,
			Description: "Redraw an existing visualization in place (same viz_id and slot), e.g. with new data or a different style. Prefer this over creating a near-duplicate.",
			InputSchema: json.RawMessage(`{"type": "object", "properties": {
  "viz_id": {"type": "string"},` + svgProps + `},
  "required": ["viz_id", "topic_id", "title", "prompt"]}`),
			handler: handler(func(ctx context.Context, e *canvas.Engine, in svgIn) (any, error) {
				return r.drawSVG(ctx, e, in, true)
			}),
		},
		{
			Name:        "create_viz",
			Description: "Show an existing session asset (e.g. an SVG the user uploaded) as a visualization.",
			InputSchema: json.RawMessage(`{"type": "object", "properties": {
  "topic_id": {"type": "string"},
  "title": {"type": "string"},
  "asset_id": {"type": "string"},
  "caption": {"type": "string"}},
  "required": ["topic_id", "title", "asset_id"]}`),
			handler: handler(func(ctx context.Context, e *canvas.Engine, in createVizIn) (any, error) {
				v, err := e.CreateViz(ctx, canvas.VizSpec{
					TopicID: in.TopicID, Title: in.Title,
					Data: canvas.SvgData{AssetID: in.AssetID, ContentURL: r.deps.AssetURL(e.SessionID(), in.AssetID), Caption: in.Caption},
				})
				if err != nil {
					return nil, err
				}
				return vizResult(v), nil
			}),
		},
		{
			Name:        "update_viz",
			Description: "Change a visualization's title or subtitle in place. To change what it shows, use replace_viz.",
			InputSchema: json.RawMessage(`{"type": "object", "properties": {
  "viz_id": {"type": "string"},
  "title": {"type": "string"},
  "subtitle": {"type": "string"}},
  "required": ["viz_id"]}`),
			handler: handler(func(ctx context.Context, e *canvas.Engine, in updateVizIn) (any, error) {
				v, err := e.UpdateViz(ctx, in.VizID, in.Title, in.Subtitle)
				if err != nil {
					return nil, err
				}
				return vizResult(v), nil
			}),
		},
		{
			Name:        "remove_viz",
			Description: "Take a visualization off the canvas (it stays in history).",
			InputSchema: json.RawMessage(`{"type": "object", "properties": {
  "viz_id": {"type": "string"},
  "reason": {"type": "string"}},
  "required": ["viz_id"]}`),
			handler: handler(func(ctx context.Context, e *canvas.Engine, in vizIDIn) (any, error) {
				if err := e.RemoveViz(ctx, in.VizID, in.Reason); err != nil {
					return nil, err
				}
				return map[string]any{"removed": in.VizID}, nil
			}),
		},
		{
			Name:        "focus_viz",
			Description: "Bring an existing visualization into focus, e.g. when the conversation returns to its topic.",
			InputSchema: json.RawMessage(`{"type": "object", "properties": {"viz_id": {"type": "string"}}, "required": ["viz_id"]}`),
			handler: handler(func(ctx context.Context, e *canvas.Engine, in vizIDIn) (any, error) {
				if err := e.FocusViz(ctx, in.VizID); err != nil {
					return nil, err
				}
				return map[string]any{"focused": in.VizID}, nil
			}),
		},
		{
			Name:        "get_canvas_state",
			Description: "Current topics, displayed visualizations (ids, titles, topics, versions) and focus.",
			InputSchema: json.RawMessage(`{"type": "object", "properties": {}}`),
			handler: handler(func(ctx context.Context, e *canvas.Engine, _ struct{}) (any, error) {
				snap, err := e.Snapshot(ctx)
				if err != nil {
					return nil, err
				}
				topics := []map[string]any{}
				for _, t := range snap.Topics {
					topics = append(topics, map[string]any{"topic_id": t.ID, "title": t.Title, "status": t.Status, "viz_ids": t.VizIDs})
				}
				vizs := []map[string]any{}
				for _, v := range snap.Visualizations {
					vizs = append(vizs, vizResult(v))
				}
				return map[string]any{
					"active_topic_id": deref(snap.ActiveTopicID), "topics": topics, "visualizations": vizs,
					"agent_focus": deref(snap.AgentFocus), "user_focus": deref(snap.UserFocus),
				}, nil
			}),
		},
	}
}

func (r *Registry) research(ctx context.Context, e *canvas.Engine, in researchIn) (any, error) {
	if _, err := e.Topic(in.TopicID); err != nil {
		return nil, err
	}
	n := in.MaxResults
	if n <= 0 {
		n = r.deps.MaxSearch
	}
	res, err := r.deps.Research.Search(ctx, research.SearchRequest{Query: in.Query, MaxResults: min(n, research.MaxMaxResults)})
	if err != nil {
		return nil, fmt.Errorf("research failed: %w", err)
	}
	if _, err := e.AddResearch(ctx, in.TopicID, res.Findings); err != nil {
		return nil, err
	}
	findings := []map[string]string{}
	for _, f := range res.Findings {
		findings = append(findings, map[string]string{"title": f.Title, "url": f.URL, "snippet": clip(f.Snippet, 300)})
	}
	out := map[string]any{"findings": findings}
	if res.Answer != "" {
		out["answer"] = clip(res.Answer, 500)
	}
	return out, nil
}

// maxFindingsInSVG caps how many stored findings are passed to the generator.
const maxFindingsInSVG = 5

func (r *Registry) drawSVG(ctx context.Context, e *canvas.Engine, in svgIn, replace bool) (any, error) {
	t, err := e.Topic(in.TopicID)
	if err != nil {
		return nil, err
	}
	if replace && in.VizID == "" {
		return nil, errors.New("viz_id is required")
	}
	req := svggen.Request{
		SessionID: e.SessionID(), TopicID: t.ID, Title: in.Title, Prompt: in.Prompt,
		Style: svggen.Style(in.Style), Unit: in.Unit, Steps: in.Steps,
		Findings: t.Research[max(0, len(t.Research)-maxFindingsInSVG):],
	}
	for _, p := range in.Series {
		req.Series = append(req.Series, svggen.Point{Label: p.Label, Value: p.Value})
	}
	if err := req.Validate(); err != nil {
		return nil, err
	}
	res, err := r.deps.SVG.Generate(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("svg generation failed: %w", err)
	}
	if err := svggen.CheckSafe(res.SVG); err != nil {
		return nil, fmt.Errorf("generated svg rejected: %w", err)
	}

	assetID := ids.NewAsset()
	if err := r.deps.Blobs.Put(ctx, blob.AssetKey(e.SessionID(), assetID), bytes.NewReader(res.SVG), "image/svg+xml"); err != nil {
		return nil, fmt.Errorf("store svg: %w", err)
	}
	sum := sha256.Sum256(res.SVG)
	w, h := float64(res.Width), float64(res.Height)
	url := r.deps.AssetURL(e.SessionID(), assetID)
	topicID := t.ID
	if err := e.AddAsset(ctx, canvas.Asset{
		ID: assetID, Name: res.Name, ContentType: "image/svg+xml", SizeBytes: int64(len(res.SVG)),
		Width: &w, Height: &h, SHA256: hex.EncodeToString(sum[:]), Origin: canvas.AssetOriginAgent,
		TopicID: &topicID, ContentURL: url, CreatedAt: timeNow(),
	}); err != nil {
		return nil, err
	}

	spec := canvas.VizSpec{
		TopicID: t.ID, Title: in.Title,
		Data:    canvas.SvgData{AssetID: assetID, ContentURL: url, Alt: res.Alt},
		Sources: sourcesFor(res.Sources, t.Research),
	}
	var v canvas.Viz
	if replace {
		v, err = e.ReplaceViz(ctx, in.VizID, spec)
	} else {
		v, err = e.CreateViz(ctx, spec)
	}
	if err != nil {
		return nil, err
	}
	out := vizResult(v)
	out["asset_id"] = assetID
	return out, nil
}

func sourcesFor(urls []string, findings []research.Finding) []canvas.Source {
	out := []canvas.Source{}
	for _, u := range urls {
		s := canvas.Source{URL: u}
		for _, f := range findings {
			if f.URL == u {
				s.Title = f.Title
				break
			}
		}
		out = append(out, s)
	}
	return out
}

func vizResult(v canvas.Viz) map[string]any {
	return map[string]any{"viz_id": v.ID, "title": v.Title, "topic_id": v.TopicID, "kind": v.Kind, "version": v.Version}
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

var timeNow = func() time.Time { return time.Now().UTC() }
