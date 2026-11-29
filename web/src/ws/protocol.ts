/**
 * The WebSocket contract, mirroring `ServerEvent` / `ClientMessage` in
 * `api/openapi.yaml` (Go: `canvas.Event`, `canvas.ClientMessage` and the
 * payload structs in `server/internal/canvas/events.go`).
 *
 * Keep this file and the Go structs in step — per CLAUDE.md they change in the
 * same commit. Only the events the canvas acts on are typed out; the rest
 * arrive as `unknown` payloads and are ignored.
 */

export type ServerEventType =
  | 'canvas.snapshot'
  | 'transcript'
  | 'transcript.replay.status'
  | 'topic.set'
  | 'topic.updated'
  | 'viz.created'
  | 'viz.updated'
  | 'viz.replaced'
  | 'viz.removed'
  | 'viz.focus'
  | 'layout.updated'
  | 'asset.created'
  | 'asset.deleted'
  | 'agent.status'
  | 'agent.say'
  | 'document.updated'
  | 'error'
  | 'pong'

/** The envelope every server event arrives in. */
export type ServerEvent = {
  type: ServerEventType | string
  session_id: string
  /**
   * Monotonic and gapless per session across persisted events. `ephemeral`
   * events reuse the latest seq, so they must not count towards gap detection.
   */
  seq: number
  at: string
  payload?: unknown
  ephemeral?: boolean
}

export type VizStatus = 'ready' | 'generating' | 'failed'

export type DocumentStatus = 'reading' | 'ready' | 'failed'

/**
 * `Document` in `api/openapi.yaml`: a file dropped on the canvas
 * (`POST /api/sessions/{id}/documents`), arriving in `document.updated`.
 */
export type CanvasDocument = {
  id: string
  name: string
  mime_type: string
  size_bytes: number
  note?: string
  status: DocumentStatus
  status_detail?: string
  /** The agent's Markdown summary; set once `status` is `ready`. */
  summary?: string
  /** Pictures found in the document, already stored as session assets. */
  images?: DocumentImage[]
  added_at: string
}

/** `DocumentImage` in `api/openapi.yaml`. */
export type DocumentImage = {
  asset_id: string
  content_url: string
  content_type: string
  width?: number
  height?: number
  label?: string
}

export type DocumentUpdatedPayload = { document: CanvasDocument }

export type Source = { url: string; title?: string }

/** `Visualization` in `api/openapi.yaml`. Data is interpreted by kind. */
export type Viz = {
  id: string
  topic_id: string
  kind: string
  title: string
  subtitle?: string
  version: number
  sources: Source[]
  data: unknown
  options?: unknown
  removed?: boolean
  /**
   * `generating` while a background `generate_svg` job is drawing: `data` is
   * `{}` for a new viz, or still the previous picture for an edit. `failed`
   * means the job gave up (`status_detail` says why).
   */
  status?: VizStatus
  status_detail?: string
  created_at: string
  updated_at: string
}

/** The `data` of a `kind: "svg"` visualization. */
export type SvgVizData = {
  asset_id?: string
  /** Where to fetch the SVG; absent while the first version is generating. */
  content_url?: string
  alt?: string
  width?: number
  height?: number
}

export type InfographicItem = {
  id: string
  label: string
  description?: string
  value?: number
  low?: number
  high?: number
  values?: InfographicSeriesValue[]
  facts?: InfographicFact[]
  lat?: number
  lon?: number
  address?: string
  date?: string
  parent_id?: string
  icon_id?: string
}

export type InfographicSeries = { id: string; label: string }
export type InfographicSeriesValue = { series: string; value?: number; low?: number; high?: number }
export type InfographicFact = { label: string; value: string }

export type InfographicData = {
  layout: 'list' | 'steps' | 'comparison' | 'quadrant' | 'funnel' | 'timeline' | 'hierarchy' | 'bar' | 'range' | 'map'
  description?: string
  route?: boolean
  unit?: string
  series?: InfographicSeries[]
  hero_icon_id?: string
  items: InfographicItem[]
  icons: InfographicIcon[]
}

export type InfographicIcon = {
  id: string
  asset_id: string
  content_url: string
  status: VizStatus
  alt?: string
  error?: string
  /** Pixel size of a ready raster drawing, used to frame it at its own aspect ratio. */
  width?: number
  height?: number
}

export type VizPlacement = {
  viz_id: string
  x: number
  y: number
  w: number
  h: number
  z: number
  collapsed: boolean
}

export type CanvasLayout = {
  version: number
  placements: VizPlacement[]
  updated_at?: string
}

/**
 * Why the layout changed. `auto` is the client placing or re-flowing viz itself
 * (a new viz, content that changed size); `user` is a drag. The agent reads
 * `user` as a signal of interest and ignores `auto`, so the distinction is not
 * cosmetic — it decides whether the report can wake a turn.
 */
export type LayoutReason = 'auto' | 'user'

export type Topic = {
  id: string
  title: string
  summary: string
  parent_id?: string
  status: 'active' | 'discussed'
  viz_ids: string[]
  source_count?: number
  created_at: string
  last_discussed_at?: string
}

/** `canvas.snapshot` — the whole canvas, sent as the first frame. */
export type CanvasSnapshot = {
  session_id: string
  seq: number
  active_topic_id: string | null
  topics: Topic[]
  visualizations: Viz[]
  layout: CanvasLayout
  agent_focus: string | null
  user_focus: string | null
  agent_status: string
}

/**
 * `TranscriptSegment` in `api/openapi.yaml`, the payload of a `transcript`
 * event. A partial arrives with `final: false` and `ephemeral: true` on the
 * envelope, one per word, and is replaced by the final with the same `id`.
 */
export type TranscriptSegment = {
  id: string
  seq?: number
  speaker?: string | null
  text: string
  start_ms: number
  end_ms: number
  final: boolean
}

export type TopicSetPayload = { topic: Topic; previous_topic_id: string | null }
export type VizCreatedPayload = { viz: Viz; near_viz_id?: string }
export type VizUpdatedPayload = { viz: Viz }
export type VizReplacedPayload = { viz: Viz; previous_kind: string }
export type VizRemovedPayload = { viz_id: string; reason?: string }
export type VizFocusPayload = { viz_id: string; highlight?: string[] }
export type LayoutUpdatedPayload = {
  version: number
  placements: VizPlacement[]
  removed_viz_ids: string[]
  reason: LayoutReason
  /** The tab that reported it, so that tab can skip its own echo. */
  client_id: string | null
}
export type ErrorPayload = { code: string; message: string; retryable?: boolean }
export type AgentStatusPayload = { status: string; detail?: string }
export type ReplayStatusPayload = { state: 'playing' | 'finished' | 'stopped'; completed: number; total: number }

/** Client → server messages. Audio frames go as binary, not as JSON. */
export type ClientMessage =
  | { type: 'audio.start'; sample_rate: number; encoding: string; channels: number; language?: string }
  | { type: 'audio.stop' }
  | { type: 'transcript.replay.start'; script: string }
  | { type: 'transcript.replay.stop' }
  | { type: 'user.focus'; viz_id: string | null }
  | {
    type: 'layout.update'
    placements: VizPlacement[]
    reason: LayoutReason
    client_id?: string
    base_version?: number
  }
  | { type: 'snapshot.request' }
  | { type: 'ping' }
