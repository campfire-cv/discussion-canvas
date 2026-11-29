import { useAtomValue } from 'jotai'
import { uploadsAtom, type Upload, type UploadStage } from '../session/uploads'
import './uploadstatus.css'

/**
 * What the dropped files are doing, bottom-left, as plain text.
 *
 * Counts, not names: the person just dropped the files and knows what they
 * were, so the only question this corner answers is whether they are getting
 * through. Nor does it carry the server's reason for a failure — "502 Bad
 * Gateway" in the corner of a canvas is noise. Failures go to the console
 * (`session/uploads.ts`) where a developer can read them.
 *
 * One line per stage, so two files dropped together are one line while they
 * upload, and split only if one of them fails. Lines clear themselves, so the
 * corner is empty whenever nothing is in flight — which is nearly always.
 */
export function UploadStatus() {
  const uploads = useAtomValue(uploadsAtom)
  if (uploads.length === 0) return null

  return (
    <div className='upload-status' role='status' aria-live='polite'>
      {STAGES.map((stage) => {
        const group = uploads.filter((u) => u.stage === stage)
        if (group.length === 0) return null
        return (
          <p key={stage} className={`upload-status__line upload-status__line--${stage}`}>
            {describe(stage, group)}
          </p>
        )
      })}
    </div>
  )
}

/** Reading order, top to bottom: where a file is in its life. */
const STAGES: UploadStage[] = ['uploading', 'reading', 'ready', 'failed']

function describe(stage: UploadStage, group: Upload[]): string {
  const n = group.length
  switch (stage) {
    case 'uploading':
      return `uploading ${documents(n)} ${percent(group)}%`
    case 'reading':
      return `reading ${documents(n)}…`
    case 'ready':
      return `${documents(n)} read`
    case 'failed':
      return n === 1 ? '1 document upload failed' : `${n} document uploads failed`
  }
}

function documents(n: number): string {
  return n === 1 ? '1 document' : `${n} documents`
}

/**
 * How far the batch has got, by bytes rather than by file — so one line moves
 * evenly instead of jumping as each file lands. Never 100 until the server
 * has actually taken them.
 */
function percent(group: Upload[]): number {
  const size = group.reduce((t, u) => t + u.size, 0)
  if (size <= 0) return 0
  const sent = group.reduce((t, u) => t + u.sent, 0)
  return Math.min(99, Math.floor((sent / size) * 100))
}
