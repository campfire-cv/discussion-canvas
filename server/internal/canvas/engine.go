package canvas

import (
	"cmp"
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
	GetVizVersion(ctx context.Context, sessionID, vizID string, version int) (Viz, error)
	GetLayout(ctx context.Context, sessionID string) (*CanvasLayout, error)
	PutLayout(ctx context.Context, sessionID string, l *CanvasLayout) error
	AppendSegment(ctx context.Context, seg *TranscriptSegment) error
	ListSegments(ctx context.Context, sessionID string, sinceSeq int64) ([]TranscriptSegment, error)
	NextSeq(ctx context.Context, sessionID string) (int64, error)
	AppendEvent(ctx context.Context, ev Event) error
	EventsAfter(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]Event, error)
}

var (
	ErrTopicNotFound     = errors.New("canvas: topic not found")
	ErrVizNotFound       = errors.New("canvas: viz not found")
	ErrVizVersionChanged = errors.New("canvas: viz version changed")
	ErrVizGenerating     = errors.New("canvas: viz is still generating")
)

// interruptedDetail marks a viz whose background job died with the previous server process.
const interruptedDetail = "generation was interrupted (server restarted); generate it again if still needed"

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
	vizOrder      []string
	layout        CanvasLayout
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
	layout, err := st.GetLayout(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("canvas load layout %s: %w", sessionID, err)
	}
	segs, err := st.ListSegments(ctx, sessionID, 0)
	if err != nil {
		return nil, fmt.Errorf("canvas load segments %s: %w", sessionID, err)
	}
	evs, err := st.EventsAfter(ctx, sessionID, 0, 0)
	if err != nil {
		return nil, fmt.Errorf("canvas load events %s: %w", sessionID, err)
	}

	failInterruptedDocuments(sess)

	var loadedLayout CanvasLayout
	if layout != nil {
		loadedLayout = *layout
	}
	if loadedLayout.Placements == nil {
		loadedLayout.Placements = []VizPlacement{}
	}

	e := &Engine{
		store:       st,
		now:         time.Now,
		session:     *sess,
		topics:      make([]Topic, 0, len(topics)),
		topicIdx:    make(map[string]int, len(topics)),
		vizs:        make(map[string]Viz, len(vizs)),
		vizOrder:    make([]string, 0, len(vizs)),
		layout:      loadedLayout,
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
		if v.Pending() {
			// No job survives a restart; show it as failed so the agent can retry.
			v.Status, v.PendingAssetID, v.StatusDetail = VizFailed, "", interruptedDetail
		}
		e.vizs[v.ID] = v
		if !v.Removed {
			e.vizOrder = append(e.vizOrder, v.ID)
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

// UntitledSession is the title of a session created without one. The first
// topic the agent sets replaces it.
const UntitledSession = "Untitled discussion"

// CreateSession creates a new session in Store and returns its Engine.
func CreateSession(ctx context.Context, st Store, title string, seed *SessionContext) (*Engine, error) {
	return CreateOwnedSession(ctx, st, "", title, seed)
}

// CreateOwnedSession is CreateSession for a session bound to the caller
// identified by ownerHash (a digest of the caller's secret, never the secret
// itself). A session with an empty ownerHash belongs to nobody and cannot be
// reached through the authenticated session API.
func CreateOwnedSession(ctx context.Context, st Store, ownerHash, title string, seed *SessionContext) (*Engine, error) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	sid := ids.NewSession()
	if strings.TrimSpace(title) == "" {
		title = UntitledSession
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
		OwnerHash: ownerHash,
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
	vizs := make([]Viz, 0, len(e.vizOrder))
	for _, id := range e.vizOrder {
		if v, ok := e.vizs[id]; ok && !v.Removed {
			vizs = append(vizs, v)
		}
	}
	layoutCopy := CanvasLayout{
		Version:    e.layout.Version,
		Placements: slices.Clone(e.layout.Placements),
	}
	if layoutCopy.Placements == nil {
		layoutCopy.Placements = []VizPlacement{}
	}
	if e.layout.UpdatedAt != nil {
		ut := *e.layout.UpdatedAt
		layoutCopy.UpdatedAt = &ut
	}
	return CanvasSnapshot{
		SessionID:      e.session.ID,
		Seq:            e.seq,
		ActiveTopicID:  cloneStrPtr(e.activeTopicID),
		Topics:         topics,
		Visualizations: vizs,
		Layout:         layoutCopy,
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

// VizHistory returns every visualization this session has had, removed ones
// included, ordered by CreatedSeq, without Data/Options (for the agent's timeline).
func (e *Engine) VizHistory() []Viz {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]Viz, 0, len(e.vizs))
	for _, v := range e.vizs {
		v.Data, v.Options = nil, nil
		v.Sources = slices.Clone(v.Sources)
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b Viz) int { return cmp.Compare(a.CreatedSeq, b.CreatedSeq) })
	return out
}

// GetVizVersion reads a saved revision. Version 0 selects the latest revision.
func (e *Engine) GetVizVersion(ctx context.Context, vizID string, version int) (Viz, error) {
	return e.store.GetVizVersion(ctx, e.session.ID, vizID, version)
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

// TranscriptEndMs is where the transcript so far ends (the latest final's
// end time). Pass it as speech.StreamOptions.OffsetMs when audio (re)starts so
// times keep increasing across audio.stop/start and session reloads.
func (e *Engine) TranscriptEndMs() int64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	var end int64
	for _, s := range e.segments {
		end = max(end, s.EndMs)
	}
	return end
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
		if t := strings.TrimSpace(e.session.Title); t == "" || t == UntitledSession {
			// An untitled canvas takes its first topic's title, so session
			// lists have something to show.
			e.session.Title = title
		}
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

// TopicContext renders the research context file for one topic of this session
// (see Topic.ContextFile).
// TopicIDByTitle finds a topic by title (case- and space-insensitive, the
// same match SetTopic uses to reuse a topic).
func (e *Engine) TopicIDByTitle(title string) (string, bool) {
	title = strings.TrimSpace(title)
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, t := range e.topics {
		if strings.EqualFold(strings.TrimSpace(t.Title), title) {
			return t.ID, true
		}
	}
	return "", false
}

// HasTopic reports whether topicID exists in this session.
func (e *Engine) HasTopic(topicID string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, ok := e.topicIdx[topicID]
	return ok
}

func (e *Engine) TopicContext(topicID string, maxBytes int) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	idx, ok := e.topicIdx[topicID]
	if !ok {
		return "", fmt.Errorf("%w: %q", ErrTopicNotFound, topicID)
	}
	return e.topics[idx].ContextFile(maxBytes), nil
}

// RecordResearch merges research findings into a topic (a repeated URL replaces the
// older finding) and emits topic.updated.
func (e *Engine) RecordResearch(ctx context.Context, topicID string, findings []research.Finding) (Topic, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	idx, ok := e.topicIdx[topicID]
	if !ok {
		return Topic{}, fmt.Errorf("%w: %q", ErrTopicNotFound, topicID)
	}
	t := e.topics[idx]
	t.Research = mergeFindings(t.Research, findings)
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
	if err := ValidateVizData(kind, data); err != nil {
		return Viz{}, err
	}
	data, err := SanitizeGenericVizData(kind, data)
	if err != nil {
		return Viz{}, err
	}
	return e.createViz(ctx, topicID, kind, title, subtitle, data, options, sources, "")
}

// CreatePendingViz creates a placeholder viz (data {}, status generating) that holds the
// slot and id while a background job draws it. The job finishes it with
// ReplaceVizIfVersion or FailViz.
func (e *Engine) CreatePendingViz(ctx context.Context, topicID, kind, title string) (Viz, error) {
	if !ValidKind(kind) {
		return Viz{}, ValidateVizData(kind, nil)
	}
	return e.createViz(ctx, topicID, kind, title, "", json.RawMessage(`{}`), nil, nil, VizGenerating)
}

// CreatePendingHTMLViz creates a pending HTML page viz (data {}, status generating) and
// immediately emits both viz.created and page.title so clients can display the title
// before the <div> structure and F13 illustrations are ready.
func (e *Engine) CreatePendingHTMLViz(ctx context.Context, topicID, title, subtitle string) (Viz, error) {
	v, err := e.createViz(ctx, topicID, KindHTML, title, subtitle, json.RawMessage(`{}`), nil, nil, VizGenerating)
	if err != nil {
		return Viz{}, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.emitLocked(ctx, EventPageTitle, PageTitlePayload{
		VizID:    v.ID,
		TopicID:  v.TopicID,
		Title:    v.Title,
		Subtitle: v.Subtitle,
	}); err != nil {
		return Viz{}, err
	}
	return v, nil
}

// UpdateHTMLVizIfVersion updates an HTML visualization progressively (first with the <div>
// structure while images are generating, then as each F13 image finishes, and finally with
// status ready) only while expectedVersion is still current.
func (e *Engine) UpdateHTMLVizIfVersion(ctx context.Context, vizID string, expectedVersion int, title, subtitle string, data json.RawMessage, sources []Source, status string) (Viz, error) {
	return e.UpdateProgressiveVizIfVersion(ctx, KindHTML, vizID, expectedVersion, title, subtitle, data, sources, status)
}

// UpdateProgressiveVizIfVersion is UpdateHTMLVizIfVersion for any kind whose data fills in
// over several versions (html pages, infographics): viz.replaced when the kind changes,
// viz.updated otherwise.
func (e *Engine) UpdateProgressiveVizIfVersion(ctx context.Context, kind, vizID string, expectedVersion int, title, subtitle string, data json.RawMessage, sources []Source, status string) (Viz, error) {
	if err := ValidateVizData(kind, data); err != nil {
		return Viz{}, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()

	v, ok := e.vizs[vizID]
	if !ok || v.Removed {
		return Viz{}, fmt.Errorf("%w: %q", ErrVizNotFound, vizID)
	}
	if expectedVersion > 0 && v.Version != expectedVersion {
		return Viz{}, fmt.Errorf("%w: %q", ErrVizVersionChanged, vizID)
	}

	prevKind := v.Kind
	v.Kind = kind
	if strings.TrimSpace(title) != "" {
		v.Title = title
	}
	if subtitle != "" {
		v.Subtitle = subtitle
	}
	v.Data = slices.Clone(data)
	if sources != nil {
		v.Sources = slices.Clone(sources)
	}
	v.Status = status
	v.StatusDetail = ""
	v.Version++
	v.UpdatedAt = e.now().UTC().Truncate(time.Millisecond)
	seq, err := e.store.NextSeq(ctx, e.session.ID)
	if err != nil {
		return Viz{}, fmt.Errorf("next seq for %s viz update: %w", kind, err)
	}
	v.UpdatedSeq = seq
	if err := e.store.UpsertViz(ctx, &v); err != nil {
		return Viz{}, fmt.Errorf("upsert %s viz: %w", kind, err)
	}
	e.vizs[v.ID] = v

	if prevKind != kind {
		if err := e.emitAtLocked(ctx, seq, EventVizReplaced, VizReplacedPayload{
			Viz:          v,
			PreviousKind: prevKind,
		}); err != nil {
			return Viz{}, err
		}
	} else {
		if err := e.emitAtLocked(ctx, seq, EventVizUpdated, VizUpdatedPayload{Viz: v}); err != nil {
			return Viz{}, err
		}
	}
	return v, nil
}

// EmitAssetCreated broadcasts an asset.created event for a newly stored session asset.
func (e *Engine) EmitAssetCreated(ctx context.Context, asset Asset) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.emitLocked(ctx, EventAssetCreated, AssetCreatedPayload{Asset: asset})
}

func (e *Engine) createViz(ctx context.Context, topicID, kind, title, subtitle string, data, options json.RawMessage, sources []Source, status string) (Viz, error) {
	if strings.TrimSpace(title) == "" {
		return Viz{}, fmt.Errorf("viz title is required")
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	tIdx, ok := e.topicIdx[topicID]
	if !ok {
		return Viz{}, fmt.Errorf("%w: %q", ErrTopicNotFound, topicID)
	}

	now := e.now().UTC().Truncate(time.Millisecond)
	pos := len(e.vizOrder)
	if sources == nil {
		sources = []Source{}
	}
	var nearVizID *string
	t := e.topics[tIdx]
	for i := len(t.VizIDs) - 1; i >= 0; i-- {
		candID := t.VizIDs[i]
		if cv, exists := e.vizs[candID]; exists && !cv.Removed {
			nearVizID = &candID
			break
		}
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
		Status:    status,
		Position:  pos,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if status == VizGenerating && kind == KindSVG {
		v.PendingAssetID = ids.NewAsset()
	}
	seq, err := e.store.NextSeq(ctx, e.session.ID)
	if err != nil {
		return Viz{}, fmt.Errorf("next seq for viz.created: %w", err)
	}
	v.CreatedSeq, v.UpdatedSeq = seq, seq
	if err := e.store.UpsertViz(ctx, &v); err != nil {
		return Viz{}, fmt.Errorf("upsert created viz: %w", err)
	}

	e.vizs[v.ID] = v
	e.vizOrder = append(e.vizOrder, v.ID)

	t.VizIDs = append(t.VizIDs, v.ID)
	if err := e.store.UpsertTopic(ctx, &t); err != nil {
		return Viz{}, fmt.Errorf("update topic viz_ids: %w", err)
	}
	e.topics[tIdx] = t

	e.session.VizCount = len(e.vizOrder)
	e.session.UpdatedAt = now
	if err := e.store.UpdateSession(ctx, &e.session); err != nil {
		return Viz{}, fmt.Errorf("update session viz count: %w", err)
	}

	if err := e.emitAtLocked(ctx, seq, EventVizCreated, VizCreatedPayload{Viz: v, NearVizID: nearVizID}); err != nil {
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
		clean, err := SanitizeGenericVizData(v.Kind, data)
		if err != nil {
			return Viz{}, err
		}
		v.Data = slices.Clone(clean)
	}
	if len(options) > 0 {
		v.Options = slices.Clone(options)
	}
	if sources != nil {
		v.Sources = slices.Clone(sources)
	}

	v.Version++
	v.UpdatedAt = e.now().UTC().Truncate(time.Millisecond)
	seq, err := e.store.NextSeq(ctx, e.session.ID)
	if err != nil {
		return Viz{}, fmt.Errorf("next seq for viz.updated: %w", err)
	}
	v.UpdatedSeq = seq
	if err := e.store.UpsertViz(ctx, &v); err != nil {
		return Viz{}, fmt.Errorf("upsert updated viz: %w", err)
	}
	e.vizs[v.ID] = v

	if err := e.emitAtLocked(ctx, seq, EventVizUpdated, VizUpdatedPayload{Viz: v}); err != nil {
		return Viz{}, err
	}
	return v, nil
}

// ReplaceViz replaces a visualization's kind and data in place, preserving ID and slot.
func (e *Engine) ReplaceViz(ctx context.Context, vizID, kind, title, subtitle string, data, options json.RawMessage, sources []Source) (Viz, error) {
	if err := ValidateVizData(kind, data); err != nil {
		return Viz{}, err
	}
	data, err := SanitizeGenericVizData(kind, data)
	if err != nil {
		return Viz{}, err
	}
	return e.replaceViz(ctx, vizID, 0, kind, title, subtitle, data, options, sources)
}

// ReplaceVizIfVersion publishes a background revision only while its input revision is current.
func (e *Engine) ReplaceVizIfVersion(ctx context.Context, vizID string, version int, kind, title, subtitle string, data, options json.RawMessage, sources []Source) (Viz, error) {
	return e.replaceViz(ctx, vizID, version, kind, title, subtitle, data, options, sources)
}

func (e *Engine) replaceViz(ctx context.Context, vizID string, expectedVersion int, kind, title, subtitle string, data, options json.RawMessage, sources []Source) (Viz, error) {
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
	if expectedVersion > 0 && v.Version != expectedVersion {
		return Viz{}, fmt.Errorf("%w: %q", ErrVizVersionChanged, vizID)
	}

	prevKind := v.Kind
	v.Status, v.PendingAssetID, v.StatusDetail = VizReady, "", ""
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
	seq, err := e.store.NextSeq(ctx, e.session.ID)
	if err != nil {
		return Viz{}, fmt.Errorf("next seq for viz.replaced: %w", err)
	}
	v.UpdatedSeq = seq

	if err := e.store.UpsertViz(ctx, &v); err != nil {
		return Viz{}, fmt.Errorf("upsert replaced viz: %w", err)
	}
	e.vizs[v.ID] = v

	if err := e.emitAtLocked(ctx, seq, EventVizReplaced, VizReplacedPayload{
		Viz:          v,
		PreviousKind: prevKind,
	}); err != nil {
		return Viz{}, err
	}
	return v, nil
}

// MarkVizGenerating flags an existing viz as being redrawn by a background job. Its
// current picture stays visible until the job replaces it. Returns ErrVizGenerating if
// a job is already running for it.
func (e *Engine) MarkVizGenerating(ctx context.Context, vizID string) (Viz, error) {
	return e.setVizStatus(ctx, vizID, 0, VizGenerating, "")
}

// FailViz records that the background job for the given viz revision failed. It is a
// no-op error (ErrVizVersionChanged) if the viz moved on since the job started.
func (e *Engine) FailViz(ctx context.Context, vizID string, version int, detail string) (Viz, error) {
	return e.setVizStatus(ctx, vizID, version, VizFailed, detail)
}

func (e *Engine) setVizStatus(ctx context.Context, vizID string, expectedVersion int, status, detail string) (Viz, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	v, ok := e.vizs[vizID]
	if !ok || v.Removed {
		return Viz{}, fmt.Errorf("%w: %q", ErrVizNotFound, vizID)
	}
	if expectedVersion > 0 && v.Version != expectedVersion {
		return Viz{}, fmt.Errorf("%w: %q", ErrVizVersionChanged, vizID)
	}
	if status == VizGenerating && v.Pending() {
		return Viz{}, fmt.Errorf("%w: %q", ErrVizGenerating, vizID)
	}
	// Versions are immutable in the store, so a status change is a new version.
	v.Status, v.StatusDetail = status, detail
	if status == VizGenerating && v.Kind == KindSVG {
		v.PendingAssetID = ids.NewAsset()
	} else {
		v.PendingAssetID = ""
	}
	v.Version++
	v.UpdatedAt = e.now().UTC().Truncate(time.Millisecond)
	seq, err := e.store.NextSeq(ctx, e.session.ID)
	if err != nil {
		return Viz{}, fmt.Errorf("next seq for viz.updated: %w", err)
	}
	v.UpdatedSeq = seq
	if err := e.store.UpsertViz(ctx, &v); err != nil {
		return Viz{}, fmt.Errorf("upsert viz status: %w", err)
	}
	e.vizs[v.ID] = v
	if err := e.emitAtLocked(ctx, seq, EventVizUpdated, VizUpdatedPayload{Viz: v}); err != nil {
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
	seq, err := e.store.NextSeq(ctx, e.session.ID)
	if err != nil {
		return fmt.Errorf("next seq for viz.removed: %w", err)
	}
	v.UpdatedSeq = seq
	if err := e.store.UpsertViz(ctx, &v); err != nil {
		return fmt.Errorf("upsert removed viz: %w", err)
	}
	e.vizs[v.ID] = v

	e.vizOrder = slices.DeleteFunc(e.vizOrder, func(id string) bool { return id == vizID })
	if e.agentFocus != nil && *e.agentFocus == vizID {
		e.agentFocus = nil
	}
	if e.userFocus != nil && *e.userFocus == vizID {
		e.userFocus = nil
	}

	e.session.VizCount = len(e.vizOrder)
	e.session.UpdatedAt = now
	if err := e.store.UpdateSession(ctx, &e.session); err != nil {
		return fmt.Errorf("update session viz count: %w", err)
	}

	hadPlacement := false
	e.layout.Placements = slices.DeleteFunc(e.layout.Placements, func(p VizPlacement) bool {
		if p.VizID == vizID {
			hadPlacement = true
			return true
		}
		return false
	})

	if err := e.emitAtLocked(ctx, seq, EventVizRemoved, VizRemovedPayload{
		VizID:  vizID,
		Reason: reason,
	}); err != nil {
		return err
	}

	if hadPlacement {
		e.layout.Version++
		e.layout.UpdatedAt = &now
		if err := e.store.PutLayout(ctx, e.session.ID, &e.layout); err != nil {
			return fmt.Errorf("put layout on remove viz: %w", err)
		}
		if err := e.emitLocked(ctx, EventLayoutUpdated, LayoutUpdatedPayload{
			Version:       e.layout.Version,
			Placements:    []VizPlacement{},
			RemovedVizIDs: []string{vizID},
			Reason:        LayoutAuto,
			ClientID:      nil,
		}); err != nil {
			return err
		}
	}
	return nil
}

// UpdateLayout validates placements, upserts them by viz_id, bumps layout version,
// persists via PutLayout, and emits layout.updated.
func (e *Engine) UpdateLayout(ctx context.Context, upd LayoutUpdate) (CanvasLayout, error) {
	if upd.Reason != LayoutAuto && upd.Reason != LayoutUser {
		return CanvasLayout{}, fmt.Errorf("invalid layout reason %q; expected auto or user", upd.Reason)
	}
	if len(upd.Placements) == 0 {
		return CanvasLayout{}, fmt.Errorf("layout placements must not be empty")
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	for _, p := range upd.Placements {
		if p.W <= 0 || p.H <= 0 {
			return CanvasLayout{}, fmt.Errorf("placement for %q requires w > 0 and h > 0", p.VizID)
		}
		v, ok := e.vizs[p.VizID]
		if !ok || v.Removed {
			return CanvasLayout{}, fmt.Errorf("%w: %q", ErrVizNotFound, p.VizID)
		}
	}

	idxByID := make(map[string]int, len(e.layout.Placements))
	for i, p := range e.layout.Placements {
		idxByID[p.VizID] = i
	}
	for _, p := range upd.Placements {
		if idx, exists := idxByID[p.VizID]; exists {
			e.layout.Placements[idx] = p
		} else {
			idxByID[p.VizID] = len(e.layout.Placements)
			e.layout.Placements = append(e.layout.Placements, p)
		}
	}

	now := e.now().UTC().Truncate(time.Millisecond)
	e.layout.Version++
	e.layout.UpdatedAt = &now
	if err := e.store.PutLayout(ctx, e.session.ID, &e.layout); err != nil {
		return CanvasLayout{}, fmt.Errorf("put layout: %w", err)
	}

	var clientID *string
	if upd.ClientID != "" {
		cid := upd.ClientID
		clientID = &cid
	}
	if err := e.emitLocked(ctx, EventLayoutUpdated, LayoutUpdatedPayload{
		Version:       e.layout.Version,
		Placements:    slices.Clone(upd.Placements),
		RemovedVizIDs: []string{},
		Reason:        upd.Reason,
		ClientID:      clientID,
	}); err != nil {
		return CanvasLayout{}, err
	}

	return CanvasLayout{
		Version:    e.layout.Version,
		Placements: slices.Clone(e.layout.Placements),
		UpdatedAt:  &now,
	}, nil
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

	if !seg.Final {
		// Partials are live-only: Gradium sends one per word, so storing them
		// would flood the event log and every replay.
		seg.Seq = 0
		ev, err := newEvent(EventTranscript, e.session.ID, e.seq, e.now().UTC().Truncate(time.Millisecond), seg)
		if err != nil {
			return TranscriptSegment{}, err
		}
		ev.Ephemeral = true
		e.broadcastLocked(ev)
		return seg, nil
	}

	seq, err := e.store.NextSeq(ctx, e.session.ID)
	if err != nil {
		return TranscriptSegment{}, fmt.Errorf("next seq for transcript: %w", err)
	}
	seg.Seq = seq
	if err := e.store.AppendSegment(ctx, &seg); err != nil {
		return TranscriptSegment{}, fmt.Errorf("append segment: %w", err)
	}
	e.segments = append(e.segments, seg)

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
	return e.emitAtLocked(ctx, seq, typ, payload)
}

// emitAtLocked emits an event with a seq the caller reserved via store.NextSeq, so
// the seq can be recorded on the entity before it is persisted.
func (e *Engine) emitAtLocked(ctx context.Context, seq int64, typ string, payload any) error {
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
		if ev.Ephemeral { // best effort; never counts toward lastSeq
			select {
			case sub.ch <- ev:
			default:
			}
			continue
		}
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
	// loads tracks the Store loads in flight per session, so that Forget can
	// invalidate a load that started before it and would publish a stale Engine.
	loads map[string]map[*engineLoad]struct{}
}

// engineLoad is one in-flight load of an Engine; forgotten is guarded by Manager.mu.
type engineLoad struct {
	forgotten bool
}

// maxLoadAttempts bounds how often Get re-reads the Store after a load was
// invalidated by Forget.
const maxLoadAttempts = 3

// NewManager creates a Manager backed by st.
func NewManager(st Store) *Manager {
	return &Manager{
		store:   st,
		engines: map[string]*Engine{},
		loads:   map[string]map[*engineLoad]struct{}{},
	}
}

// Get returns the Engine for sessionID, loading it from Store on first use.
// An Engine loaded while Forget ran for the same session is never cached or
// returned; the load is repeated against the Store, which reports a deleted
// session as not found.
func (m *Manager) Get(ctx context.Context, sessionID string) (*Engine, error) {
	for range maxLoadAttempts {
		m.mu.Lock()
		if eng, ok := m.engines[sessionID]; ok {
			m.mu.Unlock()
			return eng, nil
		}
		ld := &engineLoad{}
		if m.loads[sessionID] == nil {
			m.loads[sessionID] = map[*engineLoad]struct{}{}
		}
		m.loads[sessionID][ld] = struct{}{}
		m.mu.Unlock()

		eng, err := NewEngine(ctx, m.store, sessionID)

		m.mu.Lock()
		delete(m.loads[sessionID], ld)
		if len(m.loads[sessionID]) == 0 {
			delete(m.loads, sessionID)
		}
		if err != nil {
			m.mu.Unlock()
			return nil, err
		}
		if ld.forgotten {
			// The session was forgotten (deleted) during the load: discard the
			// possibly stale snapshot and revalidate against the Store.
			m.mu.Unlock()
			continue
		}
		if existing, ok := m.engines[sessionID]; ok {
			m.mu.Unlock()
			return existing, nil
		}
		m.engines[sessionID] = eng
		m.mu.Unlock()
		return eng, nil
	}
	return nil, fmt.Errorf("canvas load session %s: session changed while loading", sessionID)
}

// Register attaches an already-created Engine to the manager.
func (m *Manager) Register(eng *Engine) {
	m.mu.Lock()
	m.engines[eng.Session().ID] = eng
	m.mu.Unlock()
}

// Forget drops the cached Engine for sessionID, so the next Get rebuilds it
// from the Store (or fails, if the session is gone). Deleting a session must
// call it: the cache would otherwise keep answering for state that no longer
// exists, and a later write from a live Engine would re-create its documents.
// Clients already subscribed to the Engine keep their subscriptions.
func (m *Manager) Forget(sessionID string) {
	m.mu.Lock()
	delete(m.engines, sessionID)
	for ld := range m.loads[sessionID] {
		ld.forgotten = true // an in-flight load must not publish its Engine
	}
	m.mu.Unlock()
}
