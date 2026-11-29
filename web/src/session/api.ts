/**
 * The session REST calls from `docs/frontend-integration.md`.
 *
 * Everything is same-origin: in dev Vite proxies `/api` and `/ws` to the Go
 * server (`VITE_PROXY_TARGET`, default `http://localhost:8080`), so there is
 * no base URL to configure and no CORS.
 */

/** A timestamped piece of seed context, as the server records it. */
export type ContextEntry = {
  text?: string
  urls?: string[]
  added_at: string
}

/** Optional seed context for a new canvas. */
export type SessionContext = {
  text?: string
  urls?: string[]
}

export type SessionStatus = 'idle' | 'listening' | 'ended'

/** `SessionSummary` in `api/openapi.yaml` — one row of the session list. */
export type SessionSummary = {
  id: string
  title: string
  status: SessionStatus
  created_at: string
  updated_at: string
  topic_count: number
  viz_count: number
}

/** A page of `GET /api/sessions`; `next_cursor` is null on the last page. */
export type SessionPage = {
  items: SessionSummary[]
  next_cursor: string | null
}

/** `Session` in `api/openapi.yaml`. */
export type Session = SessionSummary & {
  context: ContextEntry[]
  /** Path of the session WebSocket, e.g. `/ws/sessions/s_8f2kq1`. */
  ws_url: string
}

/** An `{ error: { code, message } }` response from the server. */
export class ApiError extends Error {
  readonly status: number
  readonly code: string

  constructor(status: number, code: string, message: string) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.code = code
  }
}

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await fetch(path, {
    ...init,
    headers: { accept: 'application/json', ...init?.headers },
  })
  if (!res.ok) throw await apiError(res)
  return (await res.json()) as T
}

async function apiError(res: Response): Promise<ApiError> {
  // The server answers errors as { error: { code, message } }, but a proxy or
  // a crash can return anything, so fall back to the status line.
  let code = 'http_' + res.status
  let message = res.statusText || `request failed with ${res.status}`
  try {
    const body = (await res.json()) as { error?: { code?: string; message?: string } }
    if (body.error?.code) code = body.error.code
    if (body.error?.message) message = body.error.message
  } catch {
    // not JSON; keep the status line
  }
  return new ApiError(res.status, code, message)
}

/**
 * `POST /api/sessions` — a new canvas. An empty body is a blank one; pass a
 * title or seed context to start the agent off with something.
 */
export function createSession(init: { title?: string; context?: SessionContext } = {}): Promise<Session> {
  return request<Session>('/api/sessions', {
    method: 'POST',
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify(init),
  })
}

/**
 * `GET /api/sessions` — earlier canvases, newest first. Pass the previous
 * page's `next_cursor` to get the next page. Open one with `getSession(id)`.
 *
 * `nonEmpty` leaves out the canvases with nothing on them: every load of a
 * blank canvas creates a session, so a list meant for people wants it.
 *
 * `background` marks the request `priority: 'low'`, so the browser lets the
 * session's own `POST`/`GET` and the WebSocket handshake go first. Nobody is
 * waiting on this list: it only fills a panel that is closed.
 */
export function listSessions(
  opts: { limit?: number; cursor?: string; nonEmpty?: boolean; background?: boolean } = {},
): Promise<SessionPage> {
  const q = new URLSearchParams()
  if (opts.limit !== undefined) q.set('limit', String(opts.limit))
  if (opts.cursor) q.set('cursor', opts.cursor)
  if (opts.nonEmpty) q.set('nonempty', 'true')
  const qs = q.toString()
  return request<SessionPage>(
    '/api/sessions' + (qs ? '?' + qs : ''),
    opts.background ? { priority: 'low' } : undefined,
  )
}

/** `GET /api/sessions/{id}` — reopen a canvas. Rejects with 404 if unknown. */
export function getSession(id: string): Promise<Session> {
  return request<Session>(`/api/sessions/${encodeURIComponent(id)}`)
}

/**
 * `DELETE /api/sessions/{id}` — removes the canvas and everything on it
 * (topics, visualizations, transcript, assets). Not undoable. Rejects with
 * 404 if it is already gone.
 */
export async function deleteSession(id: string): Promise<void> {
  const res = await fetch(`/api/sessions/${encodeURIComponent(id)}`, { method: 'DELETE' })
  if (!res.ok) throw await apiError(res)
}

/**
 * The absolute `ws(s)://` URL for a session's socket.
 *
 * `ws_url` is a path, so it resolves against the page — which keeps the
 * socket on the same origin as the page and the dev proxy. Pass `afterSeq` to
 * replay the events missed since that seq instead of taking a fresh snapshot.
 */
export function socketUrl(session: Session, afterSeq?: number): string {
  const url = new URL(session.ws_url, window.location.href)
  url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:'
  if (afterSeq !== undefined) url.searchParams.set('after_seq', String(afterSeq))
  return url.toString()
}
