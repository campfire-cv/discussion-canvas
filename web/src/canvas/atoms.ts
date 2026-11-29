import { atom, getDefaultStore } from 'jotai'
import type { Getter } from 'jotai'
import type {
  CanvasSnapshot,
  InfographicData,
  LayoutReason,
  LayoutUpdatedPayload,
  SvgVizData,
  Viz,
  VizPlacement,
} from '../ws/protocol'
import { infographicWidth, positionInfographic } from '../viz/infographicLayout'
import { flyTo } from './flight'
import { placeRightOf, previewStackRect, restoreSpot, shiftRightOf } from './layout'
import type { CanvasItem, CanvasPicture, CanvasPreview, PageStyle } from './types'
import {
  fitTo,
  isRectInView,
  unionRect,
  viewportAt,
  type Viewport,
  type ViewSize,
} from './viewport'

/**
 * Canvas state, as jotai atoms.
 *
 * The pattern: one primitive atom holds the state, and every mutation is a
 * write-only "action" atom — `atom(null, (get, set, ...args) => …)`. Callers
 * never reach into `itemsAtom` themselves; they fire an action.
 *
 * Why it is worth the indirection:
 * - A component that only writes subscribes with `useSetAtom`, which does not
 *   subscribe it to the value, so the event reader never re-renders as the
 *   canvas fills up.
 * - `useSetAtom` hands back a setter that is stable for the life of the store,
 *   so the handlers passed down to `<InfiniteCanvas>` need no `useCallback`.
 * - No `<Provider>` is needed: atoms resolve against jotai's default store.
 *
 * The server owns item content and ids: everything but `moveItem`/`raiseItem`
 * is the result of applying a `canvas.snapshot` or a `viz.*` event
 * (`ws/useCanvasEvents.ts`). The canvas never invents an id.
 */

/**
 * Every visualization on the canvas. Array order is z-order: the last one is on top.
 *
 * Starts empty and only fills from server events.
 *
 * Z-order is the *only* thing the order means: a drag raises an item to the end
 * and a viz that stopped being showable for a frame comes back at the end too,
 * so anything that needs creation order (the corner overview's grid) sorts by
 * `item.createdAt` instead of reading positions off this array.
 */
export const itemsAtom = atom<CanvasItem[]>([])

/**
 * Visualizations announced (`status: "generating"`) that have no picture yet.
 * Kept out of `itemsAtom` so they render as compact stacked pills instead of
 * holding slots in the horizontal strip, appearing in layout updates, or
 * taking camera focus.
 */
export const previewsAtom = atom<CanvasPreview[]>([])

/** Latest `agent.status` from the server (`idle`, `researching`, `visualizing`, …). */
export const agentStatusAtom = atom<string>('idle')

export const setAgentStatusAtom = atom(null, (_get, set, status: string) => {
  set(agentStatusAtom, status || 'idle')
})

/** Arrival order per preview id, kept stable as earlier pills finish. */
const previewOrdersAtom = atom(new Map<string, number>())

function nextPreviewOrder(orders: Map<string, number>): number {
  let max = -1
  for (const n of orders.values()) {
    if (n > max) max = n
  }
  return max + 1
}

/**
 * What the conversation is about, as `topic.set` names it — and so the page's
 * heading (`ui/CanvasHeading.tsx`), empty until the agent has worked out a
 * subject.
 */
export const activeTopicTitleAtom = atom('')

/**
 * The title that arrived to an empty canvas and is still having its moment in
 * the middle of the page — null the rest of the time.
 *
 * The agent names the topic and starts the first page in the *same* tool step:
 * `start_page` takes a topic title rather than an id and creates the topic on
 * the way through (`mcp/topic_title.go`), and the system prompt asks for both
 * calls together because speakers should see a page within seconds. So
 * `topic.set` and the first `viz.created` land milliseconds apart, and without
 * this the title would be swept into the corner by the very page it announces,
 * too fast to read.
 *
 * It costs nothing to hold: that first page is an empty "Drawing…" placeholder
 * for the next half-minute anyway, so the few seconds go to the one thing the
 * app does know — what the conversation is about.
 *
 * Only for a title arriving to an empty canvas. A session reopened onto
 * finished work has something better to show than its own title.
 *
 * Written here, timed out in `ui/titleMoment.ts`, read by `App.tsx`.
 */
export const titleMomentAtom = atom<string | null>(null)

/** Applies `topic.set`, and starts the title's moment if the page is blank. */
export const setActiveTopicAtom = atom(null, (get, set, title: string) => {
  if (title === get(activeTopicTitleAtom)) return
  set(activeTopicTitleAtom, title)
  if (title && get(itemsAtom).length === 0 && get(previewsAtom).length === 0) {
    set(titleMomentAtom, title)
  }
})

/**
 * Each viz's page treatment, by id, in creation order. Kept outside `itemsAtom`
 * so a viz keeps the style it was given when it is replaced or re-laid out.
 */
const vizPageStylesAtom = atom(new Map<string, PageStyle>())

/**
 * Where a viz sat when it last left the canvas, by id: the left edge of its box
 * and the centre of it. Kept outside `itemsAtom` for the same reason as the page
 * styles — a frame with nothing to draw (a viz going back to `generating`) takes
 * the item off the canvas for a moment, and the viz used to come back re-placed
 * at the far right of the cascade instead of in its own slot.
 *
 * The centre rather than the top edge, because what comes back is a different
 * height: an item on the shared eye line (centre y = 0) stays on it, and one
 * the user dragged keeps the spot they put it in.
 */
const vizSpotsAtom = atom(new Map<string, { x: number; centerY: number }>())

/**
 * The `layout.version` the server last told us about, echoed back as
 * `base_version` so it can log concurrent edits. Informational: the server
 * takes the last write per viz either way.
 */
export const layoutVersionAtom = atom(0)

/**
 * Set when the canvas has moved and the server has not been told yet, to the
 * reason it moved. `ws/useLayoutSync.ts` watches it, waits for the canvas to
 * settle, sends one `layout.update` with every placement, and clears it.
 *
 * A flag rather than a queue of placements, because a report is the whole
 * canvas (`placementsOf`): there is nothing to accumulate, only the fact that
 * a report is owed and the strongest reason for it.
 */
export const layoutDueAtom = atom<LayoutReason | null>(null)

/**
 * Notes that the layout needs reporting. `user` is never downgraded to `auto`:
 * a drag has to reach the server as a drag, since that is the half of the
 * contract the agent reads as interest.
 */
const layoutDirtyAtom = atom(null, (get, set, reason: LayoutReason) => {
  if (reason === 'user' || get(layoutDueAtom) === null) set(layoutDueAtom, reason)
})

/** Called by the sender once a report is on its way. */
export const layoutSentAtom = atom(null, (_get, set) => {
  set(layoutDueAtom, null)
})

function nextPageStyle(styles: Map<string, PageStyle>): PageStyle {
  return Array.from(styles.values()).at(-1) === 'standard' ? 'editorial' : 'standard'
}

/**
 * Pan and zoom. An atom rather than local state in `<InfiniteCanvas>` because
 * things outside the canvas need it: auto-placement puts new items where the
 * user is looking, and `focus_viz` will have to move the view from elsewhere.
 */
export const viewportAtom = atom<Viewport>({ x: 160, y: 120, scale: 1 })

/**
 * Screen px along the bottom of the window that the camera must leave clear.
 *
 * Zero on the live canvas, which has nothing standing in front of the slides.
 * Replay mode sets it to the subtitle band (`ui/ReplaySubtitles.tsx`), so a
 * slide the camera flies to is framed in the space above the words rather than
 * under them.
 */
export const cameraBottomInsetAtom = atom(0)

/**
 * The part of the window the camera may use: the window itself, less anything
 * reserved along the bottom. Screen coordinates start at the top of the canvas,
 * so a shorter view is simply the same view with its bottom edge raised —
 * fitting and centring then happen inside that band and nothing else has to
 * know about the inset. Only ever read from a write function — at click time,
 * never during render.
 */
function viewSize(get: Getter): ViewSize {
  // Never give up more than a third of the window, however tall the thing
  // reserving the space says it is: a slide squeezed into a letterbox is worse
  // than one partly behind a subtitle.
  const inset = Math.max(0, Math.min(get(cameraBottomInsetAtom), window.innerHeight / 3))
  return { width: window.innerWidth, height: window.innerHeight - inset }
}

/**
 * The viz the camera last flew to — the one the user is looking at. Read by
 * the thumbnail strip to mark the current slide; it is not where the viewport
 * is, since any pan or zoom moves away from it without changing it.
 */
export const focusedVizIdAtom = atom<string | null>(null)

/**
 * A `viz.focus` the canvas cannot honour yet, because the viz it names has no
 * picture to fly to — the agent declaring the lead of a batch it just launched,
 * which will not draw for another half-minute or so.
 *
 * One slot, deliberately not a queue: the camera can only be in one place, so a
 * stack of focus requests would just be a list of places to be yanked through
 * once the drawings land. A second request replaces the first — the agent's
 * latest word on what matters is the one worth honouring.
 *
 * While it is set it also outranks arrivals (`focusArrivalAtom`): the other
 * visualizations in the batch take their places on the canvas without taking
 * the camera, so the lead still gets it whenever it finishes drawing.
 */
const pendingFocusAtom = atom<string | null>(null)

/** Cancels the flight in progress, if any. Module-level: there is only one camera. */
let cancelFlight: (() => void) | null = null
/** Where the active flight is heading, so arriving previews can tell if it already covers them. */
let flightTarget: Viewport | null = null

/**
 * How long a slide keeps the camera before another slide may take it.
 *
 * Drawings land in bursts — a turn launches two or three visualizations and each
 * publishes the moment it finishes, seconds apart — so without a floor the
 * camera flew to each as it arrived and nobody could finish reading any of
 * them. A picture that arrives now waits its turn instead.
 *
 * The clock starts when the flight starts, not when it lands, so the first
 * second of the ten is the camera travelling there.
 */
const MIN_DWELL_MS = 10_000

/**
 * When the slide in view has had its `MIN_DWELL_MS`, as a `performance.now()`
 * stamp. Zero means nothing holds the camera and the next request flies at once
 * — which is where a fresh canvas starts.
 */
let dwellUntil = 0

/**
 * The slides waiting for the camera, by id, in the order they will get it.
 *
 * A queue, unlike `pendingFocusAtom` above, which is one slot: that holds a
 * *request* for a picture that does not exist yet, and the agent's next request
 * supersedes it. These are pictures that have already arrived, each one a thing
 * the canvas has to show — dropping the ones that land inside another slide's
 * ten seconds would mean most of a burst was never seen at all.
 *
 * Ids rather than items, because a slide can be replaced between joining the
 * queue and reaching the front. It is looked up again when its turn comes, and
 * skipped if it has left the canvas by then.
 */
let focusQueue: string[] = []

/**
 * The one timer that hands the camera on, armed while the queue is non-empty.
 * Module-level with the queue and the flight: there is only one camera.
 */
let dwellTimer: ReturnType<typeof setTimeout> | null = null

/** How much of the current slide's ten seconds is left, in ms. */
function dwellRemaining(): number {
  return Math.max(0, dwellUntil - performance.now())
}

/** Frees the camera: the next request for it need not wait. */
function releaseDwell() {
  dwellUntil = 0
}

/**
 * Arms the handover timer, unless it is already waiting.
 *
 * Through the store rather than a `set` passed in from the calling write, and
 * this matters: a `set` captured inside an atom's write is refused — silently —
 * when it is later called for *that same atom*, which is exactly what the queue
 * does every time it re-arms from inside `advanceFocusQueueAtom`. Captured that
 * way the camera handed over once and then stopped. The atoms here resolve
 * against the default store anyway (see the note at the top of the file), so
 * there is nothing to thread through.
 */
function armDwellTimer() {
  if (dwellTimer !== null) return
  dwellTimer = setTimeout(() => {
    dwellTimer = null
    getDefaultStore().set(advanceFocusQueueAtom)
  }, dwellRemaining())
}

/** Drops everything waiting, and the timer that was going to serve it. */
function clearFocusQueue() {
  focusQueue = []
  if (dwellTimer !== null) {
    clearTimeout(dwellTimer)
    dwellTimer = null
  }
}

function startFlight(
  from: Viewport,
  to: Viewport,
  view: ViewSize,
  onFrame: (vp: Viewport) => void,
) {
  cancelFlight?.()
  flightTarget = to
  cancelFlight = flyTo(from, to, view, (vp) => {
    if (vp === to) flightTarget = null
    onFrame(vp)
  })
}

/**
 * Flies the view to an item and fits it (plus any active previews beside it) to
 * the screen, and starts its dwell: no other slide takes the camera for the next
 * `MIN_DWELL_MS`.
 *
 * Re-fitting the slide that is already in view does not restart the dwell. A
 * page finishes in pieces — the layout, then each illustration — and a slide
 * that kept re-fitting would otherwise hold the camera for as long as its parts
 * kept arriving.
 */
const flyToItemAtom = atom(null, (get, set, item: CanvasItem) => {
  const view = viewSize(get)
  if (get(focusedVizIdAtom) !== item.id) {
    dwellUntil = performance.now() + MIN_DWELL_MS
  }
  set(focusedVizIdAtom, item.id)
  const previews = get(previewsAtom)
  const targetRect = previews.length > 0
    ? unionRect(item, previewStackRect([item], item.id, previews.length))
    : item
  startFlight(get(viewportAtom), fitTo(targetRect, view), view, (vp) =>
    set(viewportAtom, vp),
  )
})

/**
 * Flies to an item now, dropping whatever was queued behind it.
 *
 * For the deliberate moves only — a tile picked in the overview, the slide a
 * snapshot opens on. Those are the last word on where the camera belongs, not
 * one more arrival to be fitted into the queue, and the slides that were waiting
 * were waiting to be *shown next*, which is no longer what happens next.
 */
export const focusItemAtom = atom(null, (_get, set, item: CanvasItem) => {
  clearFocusQueue()
  set(flyToItemAtom, item)
})

/**
 * Asks for a slide to be brought into view, the queue permitting: it flies at
 * once if the camera is free, and otherwise joins the queue and gets the camera
 * when the slide in view has had its ten seconds.
 *
 * `front` jumps the queue — for the lead of a batch, which is the agent's own
 * word on which slide answers the question just asked.
 */
const requestFocusAtom = atom(null, (get, set, vizId: string, front = false) => {
  const item = get(itemsAtom).find((candidate) => candidate.id === vizId)
  // Nothing to fly to. Arrivals are always on the canvas; a `viz.focus` for a
  // viz that has not drawn is held in `pendingFocusAtom` instead.
  if (!item) return

  // Already the slide in view: there is no handover to wait for, but its
  // picture may be a different size now, so re-fit it.
  if (get(focusedVizIdAtom) === vizId) {
    set(flyToItemAtom, item)
    return
  }

  if (focusQueue.length === 0 && dwellRemaining() === 0) {
    set(flyToItemAtom, item)
    return
  }

  const waiting = focusQueue.indexOf(vizId)
  if (waiting >= 0) {
    if (!front || waiting === 0) return
    focusQueue.splice(waiting, 1)
  }
  if (front) focusQueue.unshift(vizId)
  else focusQueue.push(vizId)
  armDwellTimer()
})

/**
 * Hands the camera to the slide at the front of the queue, now that the one in
 * view has had its time.
 *
 * Ids whose slide has left the canvas meanwhile are dropped on the way past: the
 * queue is a list of places to take the camera, and that is no longer a place.
 */
const advanceFocusQueueAtom = atom(null, (get, set) => {
  if (focusQueue.length === 0) return
  // Something extended the dwell after the timer was armed. Wait out the rest.
  if (dwellRemaining() > 0) {
    armDwellTimer()
    return
  }
  const items = get(itemsAtom)
  while (focusQueue.length > 0) {
    const next = focusQueue.shift() as string
    const item = items.find((candidate) => candidate.id === next)
    if (!item) continue
    set(flyToItemAtom, item)
    break
  }
  if (focusQueue.length > 0) armDwellTimer()
})

/**
 * Ensures the preview stack is comfortably in view without ever focusing a
 * preview on its own (previews stay at their natural canvas size).
 *
 * - Empty canvas: centres on the stack at `scale = 1` (zooming out only if the
 *   stack itself is taller than the screen).
 * - Non-empty canvas: if the stack to the right of the focused viz falls
 *   outside the current view, pans right / zooms out just enough to frame both.
 */
const accommodatePreviewsAtom = atom(
  null,
  (get, set, opts?: { forceCenter?: boolean; immediate?: boolean }) => {
    const previews = get(previewsAtom)
    if (previews.length === 0) return
    const view = viewSize(get)
    const items = get(itemsAtom)
    const focusedId = get(focusedVizIdAtom)
    const stack = previewStackRect(items, focusedId, previews.length)
    const currentVp = flightTarget ?? get(viewportAtom)

    if (items.length === 0) {
      const centre = { x: stack.x + stack.width / 2, y: stack.y + stack.height / 2 }
      const scale = Math.min(1, fitTo(stack, view).scale)
      const target = viewportAt(centre, scale, view)
      if (opts?.immediate || get(titleMomentAtom) !== null) {
        cancelFlight?.()
        cancelFlight = null
        flightTarget = null
        set(viewportAtom, target)
        return
      }
      if (opts?.forceCenter || !isRectInView(stack, currentVp, view)) {
        startFlight(get(viewportAtom), target, view, (vp) => set(viewportAtom, vp))
      }
      return
    }

    if (isRectInView(stack, currentVp, view)) return
    const anchor =
      (focusedId ? items.find((item) => item.id === focusedId) : undefined) ??
      items.reduce((best, item) => (item.createdAt >= best.createdAt ? item : best))
    const target = fitTo(unionRect(anchor, stack), view)
    if (opts?.immediate) {
      cancelFlight?.()
      cancelFlight = null
      flightTarget = null
      set(viewportAtom, target)
      return
    }
    startFlight(get(viewportAtom), target, view, (vp) => set(viewportAtom, vp))
  },
)

/**
 * Puts a picture that just arrived in line for the camera. It is the thing that
 * just happened and so normally worth looking at — unless the canvas is holding
 * a `viz.focus` for a viz that has yet to draw, which outranks it.
 *
 * It gets the camera at once only if no slide is part way through its ten
 * seconds; otherwise it waits in `focusQueue` for its turn.
 *
 * The arrival being the awaited one spends the request: the lead goes to the
 * front of the queue, and the pictures that arrive after it are back to claiming
 * the camera in arrival order.
 */
const focusArrivalAtom = atom(null, (get, set, item: CanvasItem) => {
  const pending = get(pendingFocusAtom)
  if (pending && pending !== item.id) return
  if (pending) set(pendingFocusAtom, null)
  set(requestFocusAtom, item.id, pending !== null)
})

/** Stops the camera where it is. Any direct pan or zoom takes over from it. */
export const stopFlightAtom = atom(null, () => {
  cancelFlight?.()
  cancelFlight = null
  flightTarget = null
})

const MAX_SVG_HEIGHT = infographicWidth * 1.5
/** Room under a standalone image for its small caption title (`.canvas-item-caption`). */
export const SVG_CAPTION_HEIGHT = 44
const MAX_INFOGRAPHIC_WIDTH = infographicWidth * 1.25

/**
 * When the server created the viz, in ms — its place in the slide order.
 *
 * Taken from the server so it survives a viz dropping off the canvas and
 * coming back (a `generating` frame with nothing to draw yet). A frame without
 * a usable `created_at` counts as "just now", which is where an arriving viz
 * belongs; items that tie keep their current order, since the sort is stable.
 */
function createdAtMs(viz: Viz): number {
  const t = Date.parse(viz.created_at)
  return Number.isNaN(t) ? Date.now() : t
}

/**
 * A pending viz that has no picture yet (`status: "generating"`), rendered as a
 * compact stacked preview pill rather than a full card.
 */
function previewOf(viz: Viz, order: number): CanvasPreview | null {
  if (viz.removed || viz.status !== 'generating') return null
  if (viz.kind === 'infographic') {
    const raw = viz.data as Partial<InfographicData> | undefined
    const hasLayout = Boolean(raw?.layout && raw.items?.length && Array.isArray(raw.icons))
    if (hasLayout) return null
    return {
      id: viz.id,
      kind: 'infographic',
      title: viz.title,
      statusDetail: viz.status_detail,
      order,
    }
  }
  if (viz.kind === 'svg') {
    const data = (viz.data ?? null) as SvgVizData | null
    if (data?.content_url) return null
    return {
      id: viz.id,
      kind: 'svg',
      title: viz.title,
      statusDetail: 'Drawing…',
      order,
    }
  }
  return null
}

/**
 * The displayable part of a viz, or null when there is nothing to show yet.
 *
 * Existing SVGs and infographics keep showing their current picture during
 * edits; newly announced visualizations with no layout/asset yet live in
 * `previewsAtom` instead.
 */
function picture(viz: Viz): CanvasPicture | null {
  if (viz.removed) return null
  if (viz.kind === 'infographic') {
    const raw = viz.data as Partial<InfographicData> | undefined
    const data = raw?.layout && raw.items?.length && Array.isArray(raw.icons)
      ? raw as InfographicData : undefined
    if (!data) return null
    const layout = positionInfographic(data, viz.title)
    const width = layout.width
    const height = layout.height + (viz.status === 'failed' ? 32 : 0)
    // Matrices may need extra columns. Give them some room while keeping their
    // footprint comparable to the other pages.
    const scale = Math.min(1, MAX_INFOGRAPHIC_WIDTH / width)
    return {
      kind: 'infographic',
      data,
      status: viz.status,
      statusDetail: viz.status_detail,
      width: width * scale,
      height: height * scale,
      title: viz.title,
    }
  }
  if (viz.kind !== 'svg') return null
  const data = (viz.data ?? null) as SvgVizData | null
  if (!data?.content_url) return null
  const { width = 0, height = 0 } = data
  // Intrinsic dimensions describe the drawing's shape. The canvas sets its scale.
  const aspect = width > 0 && height > 0 ? width / height : 1
  const title = viz.title || data.alt || ''
  return {
    kind: 'svg',
    url: data.content_url,
    width: infographicWidth,
    height: Math.min(infographicWidth / aspect, MAX_SVG_HEIGHT) + (title ? SVG_CAPTION_HEIGHT : 0),
    title,
  }
}

/**
 * Applies `canvas.snapshot`: the server's list replaces whatever is on the
 * canvas and the camera parks on the newest viz.
 *
 * Each viz goes back where the session left it (`snap.layout.placements`, which
 * some client — maybe this one, in an earlier life — reported); one with no
 * placement yet is auto-placed along the cascade and reported, so a reload
 * reproduces the canvas the user arranged instead of re-flowing it.
 *
 * The size is the content's business, never the placement's: the stored `w`/`h`
 * were the size of whatever was drawn at the time. `h` is still read, but only
 * to recover the centre the placement described, so a page that has grown since
 * comes back on the eye line rather than hanging from a stale top edge
 * (`restoreSpot`).
 */
export const applySnapshotAtom = atom(null, (get, set, snap: CanvasSnapshot) => {
  const items: CanvasItem[] = []
  const previews: CanvasPreview[] = []
  const previous = get(vizPageStylesAtom)
  const styles = new Map<string, PageStyle>()
  const orders = new Map<string, number>()
  const placed = new Map<string, VizPlacement>(
    snap.layout.placements.map((placement) => [placement.viz_id, placement]),
  )
  let unplaced = false
  for (const viz of snap.visualizations) {
    if (viz.removed || (viz.kind !== 'svg' && viz.kind !== 'infographic')) continue
    const pageStyle = previous.get(viz.id) ?? nextPageStyle(styles)
    styles.set(viz.id, pageStyle)
    const shown = picture(viz)
    if (!shown) {
      const order = nextPreviewOrder(orders)
      const preview = previewOf(viz, order)
      if (preview) {
        orders.set(viz.id, order)
        previews.push(preview)
      }
      continue
    }
    const spot = placed.get(viz.id)
    unplaced ||= !spot
    items.push({
      id: viz.id,
      createdAt: createdAtMs(viz),
      pageStyle,
      ...shown,
      ...(spot ? restoreSpot(spot, shown) : placeRightOf(items, shown)),
    })
  }
  // Z-order as it was reported; a viz nobody placed keeps the rank it has here,
  // which is its arrival index — the same scale `z` is counted on.
  const rank = new Map(items.map((item, i) => [item.id, placed.get(item.id)?.z ?? i]))
  items.sort((a, b) => (rank.get(a.id) ?? 0) - (rank.get(b.id) ?? 0))
  set(layoutVersionAtom, snap.layout.version)
  // Viz nobody has placed need a placement. Reporting writes the rest back
  // unchanged, which the server takes as a no-op upsert.
  if (unplaced && items.length > 0) set(layoutDirtyAtom, 'auto')
  const activeTitle = snap.topics.find((topic) => topic.id === snap.active_topic_id)?.title ?? ''
  set(activeTopicTitleAtom, activeTitle)
  set(agentStatusAtom, snap.agent_status || 'idle')
  // A canvas reopened with nothing drawn on it yet gives its title the same
  // moment in the middle of the page that a fresh one does; one with work on
  // it goes straight to showing the work.
  set(
    titleMomentAtom,
    activeTitle && items.length === 0 && previews.length === 0 ? activeTitle : null,
  )
  set(vizPageStylesAtom, styles)
  set(previewOrdersAtom, orders)
  // The snapshot re-lays the whole cascade out, so remembered spots are stale.
  set(vizSpotsAtom, new Map())
  // So is a focus request from before it, and so is everything that was queued
  // for the camera: the snapshot's own newest viz is where the camera goes, and
  // it goes there now rather than behind slides from the canvas being replaced.
  set(pendingFocusAtom, null)
  clearFocusQueue()
  releaseDwell()
  set(itemsAtom, items)
  set(previewsAtom, previews)
  // By creation, not by array position: the array is in z-order now that the
  // snapshot restores it, so its last element is the topmost page, which is
  // whichever one someone dragged last.
  const newest = items.reduce<CanvasItem | undefined>(
    (best, item) => (!best || item.createdAt >= best.createdAt ? item : best),
    undefined,
  )
  set(focusedVizIdAtom, null)
  if (newest) {
    set(focusItemAtom, newest)
  } else if (previews.length > 0) {
    set(accommodatePreviewsAtom, { forceCenter: true, immediate: true })
  }
})

/**
 * Applies `viz.created` / `viz.updated` / `viz.replaced`: one viz, by id.
 *
 * Pending visualizations with no picture yet live in `previewsAtom` as stacked
 * pills. Once a real picture arrives it leaves `previewsAtom` and enters
 * `itemsAtom`: a viz the canvas has never seen goes at the end of the cascade;
 * one it has keeps its place and its id, and only swaps content.
 */
export const upsertVizAtom = atom(null, (get, set, viz: Viz) => {
  const items = get(itemsAtom)
  if (viz.removed || (viz.kind !== 'svg' && viz.kind !== 'infographic')) {
    set(removeVizAtom, viz.id)
    return
  }
  const styles = get(vizPageStylesAtom)
  const pageStyle = styles.get(viz.id) ?? nextPageStyle(styles)
  if (!styles.has(viz.id)) {
    set(vizPageStylesAtom, new Map(styles).set(viz.id, pageStyle))
  }

  const previews = get(previewsAtom)
  const shown = picture(viz)
  if (!shown) {
    const orders = get(previewOrdersAtom)
    const order = orders.get(viz.id) ?? nextPreviewOrder(orders)
    const preview = previewOf(viz, order)
    if (preview) {
      if (!orders.has(viz.id)) {
        set(previewOrdersAtom, new Map(orders).set(viz.id, order))
      }
      const hadPreview = previews.some((p) => p.id === viz.id)
      const hadNoPreviews = previews.length === 0
      set(
        previewsAtom,
        hadPreview
          ? previews.map((p) => (p.id === viz.id ? preview : p))
          : [...previews, preview],
      )
      if (!hadPreview) {
        set(accommodatePreviewsAtom, { forceCenter: items.length === 0 && hadNoPreviews })
      }
    } else {
      if (previews.some((p) => p.id === viz.id)) {
        set(previewsAtom, previews.filter((p) => p.id !== viz.id))
      }
      // A viz the camera was waiting for whose drawing failed with nothing on
      // the page will never arrive. Release the camera so the rest of the batch
      // can claim it — a retry re-declares the lead if the agent still wants it.
      if (viz.status === 'failed' && get(pendingFocusAtom) === viz.id) {
        set(pendingFocusAtom, null)
      }
    }
    // Nothing to draw this frame. The viz is not gone — `viz.removed` is the
    // only thing that means that — so hold on to its spot for when it returns.
    const leaving = items.find((item) => item.id === viz.id)
    if (leaving) {
      set(vizSpotsAtom, new Map(get(vizSpotsAtom)).set(viz.id, {
        x: leaving.x,
        centerY: leaving.y + leaving.height / 2,
      }))
      set(itemsAtom, items.filter((item) => item.id !== viz.id))
    }
    return
  }

  if (previews.some((p) => p.id === viz.id)) {
    set(previewsAtom, previews.filter((p) => p.id !== viz.id))
  }

  const existing = items.find((item) => item.id === viz.id)
  if (!existing) {
    const wasEmpty = items.length === 0
    // A viz the canvas held before goes back where it was; a new one goes at
    // the end of the cascade.
    const spots = get(vizSpotsAtom)
    const spot = spots.get(viz.id)
    const item: CanvasItem = {
      id: viz.id,
      createdAt: createdAtMs(viz),
      pageStyle,
      ...shown,
      ...(spot
        ? { x: spot.x, y: spot.centerY - shown.height / 2 }
        : placeRightOf(items, shown)),
    }
    if (spot) {
      const remaining = new Map(spots)
      remaining.delete(viz.id)
      set(vizSpotsAtom, remaining)
    }
    set(itemsAtom, [...items, item])
    set(layoutDirtyAtom, 'auto')
    if (wasEmpty && get(pendingFocusAtom) && get(pendingFocusAtom) !== item.id) {
      // First real picture on an empty canvas while another viz is still the
      // declared batch lead: show this one immediately without releasing the
      // lead's claim on the camera once it finishes. Immediately, and not via
      // the queue, because there is no slide in view for a dwell to protect —
      // but its own ten seconds start here, so the lead waits them out.
      set(focusItemAtom, item)
    } else {
      set(focusArrivalAtom, item)
    }
    return
  }

  const dx = shown.width - existing.width
  const dy = shown.height - existing.height
  const next: CanvasItem = {
    ...shown,
    id: existing.id,
    createdAt: existing.createdAt,
    x: existing.x,
    // Keep the vertical centre fixed as a placeholder grows to its real height,
    // so it stays on the shared eye line (y = 0) or wherever the user dragged it.
    y: existing.y - dy / 2,
    pageStyle,
  }
  const oldRightEdge = existing.x + existing.width
  const updated = items.map((item) => (item.id === viz.id ? next : item))
  set(itemsAtom, shiftRightOf(updated, viz.id, oldRightEdge, dx))
  if (dx !== 0) {
    const spots = get(vizSpotsAtom)
    let spotsChanged = false
    const shiftedSpots = new Map(spots)
    for (const [id, spot] of spots) {
      if (spot.x >= oldRightEdge - 0.5) {
        shiftedSpots.set(id, { ...spot, x: spot.x + dx })
        spotsChanged = true
      }
    }
    if (spotsChanged) set(vizSpotsAtom, shiftedSpots)
  }
  // A planned layout or a finished drawing is a different size from the
  // placeholder it replaces, so the stored `w`/`h` (and any shifted neighbours)
  // are now wrong.
  if (dx !== 0 || dy !== 0) {
    set(layoutDirtyAtom, 'auto')
  }
  const changed = next.kind === 'svg'
    ? existing.kind !== 'svg' || next.url !== existing.url
    : next.data && (existing.kind !== 'infographic' || !existing.data)
  if (changed) set(focusArrivalAtom, next)
})

/** Applies `viz.removed`: off the canvas (the server keeps it in history). */
export const removeVizAtom = atom(null, (get, set, vizId: string) => {
  const styles = get(vizPageStylesAtom)
  if (styles.has(vizId)) {
    const remaining = new Map(styles)
    remaining.delete(vizId)
    set(vizPageStylesAtom, remaining)
  }
  const orders = get(previewOrdersAtom)
  if (orders.has(vizId)) {
    const remaining = new Map(orders)
    remaining.delete(vizId)
    set(previewOrdersAtom, remaining)
  }
  const spots = get(vizSpotsAtom)
  if (spots.has(vizId)) {
    const remaining = new Map(spots)
    remaining.delete(vizId)
    set(vizSpotsAtom, remaining)
  }
  const previews = get(previewsAtom)
  if (previews.some((preview) => preview.id === vizId)) {
    set(previewsAtom, previews.filter((preview) => preview.id !== vizId))
  }
  const items = get(itemsAtom)
  if (items.some((item) => item.id === vizId)) {
    set(itemsAtom, items.filter((item) => item.id !== vizId))
  }
  const queued = focusQueue.indexOf(vizId)
  if (queued >= 0) focusQueue.splice(queued, 1)
  if (get(focusedVizIdAtom) === vizId) {
    set(focusedVizIdAtom, null)
    // There is nothing in view left to read, so whatever is waiting need not sit
    // out the rest of a removed slide's ten seconds.
    releaseDwell()
    set(advanceFocusQueueAtom)
  }
  // Nothing is coming for it now, so stop holding the camera on its behalf.
  if (get(pendingFocusAtom) === vizId) set(pendingFocusAtom, null)
})

/**
 * Applies `viz.focus`: the agent asking for a viz to be brought into view.
 *
 * A viz that is on the canvas goes to the front of the camera queue: next, but
 * not at the cost of cutting short the slide someone is reading. One that is
 * not on the canvas — the usual case, since the agent names the lead of a batch
 * as soon as it launches it, long before anything has drawn — is held in
 * `pendingFocusAtom` and honoured when its first picture arrives.
 */
export const focusVizAtom = atom(null, (get, set, vizId: string) => {
  const item = get(itemsAtom).find((candidate) => candidate.id === vizId)
  if (item) {
    set(pendingFocusAtom, null)
    set(requestFocusAtom, vizId, true)
    return
  }
  set(pendingFocusAtom, vizId)
})

/** Moves one item to a world position. Fires continuously during a drag. */
export const moveItemAtom = atom(
  null,
  (get, set, id: string, x: number, y: number) => {
    set(
      itemsAtom,
      get(itemsAtom).map((item) =>
        item.id === id ? { ...item, x, y } : item,
      ),
    )
  },
)

/**
 * Ends a drag: the item's final position, and the one layout report the drag
 * earns. `moveItem` fires on every pointer move, which is far too often to tell
 * the server about — and a `user` report can wake an agent turn.
 */
export const commitMoveAtom = atom(null, (get, set, id: string, x: number, y: number) => {
  set(moveItemAtom, id, x, y)
  if (get(itemsAtom).some((item) => item.id === id)) set(layoutDirtyAtom, 'user')
})

/**
 * Applies `layout.updated` from another client: someone else moved a page.
 *
 * Only ids this canvas is showing are touched — a placement can name a viz
 * whose picture has not arrived here yet, and that viz gets its position from
 * `vizSpotsAtom` or the cascade when it does. This does not mark the layout
 * dirty: the server already has what it just sent us.
 *
 * A placement is read as the centre it described, like the snapshot's are
 * (`restoreSpot`): the other tab may be showing a page at a different height
 * from this one — it is further through the drawing, or further behind — and the
 * page that was moved is the same page on both canvases, not the same box.
 */
export const applyLayoutAtom = atom(null, (get, set, payload: LayoutUpdatedPayload) => {
  set(layoutVersionAtom, payload.version)
  const byId = new Map(payload.placements.map((placement) => [placement.viz_id, placement]))
  const items = get(itemsAtom)
  if (!items.some((item) => byId.has(item.id))) return

  const moved = items.map((item) => {
    const spot = byId.get(item.id)
    return spot ? { ...item, ...restoreSpot(spot, item) } : item
  })
  // Z-order too. An item the report left out keeps the rank it has, which is
  // its current index — the same scale the sender counts `z` on.
  const rank = new Map(items.map((item, i) => [item.id, byId.get(item.id)?.z ?? i]))
  moved.sort((a, b) => (rank.get(a.id) ?? 0) - (rank.get(b.id) ?? 0))
  set(itemsAtom, moved)
})

/** Raises one item to the top of the z-order by moving it last in the array. */
export const raiseItemAtom = atom(null, (get, set, id: string) => {
  const items = get(itemsAtom)
  const i = items.findIndex((item) => item.id === id)
  if (i < 0 || i === items.length - 1) return

  const next = items.slice()
  next.push(next.splice(i, 1)[0])
  set(itemsAtom, next)
})
