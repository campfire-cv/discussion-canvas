import { useSetAtom } from 'jotai'
import { useEffect, useRef, useState } from 'react'
import { cameraBottomInsetAtom } from '../canvas/atoms'
import type { ServerEvent, TranscriptSegment } from '../ws/protocol'
import './replay.css'

/**
 * Screen px the band is allowed: its distance from the bottom of the window
 * plus a box of three lines at the largest type it uses. Kept as a number
 * rather than measured, so the camera reserves the same space for every slide
 * however long the line showing at the time happens to be — see
 * `cameraBottomInsetAtom`. It tracks `.replay-subtitle` in `replay.css`; the
 * two are only out of step by a line's height, which the third of the window
 * that the camera will never give up absorbs.
 */
const BAND_PX = 152

/**
 * How long the last line stays up once nothing follows it. Lines normally
 * replace one another, so this only shows at the end of a script (or in a long
 * pause), where leaving the words on screen for good would be odd.
 */
const LINGER_MS = 6000

type Line = { key: string; speaker?: string | null; text: string }

/**
 * Replay as subtitles: the line the server just committed, centred across the
 * foot of the canvas while the slides it is producing draw behind it.
 *
 * It reads the session's own `transcript` events rather than the script it sent,
 * so what is on screen is what the agent was actually given, at the moment it
 * got it — the replay panel's own delays, the server's pacing and any trimming
 * are all already accounted for. Only finals arrive during a replay; a partial
 * (live mic, which replay mode does not use) is ignored, since a subtitle that
 * grew a word at a time would never settle.
 *
 * Mounted only in replay mode, and for as long as it is mounted the camera
 * keeps `BAND_PX` of the window clear, so `viz.focus` frames a slide in the
 * space above the words instead of behind them.
 */
export function ReplaySubtitles({ socket }: { socket: WebSocket | null }) {
  const [line, setLine] = useState<Line | null>(null)
  const setInset = useSetAtom(cameraBottomInsetAtom)
  const linger = useRef<number | null>(null)

  useEffect(() => {
    setInset(BAND_PX)
    return () => setInset(0)
  }, [setInset])

  useEffect(() => {
    return () => {
      if (linger.current !== null) window.clearTimeout(linger.current)
    }
  }, [])

  useEffect(() => {
    if (!socket) return
    const onMessage = (message: MessageEvent) => {
      if (typeof message.data !== 'string') return
      let event: ServerEvent
      try {
        event = JSON.parse(message.data) as ServerEvent
      } catch {
        return
      }
      if (event.type !== 'transcript') return
      const segment = event.payload as TranscriptSegment | undefined
      if (!segment?.final || !segment.text.trim()) return
      // Keyed by the event's seq as well as the segment id: a line repeated
      // verbatim later in a script is a new subtitle and should flash in again.
      setLine({ key: `${event.seq}:${segment.id}`, speaker: segment.speaker, text: segment.text })
      if (linger.current !== null) window.clearTimeout(linger.current)
      linger.current = window.setTimeout(() => {
        linger.current = null
        setLine(null)
      }, LINGER_MS)
    }
    socket.addEventListener('message', onMessage)
    return () => socket.removeEventListener('message', onMessage)
  }, [socket])

  if (!line) return null
  return (
    <div className='replay-subtitles' aria-live='polite'>
      <p key={line.key} className='replay-subtitle'>
        {line.speaker && <span className='replay-subtitle-speaker'>{line.speaker}</span>}
        {line.text}
      </p>
    </div>
  )
}
