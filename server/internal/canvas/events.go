package canvas

import (
	"encoding/json"
	"time"
)

// ServerEvent type constants matching ServerEvent in api/openapi.yaml.
const (
	EventCanvasSnapshot = "canvas.snapshot"
	EventTranscript     = "transcript"
	EventReplayStatus   = "transcript.replay.status"
	EventTopicSet       = "topic.set"
	EventTopicUpdated   = "topic.updated"
	EventVizCreated     = "viz.created"
	EventPageTitle      = "page.title"
	EventVizUpdated     = "viz.updated"
	EventVizReplaced    = "viz.replaced"
	EventVizRemoved     = "viz.removed"
	EventVizFocus       = "viz.focus"
	EventLayoutUpdated  = "layout.updated"
	EventAssetCreated   = "asset.created"
	EventAssetDeleted   = "asset.deleted"
	EventAgentStatus    = "agent.status"
	EventAgentSay       = "agent.say"
	EventDocument       = "document.updated"
	EventError          = "error"
	EventPong           = "pong"
)

// ClientMessage type constants matching ClientMessage in api/openapi.yaml.
const (
	MsgAudioStart      = "audio.start"
	MsgAudioStop       = "audio.stop"
	MsgReplayStart     = "transcript.replay.start"
	MsgReplayStop      = "transcript.replay.stop"
	MsgUserFocus       = "user.focus"
	MsgLayoutUpdate    = "layout.update"
	MsgSnapshotRequest = "snapshot.request"
	MsgPing            = "ping"
)

// Event is the WebSocket ServerEvent envelope matching EventEnvelope in api/openapi.yaml.
type Event struct {
	Type      string          `json:"type" bson:"type"`
	SessionID string          `json:"session_id" bson:"session_id"`
	Seq       int64           `json:"seq" bson:"seq"`
	At        time.Time       `json:"at" bson:"at"`
	Payload   json.RawMessage `json:"payload,omitempty" bson:"-"`
	// Ephemeral events (partial transcripts) are broadcast live only: not
	// stored, not replayed, and they reuse the latest seq instead of advancing it.
	Ephemeral bool `json:"ephemeral,omitempty" bson:"-"`
}

// ClientMessage is a parsed WebSocket message from client to server.
type ClientMessage struct {
	Type       string  `json:"type"`
	SampleRate int     `json:"sample_rate,omitempty"`
	Encoding   string  `json:"encoding,omitempty"`
	Channels   int     `json:"channels,omitempty"`
	Language   string  `json:"language,omitempty"`
	MicID      string  `json:"mic_id,omitempty"` // audio.start: stable per mic, lets a reconnect take over its own stream
	Script     string  `json:"script,omitempty"` // transcript.replay.start
	VizID      *string `json:"viz_id,omitempty"`
}

// ServerEvent payload types matching api/openapi.yaml.

type ReplayStatusPayload struct {
	State     string `json:"state"`
	Completed int    `json:"completed"`
	Total     int    `json:"total"`
}

type TopicSetPayload struct {
	Topic           Topic   `json:"topic"`
	PreviousTopicID *string `json:"previous_topic_id"`
}

type TopicUpdatedPayload struct {
	Topic Topic `json:"topic"`
}

type VizCreatedPayload struct {
	Viz       Viz     `json:"viz"`
	NearVizID *string `json:"near_viz_id,omitempty"`
}

type PageTitlePayload struct {
	VizID    string `json:"viz_id"`
	TopicID  string `json:"topic_id"`
	Title    string `json:"title"`
	Subtitle string `json:"subtitle,omitempty"`
}

type LayoutUpdatedPayload struct {
	Version       int            `json:"version"`
	Placements    []VizPlacement `json:"placements"`
	RemovedVizIDs []string       `json:"removed_viz_ids"`
	Reason        string         `json:"reason"`
	ClientID      *string        `json:"client_id"`
}

type VizUpdatedPayload struct {
	Viz Viz `json:"viz"`
}

type VizReplacedPayload struct {
	Viz          Viz    `json:"viz"`
	PreviousKind string `json:"previous_kind"`
}

type VizRemovedPayload struct {
	VizID  string `json:"viz_id"`
	Reason string `json:"reason,omitempty"`
}

type VizFocusPayload struct {
	VizID     string   `json:"viz_id"`
	Highlight []string `json:"highlight,omitempty"`
}

type AssetCreatedPayload struct {
	Asset Asset `json:"asset"`
}

type AssetDeletedPayload struct {
	AssetID string `json:"asset_id"`
}

type AgentStatusPayload struct {
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

type AgentSayPayload struct {
	Text     string `json:"text"`
	AudioURL string `json:"audio_url,omitempty"`
}

// DocumentPayload is the payload of document.updated: sent when a document is
// added (status reading) and again when the agent has read it (ready/failed).
type DocumentPayload struct {
	Document Document `json:"document"`
}

type ErrorPayload struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable,omitempty"`
}
