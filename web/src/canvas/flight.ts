import {
  centreOf,
  viewportAt,
  type Viewport,
  type ViewSize,
} from './viewport'

/**
 * Camera travel between two viewports — the Prezi-ish move.
 *
 * Deliberately not a CSS transition: interpolating `transform` goes in a
 * straight line, and `offset-path` does not compose with the canvas's own
 * pan/zoom transform. So this tweens on `requestAnimationFrame` and hands each
 * frame back to the caller, which writes it to `viewportAtom` — React still
 * owns the DOM.
 *
 * Three things make the move feel natural rather than mechanical:
 * - It interpolates the *world point under the centre of the view*, not the
 *   raw screen offset. Interpolating the offset while the scale changes drags
 *   the centre along a strange path.
 * - Scale moves geometrically (×2 then ×2 again, not +1 then +1), which is how
 *   zoom reads to the eye.
 * - The centre swings along a shallow arc instead of a straight line.
 */

/** How long a flight takes, in ms. */
const DURATION = 950

/** Arc height as a fraction of the distance travelled. Small — a hint of a bend. */
const CURVE = 0.07

function easeInOutCubic(t: number): number {
  return t < 0.5 ? 4 * t * t * t : 1 - Math.pow(-2 * t + 2, 3) / 2
}

function prefersReducedMotion(): boolean {
  return window.matchMedia('(prefers-reduced-motion: reduce)').matches
}

/**
 * Flies from `from` to `to`, calling `onFrame` with each intermediate viewport.
 * Returns a cancel function; calling it leaves the view wherever it had got to,
 * which is what should happen when the user grabs the canvas mid-flight.
 */
export function flyTo(
  from: Viewport,
  to: Viewport,
  view: ViewSize,
  onFrame: (vp: Viewport) => void,
): () => void {
  const a = centreOf(from, view)
  const b = centreOf(to, view)

  const dx = b.x - a.x
  const dy = b.y - a.y
  const distance = Math.hypot(dx, dy)

  if (prefersReducedMotion() || (distance < 1 && from.scale === to.scale)) {
    onFrame(to)
    return () => {}
  }

  // Unit vector at right angles to the straight line, which the arc bulges along.
  const perpX = distance === 0 ? 0 : -dy / distance
  const perpY = distance === 0 ? 0 : dx / distance
  const bulge = distance * CURVE

  const start = performance.now()
  let frame = 0
  let cancelled = false

  const step = (now: number) => {
    if (cancelled) return

    const t = Math.min(1, (now - start) / DURATION)
    const e = easeInOutCubic(t)

    // sin peaks at the midpoint and is zero at both ends, so the arc starts and
    // finishes exactly on target.
    const swing = Math.sin(Math.PI * e) * bulge
    const centre = {
      x: a.x + dx * e + perpX * swing,
      y: a.y + dy * e + perpY * swing,
    }
    const scale = from.scale * Math.pow(to.scale / from.scale, e)

    onFrame(t === 1 ? to : viewportAt(centre, scale, view))

    if (t < 1) frame = requestAnimationFrame(step)
  }

  frame = requestAnimationFrame(step)

  return () => {
    cancelled = true
    cancelAnimationFrame(frame)
  }
}
