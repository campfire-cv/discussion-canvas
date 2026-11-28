/** One SVG placed on the canvas. Positions/sizes are world px. */
export type CanvasItem = {
  /** The viz id the server assigned (`v_` + short id). Stable for its life. */
  id: string
  /** URL of the SVG to display. Served by the backend. */
  url: string
  /** The viz title, used as the image's alt text. */
  title: string
  x: number
  y: number
  width: number
  height: number
}
