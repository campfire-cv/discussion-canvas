import { useAtomValue } from 'jotai'
import { uploadsAtom, type Upload } from '../session/uploads'
import './uploadstatus.css'

/**
 * What the dropped files are doing, bottom-left, as plain text.
 *
 * Deliberately the smallest thing that answers "did that work?": no progress
 * bar, no card, no dismiss button. Lines clear themselves
 * (`session/uploads.ts`), so the corner is empty whenever nothing is in
 * flight — which is nearly always.
 */
export function UploadStatus() {
  const uploads = useAtomValue(uploadsAtom)
  if (uploads.length === 0) return null

  return (
    <div className='upload-status' role='status' aria-live='polite'>
      {uploads.map((u) => (
        <p key={u.key} className={`upload-status__line upload-status__line--${u.stage}`}>
          {describe(u)}
        </p>
      ))}
    </div>
  )
}

function describe(u: Upload): string {
  switch (u.stage) {
    case 'uploading':
      return `uploading ${u.name} ${percent(u)}%`
    case 'reading':
      return `reading ${u.name}…`
    case 'ready':
      return `${u.name} read`
    case 'failed':
      return `${u.name} — ${u.detail ?? 'failed'}`
  }
}

/** Whole percent, and never 100 until the server has actually taken it. */
function percent(u: Upload): number {
  if (u.size <= 0) return 0
  return Math.min(99, Math.floor((u.sent / u.size) * 100))
}
