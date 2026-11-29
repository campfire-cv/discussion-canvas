import { ArrowsOutCardinalIcon } from '@phosphor-icons/react'
import { useAtom, useAtomValue, useSetAtom } from 'jotai'
import { useCallback, useEffect, useRef, useState } from 'react'
import { Infographic } from '../viz/Infographic'
import {
  focusedVizIdAtom,
  itemsAtom,
  previewsAtom,
  stopFlightAtom,
  viewportAtom,
} from './atoms'
import { previewStackRect } from './layout'
import type { CanvasItem, CanvasPreview } from './types'
import { pan, zoomAt } from './viewport'
import './canvas.css'

type Props = {
  items: CanvasItem[]
  /** Fires continuously while an item is dragged (world coords). */
  onMoveItem: (id: string, x: number, y: number) => void
  /** Fires once when a drag ends — the point to persist layout from. */
  onMoveItemEnd?: (id: string, x: number, y: number) => void
  /** Fires when a drag starts, so the caller can raise the item's z-order. */
  onDragStart?: (id: string) => void
  /**
   * Holds the content back while the first title has the page to itself
   * (`ui/titleMoment.ts`). Everything still happens — items are placed, the
   * camera flies — only the paint waits, so nothing has to be queued or
   * replayed when the veil lifts. The canvas's own background stays up, which
   * is why this is the world and not the whole canvas.
   */
  veiled?: boolean
}

type ItemDrag = {
  pointerId: number
  id: string
  /** Pointer position in screen px when the drag started. */
  screenX: number
  screenY: number
  /** Item position in world px when the drag started. */
  originX: number
  originY: number
  /** Zoom at drag start: screen deltas divide by this to get world deltas. */
  scale: number
  /** Last position reported, so the end of the drag can be reported too. */
  lastX: number
  lastY: number
  moved: boolean
}

type PanDrag = {
  pointerId: number
  screenX: number
  screenY: number
}

/**
 * Zoom per px of wheel delta, as the exponent of e. A mouse notch is ~100 px of
 * deltaY, so `WHEEL_ZOOM` gives it about 1.2×; a pinch arrives as many small
 * ctrl+wheel deltas, so it needs a far larger factor per px to feel direct.
 */
const WHEEL_ZOOM = 0.002
const PINCH_ZOOM = 0.01

const PREVIEW_VERB_INTERVAL_MS = 3000

const PREVIEW_VERBS = [
  'Researching',
  'Sketching',
  'Visualizing',
  'Brainstorming',
  'Mapping',
  'Exploring',
  'Ideating',
  'Rendering',
  'Charting',
  'Plotting',
  'Composing',
  'Illustrating',
  'Conceptualizing',
  'Synthesizing',
  'Connecting',
  'Discovering',
  'Designing',
  'Drafting',
  'Refining',
  'Prototyping',
  'Arranging',
  'Structuring',
  'Interpreting',
  'Deciphering',
  'Correlating',
  'Distilling',
  'Weaving',
  'Canvascrafting',
  'Doodling',
  'Imagining',
  'Sculpting',
  'Orchestrating',
  'Harmonizing',
  'Layering',
  'Connecting the dots',
  'Painting the picture',
  'Uncovering patterns',
  'Tracing connections',
  'Shaping insights',
  'Making sense of things',
] as const

function initialVerb(preview: CanvasPreview): string {
  return PREVIEW_VERBS[preview.order % PREVIEW_VERBS.length]
}

function pickNextVerb(used: Set<string>): string {
  const candidates = PREVIEW_VERBS.filter((verb) => !used.has(verb))
  const pool = candidates.length > 0 ? candidates : PREVIEW_VERBS
  return pool[Math.floor(Math.random() * pool.length)]
}

/**
 * Stacked preview pills for pending visualizations, rendered in world space so
 * they pan and zoom naturally with the canvas without being focused or taking a
 * slot in the main horizontal strip.
 */
function CanvasPreviews() {
  const previews = useAtomValue(previewsAtom)
  const items = useAtomValue(itemsAtom)
  const focusedId = useAtomValue(focusedVizIdAtom)
  const [verbOverrides, setVerbOverrides] = useState<Record<string, string>>({})
  const previewsRef = useRef(previews)
  const turnRef = useRef(0)

  useEffect(() => {
    previewsRef.current = previews
  }, [previews])

  const hasPreviews = previews.length > 0
  useEffect(() => {
    if (!hasPreviews) {
      turnRef.current = 0
      return
    }
    const timer = window.setInterval(() => {
      const current = previewsRef.current
      if (current.length === 0) return
      const target = current[turnRef.current % current.length]
      turnRef.current += 1
      setVerbOverrides((prev) => {
        const used = new Set(current.map((p) => prev[p.id] ?? initialVerb(p)))
        return { ...prev, [target.id]: pickNextVerb(used) }
      })
    }, PREVIEW_VERB_INTERVAL_MS)
    return () => window.clearInterval(timer)
  }, [hasPreviews])

  if (previews.length === 0) return null
  const rect = previewStackRect(items, focusedId, previews.length)

  return (
    <div
      className="canvas-previews font-medium text-sm"
      style={{ transform: `translate(${rect.x}px, ${rect.y}px)` }}
    >
      {previews.map((preview) => {
        const verb = verbOverrides[preview.id] ?? initialVerb(preview)
        return (
          <div
            key={preview.id}
            className={`canvas-preview py-2 px-3 relative rounded shadow-lg w-fit text-stone-900 ${
              preview.order % 2 === 0 ? 'bg-amber-200' : 'bg-amber-100'
            }`}
          >
            {preview.title}
            <div
              key={verb}
              className="canvas-preview-status absolute top-full mt-1 left-0 pl-1 text-xs"
            >
              {verb}...
            </div>
          </div>
        )
      })}
    </div>
  )
}

export function InfiniteCanvas({
  items,
  onMoveItem,
  onMoveItemEnd,
  onDragStart,
  veiled = false,
}: Props) {
  // Pan/zoom is shared state: auto-placement reads it to drop new items into
  // the current view. `setViewport` takes the same updater function as before.
  const [viewport, setViewport] = useAtom(viewportAtom)
  const [panning, setPanning] = useState(false)
  // The item being dragged, so its handle stays visible once the pointer has
  // left the card (a drag moves the card out from under the cursor).
  const [draggingId, setDraggingId] = useState<string | null>(null)

  // Touching the canvas by hand beats whatever the camera was doing.
  const stopFlight = useSetAtom(stopFlightAtom)

  const rootRef = useRef<HTMLDivElement>(null)
  const itemDrag = useRef<ItemDrag | null>(null)
  const panDrag = useRef<PanDrag | null>(null)

  // Wheel: scrolling up/down zooms about the cursor — up in, down out. A pinch
  // (which the browser reports as ctrl+wheel) zooms too, just on its own much
  // finer deltas. Horizontal wheel/swipe still pans sideways; drag pans freely.
  // Bound by hand because React's onWheel is passive, so it could not
  // preventDefault the browser's own page zoom and overscroll.
  useEffect(() => {
    const el = rootRef.current
    if (!el) return

    const onWheel = (e: WheelEvent) => {
      e.preventDefault()
      stopFlight()
      const rect = el.getBoundingClientRect()
      const px = e.clientX - rect.left
      const py = e.clientY - rect.top
      const unit = e.deltaMode === 1 ? 16 : e.deltaMode === 2 ? rect.height : 1

      if (e.deltaY) {
        const perPx = e.ctrlKey || e.metaKey ? PINCH_ZOOM : WHEEL_ZOOM
        const factor = Math.exp(-e.deltaY * unit * perPx)
        setViewport((vp) => zoomAt(vp, factor, px, py))
      }
      if (e.deltaX) setViewport((vp) => pan(vp, -e.deltaX * unit, 0))
    }

    el.addEventListener('wheel', onWheel, { passive: false })
    return () => el.removeEventListener('wheel', onWheel)
  }, [setViewport, stopFlight])

  // Primary button on the background pans; so does the middle button anywhere
  // (items stop propagation of their own primary-button presses).
  const onRootPointerDown = useCallback(
    (e: React.PointerEvent) => {
      if (e.button !== 0 && e.button !== 1) return
      stopFlight()
      rootRef.current?.setPointerCapture(e.pointerId)
      panDrag.current = {
        pointerId: e.pointerId,
        screenX: e.clientX,
        screenY: e.clientY,
      }
      setPanning(true)
    },
    [stopFlight],
  )

  const onRootPointerMove = useCallback(
    (e: React.PointerEvent) => {
      const drag = itemDrag.current
      if (drag && drag.pointerId === e.pointerId) {
        drag.lastX = drag.originX + (e.clientX - drag.screenX) / drag.scale
        drag.lastY = drag.originY + (e.clientY - drag.screenY) / drag.scale
        drag.moved = true
        onMoveItem(drag.id, drag.lastX, drag.lastY)
        return
      }
      const p = panDrag.current
      if (p && p.pointerId === e.pointerId) {
        const dx = e.clientX - p.screenX
        const dy = e.clientY - p.screenY
        p.screenX = e.clientX
        p.screenY = e.clientY
        setViewport((vp) => pan(vp, dx, dy))
      }
    },
    [onMoveItem, setViewport],
  )

  const onRootPointerUp = useCallback(
    (e: React.PointerEvent) => {
      const drag = itemDrag.current
      if (drag && drag.pointerId === e.pointerId) {
        itemDrag.current = null
        setDraggingId(null)
        if (drag.moved) onMoveItemEnd?.(drag.id, drag.lastX, drag.lastY)
      }
      if (panDrag.current?.pointerId === e.pointerId) {
        panDrag.current = null
        setPanning(false)
      }
      rootRef.current?.releasePointerCapture(e.pointerId)
    },
    [onMoveItemEnd],
  )

  // Only the move handle starts an item drag — a press anywhere else on a card
  // falls through to the canvas and pans, like the background does.
  const onHandlePointerDown = useCallback(
    (e: React.PointerEvent, item: CanvasItem) => {
      if (e.button !== 0) return // let middle/right through to panning
      e.stopPropagation()
      stopFlight()
      rootRef.current?.setPointerCapture(e.pointerId)
      setDraggingId(item.id)
      itemDrag.current = {
        pointerId: e.pointerId,
        id: item.id,
        screenX: e.clientX,
        screenY: e.clientY,
        originX: item.x,
        originY: item.y,
        scale: viewport.scale,
        lastX: item.x,
        lastY: item.y,
        moved: false,
      }
      onDragStart?.(item.id)
    },
    [viewport.scale, onDragStart, stopFlight],
  )

  return (
    <div
      ref={rootRef}
      className={`canvas${panning ? ' is-panning' : ''}`}
      onPointerDown={onRootPointerDown}
      onPointerMove={onRootPointerMove}
      onPointerUp={onRootPointerUp}
      onPointerCancel={onRootPointerUp}
      onContextMenu={(e) => e.preventDefault()}
    >
      <div
        className={`canvas-world${veiled ? ' canvas-world--veiled' : ''}`}
        style={{
          transform: `translate(${viewport.x}px, ${viewport.y}px) scale(${viewport.scale})`,
        }}
      >
        {items.map((item) => (
          <div
            key={item.id}
            className={`canvas-item${draggingId === item.id ? ' is-dragging' : ''}`}
            data-page-style={item.pageStyle}
            style={{
              transform: `translate(${item.x}px, ${item.y}px)`,
              width: item.width,
              height: item.height,
            }}
          >
            {item.kind === 'infographic'
              ? <Infographic title={item.title} data={item.data} status={item.status} statusDetail={item.statusDetail} />
              : (
                <figure className='canvas-item-figure'>
                  <img src={item.url} alt={item.title} />
                  {item.title && <figcaption className='canvas-item-caption'>{item.title}</figcaption>}
                </figure>
              )}
            <button
              type="button"
              className="canvas-item-handle"
              aria-label={`Move ${item.title}`}
              title="Drag to move"
              onPointerDown={(e) => onHandlePointerDown(e, item)}
              onClick={(e) => e.stopPropagation()}
            >
              <ArrowsOutCardinalIcon size="100%" weight="bold" />
            </button>
          </div>
        ))}
        <CanvasPreviews />
      </div>
    </div>
  )
}
