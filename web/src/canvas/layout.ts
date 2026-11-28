import type { VizPlacement } from '../ws/protocol'
import type { CanvasItem } from './types'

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
