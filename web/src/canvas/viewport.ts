/**
 * Viewport maths for the infinite canvas.
 *
 * World coordinates are unbounded logical pixels. Screen coordinates are px
 * inside the canvas element. The mapping is:
 *
 *   screen = world * scale + offset
 *   world  = (screen - offset) / scale
 *
 * Nothing here touches the DOM, so it is easy to test.
 */

export type Viewport = {
  /** Screen-space x of world origin. */
  x: number
  /** Screen-space y of world origin. */
  y: number
  scale: number
}

/** Size of the canvas element in screen px. */
export type ViewSize = { width: number; height: number }

/** Anything with a position and a size in world px. */
export type WorldRect = { x: number; y: number; width: number; height: number }

export const MIN_SCALE = 0.1
export const MAX_SCALE = 8

export function clampScale(scale: number): number {
  return Math.min(MAX_SCALE, Math.max(MIN_SCALE, scale))
}

export function screenToWorld(
  vp: Viewport,
  screenX: number,
  screenY: number,
): { x: number; y: number } {
  return { x: (screenX - vp.x) / vp.scale, y: (screenY - vp.y) / vp.scale }
}

/**
 * Scale by `factor`, keeping the world point currently under
 * (`screenX`, `screenY`) pinned to that same screen position.
 */
export function zoomAt(
  vp: Viewport,
  factor: number,
  screenX: number,
  screenY: number,
): Viewport {
  const scale = clampScale(vp.scale * factor)
  if (scale === vp.scale) return vp
  const k = scale / vp.scale
  return {
    scale,
    x: screenX - (screenX - vp.x) * k,
    y: screenY - (screenY - vp.y) * k,
  }
}

export function pan(vp: Viewport, dx: number, dy: number): Viewport {
  return { ...vp, x: vp.x + dx, y: vp.y + dy }
}

/** World point at the centre of the view. */
export function centreOf(vp: Viewport, view: ViewSize): { x: number; y: number } {
  return screenToWorld(vp, view.width / 2, view.height / 2)
}

/** The viewport that puts world point `c` in the middle of the view. */
export function viewportAt(
  c: { x: number; y: number },
  scale: number,
  view: ViewSize,
): Viewport {
  return {
    scale,
    x: view.width / 2 - c.x * scale,
    y: view.height / 2 - c.y * scale,
  }
}

/** Padding left around a fitted rect, as a fraction of the view's short side. */
const FIT_PADDING_X = 0.08
const FIT_PADDING_Y = 0.104

/**
 * The viewport that centres `rect` and fits it to the view: a wide rect ends up
 * at full width, a tall one at full height, whichever runs out first, less
 * `FIT_PADDING_X` horizontally and `FIT_PADDING_Y` vertically of breathing room
 * on each side.
 */
export function fitTo(rect: WorldRect, view: ViewSize): Viewport {
  const shortSide = Math.min(view.width, view.height)
  const padX = shortSide * FIT_PADDING_X
  const padY = shortSide * FIT_PADDING_Y
  const scale = clampScale(
    Math.min(
      (view.width - padX * 2) / rect.width,
      (view.height - padY * 2) / rect.height,
    ),
  )
  const centre = { x: rect.x + rect.width / 2, y: rect.y + rect.height / 2 }
  return viewportAt(centre, scale, view)
}

/** Smallest rect enclosing both `a` and `b`. */
export function unionRect(a: WorldRect, b: WorldRect): WorldRect {
  const x = Math.min(a.x, b.x)
  const y = Math.min(a.y, b.y)
  const right = Math.max(a.x + a.width, b.x + b.width)
  const bottom = Math.max(a.y + a.height, b.y + b.height)
  return { x, y, width: right - x, height: bottom - y }
}

/** True when `rect` sits wholly inside the visible viewport (less a margin). */
export function isRectInView(
  rect: WorldRect,
  vp: Viewport,
  view: ViewSize,
  margin = 24,
): boolean {
  const left = rect.x * vp.scale + vp.x
  const top = rect.y * vp.scale + vp.y
  const right = (rect.x + rect.width) * vp.scale + vp.x
  const bottom = (rect.y + rect.height) * vp.scale + vp.y
  return (
    left >= margin &&
    top >= margin &&
    right <= view.width - margin &&
    bottom <= view.height - margin
  )
}
