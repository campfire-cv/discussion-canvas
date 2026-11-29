import { useAtomValue, useSetAtom } from 'jotai'
import { type CSSProperties, useEffect, useMemo, useRef, useState } from 'react'
import { focusedVizIdAtom, focusItemAtom, itemsAtom } from '../canvas/atoms'
import type { CanvasItem } from '../canvas/types'
import { VizThumbnail } from '../viz/Thumbnail'
import './vizoverview.css'

/** Inset of the grid from the window edges. Mirrors `--overview-pad`. */
const PAD = 56
/**
 * The gutter between cells. Mirrors `--overview-gap`. It is the space between
 * *cells*, so it is the least space there can be between two pictures: a tile
 * rarely fills its cell, and whatever it leaves over is added to this.
 */
const GAP = 20
/**
 * The smallest a cell is allowed to get. Below this a viz is a smudge rather
 * than something you can recognise, so the grid stops shrinking and scrolls
 * instead.
 */
const MIN_CELL = 150
/**
 * The most tiles on one screenful: four across, three down. Past twelve viz
 * the grid keeps these cells and runs on below the fold, rather than shrinking
 * every picture to fit a session's whole history on one screen.
 */
const MAX_COLS = 4
const MAX_ROWS = 3
/**
 * How far from the bottom-right corner of the window the pointer must get,
 * in px, after the overview is dismissed, before hovering the corner opens it
 * again. Raise it to make the corner harder to trip on the way back; lower it
 * to make a reopen quicker. It has nothing to do with the size of the hot
 * corner itself, which is `--overview-hot-size` in `vizoverview.css`.
 */
const REARM_DISTANCE = 50
/**
 * How long the overview takes to fade in and out, in ms. Mirrors
 * `--overview-fade` in `vizoverview.css`, which is what actually animates;
 * this is only how long the overlay is kept mounted after it is dismissed, so
 * the two have to agree.
 */
const FADE_MS = 400

/**
 * The corner rail's shape, in the units of the square it is drawn in
 * (`RAIL_BOX`, which the square's real size in px scales — see
 * `--overview-hot-size`). `RAIL_INSET` is how far the stroke's centre runs in
 * from the window's edges, `RAIL_ARM` the length of each straight arm past the
 * bend, and `RAIL_BEND` the radius of the bend itself. Raise the inset to sit
 * further off the corner; drop the arm and the bend to make it shorter.
 */
const RAIL_BOX = 44
const RAIL_INSET = 10
const RAIL_ARM = 8
const RAIL_BEND = 10

/** Down the right edge, round the corner, back along the bottom. */
const railPath = (() => {
  const far = RAIL_BOX - RAIL_INSET
  const start = far - RAIL_BEND - RAIL_ARM
  return `M ${far} ${start} V ${far - RAIL_BEND}` +
    ` A ${RAIL_BEND} ${RAIL_BEND} 0 0 1 ${far - RAIL_BEND} ${far} H ${start}`
})()

/** Half the ×'s width and height, in the same units. */
const CROSS_HALF = 6

/**
 * The × that replaces the rail while the overview is open — the same hairline,
 * crossed. It sits on the centre the bend is struck from, which is the inside
 * of the curve: further off the corner than the rail's own reach, and held by
 * the arc rather than pushed into it. Two strokes crossing read heavier than
 * one, so it is drawn a touch lighter (`--overview-cross-weight`).
 */
const crossPath = (() => {
  const mid = RAIL_BOX - RAIL_INSET - RAIL_BEND
  const lo = mid - CROSS_HALF
  const hi = mid + CROSS_HALF
  return `M ${lo} ${lo} L ${hi} ${hi} M ${hi} ${lo} L ${lo} ${hi}`
})()

type Tile = { item: CanvasItem; width: number; height: number }

/**
 * How big each viz is drawn, and in how many columns.
 *
 * Every viz keeps its aspect ratio, so a cell is rarely filled; what the grid
 * can choose is the column count. It picks the one that draws the most ink —
 * the total area the visualizations end up covering — which is what "take the
 * available space" means when the boxes are different shapes: a row of tall
 * infographics wants more columns than a row of wide drawings, and the
 * mixture lands wherever it lands.
 *
 * A screenful is at most `MAX_COLS` × `MAX_ROWS`, and never cells under
 * `MIN_CELL`. Beyond twelve viz the rows carry on below the fold: the cell
 * height is always a third of the window, so a screenful is three rows
 * wherever the scroll happens to be.
 */
function fitGrid(items: CanvasItem[], availW: number, availH: number) {
  const n = items.length
  // Whole pixels, always rounded down: the grid is laid out at exactly these
  // sizes, and half a pixel over per row is enough to overflow the window and
  // have the top and bottom rows clipped.
  const perCol = (cols: number) => Math.floor((availW - GAP * (cols - 1)) / cols)
  const perRow = (rows: number) => Math.floor((availH - GAP * (rows - 1)) / rows)

  const colCap = Math.max(
    1,
    Math.min(MAX_COLS, n, Math.floor((availW + GAP) / (MIN_CELL + GAP))),
  )
  const rowCap = Math.max(
    1,
    Math.min(MAX_ROWS, Math.floor((availH + GAP) / (MIN_CELL + GAP))),
  )
  /**
   * The fewest columns that still fit everything on one screenful. Searching
   * from here is what keeps the grid from choosing to scroll: with twelve viz
   * it is four columns of three, not three columns of four with a row hidden
   * below the fold. Past `colCap * rowCap` viz nothing fits, and this clamps
   * to the widest layout — the one that needs the least scrolling.
   */
  const minCols = Math.min(colCap, Math.max(1, Math.ceil(n / rowCap)))

  let best = { cols: colCap, cellW: perCol(colCap), cellH: perRow(rowCap), ink: -1 }
  for (let cols = minCols; cols <= colCap; cols++) {
    const cellW = perCol(cols)
    // Rows past the third are below the fold and take no height from the ones
    // on screen, so the cell height comes from the rows a screenful holds.
    const cellH = perRow(Math.min(rowCap, Math.ceil(n / cols)))
    if (cellW <= 0 || cellH <= 0) continue
    let ink = 0
    for (const item of items) {
      const scale = Math.min(cellW / item.width, cellH / item.height)
      ink += item.width * scale * (item.height * scale)
    }
    if (ink > best.ink) best = { cols, cellW, cellH, ink }
  }

  const tiles: Tile[] = items.map((item) => {
    const scale = Math.min(best.cellW / item.width, best.cellH / item.height)
    return {
      item,
      width: Math.floor(item.width * scale),
      height: Math.floor(item.height * scale),
    }
  })
  return { cols: best.cols, cellW: best.cellW, cellH: best.cellH, tiles }
}

/** The window, which is all the room the overlay has. */
function availableSize() {
  return {
    width: Math.max(MIN_CELL, window.innerWidth - PAD * 2),
    height: Math.max(MIN_CELL, window.innerHeight - PAD * 2),
  }
}

/**
 * Every visualization at once, as a grid, from the bottom-right corner.
 *
 * A hot corner in the Mac sense: the pointer reaching the corner is the whole
 * gesture — no click, no button to find. It opens over the canvas and stays
 * until it is dismissed (Escape, the corner it came from, the space around the
 * tiles) or until a tile is picked, which flies the camera to that viz, since
 * going somewhere is what an overview is for.
 *
 * The tiles are the canvas's own renderings scaled down (`VizThumbnail`), each
 * at its own aspect ratio, sized by `fitGrid` to use up the window.
 *
 * It is nothing at all while the canvas is empty: there is no overview of no
 * slides, and the corner would be a mark that opens a blank screen.
 */
export function VizOverview() {
  const items = useAtomValue(itemsAtom)
  const activeId = useAtomValue(focusedVizIdAtom)
  const focusItem = useSetAtom(focusItemAtom)
  const [open, setOpen] = useState(false)
  /**
   * True while the overview is on its way out: dismissed, but still on the
   * page for the length of the fade. The overlay is mounted when either this
   * or `open` is set.
   */
  const [closing, setClosing] = useState(false)
  const [size, setSize] = useState(availableSize)
  /**
   * False from the moment the overview is dismissed until the pointer has
   * left the corner (`REARM_DISTANCE`).
   *
   * Closing happens with the pointer sitting in the corner — that is where the
   * × is — and the corner takes pointer events back the instant the overlay
   * unmounts, which the browser reports as the pointer entering it. Without
   * this the overview reopened under the click that closed it.
   */
  const [armed, setArmed] = useState(true)

  // Slide order, not z-order: the order the server made them in, which is the
  // order they were talked about. `itemsAtom`'s own order moves with the
  // z-order (a drag raises an item to the end), which would shuffle the grid
  // under the pointer. A stable sort, so viz created in the same millisecond
  // keep server order.
  const slides = useMemo(
    () => [...items].sort((a, b) => a.createdAt - b.createdAt),
    [items],
  )

  const { cols, cellW, cellH, tiles } = useMemo(
    () => fitGrid(slides, size.width, size.height),
    [slides, size.width, size.height],
  )

  /**
   * Opening measures the window there and then, rather than in an effect: it
   * may have been resized since the last time the overlay was up, and the
   * tile sizes are computed from it, so a stale measurement would be visible
   * as one wrong frame.
   */
  function show() {
    setSize(availableSize())
    setOpen(true)
    setClosing(false)
    setArmed(false)
  }

  /** Every way out of the overview goes through here, so every one latches. */
  function hide() {
    setOpen(false)
    setClosing(true)
    setArmed(false)
  }

  // The fade out: the overlay stays mounted, marked `is-closing`, until it has
  // finished. Reopening in the middle cancels it — `show` clears the flag, so
  // this effect's cleanup drops the timer and the overlay transitions back up
  // from wherever it had faded to.
  useEffect(() => {
    if (!closing) return
    const timer = setTimeout(() => setClosing(false), FADE_MS)
    return () => clearTimeout(timer)
  }, [closing])

  /**
   * What the corner does: one gesture, both ways. Latching on the way in as
   * well as on the way out is what makes that safe — the pointer is sitting
   * in the corner the moment the overview opens, and without the latch the
   * smallest twitch out of the square and back would shut it again.
   */
  function toggle() {
    if (open) hide()
    else show()
  }

  // Re-arming: the pointer getting clear of the corner is what makes hovering
  // it mean "open" again. Measured from the bottom-right of the window rather
  // than from the button, so it does not matter that the button is 44 px and
  // the gesture is a corner.
  useEffect(() => {
    if (armed) return
    const onMove = (e: PointerEvent) => {
      const dx = window.innerWidth - e.clientX
      const dy = window.innerHeight - e.clientY
      if (Math.hypot(dx, dy) > REARM_DISTANCE) setArmed(true)
    }
    window.addEventListener('pointermove', onMove)
    return () => window.removeEventListener('pointermove', onMove)
  }, [armed])

  // Resizes while it is up. Only subscribed while open: the window size is
  // nothing to the rest of the app.
  useEffect(() => {
    if (!open) return
    const onResize = () => setSize(availableSize())
    window.addEventListener('resize', onResize)
    return () => window.removeEventListener('resize', onResize)
  }, [open])

  // Escape, from wherever the focus happens to be — the overlay is opened by a
  // pointer that never clicked anything, so nothing in it is focused.
  useEffect(() => {
    if (!open) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.stopPropagation()
        hide()
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [open])

  // Set on the active tile only, so there is never a stale element to scroll
  // to; the grid only scrolls when there are more viz than fit.
  const activeRef = useRef<HTMLButtonElement | null>(null)
  useEffect(() => {
    if (open) activeRef.current?.scrollIntoView({ block: 'nearest' })
  }, [open, activeId])

  // Nothing on the canvas means no corner and no overlay — so an overview left
  // open while the last viz is being redrawn (a viz going back to `generating`
  // leaves the canvas for a moment) comes back with it, which is what someone
  // who never dismissed it is waiting for.
  if (slides.length === 0) return null

  return (
    <>
      {/* The corner, in both states: the mark that opens the overview and the
          × that closes it are one square in one place, above the overlay. The
          pointer reaching it is the whole gesture either way — a click is
          there for anyone who would rather click, and does the same thing. */}
      <button
        type='button'
        className='overview-corner'
        aria-label={open ? 'Close overview' : 'Show all visualizations'}
        aria-expanded={open}
        // Only once the pointer has been clear of the corner since the last
        // time it acted (`REARM_DISTANCE`). A click or Tab always acts.
        onPointerEnter={() => armed && toggle()}
        onFocus={show}
        onClick={toggle}
        // The canvas pans on any pointer press that reaches it.
        onPointerDown={(e) => e.stopPropagation()}
      >
        {/* One mark in two states, drawn here rather than taken from an icon
            set so the × is the same hairline as the rail: same weight, same
            rounded ends, same place. Weight and colour are CSS
            (`.overview-corner-rail` in `vizoverview.css`); `non-scaling-stroke`
            keeps the hairline a hairline whatever the square's size, so only
            its reach follows. */}
        <svg
          className={`overview-corner-rail${open ? ' is-cross' : ''}`}
          viewBox={`0 0 ${RAIL_BOX} ${RAIL_BOX}`}
          aria-hidden='true'
          focusable='false'
        >
          <path d={open ? crossPath : railPath} vectorEffect='non-scaling-stroke' />
        </svg>
      </button>

      {(open || closing) && (
        <div
          className={`overview${closing ? ' is-closing' : ''}`}
          role='dialog'
          aria-modal='true'
          aria-label='All visualizations'
          // The backdrop dismisses; a tile stops the press reaching it.
          onPointerDown={(e) => {
            e.stopPropagation()
            if (e.target === e.currentTarget) hide()
          }}
        >
          <div
            className='overview-grid'
            style={{
              gridTemplateColumns: `repeat(${cols}, ${cellW}px)`,
              gridAutoRows: `${cellH}px`,
              // How wide a title pill may get. A tile in the first or last
              // column is centred `PAD + cellW / 2` from the window edge, and
              // the pill is centred on the tile, so twice that (less a
              // margin) is the widest one that cannot reach the edge.
              '--overview-label-max': `${cellW + PAD * 2 - 16}px`,
            } as CSSProperties}
            onPointerDown={(e) => {
              if (e.target === e.currentTarget) hide()
            }}
          >
            {tiles.map(({ item, width, height }, i) => {
              const active = item.id === activeId
              const label = item.title || `Slide ${i + 1}`
              return (
                <button
                  key={item.id}
                  ref={active ? activeRef : null}
                  type='button'
                  className='overview-tile'
                  data-page-style={item.pageStyle}
                  style={{ width, height }}
                  // Nothing marks the camera's slide to the eye any more; it
                  // is still what the grid scrolls to when it opens, and still
                  // announced to a screen reader.
                  aria-current={active ? 'true' : undefined}
                  // No `title`: the browser's own tooltip would cover the
                  // picture a moment after the pill has already named it.
                  aria-label={label}
                  onClick={() => {
                    focusItem(item)
                    hide()
                  }}
                >
                  <span className='overview-tile-frame' aria-hidden='true'>
                    <VizThumbnail item={item} />
                  </span>
                  <span className='overview-tile-label'>{label}</span>
                </button>
              )
            })}
          </div>

        </div>
      )}
    </>
  )
}
