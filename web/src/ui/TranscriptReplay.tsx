import { useEffect, useState } from 'react'
import type { ClientMessage, ErrorPayload, ReplayStatusPayload, ServerEvent } from '../ws/protocol'
import { demoTranscripts } from './demoTranscripts'
import './replay.css'

const replayErrors = new Set(['replay_invalid', 'replay_busy', 'replay_failed'])

type Playback =
  | { state: 'idle' | 'starting' }
  | ReplayStatusPayload
  | { state: 'error'; message: string }

export function TranscriptReplay({ socket }: { socket: WebSocket | null }) {
  const [script, setScript] = useState('')
  const [playback, setPlayback] = useState<Playback>({ state: 'idle' })
  const playing = playback.state === 'starting' || playback.state === 'playing'

  // The panel gets out of the way while a script plays and comes back when it
  // stops: playback puts the lines up as subtitles across the foot of the
  // canvas (`ReplaySubtitles`), which is where an open panel would otherwise be
  // sitting. Moved only by the start and the end of a playback, so reopening it
  // by hand mid-script sticks.
  const [panelOpen, setPanelOpen] = useState(true)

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
      if (event.type === 'transcript.replay.status') {
        const status = event.payload as ReplayStatusPayload
        setPlayback(status)
        if (status.state !== 'playing') setPanelOpen(true)
      } else if (event.type === 'error') {
        const error = event.payload as ErrorPayload
        if (replayErrors.has(error.code)) {
          setPlayback({ state: 'error', message: error.message })
          setPanelOpen(true)
        }
      }
    }
    const onClose = () => {
      setPlayback((current) => current.state === 'playing' || current.state === 'starting'
        ? { state: 'error', message: 'Playback stopped when the connection closed.' }
        : current)
      setPanelOpen(true)
    }
    socket.addEventListener('message', onMessage)
    socket.addEventListener('close', onClose)
    return () => {
      socket.removeEventListener('message', onMessage)
      socket.removeEventListener('close', onClose)
    }
  }, [socket])

  function play(script: string) {
    if (!script.trim() || playing || socket?.readyState !== WebSocket.OPEN) return
    const message: ClientMessage = { type: 'transcript.replay.start', script }
    const frame = JSON.stringify(message)
    if (new TextEncoder().encode(frame).byteLength > 1024 * 1024) {
      setPlayback({ state: 'error', message: 'This script is too large. Paste a shorter excerpt.' })
      return
    }
    socket.send(frame)
    setPlayback({ state: 'starting' })
    setPanelOpen(false)
  }

  function stop() {
    if (socket?.readyState !== WebSocket.OPEN) return
    const message: ClientMessage = { type: 'transcript.replay.stop' }
    socket.send(JSON.stringify(message))
  }

  let status = ''
  switch (playback.state) {
    case 'starting': status = 'Starting replay…'; break
    // Segments, not lines: a long pasted line is several of them (see
    // `parseReplay`), so counting "lines" would not match what was pasted.
    case 'playing': status = `Playing · ${playback.completed} of ${playback.total} segments`; break
    case 'finished': status = `Played ${playback.total} segments`; break
    case 'stopped': status = `Stopped after ${playback.completed} of ${playback.total} segments`; break
  }

  return (
    <>
      <a className='replay-entry' href='/'>Live canvas</a>
      <details
        className='replay-panel'
        open={panelOpen}
        onToggle={(event) => setPanelOpen(event.currentTarget.open)}
      >
        <summary>Transcript replay{playing && <span> · Playing</span>}</summary>
        <div className='replay-body'>
          <div className='replay-demos'>
            {demoTranscripts.map((demo) => (
              <button
                key={demo.name}
                type='button'
                onClick={() => play(demo.script)}
                disabled={!socket || playing}
              >
                {demo.name}
              </button>
            ))}
          </div>
          <textarea
            id='replay-script'
            aria-label='Transcript'
            value={script}
            onChange={(event) => setScript(event.target.value)}
            readOnly={playing}
            rows={6}
            spellCheck={false}
            aria-describedby='replay-format'
            placeholder={'A: We have seven days in Japan.\nB: When do the cherry blossoms peak?\n\n[+1.5s] A: Optional — stage a line to the second.'}
          />
          {/* The textarea's `aria-describedby` points here. Worth saying out
              loud, because pasting a conversation and staging one by hand now
              behave differently. */}
          <p id='replay-format' className='replay-format'>
            Paste a conversation and it plays at speaking pace; long lines are
            split into subtitles. <code>A:</code> names a speaker,
            {' '}<code>[+1.5s]</code> times a line exactly.
          </p>
          <div className='replay-actions justify-between'>
            <button type='button' onClick={() => play(script)} disabled={!socket || !script.trim() || playing}>Play</button>
            {playing && <button type='button' onClick={stop}>Stop</button>}
            <a href='/?replay=1'>New replay</a>
          </div>
          {status && <p role='status'>{status}</p>}
          {playback.state === 'error' && <p role='alert'>{playback.message}</p>}
        </div>
      </details>
    </>
  )
}
