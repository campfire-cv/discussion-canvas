import { atom } from 'jotai'
import type { CanvasSnapshot, InfographicData, SvgVizData, Viz } from '../ws/protocol'
import { infographicWidth, positionInfographic } from '../viz/infographicLayout'
import { flyTo } from './flight'
import { placeRightOf } from './layout'
import type { CanvasItem, CanvasPicture } from './types'
import { fitTo, type Viewport, type ViewSize } from './viewport'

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
 */
export const itemsAtom = atom<CanvasItem[]>([])

export const activeTopicTitleAtom = atom('')
const vizTitlesAtom = atom(new Map<string, string>())

/** The newest page's title can arrive before there is a canvas item to draw. */
export const pageHeadingAtom = atom((get) => {
  const newest = Array.from(get(vizTitlesAtom)).at(-1)
  if (!newest) return { title: get(activeTopicTitleAtom) || 'precis', centered: true }

  const [id, title] = newest
  return { title, centered: !get(itemsAtom).some((item) => item.id === id) }
})

/**
 * Pan and zoom. An atom rather than local state in `<InfiniteCanvas>` because
 * things outside the canvas need it: auto-placement puts new items where the
 * user is looking, and `focus_viz` will have to move the view from elsewhere.
 */
export const viewportAtom = atom<Viewport>({ x: 160, y: 120, scale: 1 })

/**
 * The canvas fills the window, so the window is the view. Only ever read from
 * a write function — at click time, never during render.
 */
function viewSize(): ViewSize {
  return { width: window.innerWidth, height: window.innerHeight }
}

/** Cancels the flight in progress, if any. Module-level: there is only one camera. */
let cancelFlight: (() => void) | null = null

/** Flies the view to an item and fits it to the screen. */
export const focusItemAtom = atom(null, (get, set, item: CanvasItem) => {
  const view = viewSize()
  cancelFlight?.()
  cancelFlight = flyTo(get(viewportAtom), fitTo(item, view), view, (vp) =>
    set(viewportAtom, vp),
  )
})

/** Stops the camera where it is. Any direct pan or zoom takes over from it. */
export const stopFlightAtom = atom(null, () => {
  cancelFlight?.()
  cancelFlight = null
})

/**
 * Size for a viz whose SVG did not report one. The server reads width/height
 * off the SVG when it can, so this is only a floor for odd ones.
 */
const DEFAULT_SIZE = { width: 480, height: 320 }

/**
 * The displayable part of a viz, or null when there is nothing to show yet.
 *
 * Existing SVGs keep showing their current asset during edits. Infographics
 * can display a placeholder or a partially completed layout.
 */
function picture(viz: Viz): CanvasPicture | null {
  if (viz.removed) return null
  if (viz.kind === 'infographic') {
    const raw = viz.data as Partial<InfographicData> | undefined
    const data = raw?.layout && raw.items?.length && Array.isArray(raw.icons)
      ? raw as InfographicData : undefined
    if (!data && viz.status === 'generating') return null
    const layout = data && positionInfographic(data, viz.title)
    return {
      kind: 'infographic',
      data,
      status: viz.status,
      statusDetail: viz.status_detail,
      width: layout?.width ?? infographicWidth,
      height: layout ? layout.height + (viz.status === 'failed' ? 32 : 0) : 108,
      title: viz.title,
    }
  }
  if (viz.kind !== 'svg') return null
  const data = (viz.data ?? null) as SvgVizData | null
  if (!data?.content_url) return null
  return {
    kind: 'svg',
    url: data.content_url,
    width: data.width ?? DEFAULT_SIZE.width,
    height: data.height ?? DEFAULT_SIZE.height,
    title: viz.title || data.alt || '',
  }
}

/**
 * Applies `canvas.snapshot`: the server's list replaces whatever is on the
 * canvas, laid out along the cascade in the order the viz were created, and
 * the camera parks on the newest one.
 *
 * Placements the server holds (`layout.placements`) are not read yet — the FE
 * does not write them back either, so the cascade is the single source of
 * positions for now.
 */
export const applySnapshotAtom = atom(null, (_get, set, snap: CanvasSnapshot) => {
  const items: CanvasItem[] = []
  const titles = new Map<string, string>()
  for (const viz of snap.visualizations) {
    if (!viz.removed && (viz.kind === 'svg' || viz.kind === 'infographic')) {
      titles.set(viz.id, viz.title)
    }
    const shown = picture(viz)
    if (!shown) continue
    items.push({ id: viz.id, ...shown, ...placeRightOf(items[items.length - 1], shown) })
  }
  set(activeTopicTitleAtom, snap.topics.find((topic) => topic.id === snap.active_topic_id)?.title ?? '')
  set(vizTitlesAtom, titles)
  set(itemsAtom, items)
  const newest = items[items.length - 1]
  if (newest) set(focusItemAtom, newest)
})

/**
 * Applies `viz.created` / `viz.updated` / `viz.replaced`: one viz, by id.
 *
 * A viz the canvas has not seen goes at the end of the cascade; one it has
 * keeps its place and its id, and only swaps content. Either way the camera
 * flies to it, because a new picture is the thing that just happened — but
 * not for a change that leaves the picture alone (a status bump, a retitle),
 * which would yank the view for nothing.
 */
export const upsertVizAtom = atom(null, (get, set, viz: Viz) => {
  const items = get(itemsAtom)
  if (viz.removed || (viz.kind !== 'svg' && viz.kind !== 'infographic')) {
    set(removeVizAtom, viz.id)
    return
  }
  const titles = get(vizTitlesAtom)
  if (titles.get(viz.id) !== viz.title) {
    set(vizTitlesAtom, new Map(titles).set(viz.id, viz.title))
  }

  const shown = picture(viz)
  if (!shown) {
    if (items.some((item) => item.id === viz.id)) {
      set(itemsAtom, items.filter((item) => item.id !== viz.id))
    }
    return
  }

  const existing = items.find((item) => item.id === viz.id)
  if (!existing) {
    const item: CanvasItem = {
      id: viz.id,
      ...shown,
      ...placeRightOf(items[items.length - 1], shown),
    }
    set(itemsAtom, [...items, item])
    set(focusItemAtom, item)
    return
  }

  const next: CanvasItem = { ...shown, id: existing.id, x: existing.x, y: existing.y }
  set(
    itemsAtom,
    items.map((item) => (item.id === viz.id ? next : item)),
  )
  const changed = next.kind === 'svg'
    ? existing.kind !== 'svg' || next.url !== existing.url
    : next.data && (existing.kind !== 'infographic' || !existing.data)
  if (changed) set(focusItemAtom, next)
})

/** Applies `viz.removed`: off the canvas (the server keeps it in history). */
export const removeVizAtom = atom(null, (get, set, vizId: string) => {
  const titles = get(vizTitlesAtom)
  if (titles.has(vizId)) {
    const remaining = new Map(titles)
    remaining.delete(vizId)
    set(vizTitlesAtom, remaining)
  }
  const items = get(itemsAtom)
  if (items.some((item) => item.id === vizId)) {
    set(itemsAtom, items.filter((item) => item.id !== vizId))
  }
})

/** Applies `viz.focus`: the agent asking for a viz to be brought into view. */
export const focusVizAtom = atom(null, (get, set, vizId: string) => {
  const item = get(itemsAtom).find((candidate) => candidate.id === vizId)
  if (item) set(focusItemAtom, item)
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

/** Raises one item to the top of the z-order by moving it last in the array. */
export const raiseItemAtom = atom(null, (get, set, id: string) => {
  const items = get(itemsAtom)
  const i = items.findIndex((item) => item.id === id)
  if (i < 0 || i === items.length - 1) return

  const next = items.slice()
  next.push(next.splice(i, 1)[0])
  set(itemsAtom, next)
})
