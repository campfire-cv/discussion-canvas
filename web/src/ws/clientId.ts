/**
 * This tab's id, for the round trips the server broadcasts back.
 *
 * The server fans `layout.updated` out to every client of the session,
 * including the one that sent the `layout.update`. Stamping the report with an
 * id lets this tab recognise its own echo and ignore it, instead of applying
 * positions it already has — and, worse, re-reporting them.
 *
 * Per tab, not per session: two tabs on the same canvas are two clients, and
 * each has to see the other's moves.
 */
export const CLIENT_ID = globalThis.crypto?.randomUUID?.() ??
  `c_${Math.random().toString(36).slice(2, 10)}`
