import { useEffect, useRef, useState } from 'react'
import {
  createSession,
  getSession,
  socketUrl,
  type Session,
  type SessionContext,
} from './api'

export type ConnectionStatus =
  /** Asking the server for a session (`POST`/`GET /api/sessions`). */
  | 'creating'
  /** Session in hand, WebSocket handshaking. */
  | 'connecting'
  /** Socket open; the snapshot and events are flowing. */
  | 'open'
  /** Socket closed — by us on unmount, or by the server/network. */
  | 'closed'
  /** No session, or the socket never came up. `error` says why. */
  | 'failed'

/** Where the canvas id lives in the URL: `/c/{sessionId}`. */
const ROUTE = /^\/c\/([A-Za-z0-9_-]+)\/?$/

/**
 * Reconnect backoff, in ms. A dev-server restart or a flaky network closes the
 * socket without a close frame (the browser reports 1006), and the session
 * outlives it: the server keeps the agent loop for a minute after its last
 * client leaves, and `?after_seq=` replays what was missed. So retry, and only
 * give up after the last of these.
 */
const RETRY_DELAYS = [500, 1000, 2000, 4000, 8000, 8000]

/**
 * The session id this page is for, if it is already in the URL. `?session=`
 * is accepted too, which is what the server's `/dev/mic` page uses.
 */
function sessionIdFromLocation(): string | null {
  const path = ROUTE.exec(window.location.pathname)
  if (path) return path[1]
  return new URLSearchParams(window.location.search).get('session')
}

/** Routes on the session id, so a reload reopens this canvas, not a new one. */
function routeTo(id: string) {
  if (sessionIdFromLocation() === id) return
  const url = new URL(window.location.href)
  url.pathname = `/c/${id}`
  url.searchParams.delete('session')
  window.history.replaceState(null, '', url)
}

function describe(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

/**
 * One canvas session and its live WebSocket.
 *
 * On mount it reopens the session named in the URL, or creates one and routes
 * to it. Then it opens `ws_url` and hands back the socket once it is open —
 * `null` at every other moment, so callers (the mic, the event reader) cannot
 * write to a socket that is not ready.
 *
 * A socket that drops without a clean 1000 is reopened on a backoff, resuming
 * from the last persisted `seq` so the server replays what was missed instead
 * of resending the whole canvas. Callers see `socket` go null and come back as
 * a new object, which is enough for the mic and the event reader to re-attach.
 */
export function useSession(seed: { title?: string; context?: SessionContext } = {}): {
  session: Session | null
  socket: WebSocket | null
  status: ConnectionStatus
  error: string | null
} {
  const [session, setSession] = useState<Session | null>(null)
  const [socket, setSocket] = useState<WebSocket | null>(null)
  const [closed, setClosed] = useState(false)
  const [error, setError] = useState<string | null>(null)
  /** Bumped to reopen the socket; each bump re-runs the socket effect. */
  const [attempt, setAttempt] = useState(0)

  /**
   * The last persisted seq this client has seen, for `?after_seq=` on a
   * reconnect. A ref, not state: it changes with every event and nothing
   * renders from it. `ephemeral` frames reuse the latest seq, so they are
   * skipped.
   */
  const lastSeq = useRef(-1)
  /** How many reconnects have been tried since the last successful open. */
  const retries = useRef(0)

  // Derived rather than its own state: every stage is already visible in the
  // values above, and setting status from inside the effects would mean an
  // extra render per step.
  const status: ConnectionStatus = error
    ? 'failed'
    : socket
      ? 'open'
      : closed
        ? 'closed'
        : session
          ? 'connecting'
          : 'creating'

  // The seed is only read when a session is created, so it must not retrigger
  // the effect: a caller passing an object literal would create a session per
  // render.
  const seedRef = useRef(seed)
  // One request per page load, even though StrictMode mounts twice in dev.
  const pending = useRef<Promise<Session> | null>(null)

  useEffect(() => {
    let cancelled = false
    const id = sessionIdFromLocation()
    pending.current ??= id ? getSession(id) : createSession(seedRef.current)

    pending.current
      .then((next) => {
        if (cancelled) return
        routeTo(next.id)
        setSession(next)
      })
      .catch((err: unknown) => {
        if (cancelled) return
        // A stale id in the URL should not dead-end the page; forget it and
        // let the next mount start a fresh canvas.
        pending.current = null
        setError(`could not open a session: ${describe(err)}`)
      })

    return () => {
      cancelled = true
    }
  }, [])

  useEffect(() => {
    if (!session) return

    // After a drop, ask for the events missed rather than a whole snapshot.
    const resume = lastSeq.current >= 0 ? lastSeq.current : undefined
    const ws = new WebSocket(socketUrl(session, resume))
    // Audio goes out as binary; events come back as text.
    ws.binaryType = 'arraybuffer'
    let open = false
    let gone = false
    let retry: ReturnType<typeof setTimeout> | null = null

    ws.addEventListener('open', () => {
      open = true
      retries.current = 0
      if (!gone) {
        setError(null)
        setSocket(ws)
      }
    })

    // Only to remember where we are, for the replay on reconnect. Applying
    // events is `ws/useCanvasEvents.ts`.
    ws.addEventListener('message', (message: MessageEvent) => {
      if (typeof message.data !== 'string') return
      try {
        const event = JSON.parse(message.data) as { seq?: number; ephemeral?: boolean }
        if (!event.ephemeral && typeof event.seq === 'number' && event.seq > lastSeq.current) {
          lastSeq.current = event.seq
        }
      } catch {
        // not our envelope; the event reader logs it
      }
    })

    ws.addEventListener('close', (ev) => {
      // Our own cleanup: the socket is already forgotten, and closing a
      // CONNECTING socket reports an unclean close that is not a fault.
      if (gone) return
      setSocket(null)

      // 1000 from the server (or our own earlier close) is the end of it.
      if (ev.wasClean && ev.code === 1000 && open) {
        setClosed(true)
        return
      }

      const delay = RETRY_DELAYS[retries.current]
      if (delay === undefined) {
        setError(
          open
            ? `session connection lost (${ev.code}${ev.reason ? `: ${ev.reason}` : ''}) and could not be reopened`
            : 'could not connect to the session',
        )
        return
      }
      console.warn(`[ws] closed (${ev.code}); reconnecting in ${delay} ms`)
      retries.current += 1
      retry = setTimeout(() => setAttempt((n) => n + 1), delay)
    })

    return () => {
      gone = true
      if (retry) clearTimeout(retry)
      setSocket(null)
      ws.close(1000, 'client left')
    }
  }, [session, attempt])

  return { session, socket, status, error }
}
