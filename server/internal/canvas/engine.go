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

// Store defines the persistence operations required by Engine and Manager.
// store.Store satisfies this interface.
type Store interface {
	CreateSession(ctx context.Context, s *Session) error
	GetSession(ctx context.Context, id string) (*Session, error)
	UpdateSession(ctx context.Context, s *Session) error
	UpsertTopic(ctx context.Context, t *Topic) error
	ListTopics(ctx context.Context, sessionID string) ([]Topic, error)
	UpsertViz(ctx context.Context, v *Viz) error
	ListViz(ctx context.Context, sessionID string, includeRemoved bool) ([]Viz, error)
	AppendSegment(ctx context.Context, seg *TranscriptSegment) error
	ListSegments(ctx context.Context, sessionID string, sinceSeq int64) ([]TranscriptSegment, error)
	NextSeq(ctx context.Context, sessionID string) (int64, error)
	AppendEvent(ctx context.Context, ev Event) error
	EventsAfter(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]Event, error)
}

var (
	ErrTopicNotFound = errors.New("canvas: topic not found")
	ErrVizNotFound   = errors.New("canvas: viz not found")
)

type subscriber struct {
	ch      chan Event
	lastSeq int64
}

// Engine owns the authoritative in-memory state for a single session,
// persists mutations via Store, assigns monotonic seq numbers, and fans out
// events to subscribers.
type Engine struct {
	store Store
	now   func() time.Time

	mu            sync.Mutex
	session       Session
	topics        []Topic
	topicIdx      map[string]int
	vizs          map[string]Viz
	layout        []string
	segments      []TranscriptSegment
	activeTopicID *string
	agentFocus    *string
	userFocus     *string
	agentStatus   string
	seq           int64

	subMu sync.Mutex
	subs  map[int64]*subscriber
	subID int64
}

// NewEngine loads an existing session's state from Store into memory.
func NewEngine(ctx context.Context, st Store, sessionID string) (*Engine, error) {
	sess, err := st.GetSession(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("canvas load session %s: %w", sessionID, err)
	}
	topics, err := st.ListTopics(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("canvas load topics %s: %w", sessionID, err)
	}
	vizs, err := st.ListViz(ctx, sessionID, true)
	if err != nil {
		return nil, fmt.Errorf("canvas load viz %s: %w", sessionID, err)
	}
	segs, err := st.ListSegments(ctx, sessionID, 0)
	if err != nil {
		return nil, fmt.Errorf("canvas load segments %s: %w", sessionID, err)
	}
	evs, err := st.EventsAfter(ctx, sessionID, 0, 0)
	if err != nil {
		return nil, fmt.Errorf("canvas load events %s: %w", sessionID, err)
	}

	e := &Engine{
		store:       st,
		now:         time.Now,
		session:     *sess,
		topics:      make([]Topic, 0, len(topics)),
		topicIdx:    make(map[string]int, len(topics)),
		vizs:        make(map[string]Viz, len(vizs)),
		layout:      make([]string, 0, len(vizs)),
		segments:    segs,
		agentStatus: AgentIdle,
		seq:         sess.Seq,
		subs:        make(map[int64]*subscriber),
	}

	for _, t := range topics {
		e.topicIdx[t.ID] = len(e.topics)
		e.topics = append(e.topics, t)
		if t.Status == TopicActive {
			tid := t.ID
			e.activeTopicID = &tid
		}
	}
	for _, v := range vizs {
		e.vizs[v.ID] = v
		if !v.Removed {
			e.layout = append(e.layout, v.ID)
		}
	}
	for _, ev := range evs {
		if ev.Seq > e.seq {
			e.seq = ev.Seq
		}
		if ev.Type == EventVizFocus {
			var p VizFocusPayload
			if json.Unmarshal(ev.Payload, &p) == nil && p.VizID != "" {
				if v, ok := e.vizs[p.VizID]; ok && !v.Removed {
					vid := p.VizID
					e.agentFocus = &vid
				}
			}
		}
	}

	return e, nil
}

// CreateSession creates a new session in Store and returns its Engine.
func CreateSession(ctx context.Context, st Store, title string, seed *SessionContext) (*Engine, error) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	sid := ids.NewSession()
	if strings.TrimSpace(title) == "" {
		title = "Untitled discussion"
	}
	ctxEntries := []ContextEntry{}
	if seed != nil && (strings.TrimSpace(seed.Text) != "" || len(seed.URLs) > 0) {
		ctxEntries = append(ctxEntries, ContextEntry{
			Text:    seed.Text,
			URLs:    slices.Clone(seed.URLs),
			AddedAt: now,
		})
	}
	sess := &Session{
		ID:        sid,
		Title:     title,
		Status:    SessionIdle,
		CreatedAt: now,
		UpdatedAt: now,
		Context:   ctxEntries,
		WSURL:     "/ws/sessions/" + sid,
	}
	if err := st.CreateSession(ctx, sess); err != nil {
		return nil, fmt.Errorf("canvas create session: %w", err)
	}
	return NewEngine(ctx, st, sid)
}

// Snapshot returns the current canvas state.
func (e *Engine) Snapshot() CanvasSnapshot {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.snapshotLocked()
}

func (e *Engine) snapshotLocked() CanvasSnapshot {
	topics := make([]Topic, len(e.topics))
	for i, t := range e.topics {
		topics[i] = t
		topics[i].VizIDs = slices.Clone(t.VizIDs)
		if topics[i].VizIDs == nil {
			topics[i].VizIDs = []string{}
		}
	}
	vizs := make([]Viz, 0, len(e.layout))
	for _, id := range e.layout {
		if v, ok := e.vizs[id]; ok && !v.Removed {
			vizs = append(vizs, v)
		}
	}
	return CanvasSnapshot{
		SessionID:      e.session.ID,
		Seq:            e.seq,
		ActiveTopicID:  cloneStrPtr(e.activeTopicID),
		Topics:         topics,
		Visualizations: vizs,
		Layout:         slices.Clone(e.layout),
		AgentFocus:     cloneStrPtr(e.agentFocus),
		UserFocus:      cloneStrPtr(e.userFocus),
		AgentStatus:    e.agentStatus,
	}
}

// Session returns a copy of the session metadata.
func (e *Engine) Session() Session {
	e.mu.Lock()
	defer e.mu.Unlock()
	cp := e.session
	cp.Context = slices.Clone(e.session.Context)
	return cp
}

// Topics returns a copy of all topics in order.
func (e *Engine) Topics() []Topic {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]Topic, len(e.topics))
	for i, t := range e.topics {
		out[i] = t
		out[i].VizIDs = slices.Clone(t.VizIDs)
		out[i].Research = slices.Clone(t.Research)
	}
	return out
}

// RecentSegments returns up to limit most recent final transcript segments in order.
func (e *Engine) RecentSegments(limit int) []TranscriptSegment {
	e.mu.Lock()
	defer e.mu.Unlock()
	if limit <= 0 || limit >= len(e.segments) {
		return slices.Clone(e.segments)
	}
	return slices.Clone(e.segments[len(e.segments)-limit:])
}

// Subscribe returns a channel receiving events with seq > afterSeq and an unsubscribe func.
func (e *Engine) Subscribe(ctx context.Context, afterSeq int64) (<-chan Event, func(), error) {
	e.mu.Lock()
	missed, err := e.store.EventsAfter(ctx, e.session.ID, afterSeq, 0)
	if err != nil {
		e.mu.Unlock()
		return nil, nil, fmt.Errorf("canvas subscribe replay: %w", err)
	}
	sub := &subscriber{
		ch:      make(chan Event, 128+len(missed)),
		lastSeq: afterSeq,
	}
	for _, ev := range missed {
		if ev.Seq > sub.lastSeq {
			sub.ch <- ev
			sub.lastSeq = ev.Seq
		}
	}
	e.subMu.Lock()
	e.subID++
	id := e.subID
	e.subs[id] = sub
	e.subMu.Unlock()
	e.mu.Unlock()

	unsub := func() {
		e.subMu.Lock()
		if s, ok := e.subs[id]; ok {
			delete(e.subs, id)
			close(s.ch)
		}
		e.subMu.Unlock()
	}
	return sub.ch, unsub, nil
}

// SetTopic creates a new topic or switches to an existing topic with the same title.
func (e *Engine) SetTopic(ctx context.Context, title, summary, parentID string) (Topic, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return Topic{}, fmt.Errorf("topic title is required")
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	if parentID != "" {
		if _, ok := e.topicIdx[parentID]; !ok {
			return Topic{}, fmt.Errorf("%w: parent_id %q", ErrTopicNotFound, parentID)
		}
	}

	now := e.now().UTC().Truncate(time.Millisecond)
	prevTopicID := cloneStrPtr(e.activeTopicID)

	// Mark currently active topic as discussed if switching.
	var matchIdx = -1
	for i, t := range e.topics {
		if strings.EqualFold(strings.TrimSpace(t.Title), title) {
			matchIdx = i
			break
		}
	}

	if prevTopicID != nil {
		if idx, ok := e.topicIdx[*prevTopicID]; ok && idx != matchIdx && e.topics[idx].Status == TopicActive {
			e.topics[idx].Status = TopicDiscussed
			if err := e.store.UpsertTopic(ctx, &e.topics[idx]); err != nil {
				return Topic{}, fmt.Errorf("update previous topic: %w", err)
			}
		}
	}

	var active Topic
	if matchIdx >= 0 {
		t := e.topics[matchIdx]
		t.Status = TopicActive
		if strings.TrimSpace(summary) != "" {
			t.Summary = summary
		}
		t.LastDiscussedAt = &now
		if err := e.store.UpsertTopic(ctx, &t); err != nil {
			return Topic{}, fmt.Errorf("upsert switched topic: %w", err)
		}
		e.topics[matchIdx] = t
		active = t
	} else {
		var pID *string
		if parentID != "" {
			p := parentID
			pID = &p
		}
		t := Topic{
			ID:              ids.NewTopic(),
			SessionID:       e.session.ID,
			Title:           title,
			Summary:         summary,
			ParentID:        pID,
			Status:          TopicActive,
			VizIDs:          []string{},
			CreatedAt:       now,
			LastDiscussedAt: &now,
			Research:        []research.Finding{},
		}
		if err := e.store.UpsertTopic(ctx, &t); err != nil {
			return Topic{}, fmt.Errorf("insert topic: %w", err)
		}
		e.topicIdx[t.ID] = len(e.topics)
		e.topics = append(e.topics, t)
		e.session.TopicCount = len(e.topics)
		e.session.UpdatedAt = now
		if err := e.store.UpdateSession(ctx, &e.session); err != nil {
			return Topic{}, fmt.Errorf("update session topic count: %w", err)
		}
		active = t
	}

	tid := active.ID
	e.activeTopicID = &tid
	if err := e.emitLocked(ctx, EventTopicSet, TopicSetPayload{
		Topic:           active,
		PreviousTopicID: prevTopicID,
	}); err != nil {
		return Topic{}, err
	}
	return active, nil
}

// RecordResearch appends research findings to a topic and emits topic.updated.
func (e *Engine) RecordResearch(ctx context.Context, topicID string, findings []research.Finding) (Topic, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	idx, ok := e.topicIdx[topicID]
	if !ok {
		return Topic{}, fmt.Errorf("%w: %q", ErrTopicNotFound, topicID)
	}
	t := e.topics[idx]
	t.Research = append(t.Research, findings...)
	urls := make(map[string]struct{}, len(t.Research))
	for _, f := range t.Research {
		if f.URL != "" {
			urls[f.URL] = struct{}{}
		}
	}
	t.SourceCount = len(urls)
	if err := e.store.UpsertTopic(ctx, &t); err != nil {
		return Topic{}, fmt.Errorf("upsert topic research: %w", err)
	}
	e.topics[idx] = t

	if err := e.emitLocked(ctx, EventTopicUpdated, TopicUpdatedPayload{Topic: t}); err != nil {
		return Topic{}, err
	}
	return t, nil
}

// CreateViz validates and creates a new visualization on the canvas.
func (e *Engine) CreateViz(ctx context.Context, topicID, kind, title, subtitle string, data, options json.RawMessage, sources []Source) (Viz, error) {
	if strings.TrimSpace(title) == "" {
		return Viz{}, fmt.Errorf("viz title is required")
	}
	if err := ValidateVizData(kind, data); err != nil {
		return Viz{}, err
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	tIdx, ok := e.topicIdx[topicID]
	if !ok {
		return Viz{}, fmt.Errorf("%w: %q", ErrTopicNotFound, topicID)
	}

	now := e.now().UTC().Truncate(time.Millisecond)
	pos := len(e.layout)
	if sources == nil {
		sources = []Source{}
	}
	v := Viz{
		ID:        ids.NewViz(),
		SessionID: e.session.ID,
		TopicID:   topicID,
		Kind:      kind,
		Title:     title,
		Subtitle:  subtitle,
		Version:   1,
		Sources:   slices.Clone(sources),
		Options:   slices.Clone(options),
		Data:      slices.Clone(data),
		Position:  pos,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := e.store.UpsertViz(ctx, &v); err != nil {
		return Viz{}, fmt.Errorf("upsert created viz: %w", err)
	}

	e.vizs[v.ID] = v
	e.layout = append(e.layout, v.ID)

	t := e.topics[tIdx]
	t.VizIDs = append(t.VizIDs, v.ID)
	if err := e.store.UpsertTopic(ctx, &t); err != nil {
		return Viz{}, fmt.Errorf("update topic viz_ids: %w", err)
	}
	e.topics[tIdx] = t

	e.session.VizCount = len(e.layout)
	e.session.UpdatedAt = now
	if err := e.store.UpdateSession(ctx, &e.session); err != nil {
		return Viz{}, fmt.Errorf("update session viz count: %w", err)
	}

	if err := e.emitLocked(ctx, EventVizCreated, VizCreatedPayload{Viz: v, Position: pos}); err != nil {
		return Viz{}, err
	}
	return v, nil
}

// UpdateViz applies a partial update to an existing visualization and bumps its version.
func (e *Engine) UpdateViz(ctx context.Context, vizID string, title, subtitle *string, data, options json.RawMessage, sources []Source) (Viz, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	v, ok := e.vizs[vizID]
	if !ok || v.Removed {
		return Viz{}, fmt.Errorf("%w: %q", ErrVizNotFound, vizID)
	}

	if title != nil {
		if strings.TrimSpace(*title) == "" {
			return Viz{}, fmt.Errorf("viz title must not be empty")
		}
		v.Title = *title
	}
	if subtitle != nil {
		v.Subtitle = *subtitle
	}
	if len(data) > 0 {
		if err := ValidateVizData(v.Kind, data); err != nil {
			return Viz{}, err
		}
		v.Data = slices.Clone(data)
	}
	if len(options) > 0 {
		v.Options = slices.Clone(options)
	}
	if sources != nil {
		v.Sources = slices.Clone(sources)
	}

	v.Version++
	v.UpdatedAt = e.now().UTC().Truncate(time.Millisecond)
	if err := e.store.UpsertViz(ctx, &v); err != nil {
		return Viz{}, fmt.Errorf("upsert updated viz: %w", err)
	}
	e.vizs[v.ID] = v

	if err := e.emitLocked(ctx, EventVizUpdated, VizUpdatedPayload{Viz: v}); err != nil {
		return Viz{}, err
	}
	return v, nil
}

// ReplaceViz replaces a visualization's kind and data in place, preserving ID and slot.
func (e *Engine) ReplaceViz(ctx context.Context, vizID, kind, title, subtitle string, data, options json.RawMessage, sources []Source) (Viz, error) {
	if strings.TrimSpace(title) == "" {
		return Viz{}, fmt.Errorf("viz title is required")
	}
	if err := ValidateVizData(kind, data); err != nil {
		return Viz{}, err
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	v, ok := e.vizs[vizID]
	if !ok || v.Removed {
		return Viz{}, fmt.Errorf("%w: %q", ErrVizNotFound, vizID)
	}

	prevKind := v.Kind
	v.Kind = kind
	v.Title = title
	v.Subtitle = subtitle
	v.Data = slices.Clone(data)
	v.Options = slices.Clone(options)
	if sources == nil {
		v.Sources = []Source{}
	} else {
		v.Sources = slices.Clone(sources)
	}
	v.Version++
	v.UpdatedAt = e.now().UTC().Truncate(time.Millisecond)

	if err := e.store.UpsertViz(ctx, &v); err != nil {
		return Viz{}, fmt.Errorf("upsert replaced viz: %w", err)
	}
	e.vizs[v.ID] = v

	if err := e.emitLocked(ctx, EventVizReplaced, VizReplacedPayload{
		Viz:          v,
		PreviousKind: prevKind,
	}); err != nil {
		return Viz{}, err
	}
	return v, nil
}

// RemoveViz marks a visualization as removed from the canvas while keeping its history.
func (e *Engine) RemoveViz(ctx context.Context, vizID, reason string) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	v, ok := e.vizs[vizID]
	if !ok || v.Removed {
		return fmt.Errorf("%w: %q", ErrVizNotFound, vizID)
	}

	now := e.now().UTC().Truncate(time.Millisecond)
	v.Removed = true
	v.UpdatedAt = now
	if err := e.store.UpsertViz(ctx, &v); err != nil {
		return fmt.Errorf("upsert removed viz: %w", err)
	}
	e.vizs[v.ID] = v

	e.layout = slices.DeleteFunc(e.layout, func(id string) bool { return id == vizID })
	if e.agentFocus != nil && *e.agentFocus == vizID {
		e.agentFocus = nil
	}
	if e.userFocus != nil && *e.userFocus == vizID {
		e.userFocus = nil
	}

	e.session.VizCount = len(e.layout)
	e.session.UpdatedAt = now
	if err := e.store.UpdateSession(ctx, &e.session); err != nil {
		return fmt.Errorf("update session viz count: %w", err)
	}

	return e.emitLocked(ctx, EventVizRemoved, VizRemovedPayload{
		VizID:  vizID,
		Reason: reason,
	})
}

// FocusViz sets agent_focus and emits a viz.focus event.
func (e *Engine) FocusViz(ctx context.Context, vizID string, highlight []string) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	v, ok := e.vizs[vizID]
	if !ok || v.Removed {
		return fmt.Errorf("%w: %q", ErrVizNotFound, vizID)
	}
	vid := vizID
	e.agentFocus = &vid
	return e.emitLocked(ctx, EventVizFocus, VizFocusPayload{
		VizID:     vizID,
		Highlight: slices.Clone(highlight),
	})
}

// SetUserFocus updates user_focus without emitting an agent focus event.
func (e *Engine) SetUserFocus(vizID *string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if vizID == nil {
		e.userFocus = nil
		return nil
	}
	v, ok := e.vizs[*vizID]
	if !ok || v.Removed {
		return fmt.Errorf("%w: %q", ErrVizNotFound, *vizID)
	}
	vid := *vizID
	e.userFocus = &vid
	return nil
}

// SetAgentStatus updates agent_status and emits an agent.status event.
func (e *Engine) SetAgentStatus(ctx context.Context, status, detail string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.agentStatus == status && detail == "" {
		return nil
	}
	e.agentStatus = status
	return e.emitLocked(ctx, EventAgentStatus, AgentStatusPayload{
		Status: status,
		Detail: detail,
	})
}

// AppendTranscript records a transcript segment and emits a transcript event.
// Final segments are persisted to the Store.
func (e *Engine) AppendTranscript(ctx context.Context, seg TranscriptSegment) (TranscriptSegment, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if seg.ID == "" {
		seg.ID = ids.NewSegment()
	}
	seg.SessionID = e.session.ID

	seq, err := e.store.NextSeq(ctx, e.session.ID)
	if err != nil {
		return TranscriptSegment{}, fmt.Errorf("next seq for transcript: %w", err)
	}
	seg.Seq = seq
	if seg.Final {
		if err := e.store.AppendSegment(ctx, &seg); err != nil {
			return TranscriptSegment{}, fmt.Errorf("append segment: %w", err)
		}
		e.segments = append(e.segments, seg)
	}

	ev, err := newEvent(EventTranscript, e.session.ID, seq, e.now().UTC().Truncate(time.Millisecond), seg)
	if err != nil {
		return TranscriptSegment{}, err
	}
	if err := e.store.AppendEvent(ctx, ev); err != nil {
		return TranscriptSegment{}, fmt.Errorf("append transcript event: %w", err)
	}
	e.seq = seq
	e.broadcastLocked(ev)
	return seg, nil
}

// EmitError emits an error event on the session stream.
func (e *Engine) EmitError(ctx context.Context, code, message string, retryable bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.emitLocked(ctx, EventError, ErrorPayload{
		Code:      code,
		Message:   message,
		Retryable: retryable,
	})
}

func (e *Engine) emitLocked(ctx context.Context, typ string, payload any) error {
	seq, err := e.store.NextSeq(ctx, e.session.ID)
	if err != nil {
		return fmt.Errorf("next seq for %s: %w", typ, err)
	}
	ev, err := newEvent(typ, e.session.ID, seq, e.now().UTC().Truncate(time.Millisecond), payload)
	if err != nil {
		return err
	}
	if err := e.store.AppendEvent(ctx, ev); err != nil {
		return fmt.Errorf("append event %s: %w", typ, err)
	}
	e.seq = seq
	e.broadcastLocked(ev)
	return nil
}

func (e *Engine) broadcastLocked(ev Event) {
	e.subMu.Lock()
	defer e.subMu.Unlock()
	for _, sub := range e.subs {
		if ev.Seq <= sub.lastSeq {
			continue
		}
		select {
		case sub.ch <- ev:
			sub.lastSeq = ev.Seq
		default:
			// Drop if subscriber buffer is saturated; client can resync via snapshot.
		}
	}
}

func newEvent(typ, sessionID string, seq int64, at time.Time, payload any) (Event, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return Event{}, fmt.Errorf("marshal %s payload: %w", typ, err)
	}
	return Event{
		Type:      typ,
		SessionID: sessionID,
		Seq:       seq,
		At:        at,
		Payload:   raw,
	}, nil
}

func cloneStrPtr(s *string) *string {
	if s == nil {
		return nil
	}
	cp := *s
	return &cp
}

// Manager caches active Engines by session ID.
type Manager struct {
	store   Store
	mu      sync.Mutex
	engines map[string]*Engine
}

// NewManager creates a Manager backed by st.
func NewManager(st Store) *Manager {
	return &Manager{
		store:   st,
		engines: map[string]*Engine{},
	}
}

// Get returns the Engine for sessionID, loading it from Store on first use.
func (m *Manager) Get(ctx context.Context, sessionID string) (*Engine, error) {
	m.mu.Lock()
	if eng, ok := m.engines[sessionID]; ok {
		m.mu.Unlock()
		return eng, nil
	}
	m.mu.Unlock()

	eng, err := NewEngine(ctx, m.store, sessionID)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	if existing, ok := m.engines[sessionID]; ok {
		m.mu.Unlock()
		return existing, nil
	}
	m.engines[sessionID] = eng
	m.mu.Unlock()
	return eng, nil
}

// Register attaches an already-created Engine to the manager.
func (m *Manager) Register(eng *Engine) {
	m.mu.Lock()
	m.engines[eng.Session().ID] = eng
	m.mu.Unlock()
}
