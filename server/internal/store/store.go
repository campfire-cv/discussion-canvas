// Package store persists sessions, topics, visualizations, transcript segments,
// asset metadata, and ordered events.
package store

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
)

var (
	ErrNotFound      = errors.New("store: not found")
	ErrAlreadyExists = errors.New("store: already exists")
	ErrConflict      = errors.New("store: version conflict")
	ErrInvalidCursor = errors.New("store: invalid cursor")
)

// Store is the persistence contract for Discussion Canvas.
type Store interface {
	CreateSession(ctx context.Context, s *canvas.Session) error
	GetSession(ctx context.Context, id string) (*canvas.Session, error)
	ListSessions(ctx context.Context, limit int, cursor string) ([]canvas.Session, string, error)
	UpdateSession(ctx context.Context, s *canvas.Session) error
	DeleteSession(ctx context.Context, id string) error

	UpsertTopic(ctx context.Context, t *canvas.Topic) error
	ListTopics(ctx context.Context, sessionID string) ([]canvas.Topic, error)

	UpsertViz(ctx context.Context, v *canvas.Viz) error
	ListViz(ctx context.Context, sessionID string, includeRemoved bool) ([]canvas.Viz, error)

	AppendSegment(ctx context.Context, seg *canvas.TranscriptSegment) error
	ListSegments(ctx context.Context, sessionID string, sinceSeq int64) ([]canvas.TranscriptSegment, error)

	PutAsset(ctx context.Context, a *canvas.Asset) error
	GetAsset(ctx context.Context, sessionID, assetID string) (*canvas.Asset, error)
	ListAssets(ctx context.Context, sessionID, origin string, limit int, cursor string) ([]canvas.Asset, string, error)
	DeleteAsset(ctx context.Context, sessionID, assetID string) error

	NextSeq(ctx context.Context, sessionID string) (int64, error)
	AppendEvent(ctx context.Context, ev canvas.Event) error
	EventsAfter(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]canvas.Event, error)
}

func encodeCursor(ts time.Time, id string) string {
	raw := ts.UTC().Truncate(time.Millisecond).Format(time.RFC3339Nano) + "|" + id
	return base64.URLEncoding.EncodeToString([]byte(raw))
}

func decodeCursor(cursor string) (time.Time, string, error) {
	b, err := base64.URLEncoding.DecodeString(cursor)
	if err != nil {
		return time.Time{}, "", fmt.Errorf("%w: %v", ErrInvalidCursor, err)
	}
	tsStr, id, ok := strings.Cut(string(b), "|")
	if !ok || id == "" {
		return time.Time{}, "", ErrInvalidCursor
	}
	ts, err := time.Parse(time.RFC3339Nano, tsStr)
	if err != nil {
		return time.Time{}, "", fmt.Errorf("%w: %v", ErrInvalidCursor, err)
	}
	return ts.UTC(), id, nil
}
