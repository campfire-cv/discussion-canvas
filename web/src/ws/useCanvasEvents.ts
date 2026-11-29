import { useSetAtom } from 'jotai'
import { useEffect } from 'react'
import {
  applyLayoutAtom,
  applySnapshotAtom,
  focusVizAtom,
  removeVizAtom,
  setActiveTopicAtom,
  setAgentStatusAtom,
  upsertVizAtom,
} from '../canvas/atoms'
import { applyDocumentAtom } from '../session/uploads'
import { CLIENT_ID } from './clientId'
import type {
  AgentStatusPayload,
  CanvasSnapshot,
  DocumentUpdatedPayload,
  ErrorPayload,
  LayoutUpdatedPayload,
  ServerEvent,
  TopicSetPayload,
  VizCreatedPayload,
  VizFocusPayload,
  VizRemovedPayload,
  VizReplacedPayload,
  VizUpdatedPayload,
} from './protocol'

/**
 * Applies the session's server events to the canvas.
 *
 * The server is the source of truth: this only ever hands events to the
 * canvas actions, and the canvas renders what they say. The first frame is
 * always `canvas.snapshot`; everything after it is a delta.
 *
 * Gap detection: persisted events are gapless, so a `seq` that skips means a
 * frame was missed and the canvas asks for a fresh snapshot. `ephemeral`
 * frames (partial transcripts, per-client errors) reuse the latest seq and are
 * excluded from the count.
 */
export function useCanvasEvents(socket: WebSocket | null): void {
  const applySnapshot = useSetAtom(applySnapshotAtom)
  const setActiveTopic = useSetAtom(setActiveTopicAtom)
  const setAgentStatus = useSetAtom(setAgentStatusAtom)
  const upsertViz = useSetAtom(upsertVizAtom)
  const removeViz = useSetAtom(removeVizAtom)
  const focusViz = useSetAtom(focusVizAtom)
  const applyLayout = useSetAtom(applyLayoutAtom)
  const applyDocument = useSetAtom(applyDocumentAtom)

  useEffect(() => {
    if (!socket) return

    // -1 until the first snapshot: nothing to compare a seq against yet.
    let lastSeq = -1

    const onMessage = (message: MessageEvent) => {
      if (typeof message.data !== 'string') return // audio never comes back
      let event: ServerEvent
      try {
        event = JSON.parse(message.data) as ServerEvent
      } catch {
        console.warn('[ws] dropped a frame that was not JSON')
        return
      }

      if (!event.ephemeral && event.type !== 'canvas.snapshot') {
        if (lastSeq >= 0 && event.seq > lastSeq + 1 && socket.readyState === WebSocket.OPEN) {
          console.warn(`[ws] seq gap: ${lastSeq} → ${event.seq}, asking for a snapshot`)
          socket.send(JSON.stringify({ type: 'snapshot.request' }))
        }
        lastSeq = Math.max(lastSeq, event.seq)
      }

      switch (event.type) {
        case 'canvas.snapshot': {
          const snap = event.payload as CanvasSnapshot
          lastSeq = snap.seq
          applySnapshot(snap)
          break
        }
        case 'topic.set':
          setActiveTopic((event.payload as TopicSetPayload).topic.title)
          break
        case 'viz.created':
          upsertViz((event.payload as VizCreatedPayload).viz)
          break
        case 'viz.updated':
          upsertViz((event.payload as VizUpdatedPayload).viz)
          break
        case 'viz.replaced':
          upsertViz((event.payload as VizReplacedPayload).viz)
          break
        case 'viz.removed':
          removeViz((event.payload as VizRemovedPayload).viz_id)
          break
        case 'viz.focus':
          focusViz((event.payload as VizFocusPayload).viz_id)
          break
        case 'layout.updated': {
          const layout = event.payload as LayoutUpdatedPayload
          // Our own report, fanned back out. Applying it would be harmless but
          // pointless; what it must not do is look like news.
          if (layout.client_id === CLIENT_ID) break
          applyLayout(layout)
          break
        }
        case 'agent.status':
          setAgentStatus((event.payload as AgentStatusPayload).status)
          break
        // A file dropped here: the second half of its corner status, now that
        // the bytes are the server's problem (`session/uploads.ts`).
        case 'document.updated':
          applyDocument((event.payload as DocumentUpdatedPayload).document)
          break
        case 'error': {
          const err = event.payload as ErrorPayload
          console.warn(`[ws] server error: ${err.code} — ${err.message}`)
          break
        }
        default:
          // transcript, topic.updated, agent.say, asset.*, pong: nothing on the
          // canvas depends on them yet.
          break
      }
    }

    socket.addEventListener('message', onMessage)
    return () => socket.removeEventListener('message', onMessage)
  }, [
    socket,
    applySnapshot,
    setActiveTopic,
    setAgentStatus,
    upsertViz,
    removeViz,
    focusViz,
    applyLayout,
    applyDocument,
  ])
}
