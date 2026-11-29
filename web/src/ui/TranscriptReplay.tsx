import { useEffect, useState } from 'react'
import type { ClientMessage, ErrorPayload, ReplayStatusPayload, ServerEvent } from '../ws/protocol'
import { demoTranscripts } from './demoTranscripts'
import './replay.css'

const replayErrors = new Set(['replay_invalid', 'replay_busy', 'replay_failed'])

/**
 * The one dialog of replay mode: pick a demo conversation, or paste one in, and
 * the canvas takes it from there.
 *
 * It is a one-shot. Playback puts the lines up as subtitles across the foot of
 * the canvas (`ReplaySubtitles`) and the slides draw behind them, so the moment
 * the server says it is playing the dialog goes for good — there is nothing
 * left to ask and nothing to keep in the corner. Another run means another
 * page: `/?replay=1` again.
 *
 * Until then it stays: a script the server rejects (bad stamp, session already
 * busy) leaves the dialog up with the reason, so the paste can be fixed where
 * it was typed.
 */
export function TranscriptReplay({ socket }: { socket: WebSocket | null }) {
  const [script, setScript] = useState('')
  // Sent and waiting on the server's first status. The dialog stays up, inert,
  // so a rejection can still be shown in it.
  const [sent, setSent] = useState(false)
  const [done, setDone] = useState(false)
  const [error, setError] = useState('')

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
        if (status.state === 'playing') setDone(true)
      } else if (event.type === 'error') {
        const payload = event.payload as ErrorPayload
        if (replayErrors.has(payload.code)) {
          setError(payload.message)
          setSent(false)
        }
      }
    }
    const onClose = () => {
      setSent((pending) => {
        if (pending) setError('The connection closed before playback started.')
        return false
      })
    }
    socket.addEventListener('message', onMessage)
    socket.addEventListener('close', onClose)
    return () => {
      socket.removeEventListener('message', onMessage)
      socket.removeEventListener('close', onClose)
    }
  }, [socket])

  function play(text: string) {
    if (!text.trim() || sent || socket?.readyState !== WebSocket.OPEN) return
    const message: ClientMessage = { type: 'transcript.replay.start', script: text }
    const frame = JSON.stringify(message)
    if (new TextEncoder().encode(frame).byteLength > 1024 * 1024) {
      setError('This script is too large. Paste a shorter excerpt.')
      return
    }
    socket.send(frame)
    setError('')
    setSent(true)
  }

  if (done) return null

  const ready = Boolean(socket) && !sent

  return (
    <div className='replay-layer'>
      <div className='replay-dialog' role='dialog' aria-label='Transcript replay' aria-busy={sent}>
        <p className='replay-dialog-head'>Transcript replay</p>
        <ul className='replay-demos'>
          {demoTranscripts.map((demo) => (
            <li key={demo.name}>
              <button type='button' onClick={() => play(demo.script)} disabled={!ready}>
                {demo.name}
              </button>
            </li>
          ))}
        </ul>
        <textarea
          id='replay-script'
          aria-label='Transcript'
          value={script}
          onChange={(event) => setScript(event.target.value)}
          // A pasted conversation is the whole input, so it starts there and
          // then: nothing else to say about it, and the dialog is on its way
          // out either way.
          onPaste={(event) => {
            const pasted = event.clipboardData.getData('text')
            if (!pasted.trim()) return
            event.preventDefault()
            setScript(pasted)
            play(pasted)
          }}
          readOnly={sent}
          rows={5}
          spellCheck={false}
          autoFocus
          placeholder={'Paste a conversation to play it.\n\nA: We have seven days in Japan.\nB: When do the cherry blossoms peak?\n\n[+1.5s] A: Or stage a line to the second.'}
        />
        <div className='replay-dialog-foot'>
          <div></div>
          <button type='button' onClick={() => play(script)} disabled={!ready || !script.trim()}>
            Play
          </button>
        </div>
        {error && <p className='replay-dialog-error' role='alert'>{error}</p>}
      </div>
    </div>
  )
}
