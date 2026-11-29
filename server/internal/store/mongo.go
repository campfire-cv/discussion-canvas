package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/research"
)

const (
	colSessions = "sessions"
	colTopics   = "topics"
	colVizs     = "visualizations"
	colVizVers  = "visualization_versions"
	colLayouts  = "layouts"
	colSegments = "transcript_segments"
	colEvents   = "events"
	colAssets   = "assets"
)

// Mongo implements Store using MongoDB (mongo-driver/v2).
type Mongo struct {
	db *mongo.Database
}

var _ Store = (*Mongo)(nil)

// ConnectMongo connects to MongoDB, pings the server, and returns a Mongo store.
func ConnectMongo(ctx context.Context, uri, dbName string) (*Mongo, *mongo.Client, error) {
	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		return nil, nil, fmt.Errorf("store mongo connect: %w", err)
	}
	if err := client.Ping(ctx, nil); err != nil {
		_ = client.Disconnect(context.Background())
		return nil, nil, fmt.Errorf("store mongo ping: %w", err)
	}
	m := NewMongo(client.Database(dbName))
	if err := m.EnsureIndexes(ctx); err != nil {
		_ = client.Disconnect(context.Background())
		return nil, nil, err
	}
	return m, client, nil
}

// NewMongo wraps an existing mongo.Database.
func NewMongo(db *mongo.Database) *Mongo {
	return &Mongo{db: db}
}

// EnsureIndexes creates the required collection indexes on startup.
func (m *Mongo) EnsureIndexes(ctx context.Context) error {
	specs := []struct {
		col    string
		models []mongo.IndexModel
	}{
		{
			col: colSessions,
			models: []mongo.IndexModel{
				{Keys: bson.D{{Key: "id", Value: 1}}, Options: options.Index().SetUnique(true)},
				{Keys: bson.D{{Key: "created_at", Value: -1}, {Key: "id", Value: -1}}},
			},
		},
		{
			col: colTopics,
			models: []mongo.IndexModel{
				{Keys: bson.D{{Key: "session_id", Value: 1}, {Key: "id", Value: 1}}, Options: options.Index().SetUnique(true)},
				{Keys: bson.D{{Key: "session_id", Value: 1}, {Key: "created_at", Value: 1}, {Key: "id", Value: 1}}},
			},
		},
		{
			col: colVizs,
			models: []mongo.IndexModel{
				{Keys: bson.D{{Key: "session_id", Value: 1}, {Key: "id", Value: 1}}, Options: options.Index().SetUnique(true)},
				{Keys: bson.D{{Key: "session_id", Value: 1}, {Key: "removed", Value: 1}, {Key: "position", Value: 1}}},
			},
		},
		{
			col: colVizVers,
			models: []mongo.IndexModel{
				{Keys: bson.D{{Key: "session_id", Value: 1}, {Key: "id", Value: 1}, {Key: "version", Value: 1}}, Options: options.Index().SetUnique(true)},
			},
		},
		{
			col: colLayouts,
			models: []mongo.IndexModel{
				{Keys: bson.D{{Key: "session_id", Value: 1}}, Options: options.Index().SetUnique(true)},
			},
		},
		{
			col: colSegments,
			models: []mongo.IndexModel{
				{Keys: bson.D{{Key: "session_id", Value: 1}, {Key: "id", Value: 1}}, Options: options.Index().SetUnique(true)},
				{Keys: bson.D{{Key: "session_id", Value: 1}, {Key: "seq", Value: 1}, {Key: "start_ms", Value: 1}}},
			},
		},
		{
			col: colEvents,
			models: []mongo.IndexModel{
				{Keys: bson.D{{Key: "session_id", Value: 1}, {Key: "seq", Value: 1}}, Options: options.Index().SetUnique(true)},
			},
		},
		{
			col: colAssets,
			models: []mongo.IndexModel{
				{Keys: bson.D{{Key: "session_id", Value: 1}, {Key: "id", Value: 1}}, Options: options.Index().SetUnique(true)},
				{Keys: bson.D{{Key: "session_id", Value: 1}, {Key: "origin", Value: 1}, {Key: "created_at", Value: -1}, {Key: "id", Value: -1}}},
			},
		},
	}

	for _, s := range specs {
		if _, err := m.db.Collection(s.col).Indexes().CreateMany(ctx, s.models); err != nil {
			return fmt.Errorf("store ensure indexes (%s): %w", s.col, err)
		}
	}
	return nil
}

func (m *Mongo) CreateSession(ctx context.Context, s *canvas.Session) error {
	cp := cloneSession(*s)
	cp.CreatedAt = cp.CreatedAt.UTC().Truncate(time.Millisecond)
	cp.UpdatedAt = cp.UpdatedAt.UTC().Truncate(time.Millisecond)
	if _, err := m.db.Collection(colSessions).InsertOne(ctx, cp); err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return ErrAlreadyExists
		}
		return fmt.Errorf("store create session: %w", err)
	}
	return nil
}

func (m *Mongo) GetSession(ctx context.Context, id string) (*canvas.Session, error) {
	var s canvas.Session
	err := m.db.Collection(colSessions).FindOne(ctx, bson.D{{Key: "id", Value: id}}).Decode(&s)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store get session: %w", err)
	}
	if s.Context == nil {
		s.Context = []canvas.ContextEntry{}
	}
	return &s, nil
}

func (m *Mongo) ListSessions(ctx context.Context, q SessionList) ([]canvas.Session, string, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = 20
	}
	var terms []bson.D
	if q.Cursor != "" {
		ts, id, err := decodeCursor(q.Cursor)
		if err != nil {
			return nil, "", err
		}
		terms = append(terms, bson.D{{Key: "$or", Value: bson.A{
			bson.D{{Key: "created_at", Value: bson.D{{Key: "$lt", Value: ts}}}},
			bson.D{{Key: "created_at", Value: ts}, {Key: "id", Value: bson.D{{Key: "$lt", Value: id}}}},
		}}})
	}
	if q.OwnerHash != "" {
		terms = append(terms, bson.D{{Key: "owner_hash", Value: q.OwnerHash}})
	}
	if q.NonEmpty {
		terms = append(terms, bson.D{{Key: "$or", Value: bson.A{
			bson.D{{Key: "topic_count", Value: bson.D{{Key: "$gt", Value: 0}}}},
			bson.D{{Key: "viz_count", Value: bson.D{{Key: "$gt", Value: 0}}}},
		}}})
	}
	// Two $or terms cannot share one document, hence the $and.
	filter := bson.D{}
	if len(terms) == 1 {
		filter = terms[0]
	} else if len(terms) > 1 {
		and := bson.A{}
		for _, t := range terms {
			and = append(and, t)
		}
		filter = bson.D{{Key: "$and", Value: and}}
	}

	opts := options.Find().
		SetSort(bson.D{{Key: "created_at", Value: -1}, {Key: "id", Value: -1}}).
		SetLimit(int64(limit + 1))

	cur, err := m.db.Collection(colSessions).Find(ctx, filter, opts)
	if err != nil {
		return nil, "", fmt.Errorf("store list sessions: %w", err)
	}
	defer cur.Close(ctx)

	var out []canvas.Session
	for cur.Next(ctx) {
		var s canvas.Session
		if err := cur.Decode(&s); err != nil {
			return nil, "", fmt.Errorf("store decode session: %w", err)
		}
		if s.Context == nil {
			s.Context = []canvas.ContextEntry{}
		}
		out = append(out, s)
	}
	if err := cur.Err(); err != nil {
		return nil, "", fmt.Errorf("store list sessions cursor: %w", err)
	}

	var nextCursor string
	if len(out) > limit {
		out = out[:limit]
		last := out[len(out)-1]
		nextCursor = encodeCursor(last.CreatedAt, last.ID)
	}
	if out == nil {
		out = []canvas.Session{}
	}
	return out, nextCursor, nil
}

func (m *Mongo) UpdateSession(ctx context.Context, s *canvas.Session) error {
	cp := cloneSession(*s)
	cp.UpdatedAt = cp.UpdatedAt.UTC().Truncate(time.Millisecond)
	update := bson.D{{Key: "$set", Value: bson.D{
		{Key: "title", Value: cp.Title},
		{Key: "status", Value: cp.Status},
		{Key: "updated_at", Value: cp.UpdatedAt},
		{Key: "topic_count", Value: cp.TopicCount},
		{Key: "viz_count", Value: cp.VizCount},
		{Key: "context", Value: cp.Context},
		{Key: "ws_url", Value: cp.WSURL},
	}}}
	res, err := m.db.Collection(colSessions).UpdateOne(ctx, bson.D{{Key: "id", Value: cp.ID}}, update)
	if err != nil {
		return fmt.Errorf("store update session: %w", err)
	}
	if res.MatchedCount == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteSession removes a session and every document scoped to it. There is
// no transaction, so the order matters: the children go first and the session
// document last. Interrupted the other way round (a cancelled context, a
// crash) it would leave children no listing can see and nothing can delete,
// because every other read starts from the session; this way an interrupted
// delete leaves a session that is still listed and can simply be deleted
// again.
func (m *Mongo) DeleteSession(ctx context.Context, id string) error {
	if _, err := m.GetSession(ctx, id); err != nil {
		return err // ErrNotFound, so deleting twice is still a 404
	}
	filter := bson.D{{Key: "session_id", Value: id}}
	for _, col := range []string{colTopics, colVizs, colVizVers, colLayouts, colSegments, colEvents, colAssets} {
		if _, err := m.db.Collection(col).DeleteMany(ctx, filter); err != nil {
			return fmt.Errorf("store delete session %s: %w", col, err)
		}
	}
	res, err := m.db.Collection(colSessions).DeleteOne(ctx, bson.D{{Key: "id", Value: id}})
	if err != nil {
		return fmt.Errorf("store delete session: %w", err)
	}
	if res.DeletedCount == 0 {
		return ErrNotFound
	}
	return nil
}

func (m *Mongo) EmptySessionIDs(ctx context.Context, before time.Time, limit int) ([]string, error) {
	if limit <= 0 {
		limit = 50
	}
	zero := func(field string) bson.D {
		return bson.D{{Key: "$or", Value: bson.A{
			bson.D{{Key: field, Value: 0}},
			bson.D{{Key: field, Value: bson.D{{Key: "$exists", Value: false}}}},
		}}}
	}
	filter := bson.D{{Key: "$and", Value: bson.A{
		bson.D{{Key: "$or", Value: bson.A{
			bson.D{{Key: "title", Value: ""}},
			bson.D{{Key: "title", Value: canvas.UntitledSession}},
		}}},
		zero("topic_count"),
		zero("viz_count"),
		bson.D{{Key: "updated_at", Value: bson.D{{Key: "$lt", Value: before.UTC()}}}},
	}}}
	opts := options.Find().
		SetSort(bson.D{{Key: "updated_at", Value: 1}}). // oldest leftovers first
		SetProjection(bson.D{{Key: "id", Value: 1}}).
		SetLimit(int64(limit))
	cur, err := m.db.Collection(colSessions).Find(ctx, filter, opts)
	if err != nil {
		return nil, fmt.Errorf("store empty sessions: %w", err)
	}
	defer cur.Close(ctx)
	var out []string
	for cur.Next(ctx) {
		var doc struct {
			ID string `bson:"id"`
		}
		if err := cur.Decode(&doc); err != nil {
			return nil, fmt.Errorf("store empty sessions: %w", err)
		}
		out = append(out, doc.ID)
	}
	if err := cur.Err(); err != nil {
		return nil, fmt.Errorf("store empty sessions: %w", err)
	}
	return out, nil
}

func (m *Mongo) UpsertTopic(ctx context.Context, t *canvas.Topic) error {
	cp := cloneTopic(*t)
	cp.CreatedAt = cp.CreatedAt.UTC().Truncate(time.Millisecond)
	if cp.LastDiscussedAt != nil {
		ldt := cp.LastDiscussedAt.UTC().Truncate(time.Millisecond)
		cp.LastDiscussedAt = &ldt
	}
	filter := bson.D{{Key: "session_id", Value: cp.SessionID}, {Key: "id", Value: cp.ID}}
	_, err := m.db.Collection(colTopics).UpdateOne(ctx, filter, bson.D{{Key: "$set", Value: cp}}, options.UpdateOne().SetUpsert(true))
	if err != nil {
		return fmt.Errorf("store upsert topic: %w", err)
	}
	return nil
}

func (m *Mongo) ListTopics(ctx context.Context, sessionID string) ([]canvas.Topic, error) {
	opts := options.Find().SetSort(bson.D{{Key: "created_at", Value: 1}, {Key: "id", Value: 1}})
	cur, err := m.db.Collection(colTopics).Find(ctx, bson.D{{Key: "session_id", Value: sessionID}}, opts)
	if err != nil {
		return nil, fmt.Errorf("store list topics: %w", err)
	}
	defer cur.Close(ctx)

	out := make([]canvas.Topic, 0)
	for cur.Next(ctx) {
		var t canvas.Topic
		if err := cur.Decode(&t); err != nil {
			return nil, fmt.Errorf("store decode topic: %w", err)
		}
		if t.VizIDs == nil {
			t.VizIDs = []string{}
		}
		if t.Research == nil {
			t.Research = []research.Finding{}
		}
		out = append(out, t)
	}
	if err := cur.Err(); err != nil {
		return nil, fmt.Errorf("store list topics cursor: %w", err)
	}
	return out, nil
}

type mongoViz struct {
	ID          string          `bson:"id"`
	SessionID   string          `bson:"session_id"`
	TopicID     string          `bson:"topic_id"`
	Kind        string          `bson:"kind"`
	Title       string          `bson:"title"`
	Subtitle    string          `bson:"subtitle,omitempty"`
	Version     int             `bson:"version"`
	Sources     []canvas.Source `bson:"sources"`
	OptionsJSON string          `bson:"options_json,omitempty"`
	DataJSON    string          `bson:"data_json"`
	Removed        bool            `bson:"removed"`
	Status         string          `bson:"status,omitempty"`
	PendingAssetID string          `bson:"pending_asset_id,omitempty"`
	StatusInfo     string          `bson:"status_detail,omitempty"`
	Position    int             `bson:"position"`
	CreatedSeq  int64           `bson:"created_seq"`
	UpdatedSeq  int64           `bson:"updated_seq"`
	CreatedAt   time.Time       `bson:"created_at"`
	UpdatedAt   time.Time       `bson:"updated_at"`
}

func (m *Mongo) UpsertViz(ctx context.Context, v *canvas.Viz) error {
	cp := cloneViz(*v)
	doc := mongoViz{
		ID:          cp.ID,
		SessionID:   cp.SessionID,
		TopicID:     cp.TopicID,
		Kind:        cp.Kind,
		Title:       cp.Title,
		Subtitle:    cp.Subtitle,
		Version:     cp.Version,
		Sources:     cp.Sources,
		OptionsJSON: string(cp.Options),
		DataJSON:    string(cp.Data),
		Removed:        cp.Removed,
		Status:         cp.Status,
		PendingAssetID: cp.PendingAssetID,
		StatusInfo:     cp.StatusDetail,
		Position:    cp.Position,
		CreatedSeq:  cp.CreatedSeq,
		UpdatedSeq:  cp.UpdatedSeq,
		CreatedAt:   cp.CreatedAt.UTC().Truncate(time.Millisecond),
		UpdatedAt:   cp.UpdatedAt.UTC().Truncate(time.Millisecond),
	}
	filter := bson.D{{Key: "session_id", Value: doc.SessionID}, {Key: "id", Value: doc.ID}}
	collection := m.db.Collection(colVizs)
	var previous mongoViz
	err := collection.FindOne(ctx, filter).Decode(&previous)
	if errors.Is(err, mongo.ErrNoDocuments) {
		_, err := collection.InsertOne(ctx, doc)
		if mongo.IsDuplicateKeyError(err) {
			return ErrConflict
		}
		if err != nil {
			return fmt.Errorf("store insert viz: %w", err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("store load previous viz: %w", err)
	}
	if err := checkVizWrite(previous.visualization(), doc.visualization()); err != nil {
		return err
	}
	filter = append(filter, bson.E{Key: "version", Value: previous.Version})
	if doc.Version > previous.Version {
		// Archive only committed content, before replacing it. If the write
		// fails after this step, the archive still matches the current revision.
		_, err := m.db.Collection(colVizVers).UpdateOne(ctx, filter,
			bson.D{{Key: "$setOnInsert", Value: previous}}, options.UpdateOne().SetUpsert(true))
		if err != nil && !mongo.IsDuplicateKeyError(err) {
			return fmt.Errorf("store archive viz: %w", err)
		}
	}
	filter = append(filter, bson.E{Key: "removed", Value: previous.Removed})
	result, err := collection.ReplaceOne(ctx, filter, doc)
	if err != nil {
		return fmt.Errorf("store replace current viz: %w", err)
	}
	if result.MatchedCount == 0 {
		return ErrConflict
	}
	return nil
}

func (m *Mongo) GetVizVersion(ctx context.Context, sessionID, vizID string, version int) (canvas.Viz, error) {
	filter := bson.D{{Key: "session_id", Value: sessionID}, {Key: "id", Value: vizID}}
	latest, err := decodeViz(m.db.Collection(colVizs).FindOne(ctx, filter))
	if err != nil || version == 0 || version == latest.Version {
		return latest, err
	}
	if version < 1 || version > latest.Version {
		return canvas.Viz{}, ErrNotFound
	}
	filter = append(filter, bson.E{Key: "version", Value: version})
	viz, err := decodeViz(m.db.Collection(colVizVers).FindOne(ctx, filter))
	if !errors.Is(err, ErrNotFound) {
		return viz, err
	}
	legacy, err := vizVersionsFromEvents(ctx, m, latest)
	if err != nil {
		return canvas.Viz{}, err
	}
	if viz, ok := legacy[version]; ok {
		return viz, nil
	}
	return canvas.Viz{}, ErrNotFound
}

func (m *Mongo) ListVizVersions(ctx context.Context, sessionID, vizID string) ([]int, error) {
	latest, err := m.GetVizVersion(ctx, sessionID, vizID, 0)
	if err != nil {
		return nil, err
	}
	filter := bson.D{{Key: "session_id", Value: sessionID}, {Key: "id", Value: vizID},
		{Key: "version", Value: bson.D{{Key: "$lt", Value: latest.Version}}}}
	opts := options.Find().SetProjection(bson.D{{Key: "version", Value: 1}, {Key: "_id", Value: 0}})
	cur, err := m.db.Collection(colVizVers).Find(ctx, filter, opts)
	if err != nil {
		return nil, fmt.Errorf("store list viz versions: %w", err)
	}
	var docs []struct {
		Version int `bson:"version"`
	}
	if err := cur.All(ctx, &docs); err != nil {
		return nil, fmt.Errorf("store decode viz versions: %w", err)
	}
	versions := make([]int, 0, len(docs)+1)
	for _, doc := range docs {
		versions = append(versions, doc.Version)
	}
	return listVizVersionNumbers(ctx, m, latest, versions)
}

func decodeViz(result *mongo.SingleResult) (canvas.Viz, error) {
	var doc mongoViz
	if err := result.Decode(&doc); err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return canvas.Viz{}, ErrNotFound
		}
		return canvas.Viz{}, fmt.Errorf("store decode viz: %w", err)
	}
	return doc.visualization(), nil
}

func (doc mongoViz) visualization() canvas.Viz {
	sources := doc.Sources
	if sources == nil {
		sources = []canvas.Source{}
	}
	var optsRaw json.RawMessage
	if doc.OptionsJSON != "" {
		optsRaw = json.RawMessage(doc.OptionsJSON)
	}
	return canvas.Viz{
		ID: doc.ID, SessionID: doc.SessionID, TopicID: doc.TopicID, Kind: doc.Kind,
		Title: doc.Title, Subtitle: doc.Subtitle, Version: doc.Version, Sources: sources,
		Options: optsRaw, Data: json.RawMessage(doc.DataJSON), Removed: doc.Removed, Position: doc.Position,
		Status: doc.Status, PendingAssetID: doc.PendingAssetID, StatusDetail: doc.StatusInfo,
		CreatedSeq: doc.CreatedSeq, UpdatedSeq: doc.UpdatedSeq, CreatedAt: doc.CreatedAt.UTC(), UpdatedAt: doc.UpdatedAt.UTC(),
	}
}

func (m *Mongo) ListViz(ctx context.Context, sessionID string, includeRemoved bool) ([]canvas.Viz, error) {
	filter := bson.D{{Key: "session_id", Value: sessionID}}
	if !includeRemoved {
		filter = append(filter, bson.E{Key: "removed", Value: false})
	}
	opts := options.Find().SetSort(bson.D{{Key: "position", Value: 1}, {Key: "created_at", Value: 1}, {Key: "id", Value: 1}})
	cur, err := m.db.Collection(colVizs).Find(ctx, filter, opts)
	if err != nil {
		return nil, fmt.Errorf("store list viz: %w", err)
	}
	defer cur.Close(ctx)

	out := make([]canvas.Viz, 0)
	for cur.Next(ctx) {
		var doc mongoViz
		if err := cur.Decode(&doc); err != nil {
			return nil, fmt.Errorf("store decode viz: %w", err)
		}
		out = append(out, doc.visualization())
	}
	if err := cur.Err(); err != nil {
		return nil, fmt.Errorf("store list viz cursor: %w", err)
	}
	return out, nil
}

type mongoLayout struct {
	SessionID  string                `bson:"session_id"`
	Version    int                   `bson:"version"`
	Placements []canvas.VizPlacement `bson:"placements"`
	UpdatedAt  *time.Time            `bson:"updated_at,omitempty"`
}

func (m *Mongo) GetLayout(ctx context.Context, sessionID string) (*canvas.CanvasLayout, error) {
	var doc mongoLayout
	err := m.db.Collection(colLayouts).FindOne(ctx, bson.D{{Key: "session_id", Value: sessionID}}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return &canvas.CanvasLayout{Version: 0, Placements: []canvas.VizPlacement{}}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store get layout: %w", err)
	}
	placements := doc.Placements
	if placements == nil {
		placements = []canvas.VizPlacement{}
	}
	return &canvas.CanvasLayout{
		Version:    doc.Version,
		Placements: placements,
		UpdatedAt:  doc.UpdatedAt,
	}, nil
}

func (m *Mongo) PutLayout(ctx context.Context, sessionID string, l *canvas.CanvasLayout) error {
	cp := cloneLayout(*l)
	var ut *time.Time
	if cp.UpdatedAt != nil {
		t := cp.UpdatedAt.UTC().Truncate(time.Millisecond)
		ut = &t
	}
	doc := mongoLayout{
		SessionID:  sessionID,
		Version:    cp.Version,
		Placements: cp.Placements,
		UpdatedAt:  ut,
	}
	_, err := m.db.Collection(colLayouts).UpdateOne(
		ctx,
		bson.D{{Key: "session_id", Value: sessionID}},
		bson.D{{Key: "$set", Value: doc}},
		options.UpdateOne().SetUpsert(true),
	)
	if err != nil {
		return fmt.Errorf("store put layout: %w", err)
	}
	return nil
}

func (m *Mongo) AppendSegment(ctx context.Context, seg *canvas.TranscriptSegment) error {
	if _, err := m.db.Collection(colSegments).InsertOne(ctx, seg); err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return ErrAlreadyExists
		}
		return fmt.Errorf("store append segment: %w", err)
	}
	return nil
}

func (m *Mongo) ListSegments(ctx context.Context, sessionID string, sinceSeq int64) ([]canvas.TranscriptSegment, error) {
	filter := bson.D{{Key: "session_id", Value: sessionID}}
	if sinceSeq > 0 {
		filter = append(filter, bson.E{Key: "seq", Value: bson.D{{Key: "$gt", Value: sinceSeq}}})
	}
	opts := options.Find().SetSort(bson.D{{Key: "seq", Value: 1}, {Key: "start_ms", Value: 1}})
	cur, err := m.db.Collection(colSegments).Find(ctx, filter, opts)
	if err != nil {
		return nil, fmt.Errorf("store list segments: %w", err)
	}
	defer cur.Close(ctx)

	out := make([]canvas.TranscriptSegment, 0)
	for cur.Next(ctx) {
		var seg canvas.TranscriptSegment
		if err := cur.Decode(&seg); err != nil {
			return nil, fmt.Errorf("store decode segment: %w", err)
		}
		out = append(out, seg)
	}
	if err := cur.Err(); err != nil {
		return nil, fmt.Errorf("store list segments cursor: %w", err)
	}
	return out, nil
}

func (m *Mongo) PutAsset(ctx context.Context, a *canvas.Asset) error {
	cp := cloneAsset(*a)
	cp.CreatedAt = cp.CreatedAt.UTC().Truncate(time.Millisecond)
	if !cp.UpdatedAt.IsZero() {
		cp.UpdatedAt = cp.UpdatedAt.UTC().Truncate(time.Millisecond)
	}
	filter := bson.D{{Key: "session_id", Value: cp.SessionID}, {Key: "id", Value: cp.ID}}
	_, err := m.db.Collection(colAssets).UpdateOne(ctx, filter, bson.D{{Key: "$set", Value: cp}}, options.UpdateOne().SetUpsert(true))
	if err != nil {
		return fmt.Errorf("store put asset: %w", err)
	}
	return nil
}

func (m *Mongo) GetAsset(ctx context.Context, sessionID, assetID string) (*canvas.Asset, error) {
	var a canvas.Asset
	err := m.db.Collection(colAssets).FindOne(ctx, bson.D{{Key: "session_id", Value: sessionID}, {Key: "id", Value: assetID}}).Decode(&a)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store get asset: %w", err)
	}
	return &a, nil
}

func (m *Mongo) ListAssets(ctx context.Context, sessionID, origin string, limit int, cursor string) ([]canvas.Asset, string, error) {
	if limit <= 0 {
		limit = 50
	}
	filter := bson.D{{Key: "session_id", Value: sessionID}}
	if origin != "" {
		filter = append(filter, bson.E{Key: "origin", Value: origin})
	}
	if cursor != "" {
		ts, id, err := decodeCursor(cursor)
		if err != nil {
			return nil, "", err
		}
		filter = append(filter, bson.E{Key: "$or", Value: bson.A{
			bson.D{{Key: "created_at", Value: bson.D{{Key: "$lt", Value: ts}}}},
			bson.D{{Key: "created_at", Value: ts}, {Key: "id", Value: bson.D{{Key: "$lt", Value: id}}}},
		}})
	}

	opts := options.Find().
		SetSort(bson.D{{Key: "created_at", Value: -1}, {Key: "id", Value: -1}}).
		SetLimit(int64(limit + 1))

	cur, err := m.db.Collection(colAssets).Find(ctx, filter, opts)
	if err != nil {
		return nil, "", fmt.Errorf("store list assets: %w", err)
	}
	defer cur.Close(ctx)

	out := make([]canvas.Asset, 0)
	for cur.Next(ctx) {
		var a canvas.Asset
		if err := cur.Decode(&a); err != nil {
			return nil, "", fmt.Errorf("store decode asset: %w", err)
		}
		out = append(out, a)
	}
	if err := cur.Err(); err != nil {
		return nil, "", fmt.Errorf("store list assets cursor: %w", err)
	}

	var nextCursor string
	if len(out) > limit {
		out = out[:limit]
		last := out[len(out)-1]
		nextCursor = encodeCursor(last.CreatedAt, last.ID)
	}
	return out, nextCursor, nil
}

func (m *Mongo) DeleteAsset(ctx context.Context, sessionID, assetID string) error {
	res, err := m.db.Collection(colAssets).DeleteOne(ctx, bson.D{{Key: "session_id", Value: sessionID}, {Key: "id", Value: assetID}})
	if err != nil {
		return fmt.Errorf("store delete asset: %w", err)
	}
	if res.DeletedCount == 0 {
		return ErrNotFound
	}
	return nil
}

func (m *Mongo) NextSeq(ctx context.Context, sessionID string) (int64, error) {
	var res struct {
		Seq int64 `bson:"seq"`
	}
	opts := options.FindOneAndUpdate().
		SetReturnDocument(options.After).
		SetProjection(bson.D{{Key: "seq", Value: 1}})
	err := m.db.Collection(colSessions).FindOneAndUpdate(
		ctx,
		bson.D{{Key: "id", Value: sessionID}},
		bson.D{{Key: "$inc", Value: bson.D{{Key: "seq", Value: 1}}}},
		opts,
	).Decode(&res)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("store next seq: %w", err)
	}
	return res.Seq, nil
}

type mongoEvent struct {
	Type        string    `bson:"type"`
	SessionID   string    `bson:"session_id"`
	Seq         int64     `bson:"seq"`
	At          time.Time `bson:"at"`
	PayloadJSON string    `bson:"payload_json,omitempty"`
}

func (m *Mongo) AppendEvent(ctx context.Context, ev canvas.Event) error {
	doc := mongoEvent{
		Type:        ev.Type,
		SessionID:   ev.SessionID,
		Seq:         ev.Seq,
		At:          ev.At.UTC().Truncate(time.Millisecond),
		PayloadJSON: string(ev.Payload),
	}
	if _, err := m.db.Collection(colEvents).InsertOne(ctx, doc); err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return ErrConflict
		}
		return fmt.Errorf("store append event: %w", err)
	}
	return nil
}

func (m *Mongo) EventsAfter(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]canvas.Event, error) {
	filter := bson.D{
		{Key: "session_id", Value: sessionID},
		{Key: "seq", Value: bson.D{{Key: "$gt", Value: afterSeq}}},
	}
	opts := options.Find().SetSort(bson.D{{Key: "seq", Value: 1}})
	if limit > 0 {
		opts.SetLimit(int64(limit))
	}
	cur, err := m.db.Collection(colEvents).Find(ctx, filter, opts)
	if err != nil {
		return nil, fmt.Errorf("store events after: %w", err)
	}
	defer cur.Close(ctx)

	out := make([]canvas.Event, 0)
	for cur.Next(ctx) {
		var doc mongoEvent
		if err := cur.Decode(&doc); err != nil {
			return nil, fmt.Errorf("store decode event: %w", err)
		}
		var payload json.RawMessage
		if doc.PayloadJSON != "" {
			payload = json.RawMessage(doc.PayloadJSON)
		}
		out = append(out, canvas.Event{
			Type:      doc.Type,
			SessionID: doc.SessionID,
			Seq:       doc.Seq,
			At:        doc.At.UTC(),
			Payload:   payload,
		})
	}
	if err := cur.Err(); err != nil {
		return nil, fmt.Errorf("store events after cursor: %w", err)
	}
	return out, nil
}
