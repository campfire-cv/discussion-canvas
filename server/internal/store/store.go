// Package store persists sessions, topics, visualizations, transcript segments,
// asset metadata, and ordered events.
package store

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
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

// SessionList is one page of a session listing: newest first, by creation
// time then id.
type SessionList struct {
	// Limit is the page size; 0 means the default of 20.
	Limit int
	// Cursor continues a previous page (its `next_cursor`); "" starts at the
	// newest session.
	Cursor string
	// NonEmpty keeps only sessions with a topic or a visualization. Every load
	// of a blank canvas creates a session, so a listing meant for people wants
	// it; the filter applies before paging, so pages stay full.
	NonEmpty bool
	// OwnerHash keeps only sessions owned by this caller (Session.OwnerHash).
	// Empty applies no owner filter; API handlers always set it.
	OwnerHash string
}

// Store is the persistence contract for Discussion Canvas.
type Store interface {
	CreateSession(ctx context.Context, s *canvas.Session) error
	GetSession(ctx context.Context, id string) (*canvas.Session, error)
	ListSessions(ctx context.Context, q SessionList) ([]canvas.Session, string, error)
	UpdateSession(ctx context.Context, s *canvas.Session) error
	DeleteSession(ctx context.Context, id string) error
	// EmptySessionIDs returns the ids of sessions worth collecting: never
	// titled, no topics, no visualizations, and not updated since before.
	// Deleting them is the caller's business (it alone knows which sessions
	// are live), through DeleteSession.
	EmptySessionIDs(ctx context.Context, before time.Time, limit int) ([]string, error)

	UpsertTopic(ctx context.Context, t *canvas.Topic) error
	ListTopics(ctx context.Context, sessionID string) ([]canvas.Topic, error)

	UpsertViz(ctx context.Context, v *canvas.Viz) error
	ListViz(ctx context.Context, sessionID string, includeRemoved bool) ([]canvas.Viz, error)
	GetVizVersion(ctx context.Context, sessionID, vizID string, version int) (canvas.Viz, error)
	ListVizVersions(ctx context.Context, sessionID, vizID string) ([]int, error)

	GetLayout(ctx context.Context, sessionID string) (*canvas.CanvasLayout, error)
	PutLayout(ctx context.Context, sessionID string, l *canvas.CanvasLayout) error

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

// A version can only be edited by assigning a new version number. Removal
// changes the canvas state without changing the content of the last version.
func checkVizWrite(current, next canvas.Viz) error {
	if current.Removed && !next.Removed {
		return ErrConflict
	}
	if next.Version > current.Version {
		return nil
	}
	if next.Version < current.Version {
		return ErrConflict
	}
	if next.Removed && !current.Removed {
		current.Removed = true
		current.UpdatedAt = next.UpdatedAt
		current.UpdatedSeq = next.UpdatedSeq
	}
	if !reflect.DeepEqual(current, next) {
		return ErrConflict
	}
	return nil
}

// Older databases kept only the latest visualization document, but their
// visualization events contain the full rendered state for each edit.
func vizVersionsFromEvents(ctx context.Context, st Store, latest canvas.Viz) (map[int]canvas.Viz, error) {
	events, err := st.EventsAfter(ctx, latest.SessionID, max(0, latest.CreatedSeq-1), 0)
	if err != nil {
		return nil, err
	}
	versions := make(map[int]canvas.Viz)
	for _, event := range events {
		switch event.Type {
		case canvas.EventVizCreated, canvas.EventVizUpdated, canvas.EventVizReplaced:
			var payload struct {
				Viz canvas.Viz `json:"viz"`
			}
			if json.Unmarshal(event.Payload, &payload) != nil || payload.Viz.ID != latest.ID {
				continue
			}
			v := payload.Viz
			if v.Version >= 1 && v.Version < latest.Version {
				v.SessionID = latest.SessionID
				v.Position = latest.Position
				v.CreatedSeq, v.UpdatedSeq = latest.CreatedSeq, event.Seq
				versions[v.Version] = v
			}
		}
	}
	return versions, nil
}

func listVizVersionNumbers(ctx context.Context, st Store, latest canvas.Viz, archived []int) ([]int, error) {
	versions := append(archived, latest.Version)
	if len(versions) < latest.Version {
		legacy, err := vizVersionsFromEvents(ctx, st, latest)
		if err != nil {
			return nil, err
		}
		for version := range legacy {
			versions = append(versions, version)
		}
	}
	slices.Sort(versions)
	slices.Reverse(versions)
	return slices.Compact(versions), nil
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
