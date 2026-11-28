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
        setPlayback(event.payload as ReplayStatusPayload)
      } else if (event.type === 'error') {
        const error = event.payload as ErrorPayload
        if (replayErrors.has(error.code)) setPlayback({ state: 'error', message: error.message })
      }
    }
    const onClose = () => {
      setPlayback((current) => current.state === 'playing' || current.state === 'starting'
        ? { state: 'error', message: 'Playback stopped when the connection closed.' }
        : current)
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
  }

  function stop() {
    if (socket?.readyState !== WebSocket.OPEN) return
    const message: ClientMessage = { type: 'transcript.replay.stop' }
    socket.send(JSON.stringify(message))
  }

  let status = ''
  switch (playback.state) {
    case 'starting': status = 'Starting replay…'; break
    case 'playing': status = `Playing · ${playback.completed} of ${playback.total} lines`; break
    case 'finished': status = `Played ${playback.total} lines`; break
    case 'stopped': status = `Stopped after ${playback.completed} of ${playback.total} lines`; break
  }

  return (
    <>
      <a className='replay-entry' href='/'>Live canvas</a>
      <details className='replay-panel' open>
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
            placeholder={'[+0.5s] A: We have seven days in Japan.\n[+1.5s] B: When do the cherry blossoms peak?'}
          />
          <p id='replay-format'>Each line plays after its delay. Untimed lines wait 1.5 seconds.</p>
          <div className='replay-actions'>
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
