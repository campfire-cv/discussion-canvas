import type { CanvasItem } from './types'

/**
 * Auto-placement: where a newly arrived SVG goes before anyone drags it.
 *
 * Per CLAUDE.md the FE owns layout — `viz.created` carries no position, so the
 * client picks one and reports it back with `layout.update { reason: "auto" }`.
 * This is that choice: a row running right, every item centred on the world
 * x-axis. The camera then flies along it (see `flight.ts`), so the canvas reads
 * as one long strip you travel down rather than a pile.
 */

/** World px between an item and the next one along. */
const GAP = 160

export function placeRightOf(
  last: CanvasItem | undefined,
  size: { width: number; height: number },
): { x: number; y: number } {
  return {
    x: last ? last.x + last.width + GAP : 0,
    // Centred on y = 0, so tall and wide SVGs still share one eye line.
    y: -size.height / 2,
  }
}
