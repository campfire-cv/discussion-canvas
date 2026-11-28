import { useAtomValue, useSetAtom } from 'jotai'
import { useEffect, useMemo, useRef } from 'react'
import { focusedVizIdAtom, focusItemAtom, itemsAtom } from '../canvas/atoms'
import type { CanvasItem } from '../canvas/types'
import { Infographic } from '../viz/Infographic'
import './slidestrip.css'

/**
 * The slide itself, drawn small. Not a separate rendering: an SVG viz is the
 * same `<img>` the canvas shows and an infographic is the same component, both
 * scaled down by their box, so a thumbnail can never disagree with the canvas.
 */
function Thumbnail({ item }: { item: CanvasItem }) {
  if (item.kind === 'infographic') {
    return (
      <Infographic
        title={item.title}
        data={item.data}
        status={item.status}
        statusDetail={item.statusDetail}
      />
    )
  }
  return <img src={item.url} alt='' loading='lazy' draggable={false} />
}

/**
 * Bottom-centred filmstrip: one thumbnail per visualization on the canvas, in
 * the order the server created them, newest last. Clicking one flies the camera
 * to it; whatever the camera is on is marked and scrolled into view, so a viz
 * arriving over the WebSocket brings its own thumbnail along.
 *
 * It renders nothing while the canvas is empty, which is also what keeps the
 * waveform's hero placement clear (see `waveform.css`).
 */
export function SlideStrip() {
  const items = useAtomValue(itemsAtom)
  const activeId = useAtomValue(focusedVizIdAtom)
  const focusItem = useSetAtom(focusItemAtom)

  // Slide order is creation order. `itemsAtom`'s own order is z-order, which
  // moves for reasons that have nothing to do with the slides: a drag raises
  // an item to the end, and so does a viz the server re-sends after a frame
  // with nothing to draw (`upsertVizAtom` drops it, then appends it back). A
  // stable sort, so viz created in the same millisecond keep server order.
  const slides = useMemo(
    () => [...items].sort((a, b) => a.createdAt - b.createdAt),
    [items],
  )

  // Set on the active thumbnail only: React nulls it on the old one, so there
  // is never a stale element to scroll to.
  const activeRef = useRef<HTMLButtonElement | null>(null)

  useEffect(() => {
    activeRef.current?.scrollIntoView({ behavior: 'smooth', block: 'nearest', inline: 'center' })
  }, [activeId, slides.length])

  if (slides.length === 0) return null

  return (
    <nav
      className='slide-strip'
      aria-label='Slides'
      // A trackpad's vertical scroll is the natural gesture over a horizontal
      // strip. React's onWheel is passive, so this cannot preventDefault —
      // nothing else scrolls (body is `overflow: hidden`), and the canvas's own
      // wheel handler is on a sibling, so it never sees this event.
      onWheel={(e) => {
        const el = e.currentTarget
        if (Math.abs(e.deltaY) > Math.abs(e.deltaX)) el.scrollLeft += e.deltaY
      }}
      // The canvas pans on any pointer press that reaches it.
      onPointerDown={(e) => e.stopPropagation()}
    >
      {slides.map((item, i) => {
        const active = item.id === activeId
        return (
          <button
            key={item.id}
            ref={active ? activeRef : null}
            type='button'
            className={`slide-thumb${active ? ' is-active' : ''}`}
            aria-current={active ? 'true' : undefined}
            title={item.title || `Slide ${i + 1}`}
            aria-label={item.title || `Slide ${i + 1}`}
            onClick={() => focusItem(item)}
          >
            <span className='slide-thumb-frame' aria-hidden='true'>
              <Thumbnail item={item} />
            </span>
          </button>
        )
      })}
    </nav>
  )
}
