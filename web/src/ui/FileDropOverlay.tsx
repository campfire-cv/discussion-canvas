import { CampfireIcon } from '@phosphor-icons/react'
import { useSetAtom } from 'jotai'
import { useEffect, useRef, useState } from 'react'
import { dropFilesAtom } from '../session/uploads'
import './filedrop.css'

/** The window has let go of the drag if no `dragover` arrives for this long. */
const DRAG_IDLE_MS = 900

/** Is this drag carrying files, as opposed to text or a dragged-around card? */
function hasFiles(transfer: DataTransfer | null): boolean {
  if (!transfer) return false
  return Array.from(transfer.types).includes('Files')
}

/**
 * Whether a file is currently being dragged over the window.
 *
 * Tracked on `window` rather than on an element, because the drop target is
 * the page: there is nowhere to aim, so anywhere counts.
 *
 * Two signals, because neither is enough alone. The `dragenter`/`dragleave`
 * pair nests — entering a child fires `dragenter` on it *and* `dragleave` on
 * its parent — so it is counted rather than toggled, and the count reaching
 * zero is the pointer leaving the window. That count also leaks: a drag that
 * ends outside the window, or over a child that is removed mid-drag, can
 * swallow its own `dragleave`. So `dragover`, which keeps firing for as long
 * as the pointer is over the page, doubles as a heartbeat: when it stops, the
 * drag is over whatever the count says.
 */
function useFileDrag(onDrop: (files: File[]) => void): boolean {
  const [dragging, setDragging] = useState(false)
  // Through a ref, so the listeners are installed once: `onDrop` closes over
  // the session id, which arrives a moment after the first render, and
  // re-subscribing mid-drag would lose the enter/leave count.
  const drop = useRef(onDrop)
  useEffect(() => {
    drop.current = onDrop
  }, [onDrop])

  useEffect(() => {
    let depth = 0
    let idle = 0

    const clear = () => {
      depth = 0
      window.clearTimeout(idle)
      setDragging(false)
    }

    const onEnter = (e: DragEvent) => {
      if (!hasFiles(e.dataTransfer)) return
      depth++
      setDragging(true)
    }

    const onOver = (e: DragEvent) => {
      if (!hasFiles(e.dataTransfer)) return
      // Without this the browser refuses the drop and, on release, navigates
      // the tab to the file — which would take the canvas with it.
      e.preventDefault()
      setDragging(true)
      window.clearTimeout(idle)
      idle = window.setTimeout(clear, DRAG_IDLE_MS)
    }

    const onLeave = (e: DragEvent) => {
      if (!hasFiles(e.dataTransfer)) return
      depth = Math.max(0, depth - 1)
      if (depth === 0) clear()
    }

    // The drop is swallowed — otherwise the browser navigates the tab to the
    // file — the overlay comes down, and the files go to the upload queue.
    const onDrop = (e: DragEvent) => {
      if (!hasFiles(e.dataTransfer)) return
      e.preventDefault()
      clear()
      const files = Array.from(e.dataTransfer?.files ?? [])
      if (files.length > 0) drop.current(files)
    }

    window.addEventListener('dragenter', onEnter)
    window.addEventListener('dragover', onOver)
    window.addEventListener('dragleave', onLeave)
    window.addEventListener('drop', onDrop)
    window.addEventListener('dragend', clear)
    return () => {
      window.removeEventListener('dragenter', onEnter)
      window.removeEventListener('dragover', onOver)
      window.removeEventListener('dragleave', onLeave)
      window.removeEventListener('drop', onDrop)
      window.removeEventListener('dragend', clear)
      window.clearTimeout(idle)
    }
  }, [])

  return dragging
}

/**
 * The invitation, while a file is over the window: the page veils itself, the
 * campfire stands in the middle of it, and the words say what is allowed —
 * anything.
 *
 * On release the files are posted to the session (`session/uploads.ts`), which
 * is also what reports them in the corner; this component's own output is
 * mounted only for the length of the drag, so its entrance animations run each
 * time rather than once per page load.
 */
export function FileDropOverlay({ sessionId }: { sessionId: string | null }) {
  const dropFiles = useSetAtom(dropFilesAtom)
  const dragging = useFileDrag((files) => dropFiles({ sessionId, files }))
  if (!dragging) return null

  return (
    <div className='file-drop' aria-hidden='true'>
      <CampfireIcon className='file-drop__icon' weight='duotone' size={88} />
      <p className='file-drop__label'>Drag Anything</p>
    </div>
  )
}
