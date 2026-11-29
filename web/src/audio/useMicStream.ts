import { useEffect, useState } from 'react'
import { MicStreamer } from './mic'

export type MicStatus =
  /** No socket yet, or the permission prompt is up. */
  | 'requesting'
  /** Live: 24 kHz PCM16 frames are going to the server. */
  | 'listening'
  /** Switched off by the user; the device is released. */
  | 'off'
  /** User said no, or the browser blocked it (e.g. insecure origin). */
  | 'denied'
  /** No microphone, no getUserMedia, or the server refused the audio. */
  | 'unavailable'

/** Server error codes that mean this client will not be streaming audio. */
const FATAL_AUDIO_ERRORS = new Set(['stt_unavailable', 'audio_format'])

/**
 * `audio_busy` is usually a handover, not a refusal: the session allows one
 * mic at a time, and a reconnecting client (or StrictMode's second mount) can
 * ask before the server has finished letting go of the previous one. So retry
 * a few times before reporting it.
 */
const BUSY_RETRY_MS = 1200
const BUSY_RETRIES = 3

function captureSupported(): boolean {
  return typeof navigator !== 'undefined' && !!navigator.mediaDevices?.getUserMedia
}

function deniedError(err: unknown): boolean {
  const name = err instanceof DOMException ? err.name : ''
  return name === 'NotAllowedError' || name === 'SecurityError'
}

/**
 * Streams the microphone to an open session socket.
 *
 * `MicStreamer` (`audio/mic.ts`) owns the audio graph: it asks for the device,
 * runs `pcm-worklet.js` to resample to mono 24 kHz PCM16, sends `audio.start`,
 * then posts one 80 ms binary frame (3840 bytes) to the socket at a time —
 * through silence too, because the server ends sentences on the pauses.
 *
 * It waits for `socket`, so nothing asks for the microphone until there is
 * somewhere to send it; a dropped socket stops the stream (`audio.stop`) and a
 * new one starts it again.
 *
 * `enabled` is the user's switch (the top-right indicator). Turning it off
 * stops the stream and hands the device back — the server frees its mic slot
 * on `audio.stop` and a later `audio.start` opens a fresh STT stream whose
 * transcript times continue where this one left off, so a pause loses nothing
 * already said.
 */
export function useMicStream(
  socket: WebSocket | null,
  enabled = true,
): {
  status: MicStatus
  stream: MediaStream | null
} {
  // Tagged with the socket it belongs to, so a new (or dropped) socket resets
  // what is reported; the effect's cleanup clears it too, so a switch-off
  // never leaves a dead stream on display.
  const [capture, setCapture] = useState<{
    socket: WebSocket
    status: MicStatus
    stream: MediaStream | null
  } | null>(null)

  const current = capture && capture.socket === socket ? capture : null
  const idle: MicStatus = enabled ? 'requesting' : 'off'
  const status: MicStatus = current?.status ?? (captureSupported() ? idle : 'unavailable')
  const stream = current?.stream ?? null

  useEffect(() => {
    if (!socket || !enabled || !captureSupported()) return

    // Aliased because the callbacks below are declared, not inlined, so they
    // do not keep the narrowing the guard above gave `socket`.
    const ws = socket
    let cancelled = false
    let busyRetries = 0
    let retryTimer: ReturnType<typeof setTimeout> | null = null
    let backlogWarned = false
    const mic = new MicStreamer(socket)
    const report = (next: MicStatus, live: MediaStream | null = null) =>
      setCapture({ socket, status: next, stream: live })

    // The server reports a refused or broken audio stream as an `error` event
    // rather than by closing the socket, so watch for the audio codes.
    const onMessage = (ev: MessageEvent) => {
      if (typeof ev.data !== 'string') return
      let frame: { type?: string; payload?: { code?: string; message?: string } }
      try {
        frame = JSON.parse(ev.data)
      } catch {
        return
      }
      const code = frame.type === 'error' ? frame.payload?.code : undefined
      if (!code) return

      if (code === 'audio_busy' && busyRetries < BUSY_RETRIES) {
        busyRetries += 1
        console.warn(`[mic] audio slot busy; retry ${busyRetries}/${BUSY_RETRIES} in ${BUSY_RETRY_MS} ms`)
        mic.stop()
        retryTimer = setTimeout(() => {
          if (!cancelled) start()
        }, BUSY_RETRY_MS)
        return
      }
      if (code !== 'audio_busy' && !FATAL_AUDIO_ERRORS.has(code)) return

      console.warn(`[mic] server refused audio: ${code} — ${frame.payload?.message ?? ''}`)
      mic.stop()
      if (!cancelled) report('unavailable')
    }
    socket.addEventListener('message', onMessage)

    function start() {
      mic
        .start({
          language: 'en',
          onBacklog: (queued) => {
            if (backlogWarned) return
            backlogWarned = true
            console.warn(`[mic] socket backed up (${queued} bytes queued): the upload is too slow`)
          },
        })
        .then(() => {
          // StrictMode's double mount (and fast unmounts) can land here after
          // cleanup: hand the device straight back instead of leaking it.
          if (cancelled) {
            mic.stop()
            return
          }
          const live = mic.mediaStream
          // Unplugged device, or permission revoked mid-session.
          for (const track of live?.getAudioTracks() ?? []) {
            track.addEventListener('ended', () => {
              if (!cancelled) report('unavailable')
            })
          }
          report('listening', live)
        })
        .catch((err: unknown) => {
          if (cancelled) return
          // The socket dying mid-start is the session's problem to fix (it
          // reconnects, and this effect re-runs with the new socket), so it is
          // not reported as a microphone fault.
          if (ws.readyState !== WebSocket.OPEN) {
            console.warn('[mic] socket closed while starting; waiting for the next one')
            return
          }
          console.warn('[mic] could not start capture', err)
          report(deniedError(err) ? 'denied' : 'unavailable')
        })
    }

    start()

    return () => {
      cancelled = true
      if (retryTimer) clearTimeout(retryTimer)
      socket.removeEventListener('message', onMessage)
      mic.stop() // sends audio.stop; the last transcript lines still arrive
      setCapture(null)
    }
  }, [socket, enabled])

  return { status, stream }
}
