import { atom } from 'jotai'
import type { CanvasDocument } from '../ws/protocol'
import { uploadDocument } from './documents'

/**
 * Files dropped on the canvas, and how far along each one is.
 *
 * Two halves of one life: this client watches the bytes go out (`uploading`),
 * then the server takes over and the rest arrives as `document.updated`
 * events — the agent reading and summarising it (`reading`), then `ready` or
 * `failed`. Both halves are one line in the corner (`ui/UploadStatus.tsx`),
 * because to the person who dropped the file it is one act.
 */

export type UploadStage = 'uploading' | 'reading' | 'ready' | 'failed'

export type Upload = {
  /** Local id: the document id only exists once the server has accepted it. */
  key: string
  name: string
  /** Bytes sent and the file's size, for the percentage. */
  sent: number
  size: number
  stage: UploadStage
  /** `Document.id`, once the 202 comes back — how events find this entry. */
  docId?: string
}

/** How long a finished line stays up before it clears itself. */
const LINGER_MS: Record<'ready' | 'failed', number> = { ready: 3500, failed: 9000 }

let nextKey = 0

export const uploadsAtom = atom<Upload[]>([])

/** Replaces one entry, by key. Nothing else ever writes `uploadsAtom`. */
const patchAtom = atom(null, (get, set, key: string, patch: Partial<Upload>) => {
  set(uploadsAtom, get(uploadsAtom).map((u) => (u.key === key ? { ...u, ...patch } : u)))
})

const dismissAtom = atom(null, (get, set, key: string) => {
  set(uploadsAtom, get(uploadsAtom).filter((u) => u.key !== key))
})

/**
 * Settles a line and starts its clock.
 *
 * The reason for a failure is logged rather than shown: the corner says that
 * a document didn't make it, and "502 Bad Gateway" or a MIME sniffing message
 * belongs in the console, for whoever is debugging it.
 */
const finishAtom = atom(null, (get, set, key: string, stage: 'ready' | 'failed', detail?: string) => {
  if (stage === 'failed') {
    const name = get(uploadsAtom).find((u) => u.key === key)?.name ?? 'document'
    console.warn(`[upload] ${name}: ${detail ?? 'failed'}`)
  }
  set(patchAtom, key, { stage })
  window.setTimeout(() => set(dismissAtom, key), LINGER_MS[stage])
})

/**
 * Uploads run one at a time, however many were dropped at once: each one
 * starts an agent turn on the session, and three documents racing into the
 * same canvas would have the agent opening three discussions over each other.
 */
let queue: Promise<void> = Promise.resolve()

/**
 * The drop itself: one line per file, then the queue.
 *
 * `sessionId` is null for the moment between the page loading and the session
 * coming back, which is a real window for a fast drop — the file is refused
 * rather than silently dropped on the floor.
 */
export const dropFilesAtom = atom(
  null,
  (get, set, { sessionId, files }: { sessionId: string | null; files: File[] }) => {
    if (files.length === 0) return

    const queued = files.map((file) => ({
      file,
      entry: {
        key: `u_${nextKey++}`,
        name: file.name || 'document',
        sent: 0,
        size: file.size,
        stage: 'uploading' as UploadStage,
      },
    }))
    set(uploadsAtom, [...get(uploadsAtom), ...queued.map((q) => q.entry)])

    if (!sessionId) {
      for (const { entry } of queued) {
        set(finishAtom, entry.key, 'failed', 'the canvas is still opening')
      }
      return
    }

    for (const { file, entry } of queued) {
      queue = queue.then(async () => {
        try {
          const doc = await uploadDocument(sessionId, file, {
            onProgress: (sent, total) => set(patchAtom, entry.key, { sent, size: total }),
          })
          // 202: the bytes are in and the agent has started reading. The
          // document id is what `document.updated` will arrive under.
          set(patchAtom, entry.key, { stage: 'reading', docId: doc.id, sent: entry.size })
        } catch (err) {
          set(finishAtom, entry.key, 'failed', err instanceof Error ? err.message : String(err))
        }
      })
    }
  },
)

/**
 * A `document.updated` event, folded into the line it belongs to.
 *
 * Normally found by `docId`. The fallback is for the race the server's own
 * ordering creates: it emits `document.updated` with `status: reading` from
 * inside the upload request, so that event can reach us *before* the 202 that
 * tells us the document's id. An active line for a file of the same name with
 * no id yet is that upload, so it adopts the id.
 *
 * A document from another tab, or one from a page load before this one,
 * matches nothing and is ignored — this corner reports what *was dropped
 * here*, not everything the session holds.
 */
export const applyDocumentAtom = atom(null, (get, set, doc: CanvasDocument) => {
  const uploads = get(uploadsAtom)
  let mine = uploads.find((u) => u.docId === doc.id)
  if (!mine) {
    const waiting = uploads.filter((u) => !u.docId && u.name === doc.name && u.stage !== 'failed')
    if (waiting.length !== 1) return
    mine = waiting[0]
    set(patchAtom, mine.key, { docId: doc.id })
  }

  if (doc.status === 'reading') {
    set(patchAtom, mine.key, { stage: 'reading', sent: mine.size })
    return
  }
  set(finishAtom, mine.key, doc.status, doc.status_detail)
})
