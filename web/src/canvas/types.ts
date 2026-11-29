import type { InfographicData, VizStatus } from '../ws/protocol'

export type PageStyle = 'standard' | 'editorial'

type CanvasPicture = {
  title: string
  width: number
  height: number
} & (
  | { kind: 'svg'; url: string }
  | { kind: 'infographic'; data?: InfographicData; status?: VizStatus; statusDetail?: string }
)

/** One visualization placed on the canvas. Positions and sizes are world px. */
export type CanvasItem = CanvasPicture & {
  /** The viz id the server assigned (`v_` + short id). Stable for its life. */
  id: string
  /**
   * When the server created the viz (`created_at`, ms since the epoch). The
   * overview's grid orders by this rather than by array position, so a viz
   * keeps its slide number however the array is reshuffled.
   */
  createdAt: number
  pageStyle: PageStyle
  x: number
  y: number
}

/**
 * A visualization that has been announced (`status: "generating"`, no picture
 * yet). Rendered as a compact stacked pill on the canvas rather than a full
 * card, so it never takes a slot in the main strip or steals camera focus.
 */
export type CanvasPreview = {
  id: string
  kind: 'svg' | 'infographic'
  title: string
  statusDetail?: string
  /** Arrival order among previews: drives alternating tint and initial verb. */
  order: number
}

export type { CanvasPicture }
