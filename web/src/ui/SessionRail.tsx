import { useCallback, useEffect, useRef, useState } from 'react'
import { deleteSession, listSessions, type SessionSummary } from '../session/api'
import './sessionrail.css'

/** How many canvases the rail shows. One page, no paging: it is a shortcut. */
const LIMIT = 12
/** Refetch on hover if the list is older than this. */
const STALE_MS = 30_000

/** "just now" / "4m" / "3h" / "2d" — short enough to sit beside a title. */
function ago(iso: string): string {
  const ms = Date.now() - new Date(iso).getTime()
  if (!Number.isFinite(ms)) return ''
  const min = Math.floor(ms / 60_000)
  if (min < 1) return 'just now'
  if (min < 60) return `${min}m`
  const hours = Math.floor(min / 60)
  if (hours < 24) return `${hours}h`
  const days = Math.floor(hours / 24)
  if (days < 7) return `${days}d`
  return `${Math.floor(days / 7)}w`
}

/**
 * Recent canvases, on the left edge: a hairline until the pointer (or the
 * keyboard) reaches it, then a list that slides out over the canvas.
 *
 * Collapsed, only a ~32 px strip takes pointer events — wide enough that the
 * rail opens as the pointer nears the edge, narrow enough that the canvas
 * keeps the rest of it, so panning and dragging elsewhere are unaffected.
 *
 * The list is prefetched on mount, at `priority: 'low'` — the browser is what
 * keeps it out of the way of the session request and the WebSocket handshake,
 * which are what the user is actually waiting for. It does not wait for
 * `currentId`: the list is the same whichever canvas this page is on, and
 * waiting put the request behind a session round trip the user was already
 * waiting out, so the rail could still be empty when they reached the edge.
 * Opening it before the list lands shows "Loading…", and hovering refetches
 * once the list is stale.
 *
 * Rows are plain links to `/c/{id}`: a full page load is what reopens a
 * canvas cleanly (`useSession` reads the id from the URL on mount, and the old
 * socket and canvas state go with the page).
 */
export function SessionRail({ currentId }: { currentId?: string | null }) {
  const [sessions, setSessions] = useState<SessionSummary[] | null>(null)
  const [error, setError] = useState<string | null>(null)
  /** Ids with a delete in flight: their row is greyed and its × inert. */
  const [deleting, setDeleting] = useState<ReadonlySet<string>>(new Set())
  /** When the list last arrived, for the staleness check. */
  const fetchedAt = useRef(0)
  /** The request in flight, so hover-in/hover-out cannot stack requests. */
  const pending = useRef<Promise<unknown> | null>(null)
  /** Set when the prefetch has run, so it only happens once per page. */
  const prefetched = useRef(false)

  const load = useCallback((background = false) => {
    if (pending.current) return
    if (sessions && Date.now() - fetchedAt.current < STALE_MS) return
    // `nonEmpty`: a blank canvas is created by every page load, and a list of
    // "Untitled discussion" rows with nothing behind them is unreadable — and
    // impossible to tell apart after deleting one.
    pending.current = listSessions({ limit: LIMIT, nonEmpty: true, background })
      .then((page) => {
        setSessions(page.items)
        setError(null)
        fetchedAt.current = Date.now()
      })
      .catch((err: unknown) => {
        setError(err instanceof Error ? err.message : String(err))
      })
      .finally(() => {
        pending.current = null
      })
  }, [sessions])

  // The prefetch: issued on mount, so the list is in hand well before anyone
  // reaches the edge. `priority: 'low'` is the whole of the deference — it
  // leaves the ordering to the browser, which knows what else is in flight,
  // instead of holding the request back on a timer and hoping the user waits.
  //
  // Once per page: the ref survives StrictMode's double mount in dev (nothing
  // here is cancelled on unmount, so the first request still lands), and the
  // effect re-runs on every new `load`, which changes with `sessions`.
  useEffect(() => {
    if (prefetched.current) return
    prefetched.current = true
    load(true)
  }, [load])

  /**
   * Deletes a canvas and drops its row. One click, no confirmation — and the
   * server deletes everything on it, so this cannot be undone.
   *
   * Deleting the canvas this page is on leaves nothing to show: the socket is
   * dead and the state is gone, so go to `/`, which starts a fresh one.
   */
  const remove = useCallback(
    (s: SessionSummary) => {
      setDeleting((ids) => new Set(ids).add(s.id))
      deleteSession(s.id)
        .then(() => {
          if (s.id === currentId) {
            window.location.assign('/')
            return
          }
          setSessions((list) => list?.filter((x) => x.id !== s.id) ?? null)
          setError(null)
        })
        .catch((err: unknown) => {
          setError(`could not delete: ${err instanceof Error ? err.message : String(err)}`)
        })
        .finally(() => {
          setDeleting((ids) => {
            const next = new Set(ids)
            next.delete(s.id)
            return next
          })
        })
    },
    [currentId],
  )

  return (
    <nav
      className='session-rail'
      aria-label='Recent canvases'
      // A refetch for a stale list — and the retry if the prefetch failed.
      onPointerEnter={() => load()}
      onFocus={() => load()}
      // The canvas pans on any pointer press that reaches it.
      onPointerDown={(e) => e.stopPropagation()}
    >
      <span className='session-rail-hit' aria-hidden='true'>
        <span className='session-rail-line' />
      </span>
      <div className='session-rail-panel'>
        <p className='session-rail-head'>Recent</p>
        {error && <p className='session-rail-note'>{error}</p>}
        {!error && sessions === null && <p className='session-rail-note'>Loading…</p>}
        {!error && sessions?.length === 0 && <p className='session-rail-note'>No earlier canvases</p>}
        <ul>
          {sessions?.map((s) => {
            const current = s.id === currentId
            const busy = deleting.has(s.id)
            return (
              <li key={s.id} className={`session-rail-item${busy ? ' is-busy' : ''}`}>
                <a
                  className={`session-rail-row${current ? ' is-current' : ''}`}
                  href={`/c/${encodeURIComponent(s.id)}`}
                  aria-current={current ? 'page' : undefined}
                  title={current ? `${s.title} (this canvas)` : s.title}
                >
                  <span className='session-rail-title'>{s.title}</span>
                  <time className='session-rail-when' dateTime={s.updated_at}>
                    {ago(s.updated_at)}
                  </time>
                </a>
                {/* Sits over the age, which fades out on hover. A sibling of
                    the link, not a child: a button inside an anchor is
                    invalid, and nesting would make the whole row deletable. */}
                <button
                  type='button'
                  className='session-rail-delete'
                  disabled={busy}
                  title={`Delete “${s.title}”`}
                  aria-label={`Delete ${s.title}`}
                  onClick={() => remove(s)}
                >
                  <svg viewBox='0 0 16 16' aria-hidden='true' focusable='false'>
                    <path
                      d='M4.5 4.5l7 7m0-7l-7 7'
                      fill='none'
                      stroke='currentColor'
                      strokeWidth='1.6'
                      strokeLinecap='round'
                    />
                  </svg>
                </button>
              </li>
            )
          })}
        </ul>
      </div>
    </nav>
  )
}
