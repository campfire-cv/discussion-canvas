import { useEffect, useState } from 'react'

export type MicStatus =
  /** Permission prompt is up (or the device is still opening). */
  | 'requesting'
  /** Live stream: we are listening. */
  | 'listening'
  /** User said no, or the browser blocked it (e.g. insecure origin). */
  | 'denied'
  /** No microphone, no getUserMedia, or the device dropped out. */
  | 'unavailable'

/**
 * Mono capture, cleaned up for speech. Sample rate is deliberately left to the
 * device: resampling to the 24 kHz the STT wants belongs in the audio graph,
 * not in a constraint that some browsers quietly ignore.
 */
const CONSTRAINTS: MediaStreamConstraints = {
  audio: {
    channelCount: 1,
    echoCancellation: true,
    noiseSuppression: true,
    autoGainControl: true,
  },
}

function stopTracks(stream: MediaStream) {
  for (const track of stream.getTracks()) track.stop()
}

function captureSupported(): boolean {
  return typeof navigator !== 'undefined' && !!navigator.mediaDevices?.getUserMedia
}

/**
 * Asks for the microphone once, on mount, and holds the stream open.
 *
 * The stream is returned so the transcription pipeline can tap it later; for
 * now the only consumer is the listening indicator.
 */
export function useMicrophone(): {
  status: MicStatus
  stream: MediaStream | null
} {
  const [status, setStatus] = useState<MicStatus>(() =>
    captureSupported() ? 'requesting' : 'unavailable',
  )
  const [stream, setStream] = useState<MediaStream | null>(null)

  useEffect(() => {
    const media = navigator.mediaDevices
    if (!media?.getUserMedia) return

    let cancelled = false
    let acquired: MediaStream | null = null

    media
      .getUserMedia(CONSTRAINTS)
      .then((next) => {
        acquired = next
        // StrictMode's double mount (and fast unmounts) can land here after
        // cleanup: hand the device straight back instead of leaking it.
        if (cancelled) {
          stopTracks(next)
          return
        }
        // Unplugged device, or permission revoked mid-session.
        for (const track of next.getAudioTracks()) {
          track.addEventListener('ended', () => {
            if (!cancelled) setStatus('unavailable')
          })
        }
        setStream(next)
        setStatus('listening')
      })
      .catch((err: unknown) => {
        if (cancelled) return
        const name = err instanceof DOMException ? err.name : ''
        setStatus(
          name === 'NotAllowedError' || name === 'SecurityError'
            ? 'denied'
            : 'unavailable',
        )
      })

    return () => {
      cancelled = true
      if (acquired) stopTracks(acquired)
      setStream(null)
    }
  }, [])

  return { status, stream }
}
