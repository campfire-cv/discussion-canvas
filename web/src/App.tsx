import { useAtomValue, useSetAtom } from 'jotai'
import { useState } from 'react'
import { useMicStream } from './audio/useMicStream'
import {
  activeTopicTitleAtom,
  commitMoveAtom,
  itemsAtom,
  moveItemAtom,
  previewsAtom,
  raiseItemAtom,
} from './canvas/atoms'
import { InfiniteCanvas } from './canvas/InfiniteCanvas'
import { useSession } from './session/useSession'
import { CanvasHeading } from './ui/CanvasHeading'
import { FileDropOverlay } from './ui/FileDropOverlay'
import { ListeningIndicator } from './ui/ListeningIndicator'
import { ReplaySubtitles } from './ui/ReplaySubtitles'
import { SessionRail } from './ui/SessionRail'
import { useTitleMoment } from './ui/titleMoment'
import { TranscriptReplay } from './ui/TranscriptReplay'
import { UploadStatus } from './ui/UploadStatus'
import { VizOverview } from './ui/VizOverview'
import { Waveform } from './ui/Waveform'
import { useCanvasEvents } from './ws/useCanvasEvents'
import { useLayoutSync } from './ws/useLayoutSync'

function App() {
  const replayMode = new URLSearchParams(window.location.search).get('replay') === '1'
  // Canvas state lives in atoms (see `canvas/atoms.ts`). The setters below are
  // stable, so the handlers need no `useCallback`. The canvas starts empty and
  // only the server puts anything on it.
  const items = useAtomValue(itemsAtom)
  const previews = useAtomValue(previewsAtom)
  const topicTitle = useAtomValue(activeTopicTitleAtom)
  const moveItem = useSetAtom(moveItemAtom)
  const commitMove = useSetAtom(commitMoveAtom)
  const raiseItem = useSetAtom(raiseItemAtom)

  // The agent names the topic and starts its first page in one tool step, so
  // both land at once and the title would never be seen. While its moment
  // lasts the title keeps the middle of the page and the canvas waits behind
  // it — see `titleMomentAtom`.
  const titleHasThePage = useTitleMoment()
  const hasContent = items.length > 0 || previews.length > 0
  const docked = hasContent && !titleHasThePage

  // Opens (or reopens) the canvas session and its WebSocket. `socket` is only
  // non-null once it is open, which is what gates the microphone below.
  const { session, socket, error: sessionError } = useSession()

  // Asks for the mic as soon as the session is live and streams it to the
  // server as 24 kHz PCM16; the waveform taps the same stream to show that
  // something is being heard. The top-right light is also the switch: turning
  // it off releases the device and the server's mic slot, and turning it back
  // on opens a new stream that carries on from the last thing transcribed.
  const [micOn, setMicOn] = useState(true)
  const { status: micStatus, stream } = useMicStream(replayMode ? null : socket, micOn)

  // Puts the server's visualizations on the canvas: the snapshot on connect,
  // then each `viz.*` event as the agent draws. The camera follows whatever
  // just arrived (see `upsertVizAtom`).
  useCanvasEvents(socket)

  // Reports back where the canvas put things, so the arrangement outlives the
  // tab and reaches anyone else on the same session.
  useLayoutSync(socket)

  return (
    <>
      {/* The app name, then the topic writing itself across an empty canvas,
          then the topic in the corner once there is something to look at. */}
      <CanvasHeading title={topicTitle} docked={docked} />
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
        veiled={titleHasThePage && hasContent}
      />
      {/* Bottom-right hot corner: every viz at once, in a grid. */}
      <VizOverview />
      <SessionRail currentId={session?.id} />
      {/* Over everything, for as long as a file is held over the window; on
          release it posts the files to this session and the corner below
          reports them. */}
      <FileDropOverlay sessionId={session?.id ?? null} />
      <UploadStatus />
      {replayMode ? (
        <>
          {/* Each line as it reaches the agent, centred at the foot of the
              canvas. Its band is also kept clear of the slides the camera
              flies to, for as long as replay mode is on. */}
          <ReplaySubtitles socket={socket} />
          <TranscriptReplay socket={socket} />
          {/* The same strip the live canvas opens with, drawn from a stand-in
              level since replay mode never opens the microphone. It leaves on
              the same cue: the first topic title. */}
          <Waveform stream={null} simulate retire={topicTitle !== ''} />
        </>
      ) : (
        <>
          {/* One hover area in the corner: the mic switch, and the debug door
              into replay mode as plain text beside it. They share a parent so
              the pointer can travel from the light to the text without the
              hover lapsing in between. */}
          <div className='mic-corner'>
            <a className='replay-hint hover:underline underline-offset-2' href='/?replay=1'>Replay mode</a>
            <ListeningIndicator status={micStatus} onToggle={() => setMicOn((on) => !on)} />
          </div>
          {/* Fills the blank page until the conversation has a subject to
              print there instead, then fades out for good. */}
          <Waveform stream={stream} retire={topicTitle !== ''} />
        </>
      )}
    </>
  )
}

export default App
