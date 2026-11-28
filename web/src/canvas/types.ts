import type { InfographicData, VizStatus } from '../ws/protocol'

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
  x: number
  y: number
}

export type { CanvasPicture }
