// Package canvas defines the canonical session, topic, visualization, asset,
// transcript, and WebSocket event types matching api/openapi.yaml.
package canvas

import (
	"encoding/json"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/research"
)

// Session statuses matching SessionStatus in api/openapi.yaml.
const (
	SessionIdle      = "idle"
	SessionListening = "listening"
	SessionEnded     = "ended"
)

// Topic statuses matching Topic.status in api/openapi.yaml.
const (
	TopicActive    = "active"
	TopicDiscussed = "discussed"
)

// Agent statuses matching AgentStatus in api/openapi.yaml.
const (
	AgentIdle        = "idle"
	AgentListening   = "listening"
	AgentThinking    = "thinking"
	AgentResearching = "researching"
	AgentVisualizing = "visualizing"
)

// Asset origins matching AssetOrigin in api/openapi.yaml.
const (
	AssetOriginUpload = "upload"
	AssetOriginAgent  = "agent"
	// AssetOriginDocument marks an image taken from a document dropped on the canvas.
	AssetOriginDocument = "document"
)

// Visualization kinds matching VizKind in api/openapi.yaml.
const (
	KindBar             = "bar"
	KindComparisonTable = "comparison_table"
	KindCards           = "cards"
	KindTimeline        = "timeline"
	KindTree            = "tree"
	KindNetwork         = "network"
	KindMap             = "map"
	KindScatter         = "scatter"
	KindSVG             = "svg"
	KindHTML            = "html"
	KindInfographic     = "infographic"
)

// Viz statuses matching VizStatus in api/openapi.yaml.
const (
	VizReady      = "ready"
	VizGenerating = "generating"
	VizFailed     = "failed"
)

// Pending reports whether a background job is still producing this viz's content.
func (v Viz) Pending() bool { return v.Status == VizGenerating }

// Layout change reasons matching LayoutChangeReason in api/openapi.yaml.
const (
	LayoutAuto = "auto"
	LayoutUser = "user"
)

// SessionContext is optional seed or mid-discussion context.
type SessionContext struct {
	Text string   `json:"text,omitempty" bson:"text,omitempty"`
	URLs []string `json:"urls,omitempty" bson:"urls,omitempty"`
}

// ContextEntry is a timestamped SessionContext recorded on a Session. An
// entry made by a document upload carries Document; its Text is the agent's
// summary of the document once it has been read.
type ContextEntry struct {
	Text     string       `json:"text,omitempty" bson:"text,omitempty"`
	URLs     []string     `json:"urls,omitempty" bson:"urls,omitempty"`
	AddedAt  time.Time    `json:"added_at" bson:"added_at"`
	Document *DocumentRef `json:"document,omitempty" bson:"document,omitempty"`
}

// Document statuses matching DocumentStatus in api/openapi.yaml.
const (
	DocumentReading = "reading"
	DocumentReady   = "ready"
	DocumentFailed  = "failed"
)

// DocumentRef describes a file the user dropped onto the canvas. The bytes are
// not kept: the agent reads them once, and the summary stays on the session.
type DocumentRef struct {
	ID           string `json:"id" bson:"id"`
	Name         string `json:"name" bson:"name"`
	MimeType     string `json:"mime_type" bson:"mime_type"`
	SizeBytes    int64  `json:"size_bytes" bson:"size_bytes"`
	Note         string `json:"note,omitempty" bson:"note,omitempty"`
	Status       string `json:"status" bson:"status"`
	StatusDetail string `json:"status_detail,omitempty" bson:"status_detail,omitempty"`
	// Images are the pictures found in the document, saved as session assets
	// (origin document) before the agent read it, in document order.
	Images []DocumentImage `json:"images,omitempty" bson:"images,omitempty"`
}

// DocumentImage is one picture from a document, stored as a session asset.
type DocumentImage struct {
	AssetID     string `json:"asset_id" bson:"asset_id"`
	ContentURL  string `json:"content_url" bson:"content_url"`
	ContentType string `json:"content_type" bson:"content_type"`
	Width       int    `json:"width,omitempty" bson:"width,omitempty"`
	Height      int    `json:"height,omitempty" bson:"height,omitempty"`
	// Label says where it came from, e.g. "image 2 in the PDF" or "word/media/image1.png".
	Label string `json:"label,omitempty" bson:"label,omitempty"`
}

// Document matches Document in api/openapi.yaml: a document upload's ref with
// its summary and when it was added.
type Document struct {
	DocumentRef
	Summary string    `json:"summary,omitempty"`
	AddedAt time.Time `json:"added_at"`
}

// AsDocument returns the entry as a Document, if it is one.
func (c ContextEntry) AsDocument() (Document, bool) {
	if c.Document == nil {
		return Document{}, false
	}
	return Document{DocumentRef: *c.Document, Summary: c.Text, AddedAt: c.AddedAt}, true
}

// SessionSummary matches SessionSummary in api/openapi.yaml.
type SessionSummary struct {
	ID         string    `json:"id" bson:"id"`
	Title      string    `json:"title" bson:"title"`
	Status     string    `json:"status" bson:"status"`
	CreatedAt  time.Time `json:"created_at" bson:"created_at"`
	UpdatedAt  time.Time `json:"updated_at" bson:"updated_at"`
	TopicCount int       `json:"topic_count" bson:"topic_count"`
	VizCount   int       `json:"viz_count" bson:"viz_count"`
}

// Session matches Session in api/openapi.yaml.
type Session struct {
	ID         string         `json:"id" bson:"id"`
	Title      string         `json:"title" bson:"title"`
	Status     string         `json:"status" bson:"status"`
	CreatedAt  time.Time      `json:"created_at" bson:"created_at"`
	UpdatedAt  time.Time      `json:"updated_at" bson:"updated_at"`
	TopicCount int            `json:"topic_count" bson:"topic_count"`
	VizCount   int            `json:"viz_count" bson:"viz_count"`
	Context    []ContextEntry `json:"context" bson:"context"`
	WSURL      string         `json:"ws_url" bson:"ws_url"`
	Seq        int64          `json:"-" bson:"seq"`
	// OwnerHash is the SHA-256 of the secret held by the session's creator. It
	// is never serialized to clients.
	OwnerHash string `json:"-" bson:"owner_hash,omitempty"`
}

// Summary returns the SessionSummary projection.
func (s Session) Summary() SessionSummary {
	return SessionSummary{
		ID:         s.ID,
		Title:      s.Title,
		Status:     s.Status,
		CreatedAt:  s.CreatedAt,
		UpdatedAt:  s.UpdatedAt,
		TopicCount: s.TopicCount,
		VizCount:   s.VizCount,
	}
}

// Topic matches Topic in api/openapi.yaml (with Research kept for persistence & TopicDetail).
type Topic struct {
	ID              string             `json:"id" bson:"id"`
	SessionID       string             `json:"-" bson:"session_id"`
	Title           string             `json:"title" bson:"title"`
	Summary         string             `json:"summary" bson:"summary"`
	ParentID        *string            `json:"parent_id,omitempty" bson:"parent_id,omitempty"`
	Status          string             `json:"status" bson:"status"`
	VizIDs          []string           `json:"viz_ids" bson:"viz_ids"`
	SourceCount     int                `json:"source_count,omitempty" bson:"source_count"`
	CreatedAt       time.Time          `json:"created_at" bson:"created_at"`
	LastDiscussedAt *time.Time         `json:"last_discussed_at,omitempty" bson:"last_discussed_at,omitempty"`
	Research        []research.Finding `json:"-" bson:"research"`
}

// TopicDetail matches TopicDetail in api/openapi.yaml.
type TopicDetail struct {
	Topic
	Research []research.Finding `json:"research"`
}

// Source matches Source in api/openapi.yaml.
type Source struct {
	URL   string `json:"url" bson:"url"`
	Title string `json:"title,omitempty" bson:"title,omitempty"`
}

// Viz matches Visualization in api/openapi.yaml.
type Viz struct {
	ID        string          `json:"id" bson:"id"`
	SessionID string          `json:"-" bson:"session_id"`
	TopicID   string          `json:"topic_id" bson:"topic_id"`
	Kind      string          `json:"kind" bson:"kind"`
	Title     string          `json:"title" bson:"title"`
	Subtitle  string          `json:"subtitle,omitempty" bson:"subtitle,omitempty"`
	Version   int             `json:"version" bson:"version"`
	Sources   []Source        `json:"sources" bson:"sources"`
	Options   json.RawMessage `json:"options,omitempty" bson:"-"`
	Data      json.RawMessage `json:"data" bson:"-"`
	Removed   bool            `json:"removed,omitempty" bson:"removed"`
	// Status is VizGenerating while a background generate_svg job is drawing this viz
	// (Data still holds the previous picture, or {} for a new viz), VizFailed if that
	// job failed (StatusDetail says why), and empty or VizReady when Data is current.
	Status         string `json:"status,omitempty" bson:"status,omitempty"`
	PendingAssetID string `json:"pending_asset_id,omitempty" bson:"pending_asset_id,omitempty"`
	StatusDetail   string `json:"status_detail,omitempty" bson:"status_detail,omitempty"`
	Position       int    `json:"-" bson:"position"`
	// CreatedSeq / UpdatedSeq are the session event seqs of the viz's creation and its
	// latest change (update, replace, remove). Transcript segments share the same seq
	// space, so the agent's conversation timeline can show where each change happened.
	CreatedSeq int64     `json:"-" bson:"created_seq"`
	UpdatedSeq int64     `json:"-" bson:"updated_seq"`
	CreatedAt  time.Time `json:"created_at" bson:"created_at"`
	UpdatedAt  time.Time `json:"updated_at" bson:"updated_at"`
}

// Asset holds the public asset metadata and its server-side provenance.
type Asset struct {
	ID               string    `json:"id" bson:"id"`
	SessionID        string    `json:"session_id" bson:"session_id"`
	Name             string    `json:"name" bson:"name"`
	ContentType      string    `json:"content_type" bson:"content_type"`
	SizeBytes        int64     `json:"size_bytes" bson:"size_bytes"`
	Width            *float64  `json:"width,omitempty" bson:"width,omitempty"`
	Height           *float64  `json:"height,omitempty" bson:"height,omitempty"`
	SHA256           string    `json:"sha256,omitempty" bson:"sha256,omitempty"`
	Origin           string    `json:"origin" bson:"origin"`
	TopicID          *string   `json:"topic_id,omitempty" bson:"topic_id,omitempty"`
	DocumentID       string    `json:"document_id,omitempty" bson:"document_id,omitempty"` // origin document
	ContentURL       string    `json:"content_url" bson:"content_url"`
	BlobKey          string    `json:"-" bson:"blob_key,omitempty"`
	GenerationPrompt string    `json:"-" bson:"generation_prompt,omitempty"`
	CreatedAt        time.Time `json:"created_at" bson:"created_at"`
	UpdatedAt        time.Time `json:"updated_at,omitempty" bson:"updated_at,omitempty"`
}

// TranscriptSegment matches TranscriptSegment in api/openapi.yaml.
type TranscriptSegment struct {
	ID        string  `json:"id" bson:"id"`
	SessionID string  `json:"-" bson:"session_id"`
	Seq       int64   `json:"seq,omitempty" bson:"seq"`
	Speaker   *string `json:"speaker,omitempty" bson:"speaker,omitempty"`
	Text      string  `json:"text" bson:"text"`
	StartMs   int64   `json:"start_ms" bson:"start_ms"`
	EndMs     int64   `json:"end_ms" bson:"end_ms"`
	Final     bool    `json:"final" bson:"final"`
}

// VizPlacement matches VizPlacement in api/openapi.yaml.
type VizPlacement struct {
	VizID     string  `json:"viz_id" bson:"viz_id"`
	X         float64 `json:"x" bson:"x"`
	Y         float64 `json:"y" bson:"y"`
	W         float64 `json:"w" bson:"w"`
	H         float64 `json:"h" bson:"h"`
	Z         int     `json:"z" bson:"z"`
	Collapsed bool    `json:"collapsed" bson:"collapsed"`
}

// CanvasLayout matches CanvasLayout in api/openapi.yaml.
type CanvasLayout struct {
	Version    int            `json:"version" bson:"version"`
	Placements []VizPlacement `json:"placements" bson:"placements"`
	UpdatedAt  *time.Time     `json:"updated_at,omitempty" bson:"updated_at,omitempty"`
}

// LayoutUpdate matches LayoutUpdate in api/openapi.yaml.
type LayoutUpdate struct {
	Placements  []VizPlacement `json:"placements"`
	Reason      string         `json:"reason"`
	ClientID    string         `json:"client_id,omitempty"`
	BaseVersion *int           `json:"base_version,omitempty"`
}

// CanvasSnapshot matches CanvasSnapshot in api/openapi.yaml.
type CanvasSnapshot struct {
	SessionID      string       `json:"session_id"`
	Seq            int64        `json:"seq"`
	ActiveTopicID  *string      `json:"active_topic_id"`
	Topics         []Topic      `json:"topics"`
	Visualizations []Viz        `json:"visualizations"`
	Layout         CanvasLayout `json:"layout"`
	AgentFocus     *string      `json:"agent_focus"`
	UserFocus      *string      `json:"user_focus"`
	AgentStatus    string       `json:"agent_status"`
}
