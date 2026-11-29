import { useAtom } from 'jotai'
import { useEffect } from 'react'
import { titleMomentAtom } from '../canvas/atoms'

/**
 * How long the title's arrival takes, start to finish. One file because the
 * three numbers are one gesture: the waveform leaves, the words land, the page
 * holds still long enough to be read. `ui/CanvasHeading.tsx` draws it,
 * `App.tsx` keeps the canvas back until it is over.
 */

/**
 * Before the first word, in ms. The waveform is fading out of the middle of
 * the page at that moment (`FADE_MS` in `Waveform.tsx`) and the two of them
 * crossing in the same spot reads as clutter — the strip clears, then the
 * title starts writing itself.
 */
export const LEAD_MS = 460

/**
 * Between words, in ms. Fast enough to be writing rather than spelling, slow
 * enough that a three-word topic is still an event: the title is the app's
 * first sign that it understood what is being talked about, and printing it
 * instantly throws that away.
 */
export const WORD_MS = 400

/** Still, after the last word, before anything is allowed to take the page. */
const SETTLE_MS = 2400

/**
 * The floor, whatever the word count: short titles would otherwise get a
 * shorter turn on screen than long ones, when if anything it is the short
 * ones that need the pause to register as a statement.
 */
const FLOOR_MS = 4500

/** The whole moment, for one title. */
export function titleMomentMs(title: string): number {
  const words = title.split(/\s+/).filter(Boolean).length
  return Math.max(FLOOR_MS, LEAD_MS + words * WORD_MS + SETTLE_MS)
}

/**
 * True while the title owns the page — it has arrived to a blank canvas and
 * its moment is not up yet (`titleMomentAtom`).
 *
 * The clock lives here rather than in the atom because only a component can
 * hold a timer; the atom holds the fact. Call it once, from the one place that
 * decides what the title's moment means for everything else.
 */
export function useTitleMoment(): boolean {
  const [title, setTitle] = useAtom(titleMomentAtom)

  useEffect(() => {
    if (title === null) return
    const timer = window.setTimeout(() => setTitle(null), titleMomentMs(title))
    return () => window.clearTimeout(timer)
  }, [title, setTitle])

  return title !== null
}
