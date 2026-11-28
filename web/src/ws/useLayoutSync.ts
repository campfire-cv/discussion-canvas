import { useAtomValue, useSetAtom, useStore } from 'jotai'
import { useEffect } from 'react'
import {
  itemsAtom,
  layoutDueAtom,
  layoutSentAtom,
  layoutVersionAtom,
} from '../canvas/atoms'
import { placementsOf } from '../canvas/layout'
import { CLIENT_ID } from './clientId'
import type { ClientMessage } from './protocol'

/**
 * How long the canvas has to sit still before the layout is reported.
 *
 * Long enough that a drag is one message rather than one per frame, and that
 * the two or three viz of a batch arriving together are reported once. Short
 * enough that a reload a moment after a drag still finds the new position.
 */
const SETTLE_MS = 250

/**
 * Reports where the canvas put things, which is the one piece of state the
 * frontend owns (per CLAUDE.md: the server owns content and ids, the FE owns
 * layout). Without this a session's positions lived and died in the tab.
 *
 * It sends the whole canvas each time, stamped with `CLIENT_ID` so the echo
 * that comes back can be ignored, and a `base_version` so the server can spot
 * two clients arranging the same canvas at once.
 *
 * Nothing is sent while the socket is down: the flag stays up and
 * `useSession`'s reconnect hands over a new socket, which re-runs this.
 */
export function useLayoutSync(socket: WebSocket | null): void {
  const store = useStore()
  const due = useAtomValue(layoutDueAtom)
  const sent = useSetAtom(layoutSentAtom)

  useEffect(() => {
    if (!socket || !due || socket.readyState !== WebSocket.OPEN) return

    const timer = setTimeout(() => {
      // Read the canvas now, not when the report was owed: this is the point of
      // waiting, and a placement for a viz that has since gone would make the
      // server reject the message whole (`unknown_viz`).
      const placements = placementsOf(store.get(itemsAtom))
      sent()
      if (placements.length === 0) return
      const message: ClientMessage = {
        type: 'layout.update',
        placements,
        reason: due,
        client_id: CLIENT_ID,
        base_version: store.get(layoutVersionAtom),
      }
      socket.send(JSON.stringify(message))
    }, SETTLE_MS)

    return () => clearTimeout(timer)
  }, [socket, due, store, sent])
}
