import type { CanvasDocument } from '../ws/protocol'
import { ApiError } from './api'

/**
 * `POST /api/sessions/{id}/documents` — drop a file on the canvas.
 *
 * `XMLHttpRequest` rather than `fetch`, for the one thing it still does that
 * `fetch` cannot: report how much of the *request* body has gone out. A 15 MB
 * PDF on a slow uplink is seconds of silence otherwise, and the corner status
 * (`ui/UploadStatus.tsx`) exists to fill them.
 *
 * Resolves with the `Document` the server echoes back (202 Accepted) — the
 * agent is only *starting* to read it at that point; the rest arrives as
 * `document.updated` events.
 */

/** `maxDocumentBytes` in `server/internal/api/documents.go`. */
export const MAX_DOCUMENT_BYTES = 15 * 1024 * 1024

export function uploadDocument(
  sessionId: string,
  file: File,
  opts: { note?: string; onProgress?: (sent: number, total: number) => void } = {},
): Promise<CanvasDocument> {
  // Checked here as well as on the server, so an oversized file fails on the
  // spot instead of after a long upload the server will refuse anyway.
  if (file.size > MAX_DOCUMENT_BYTES) {
    return Promise.reject(
      new ApiError(413, 'too_large', `the file is larger than ${MAX_DOCUMENT_BYTES >> 20} MB`),
    )
  }

  const form = new FormData()
  form.append('file', file)
  if (opts.note) form.append('note', opts.note)

  return new Promise<CanvasDocument>((resolve, reject) => {
    const xhr = new XMLHttpRequest()
    xhr.open('POST', `/api/sessions/${encodeURIComponent(sessionId)}/documents`)
    xhr.setRequestHeader('accept', 'application/json')
    // No content-type header: `FormData` sets it, with the multipart boundary.

    xhr.upload.addEventListener('progress', (e) => {
      // `lengthComputable` is false for a chunked body; the file's own size is
      // the right denominator either way.
      opts.onProgress?.(e.loaded, e.lengthComputable ? e.total : file.size)
    })

    xhr.addEventListener('load', () => {
      if (xhr.status >= 200 && xhr.status < 300) {
        try {
          resolve(JSON.parse(xhr.responseText) as CanvasDocument)
        } catch {
          reject(new ApiError(xhr.status, 'invalid_response', 'the server sent a reply we could not read'))
        }
        return
      }
      reject(errorFrom(xhr))
    })

    xhr.addEventListener('error', () => {
      reject(new ApiError(0, 'network_error', 'the upload did not reach the server'))
    })
    xhr.addEventListener('abort', () => {
      reject(new ApiError(0, 'aborted', 'the upload was cancelled'))
    })

    xhr.send(form)
  })
}

/** The server's `{ error: { code, message } }`, or the status line. */
function errorFrom(xhr: XMLHttpRequest): ApiError {
  let code = 'http_' + xhr.status
  let message = xhr.statusText || `the upload failed with ${xhr.status}`
  try {
    const body = JSON.parse(xhr.responseText) as { error?: { code?: string; message?: string } }
    if (body.error?.code) code = body.error.code
    if (body.error?.message) message = body.error.message
  } catch {
    // not JSON — a proxy or a crash; keep the status line
  }
  return new ApiError(xhr.status, code, message)
}
