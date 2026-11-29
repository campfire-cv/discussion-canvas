import type { VizPlacement } from '../ws/protocol'
import type { CanvasItem } from './types'
import type { WorldRect } from './viewport'

/**
 * Auto-placement: where a newly arrived SVG goes before anyone drags it.
 *
 * Per CLAUDE.md the FE owns layout — `viz.created` carries no position, so the
 * client picks one and reports it back with `layout.update { reason: "auto" }`.
 * This is that choice: a row running right, every item centred on the world
 * x-axis. The camera then flies along it (see `flight.ts`), so the canvas reads
 * as one long strip you travel down rather than a pile.
 *
 * A viz that already has a spot does not come back through here: `atoms.ts`
 * remembers where it was (`vizSpotsAtom`) and puts it back.
 */

/** World px between an item and the next one along. */
const GAP = 160

/** Nominal world dimensions of the stacked preview pills (matches `.canvas-previews`). */
export const PREVIEW_WIDTH = 300
const PREVIEW_PILL_HEIGHT = 38
const PREVIEW_STACK_GAP = 36
const PREVIEW_CAPTION_HEIGHT = 20
const PREVIEW_OFFSET_X = 48
const PREVIEW_OFFSET_Y = 24

/**
 * Where the preview stack sits in world coordinates, and the box it occupies.
 *
 * - Empty canvas (`items.length === 0`): centred horizontally around x = 0 and
 *   anchored slightly above y = 0 so 1–3 stacked pills straddle the centre
 *   without shifting earlier pills as new ones arrive underneath.
 * - Otherwise: to the right of the currently focused viz (falling back to the
 *   newest viz if focus is unset).
 */
export function previewStackRect(
  items: readonly CanvasItem[],
  focusedId: string | null,
  previewCount: number,
): WorldRect {
  const count = Math.max(1, previewCount)
  const height =
    count * PREVIEW_PILL_HEIGHT +
    (count - 1) * PREVIEW_STACK_GAP +
    PREVIEW_CAPTION_HEIGHT

  if (items.length === 0) {
    return {
      x: -PREVIEW_WIDTH / 2,
      y: -72,
      width: PREVIEW_WIDTH,
      height,
    }
  }

  const anchor =
    (focusedId ? items.find((item) => item.id === focusedId) : undefined) ??
    items.reduce((best, item) => (item.createdAt >= best.createdAt ? item : best))

  return {
    x: anchor.x + anchor.width + PREVIEW_OFFSET_X,
    y: anchor.y + PREVIEW_OFFSET_Y,
    width: PREVIEW_WIDTH,
    height,
  }
}

/**
 * Puts a new item past the right edge of everything already placed.
 *
 * It takes the whole canvas, not "the last item", because array order is
 * z-order (`itemsAtom`): dragging a page raises it to the end of the array
 * without moving it along the row, and placing after *that* dropped the new
 * page on top of a page already there.
 */
export function placeRightOf(
  items: readonly CanvasItem[],
  size: { width: number; height: number },
): { x: number; y: number } {
  let right: number | null = null
  for (const item of items) {
    const edge = item.x + item.width
    if (right === null || edge > right) right = edge
  }
  return {
    x: right === null ? 0 : right + GAP,
    // Centred on y = 0, so tall and wide SVGs still share one eye line.
    y: -size.height / 2,
  }
}

/**
 * Puts an item back where a stored placement says it was, at the size it is
 * *now*.
 *
 * The placement's `y` is a top edge, recorded against whatever the item's
 * height was when some client last reported it — and a page's height is not
 * stable: an infographic grows as its illustrations land, and the last growth
 * before a tab closed may never have been reported at all. Restoring that top
 * edge against a new height therefore drops the page off the eye line, which is
 * how a canvas reopened from the rail ended up with some pages hanging from a
 * shared top edge while the ones arriving live centred on y = 0.
 *
 * So the placement is read as the centre it described (`y + h / 2`) and the
 * item re-hung from that centre. A page left on the shared eye line comes back
 * on it however much it has grown, and a page someone dragged comes back where
 * they put it — the same rule `vizSpotsAtom` uses for a page that drops off the
 * canvas for a frame.
 *
 * A placement without a usable height (nothing the server accepts, but the
 * canvas does not need to care) is taken at its word.
 */
export function restoreSpot(
  placement: { x: number; y: number; h?: number },
  size: { height: number },
): { x: number; y: number } {
  const h = placement.h
  if (!h || h <= 0) return { x: placement.x, y: placement.y }
  return { x: placement.x, y: placement.y + h / 2 - size.height / 2 }
}

/**
 * Shifts every item to the right of a resized item's previous right edge by
 * `dx`, so a card growing (or shrinking) in place keeps the same gap to its
 * neighbours instead of colliding with them.
 *
 * The resized item keeps its own left edge (`x`), and anything to its left or
 * stacked directly above/below it stays put.
 */
export function shiftRightOf(
  items: readonly CanvasItem[],
  resizedId: string,
  oldRightEdge: number,
  dx: number,
): CanvasItem[] {
  if (dx === 0) return items.slice()
  return items.map((item) =>
    item.id !== resizedId && item.x >= oldRightEdge - 0.5
      ? { ...item, x: item.x + dx }
      : item,
  )
}

/**
 * The canvas as the server stores it: one placement per item.
 *
 * The whole canvas every time, not just what moved. Every field here is derived
 * from `itemsAtom` — `z` is the array index — so moving one page renumbers
 * others, and sending the lot is both simpler and smaller than working out
 * which of them the server still agrees with. It upserts by `viz_id`.
 *
 * `collapsed` is always false: nothing collapses a page yet.
 */
export function placementsOf(items: readonly CanvasItem[]): VizPlacement[] {
  return items.map((item, z) => ({
    viz_id: item.id,
    x: item.x,
    y: item.y,
    w: item.width,
    h: item.height,
    z,
    collapsed: false,
  }))
}
