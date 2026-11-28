import { useAtomValue, useSetAtom } from 'jotai'
import { useMicStream } from './audio/useMicStream'
import {
  commitMoveAtom,
  itemsAtom,
  moveItemAtom,
  pageHeadingAtom,
  raiseItemAtom,
} from './canvas/atoms'
import { InfiniteCanvas } from './canvas/InfiniteCanvas'
import { useSession } from './session/useSession'
import { ListeningIndicator } from './ui/ListeningIndicator'
import { SessionRail } from './ui/SessionRail'
import { SlideStrip } from './ui/SlideStrip'
import { TranscriptReplay } from './ui/TranscriptReplay'
import { Waveform } from './ui/Waveform'
import { useCanvasEvents } from './ws/useCanvasEvents'
import { useLayoutSync } from './ws/useLayoutSync'

function App() {
  const replayMode = new URLSearchParams(window.location.search).get('replay') === '1'
  // Canvas state lives in atoms (see `canvas/atoms.ts`). The setters below are
  // stable, so the handlers need no `useCallback`. The canvas starts empty and
  // only the server puts anything on it.
  const items = useAtomValue(itemsAtom)
  const heading = useAtomValue(pageHeadingAtom)
  const moveItem = useSetAtom(moveItemAtom)
  const commitMove = useSetAtom(commitMoveAtom)
  const raiseItem = useSetAtom(raiseItemAtom)

  // Opens (or reopens) the canvas session and its WebSocket. `socket` is only
  // non-null once it is open, which is what gates the microphone below.
  const { session, socket, error: sessionError } = useSession()

  // Asks for the mic as soon as the session is live and streams it to the
  // server as 24 kHz PCM16; the waveform taps the same stream to show that
  // something is being heard.
  const { status: micStatus, stream } = useMicStream(replayMode ? null : socket)

  // Puts the server's visualizations on the canvas: the snapshot on connect,
  // then each `viz.*` event as the agent draws. The camera follows whatever
  // just arrived (see `upsertVizAtom`).
  useCanvasEvents(socket)

  // Reports back where the canvas put things, so the arrangement outlives the
  // tab and reaches anyone else on the same session.
  useLayoutSync(socket)

  return (
    <>
      <h1 className='canvas-heading' aria-live='polite'>
        {heading}
      </h1>
      {sessionError && (
        <p
          role='alert'
          className='absolute z-10 top-16 left-8 pointer-events-none max-w-md text-sm opacity-60'
        >
          {sessionError}
        </p>
      )}
      <InfiniteCanvas
        items={items}
        onMoveItem={moveItem}
        onMoveItemEnd={commitMove}
        onDragStart={raiseItem}
      />
      <SlideStrip />
      <SessionRail currentId={session?.id} />
      {replayMode ? <TranscriptReplay socket={socket} /> : (
        <>
          <ListeningIndicator status={micStatus} />
          <Waveform stream={stream} centered={items.length === 0} />
          <a className='replay-entry' href='/?replay=1'>Replay</a>
        </>
      )}
    </>
  )
}

export default App
