package store

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/research"
)

// Mem is a thread-safe in-memory Store for tests and offline development.
type Mem struct {
	mu          sync.RWMutex
	sessions    map[string]canvas.Session
	topics      map[string]map[string]canvas.Topic
	vizs        map[string]map[string]canvas.Viz
	vizVersions map[string]map[string][]canvas.Viz
	layouts     map[string]canvas.CanvasLayout
	segments    map[string][]canvas.TranscriptSegment
	assets      map[string]map[string]canvas.Asset
	events      map[string][]canvas.Event
}

var _ Store = (*Mem)(nil)

// NewMem creates an empty in-memory Store.
func NewMem() *Mem {
	return &Mem{
		sessions:    map[string]canvas.Session{},
		topics:      map[string]map[string]canvas.Topic{},
		vizs:        map[string]map[string]canvas.Viz{},
		vizVersions: map[string]map[string][]canvas.Viz{},
		layouts:     map[string]canvas.CanvasLayout{},
		segments:    map[string][]canvas.TranscriptSegment{},
		assets:      map[string]map[string]canvas.Asset{},
		events:      map[string][]canvas.Event{},
	}
}

func (m *Mem) CreateSession(ctx context.Context, s *canvas.Session) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.sessions[s.ID]; exists {
		return ErrAlreadyExists
	}
	cp := cloneSession(*s)
	cp.CreatedAt = cp.CreatedAt.UTC().Truncate(time.Millisecond)
	cp.UpdatedAt = cp.UpdatedAt.UTC().Truncate(time.Millisecond)
	m.sessions[s.ID] = cp
	return nil
}

func (m *Mem) GetSession(ctx context.Context, id string) (*canvas.Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.sessions[id]
	if !ok {
		return nil, ErrNotFound
	}
	cp := cloneSession(s)
	return &cp, nil
}

func (m *Mem) ListSessions(ctx context.Context, q SessionList) ([]canvas.Session, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 20
	}
	var cursorTS time.Time
	var cursorID string
	if q.Cursor != "" {
		var err error
		cursorTS, cursorID, err = decodeCursor(q.Cursor)
		if err != nil {
			return nil, "", err
		}
	}

	m.mu.RLock()
	all := make([]canvas.Session, 0, len(m.sessions))
	for _, s := range m.sessions {
		if q.Cursor != "" {
			if s.CreatedAt.After(cursorTS) || (s.CreatedAt.Equal(cursorTS) && s.ID >= cursorID) {
				continue
			}
		}
		if q.NonEmpty && s.TopicCount == 0 && s.VizCount == 0 {
			continue
		}
		if q.OwnerHash != "" && s.OwnerHash != q.OwnerHash {
			continue
		}
		all = append(all, cloneSession(s))
	}
	m.mu.RUnlock()

	slices.SortFunc(all, func(a, b canvas.Session) int {
		if !a.CreatedAt.Equal(b.CreatedAt) {
			if a.CreatedAt.After(b.CreatedAt) {
				return -1
			}
			return 1
		}
		return cmp.Compare(b.ID, a.ID)
	})

	if len(all) <= limit {
		return all, "", nil
	}
	page := all[:limit]
	last := page[len(page)-1]
	return page, encodeCursor(last.CreatedAt, last.ID), nil
}

func (m *Mem) UpdateSession(ctx context.Context, s *canvas.Session) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	prev, ok := m.sessions[s.ID]
	if !ok {
		return ErrNotFound
	}
	cp := cloneSession(*s)
	cp.CreatedAt = cp.CreatedAt.UTC().Truncate(time.Millisecond)
	cp.UpdatedAt = cp.UpdatedAt.UTC().Truncate(time.Millisecond)
	if cp.Seq < prev.Seq {
		cp.Seq = prev.Seq
	}
	m.sessions[s.ID] = cp
	return nil
}

func (m *Mem) DeleteSession(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.sessions[id]; !ok {
		return ErrNotFound
	}
	delete(m.sessions, id)
	delete(m.topics, id)
	delete(m.vizs, id)
	delete(m.vizVersions, id)
	delete(m.layouts, id)
	delete(m.segments, id)
	delete(m.assets, id)
	delete(m.events, id)
	return nil
}

func (m *Mem) EmptySessionIDs(ctx context.Context, before time.Time, limit int) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 50
	}
	m.mu.RLock()
	var out []string
	for id, s := range m.sessions {
		if collectable(s, before) {
			out = append(out, id)
		}
	}
	m.mu.RUnlock()
	slices.Sort(out) // a map gives no order; tests want a stable one
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// collectable reports whether a session is leftover: never titled, nothing on
// it, and untouched since before.
func collectable(s canvas.Session, before time.Time) bool {
	if s.Title != "" && s.Title != canvas.UntitledSession {
		return false
	}
	return s.TopicCount == 0 && s.VizCount == 0 && s.UpdatedAt.Before(before)
}

func (m *Mem) UpsertTopic(ctx context.Context, t *canvas.Topic) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.topics[t.SessionID] == nil {
		m.topics[t.SessionID] = map[string]canvas.Topic{}
	}
	cp := cloneTopic(*t)
	cp.CreatedAt = cp.CreatedAt.UTC().Truncate(time.Millisecond)
	if cp.LastDiscussedAt != nil {
		ldt := cp.LastDiscussedAt.UTC().Truncate(time.Millisecond)
		cp.LastDiscussedAt = &ldt
	}
	m.topics[t.SessionID][t.ID] = cp
	return nil
}

func (m *Mem) ListTopics(ctx context.Context, sessionID string) ([]canvas.Topic, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	byID := m.topics[sessionID]
	out := make([]canvas.Topic, 0, len(byID))
	for _, t := range byID {
		out = append(out, cloneTopic(t))
	}
	slices.SortFunc(out, func(a, b canvas.Topic) int {
		if !a.CreatedAt.Equal(b.CreatedAt) {
			if a.CreatedAt.Before(b.CreatedAt) {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out, nil
}

func (m *Mem) UpsertViz(ctx context.Context, v *canvas.Viz) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.vizs[v.SessionID] == nil {
		m.vizs[v.SessionID] = map[string]canvas.Viz{}
	}
	cp := cloneViz(*v)
	cp.CreatedAt = cp.CreatedAt.UTC().Truncate(time.Millisecond)
	cp.UpdatedAt = cp.UpdatedAt.UTC().Truncate(time.Millisecond)
	if prev, exists := m.vizs[v.SessionID][v.ID]; exists {
		if err := checkVizWrite(prev, cp); err != nil {
			return err
		}
		if cp.Version > prev.Version {
			if m.vizVersions[v.SessionID] == nil {
				m.vizVersions[v.SessionID] = make(map[string][]canvas.Viz)
			}
			byID := m.vizVersions[v.SessionID]
			byID[v.ID] = append(byID[v.ID], prev)
		}
	}
	m.vizs[v.SessionID][v.ID] = cp
	return nil
}

func (m *Mem) GetVizVersion(ctx context.Context, sessionID, vizID string, version int) (canvas.Viz, error) {
	if err := ctx.Err(); err != nil {
		return canvas.Viz{}, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	latest, ok := m.vizs[sessionID][vizID]
	if !ok {
		return canvas.Viz{}, ErrNotFound
	}
	if version == 0 || version == latest.Version {
		return cloneViz(latest), nil
	}
	for _, v := range m.vizVersions[sessionID][vizID] {
		if v.Version == version {
			return cloneViz(v), nil
		}
	}
	return canvas.Viz{}, ErrNotFound
}

func (m *Mem) ListVizVersions(ctx context.Context, sessionID, vizID string) ([]int, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	latest, ok := m.vizs[sessionID][vizID]
	if !ok {
		return nil, ErrNotFound
	}
	versions := []int{latest.Version}
	archived := m.vizVersions[sessionID][vizID]
	for i := len(archived) - 1; i >= 0; i-- {
		versions = append(versions, archived[i].Version)
	}
	return versions, nil
}

func (m *Mem) ListViz(ctx context.Context, sessionID string, includeRemoved bool) ([]canvas.Viz, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	byID := m.vizs[sessionID]
	out := make([]canvas.Viz, 0, len(byID))
	for _, v := range byID {
		if !includeRemoved && v.Removed {
			continue
		}
		out = append(out, cloneViz(v))
	}
	slices.SortFunc(out, func(a, b canvas.Viz) int {
		if a.Position != b.Position {
			return cmp.Compare(a.Position, b.Position)
		}
		if !a.CreatedAt.Equal(b.CreatedAt) {
			if a.CreatedAt.Before(b.CreatedAt) {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out, nil
}

func (m *Mem) GetLayout(ctx context.Context, sessionID string) (*canvas.CanvasLayout, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	l, ok := m.layouts[sessionID]
	if !ok {
		return &canvas.CanvasLayout{Version: 0, Placements: []canvas.VizPlacement{}}, nil
	}
	cp := cloneLayout(l)
	return &cp, nil
}

func (m *Mem) PutLayout(ctx context.Context, sessionID string, l *canvas.CanvasLayout) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := cloneLayout(*l)
	if cp.UpdatedAt != nil {
		ut := cp.UpdatedAt.UTC().Truncate(time.Millisecond)
		cp.UpdatedAt = &ut
	}
	m.layouts[sessionID] = cp
	return nil
}

func (m *Mem) AppendSegment(ctx context.Context, seg *canvas.TranscriptSegment) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *seg
	if seg.Speaker != nil {
		sp := *seg.Speaker
		cp.Speaker = &sp
	}
	m.segments[seg.SessionID] = append(m.segments[seg.SessionID], cp)
	return nil
}

func (m *Mem) ListSegments(ctx context.Context, sessionID string, sinceSeq int64) ([]canvas.TranscriptSegment, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []canvas.TranscriptSegment
	for _, seg := range m.segments[sessionID] {
		if seg.Seq <= sinceSeq {
			continue
		}
		cp := seg
		if seg.Speaker != nil {
			sp := *seg.Speaker
			cp.Speaker = &sp
		}
		out = append(out, cp)
	}
	slices.SortFunc(out, func(a, b canvas.TranscriptSegment) int {
		if a.Seq != b.Seq {
			return cmp.Compare(a.Seq, b.Seq)
		}
		return cmp.Compare(a.StartMs, b.StartMs)
	})
	if out == nil {
		out = []canvas.TranscriptSegment{}
	}
	return out, nil
}

func (m *Mem) PutAsset(ctx context.Context, a *canvas.Asset) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.assets[a.SessionID] == nil {
		m.assets[a.SessionID] = map[string]canvas.Asset{}
	}
	cp := cloneAsset(*a)
	cp.CreatedAt = cp.CreatedAt.UTC().Truncate(time.Millisecond)
	if !cp.UpdatedAt.IsZero() {
		cp.UpdatedAt = cp.UpdatedAt.UTC().Truncate(time.Millisecond)
	}
	m.assets[a.SessionID][a.ID] = cp
	return nil
}

func (m *Mem) GetAsset(ctx context.Context, sessionID, assetID string) (*canvas.Asset, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	a, ok := m.assets[sessionID][assetID]
	if !ok {
		return nil, ErrNotFound
	}
	cp := cloneAsset(a)
	return &cp, nil
}

func (m *Mem) ListAssets(ctx context.Context, sessionID, origin string, limit int, cursor string) ([]canvas.Asset, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	if limit <= 0 {
		limit = 50
	}
	var cursorTS time.Time
	var cursorID string
	if cursor != "" {
		var err error
		cursorTS, cursorID, err = decodeCursor(cursor)
		if err != nil {
			return nil, "", err
		}
	}

	m.mu.RLock()
	byID := m.assets[sessionID]
	all := make([]canvas.Asset, 0, len(byID))
	for _, a := range byID {
		if origin != "" && a.Origin != origin {
			continue
		}
		if cursor != "" {
			if a.CreatedAt.After(cursorTS) || (a.CreatedAt.Equal(cursorTS) && a.ID >= cursorID) {
				continue
			}
		}
		all = append(all, cloneAsset(a))
	}
	m.mu.RUnlock()

	slices.SortFunc(all, func(a, b canvas.Asset) int {
		if !a.CreatedAt.Equal(b.CreatedAt) {
			if a.CreatedAt.After(b.CreatedAt) {
				return -1
			}
			return 1
		}
		return cmp.Compare(b.ID, a.ID)
	})

	if len(all) <= limit {
		return all, "", nil
	}
	page := all[:limit]
	last := page[len(page)-1]
	return page, encodeCursor(last.CreatedAt, last.ID), nil
}

func (m *Mem) DeleteAsset(ctx context.Context, sessionID, assetID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.assets[sessionID][assetID]; !ok {
		return ErrNotFound
	}
	delete(m.assets[sessionID], assetID)
	return nil
}

func (m *Mem) NextSeq(ctx context.Context, sessionID string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[sessionID]
	if !ok {
		return 0, ErrNotFound
	}
	s.Seq++
	m.sessions[sessionID] = s
	return s.Seq, nil
}

func (m *Mem) AppendEvent(ctx context.Context, ev canvas.Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := ev
	cp.At = cp.At.UTC().Truncate(time.Millisecond)
	cp.Payload = slices.Clone(ev.Payload)
	m.events[ev.SessionID] = append(m.events[ev.SessionID], cp)
	return nil
}

func (m *Mem) EventsAfter(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]canvas.Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]canvas.Event, 0)
	for _, ev := range m.events[sessionID] {
		if ev.Seq <= afterSeq {
			continue
		}
		cp := ev
		cp.Payload = slices.Clone(ev.Payload)
		out = append(out, cp)
	}
	slices.SortFunc(out, func(a, b canvas.Event) int {
		return cmp.Compare(a.Seq, b.Seq)
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func cloneSession(s canvas.Session) canvas.Session {
	cp := s
	cp.Context = make([]canvas.ContextEntry, len(s.Context))
	for i, c := range s.Context {
		cp.Context[i] = canvas.ContextEntry{
			Text:    c.Text,
			URLs:    slices.Clone(c.URLs),
			AddedAt: c.AddedAt.UTC().Truncate(time.Millisecond),
		}
		if c.Document != nil {
			d := *c.Document
			d.Images = slices.Clone(c.Document.Images)
			cp.Context[i].Document = &d
		}
	}
	return cp
}

func cloneTopic(t canvas.Topic) canvas.Topic {
	cp := t
	if t.ParentID != nil {
		p := *t.ParentID
		cp.ParentID = &p
	}
	if t.VizIDs == nil {
		cp.VizIDs = []string{}
	} else {
		cp.VizIDs = slices.Clone(t.VizIDs)
	}
	if t.LastDiscussedAt != nil {
		ldt := *t.LastDiscussedAt
		cp.LastDiscussedAt = &ldt
	}
	cp.Research = slices.Clone(t.Research)
	if cp.Research == nil {
		cp.Research = []research.Finding{}
	}
	return cp
}

func cloneViz(v canvas.Viz) canvas.Viz {
	cp := v
	if v.Sources == nil {
		cp.Sources = []canvas.Source{}
	} else {
		cp.Sources = slices.Clone(v.Sources)
	}
	cp.Options = json.RawMessage(slices.Clone(v.Options))
	cp.Data = json.RawMessage(slices.Clone(v.Data))
	return cp
}

func cloneAsset(a canvas.Asset) canvas.Asset {
	cp := a
	if a.Width != nil {
		w := *a.Width
		cp.Width = &w
	}
	if a.Height != nil {
		h := *a.Height
		cp.Height = &h
	}
	if a.TopicID != nil {
		tid := *a.TopicID
		cp.TopicID = &tid
	}
	return cp
}

func cloneLayout(l canvas.CanvasLayout) canvas.CanvasLayout {
	cp := l
	if l.Placements == nil {
		cp.Placements = []canvas.VizPlacement{}
	} else {
		cp.Placements = slices.Clone(l.Placements)
	}
	if l.UpdatedAt != nil {
		ut := *l.UpdatedAt
		cp.UpdatedAt = &ut
	}
	return cp
}
