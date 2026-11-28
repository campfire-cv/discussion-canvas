package canvas

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/ids"
	"github.com/yoavschneider/discussion-canvas/server/internal/research"
)

// Store is the subset of store.Store the engine needs. It is declared here
// (store imports canvas, so canvas cannot import store).
type Store interface {
	GetSession(ctx context.Context, id string) (*Session, error)
	UpsertTopic(ctx context.Context, t *Topic) error
	ListTopics(ctx context.Context, sessionID string) ([]Topic, error)
	UpsertViz(ctx context.Context, v *Viz) error
	ListViz(ctx context.Context, sessionID string, includeRemoved bool) ([]Viz, error)
	AppendSegment(ctx context.Context, seg *TranscriptSegment) error
	ListSegments(ctx context.Context, sessionID string, sinceSeq int64) ([]TranscriptSegment, error)
	PutAsset(ctx context.Context, a *Asset) error
	GetAsset(ctx context.Context, sessionID, assetID string) (*Asset, error)
	NextSeq(ctx context.Context, sessionID string) (int64, error)
	AppendEvent(ctx context.Context, ev Event) error
	EventsAfter(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]Event, error)
}

// Errors returned by Engine operations. Messages are written to be read by
// the LLM, which gets them back as tool errors.
var (
	ErrUnknownTopic = errors.New("unknown topic_id; call list_topics or set_topic first")
	ErrUnknownViz   = errors.New("unknown viz_id; call get_canvas_state for the current ids")
	ErrVizRemoved   = errors.New("viz was removed; create a new one instead")
	ErrBadViz       = errors.New("invalid visualization")
)

// subscriberBuffer is how many events a slow subscriber may lag before it is
// dropped (its channel closed); it must then resync with a snapshot.
const subscriberBuffer = 256

// transcriptWindow is how many final transcript lines the engine keeps for
// the agent's prompt.
const transcriptWindow = 200

// Engine is the in-memory canvas state for one session. Every mutation runs
// under its mutex: persist through Store, assign seq, append to the event
// log, then publish to subscribers. It is the only writer of canvas state.
type Engine struct {
	mu        sync.Mutex
	st        Store
	sessionID string
	now       func() time.Time

	topics      map[string]*Topic
	topicOrder  []string
	viz         map[string]*Viz
	vizOrder    []string // includes removed, in creation order
	activeTopic string
	agentFocus  string
	userFocus   string
	agentStatus string
	transcript  []TranscriptSegment // recent finals
	context     []ContextEntry

	subs   map[int]chan Event
	nextID int
}

// Load builds an Engine from the persisted state of an existing session.
func Load(ctx context.Context, st Store, sessionID string) (*Engine, error) {
	sess, err := st.GetSession(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("load session %s: %w", sessionID, err)
	}
	topics, err := st.ListTopics(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("load topics: %w", err)
	}
	vizs, err := st.ListViz(ctx, sessionID, true)
	if err != nil {
		return nil, fmt.Errorf("load visualizations: %w", err)
	}
	segs, err := st.ListSegments(ctx, sessionID, 0)
	if err != nil {
		return nil, fmt.Errorf("load transcript: %w", err)
	}
	e := &Engine{
		st:          st,
		sessionID:   sessionID,
		now:         func() time.Time { return time.Now().UTC() },
		topics:      map[string]*Topic{},
		viz:         map[string]*Viz{},
		agentStatus: AgentIdle,
		context:     sess.Context,
		subs:        map[int]chan Event{},
	}
	for i := range topics {
		t := topics[i]
		e.topics[t.ID] = &t
		e.topicOrder = append(e.topicOrder, t.ID)
		if t.Status == TopicActive {
			e.activeTopic = t.ID
		}
	}
	for i := range vizs {
		v := vizs[i]
		e.viz[v.ID] = &v
		e.vizOrder = append(e.vizOrder, v.ID)
	}
	for _, s := range segs {
		if s.Final {
			e.transcript = append(e.transcript, s)
		}
	}
	e.trimTranscript()
	return e, nil
}

// SessionID returns the engine's session.
func (e *Engine) SessionID() string { return e.sessionID }

// emit persists and publishes one event. Callers hold e.mu.
func (e *Engine) emit(ctx context.Context, typ string, payload any) error {
	seq, err := e.st.NextSeq(ctx, e.sessionID)
	if err != nil {
		return fmt.Errorf("next seq: %w", err)
	}
	return e.emitSeq(ctx, seq, typ, payload)
}

// emitSeq is emit with a seq the caller already allocated.
func (e *Engine) emitSeq(ctx context.Context, seq int64, typ string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode %s payload: %w", typ, err)
	}
	ev := Event{Type: typ, SessionID: e.sessionID, Seq: seq, At: e.now(), Payload: raw}
	if err := e.st.AppendEvent(ctx, ev); err != nil {
		return fmt.Errorf("append %s event: %w", typ, err)
	}
	for id, ch := range e.subs {
		select {
		case ch <- ev:
		default: // too slow: drop it; it resyncs from a snapshot
			close(ch)
			delete(e.subs, id)
		}
	}
	return nil
}

// Subscribe replays events after afterSeq and then streams new ones. The
// channel is closed on unsubscribe or if the subscriber falls too far behind.
func (e *Engine) Subscribe(ctx context.Context, afterSeq int64) (<-chan Event, func(), error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	backlog, err := e.st.EventsAfter(ctx, e.sessionID, afterSeq, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("replay events: %w", err)
	}
	ch := make(chan Event, max(subscriberBuffer, len(backlog)+subscriberBuffer/2))
	for _, ev := range backlog {
		ch <- ev
	}
	id := e.nextID
	e.nextID++
	e.subs[id] = ch
	unsub := func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		if c, ok := e.subs[id]; ok {
			close(c)
			delete(e.subs, id)
		}
	}
	return ch, unsub, nil
}

// --- topics ---

// SetTopic makes a topic active, reusing an existing one with the same title
// (case-insensitive) so returning to a subject does not duplicate it.
func (e *Engine) SetTopic(ctx context.Context, title, summary, parentID string) (Topic, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return Topic{}, errors.New("title is required")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if parentID != "" && e.topics[parentID] == nil {
		return Topic{}, fmt.Errorf("parent_id: %w", ErrUnknownTopic)
	}
	now := e.now()
	var t *Topic
	for _, id := range e.topicOrder {
		if strings.EqualFold(e.topics[id].Title, title) {
			t = e.topics[id]
			break
		}
	}
	if t == nil {
		t = &Topic{ID: ids.NewTopic(), SessionID: e.sessionID, Title: title, VizIDs: []string{}, CreatedAt: now}
		e.topics[t.ID] = t
		e.topicOrder = append(e.topicOrder, t.ID)
	}
	if summary != "" {
		t.Summary = summary
	}
	if parentID != "" && parentID != t.ID {
		p := parentID
		t.ParentID = &p
	}
	var prev *string
	if e.activeTopic != "" && e.activeTopic != t.ID {
		old := e.topics[e.activeTopic]
		old.Status = TopicDiscussed
		if err := e.st.UpsertTopic(ctx, old); err != nil {
			return Topic{}, fmt.Errorf("persist topic: %w", err)
		}
		p := old.ID
		prev = &p
	}
	t.Status = TopicActive
	t.LastDiscussedAt = &now
	if err := e.st.UpsertTopic(ctx, t); err != nil {
		return Topic{}, fmt.Errorf("persist topic: %w", err)
	}
	e.activeTopic = t.ID
	if err := e.emit(ctx, EventTopicSet, TopicSetPayload{Topic: *t, PreviousTopicID: prev}); err != nil {
		return Topic{}, err
	}
	return cloneTopic(*t), nil
}

// Topics returns all topics in creation order.
func (e *Engine) Topics() []Topic {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]Topic, 0, len(e.topicOrder))
	for _, id := range e.topicOrder {
		out = append(out, cloneTopic(*e.topics[id]))
	}
	return out
}

// Topic returns one topic, including its research.
func (e *Engine) Topic(id string) (Topic, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	t := e.topics[id]
	if t == nil {
		return Topic{}, ErrUnknownTopic
	}
	return cloneTopic(*t), nil
}

// AddResearch stores findings on a topic (deduplicated by URL).
func (e *Engine) AddResearch(ctx context.Context, topicID string, findings []research.Finding) (Topic, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	t := e.topics[topicID]
	if t == nil {
		return Topic{}, ErrUnknownTopic
	}
	for _, f := range findings {
		if !slices.ContainsFunc(t.Research, func(g research.Finding) bool { return g.URL == f.URL }) {
			t.Research = append(t.Research, f)
		}
	}
	t.SourceCount = len(t.Research)
	if err := e.st.UpsertTopic(ctx, t); err != nil {
		return Topic{}, fmt.Errorf("persist topic: %w", err)
	}
	if err := e.emit(ctx, EventTopicUpdated, TopicUpdatedPayload{Topic: *t}); err != nil {
		return Topic{}, err
	}
	return cloneTopic(*t), nil
}

// --- assets ---

// AddAsset records an asset's metadata (bytes are already in the blob store).
func (e *Engine) AddAsset(ctx context.Context, a Asset) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	a.SessionID = e.sessionID
	if err := e.st.PutAsset(ctx, &a); err != nil {
		return fmt.Errorf("persist asset: %w", err)
	}
	return e.emit(ctx, EventAssetCreated, AssetCreatedPayload{Asset: a})
}

// --- visualizations ---

// SvgData is the Data of an svg viz (SvgData in api/openapi.yaml).
type SvgData struct {
	AssetID    string `json:"asset_id"`
	ContentURL string `json:"content_url"`
	Alt        string `json:"alt,omitempty"`
	Caption    string `json:"caption,omitempty"`
}

// VizSpec is what a caller supplies to create or replace a viz.
type VizSpec struct {
	TopicID  string
	Title    string
	Subtitle string
	Data     SvgData
	Sources  []Source
}

func (e *Engine) validateSpec(ctx context.Context, s VizSpec) error {
	if strings.TrimSpace(s.Title) == "" {
		return fmt.Errorf("%w: title is required", ErrBadViz)
	}
	if s.Data.AssetID == "" || s.Data.ContentURL == "" {
		return fmt.Errorf("%w: svg data needs asset_id and content_url", ErrBadViz)
	}
	if _, err := e.st.GetAsset(ctx, e.sessionID, s.Data.AssetID); err != nil {
		return fmt.Errorf("%w: asset %s not found in this session", ErrBadViz, s.Data.AssetID)
	}
	return nil
}

// CreateViz adds an svg viz for a topic and appends it to the canvas.
func (e *Engine) CreateViz(ctx context.Context, s VizSpec) (Viz, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	t := e.topics[s.TopicID]
	if t == nil {
		return Viz{}, ErrUnknownTopic
	}
	if err := e.validateSpec(ctx, s); err != nil {
		return Viz{}, err
	}
	data, _ := json.Marshal(s.Data)
	now := e.now()
	v := &Viz{
		ID: ids.NewViz(), SessionID: e.sessionID, TopicID: t.ID, Kind: KindSVG,
		Title: s.Title, Subtitle: s.Subtitle, Version: 1, Sources: nonNilSources(s.Sources),
		Data: data, Position: len(e.vizOrder), CreatedAt: now, UpdatedAt: now,
	}
	if err := e.st.UpsertViz(ctx, v); err != nil {
		return Viz{}, fmt.Errorf("persist viz: %w", err)
	}
	t.VizIDs = append(t.VizIDs, v.ID)
	if err := e.st.UpsertTopic(ctx, t); err != nil {
		return Viz{}, fmt.Errorf("persist topic: %w", err)
	}
	e.viz[v.ID] = v
	e.vizOrder = append(e.vizOrder, v.ID)
	if err := e.emit(ctx, EventVizCreated, VizCreatedPayload{Viz: *v, Position: v.Position}); err != nil {
		return Viz{}, err
	}
	return cloneViz(*v), nil
}

func (e *Engine) liveViz(id string) (*Viz, error) {
	v := e.viz[id]
	switch {
	case v == nil:
		return nil, ErrUnknownViz
	case v.Removed:
		return nil, ErrVizRemoved
	}
	return v, nil
}

// UpdateViz changes a viz's title and/or subtitle in place.
func (e *Engine) UpdateViz(ctx context.Context, id string, title, subtitle *string) (Viz, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	v, err := e.liveViz(id)
	if err != nil {
		return Viz{}, err
	}
	if title == nil && subtitle == nil {
		return Viz{}, fmt.Errorf("%w: nothing to update", ErrBadViz)
	}
	if title != nil {
		if strings.TrimSpace(*title) == "" {
			return Viz{}, fmt.Errorf("%w: title cannot be empty", ErrBadViz)
		}
		v.Title = *title
	}
	if subtitle != nil {
		v.Subtitle = *subtitle
	}
	v.Version++
	v.UpdatedAt = e.now()
	if err := e.st.UpsertViz(ctx, v); err != nil {
		return Viz{}, fmt.Errorf("persist viz: %w", err)
	}
	if err := e.emit(ctx, EventVizUpdated, VizUpdatedPayload{Viz: *v}); err != nil {
		return Viz{}, err
	}
	return cloneViz(*v), nil
}

// ReplaceViz swaps a viz's content in place: same id, same slot.
func (e *Engine) ReplaceViz(ctx context.Context, id string, s VizSpec) (Viz, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	v, err := e.liveViz(id)
	if err != nil {
		return Viz{}, err
	}
	if err := e.validateSpec(ctx, s); err != nil {
		return Viz{}, err
	}
	prevKind := v.Kind
	data, _ := json.Marshal(s.Data)
	v.Kind, v.Title, v.Subtitle, v.Data = KindSVG, s.Title, s.Subtitle, data
	v.Sources = nonNilSources(s.Sources)
	v.Version++
	v.UpdatedAt = e.now()
	if err := e.st.UpsertViz(ctx, v); err != nil {
		return Viz{}, fmt.Errorf("persist viz: %w", err)
	}
	if err := e.emit(ctx, EventVizReplaced, VizReplacedPayload{Viz: *v, PreviousKind: prevKind}); err != nil {
		return Viz{}, err
	}
	return cloneViz(*v), nil
}

// RemoveViz takes a viz off the canvas; it stays in history.
func (e *Engine) RemoveViz(ctx context.Context, id, reason string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	v, err := e.liveViz(id)
	if err != nil {
		return err
	}
	v.Removed = true
	v.UpdatedAt = e.now()
	if err := e.st.UpsertViz(ctx, v); err != nil {
		return fmt.Errorf("persist viz: %w", err)
	}
	if e.agentFocus == id {
		e.agentFocus = ""
	}
	return e.emit(ctx, EventVizRemoved, VizRemovedPayload{VizID: id, Reason: reason})
}

// FocusViz asks clients to bring a viz into view.
func (e *Engine) FocusViz(ctx context.Context, id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, err := e.liveViz(id); err != nil {
		return err
	}
	e.agentFocus = id
	return e.emit(ctx, EventVizFocus, VizFocusPayload{VizID: id})
}

// SetUserFocus records which viz a user is looking at (from user.focus).
func (e *Engine) SetUserFocus(id string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.userFocus = id
}

// --- transcript, status, errors ---

// AppendTranscript publishes a transcript segment; finals are also persisted
// and kept for the agent's prompt. It assigns an id if the segment has none.
func (e *Engine) AppendTranscript(ctx context.Context, seg TranscriptSegment) (TranscriptSegment, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	seg.SessionID = e.sessionID
	if seg.ID == "" {
		seg.ID = ids.NewSegment()
	}
	seq, err := e.st.NextSeq(ctx, e.sessionID)
	if err != nil {
		return seg, fmt.Errorf("next seq: %w", err)
	}
	if seg.Final { // the segment shares its event's seq
		seg.Seq = seq
		if err := e.st.AppendSegment(ctx, &seg); err != nil {
			return seg, fmt.Errorf("persist segment: %w", err)
		}
		e.transcript = append(e.transcript, seg)
		e.trimTranscript()
	}
	return seg, e.emitSeq(ctx, seq, EventTranscript, seg)
}

func (e *Engine) trimTranscript() {
	if n := len(e.transcript); n > transcriptWindow {
		e.transcript = slices.Clone(e.transcript[n-transcriptWindow:])
	}
}

// RecentTranscript returns up to n of the latest final segments, oldest first.
func (e *Engine) RecentTranscript(n int) []TranscriptSegment {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.transcript[max(0, len(e.transcript)-n):])
}

// SetAgentStatus publishes agent.status when the status or detail changes.
func (e *Engine) SetAgentStatus(ctx context.Context, status, detail string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if status == e.agentStatus && detail == "" {
		return nil
	}
	e.agentStatus = status
	return e.emit(ctx, EventAgentStatus, AgentStatusPayload{Status: status, Detail: detail})
}

// EmitError publishes an error event to clients.
func (e *Engine) EmitError(ctx context.Context, code, msg string, retryable bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.emit(ctx, EventError, ErrorPayload{Code: code, Message: msg, Retryable: retryable})
}

// --- snapshots ---

// Snapshot returns the current canvas (non-removed visualizations only).
func (e *Engine) Snapshot(ctx context.Context) (CanvasSnapshot, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	sess, err := e.st.GetSession(ctx, e.sessionID)
	if err != nil {
		return CanvasSnapshot{}, fmt.Errorf("load session: %w", err)
	}
	snap := CanvasSnapshot{
		SessionID: e.sessionID, Seq: sess.Seq, Topics: []Topic{}, Visualizations: []Viz{},
		Layout: []string{}, AgentStatus: e.agentStatus,
		ActiveTopicID: optional(e.activeTopic), AgentFocus: optional(e.agentFocus), UserFocus: optional(e.userFocus),
	}
	for _, id := range e.topicOrder {
		snap.Topics = append(snap.Topics, cloneTopic(*e.topics[id]))
	}
	for _, id := range e.vizOrder {
		if v := e.viz[id]; !v.Removed {
			snap.Visualizations = append(snap.Visualizations, cloneViz(*v))
			snap.Layout = append(snap.Layout, id)
		}
	}
	return snap, nil
}

// Context returns the session's seed and added context, joined for prompts.
func (e *Engine) Context() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var parts []string
	for _, c := range e.context {
		if c.Text != "" {
			parts = append(parts, c.Text)
		}
		for _, u := range c.URLs {
			parts = append(parts, u)
		}
	}
	return strings.Join(parts, "\n")
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func nonNilSources(s []Source) []Source {
	if s == nil {
		return []Source{}
	}
	return slices.Clone(s)
}

func cloneTopic(t Topic) Topic {
	t.VizIDs = slices.Clone(t.VizIDs)
	if t.VizIDs == nil {
		t.VizIDs = []string{}
	}
	t.Research = slices.Clone(t.Research)
	return t
}

func cloneViz(v Viz) Viz {
	v.Sources = slices.Clone(v.Sources)
	v.Data = slices.Clone(v.Data)
	v.Options = slices.Clone(v.Options)
	return v
}

// --- manager ---

// Manager hands out one Engine per session, loading it on first use.
type Manager struct {
	st      Store
	mu      sync.Mutex
	engines map[string]*Engine
}

// NewManager creates a Manager backed by st.
func NewManager(st Store) *Manager {
	return &Manager{st: st, engines: map[string]*Engine{}}
}

// Get returns the session's engine, loading it from the store if needed.
func (m *Manager) Get(ctx context.Context, sessionID string) (*Engine, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e := m.engines[sessionID]; e != nil {
		return e, nil
	}
	e, err := Load(ctx, m.st, sessionID)
	if err != nil {
		return nil, err
	}
	m.engines[sessionID] = e
	return e, nil
}
