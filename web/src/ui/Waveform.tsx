import { useEffect, useRef } from 'react'
import './waveform.css'

/**
 * Distance between bars, in CSS px. The count follows the width instead of
 * being fixed, so the hairlines stay hairlines whether the widget is the
 * centred hero or the docked strip — only the span of time on screen changes.
 */
const PITCH = 6

/** Ring buffer size, so the widest sensible widget still has history to show. */
const CAP = 512

/**
 * How often a bar is pushed, in ms. `requestAnimationFrame` runs at the
 * display's refresh rate — 60 Hz on most screens, 120 Hz on a ProMotion Mac —
 * so a bar per frame would scroll twice as fast on the better hardware. A
 * fixed cadence keeps the speed identical everywhere and cuts drawing to
 * ~18 fps. The window it works out to is about 4 s docked and 10 s as the
 * hero, since the bar count follows the width.
 */
const BAR_MS = 55

/** Share of a bar's slot that is ink; the rest is the gap beside it. */
const INK = 0.3

/**
 * Auto-gain. Live audio has no "loudest moment" to normalise against the way a
 * finished recording does, so the loudest recent bar stands in for it and
 * fades by this factor each push — loud passages shrink back, quiet rooms open
 * up again over a couple of seconds.
 */
const PEAK_DECAY = 0.94

/** Floor for that peak, so room tone cannot fill the widget. */
const PEAK_FLOOR = 0.015

/**
 * Thin mirrored bars, oldest on the left. Everything is integer device pixels:
 * a 1–2 px bar on a half-pixel boundary turns into two grey columns.
 */
function draw(
  ctx: CanvasRenderingContext2D,
  levels: Float32Array,
  written: number,
  ink: string,
) {
  const { width, height } = ctx.canvas
  if (width === 0 || height === 0) return

  ctx.clearRect(0, 0, width, height)

  const bars = barCount(ctx.canvas)
  const mid = Math.round(height / 2)
  const pitch = width / bars
  const barW = Math.max(1, Math.round(pitch * INK))
  const span = height - 2

  // One path, one fill, for all of the bars: far cheaper than a `fillRect`
  // apiece, and it keeps the canvas state untouched inside the loop.
  ctx.fillStyle = ink
  ctx.beginPath()
  for (let i = 0; i < bars; i++) {
    // `written` counts every bar ever pushed, so the last `bars` of them are
    // the window — and the count can change on resize without disturbing the
    // history the way a head index would.
    const age = written - bars + i
    const level = age < 0 ? 0 : levels[age % CAP]
    const x = Math.round(i * pitch + (pitch - barW) / 2)
    // Halved and doubled so the bar is symmetric about the centre line, and
    // never shorter than it is wide — silence reads as a row of dots.
    const half = Math.max(barW, Math.round(level * span)) >> 1
    ctx.rect(x, mid - half, barW, Math.max(barW, half * 2))
  }
  ctx.fill()
}

/** How many bars fit the element's current CSS width, at roughly `PITCH` apart. */
function barCount(canvas: HTMLCanvasElement) {
  return Math.min(CAP, Math.max(8, Math.round(canvas.clientWidth / PITCH)))
}

/**
 * Matches the backing store to the CSS box. devicePixelRatio is capped at 2:
 * a 3x phone would cost 2.25x the fill for no visible gain on hairline bars.
 */
function sizeToBox(canvas: HTMLCanvasElement) {
  const dpr = Math.min(window.devicePixelRatio || 1, 2)
  const width = Math.round(canvas.clientWidth * dpr)
  const height = Math.round(canvas.clientHeight * dpr)
  // Assigning either attribute wipes the canvas, so only touch them on a real
  // change.
  if (canvas.width !== width) canvas.width = width
  if (canvas.height !== height) canvas.height = height
}

/**
 * Live level history for the microphone stream `useMicrophone` holds open.
 *
 * Reads amplitude straight off an `AnalyserNode` rather than decoding and
 * bucketing a whole file, so the per-frame cost is one pass over 1024 samples
 * and nothing is allocated once the graph is up. React never re-renders while
 * it runs: the loop talks to the canvas directly through the effect's locals.
 *
 * With no stream it still paints the idle row of dots, so the widget is there
 * while the permission prompt is up.
 *
 * `centered` is the empty-canvas state: nothing has arrived from the backend
 * yet, so the waveform is the whole screen's content and sits in the middle at
 * 80% width. Once the first viz lands it docks to the bottom edge. Only the
 * class changes — the resize observer picks the new box up and the audio graph
 * is left alone.
 */
export function Waveform({
  stream,
  centered = false,
}: {
  stream: MediaStream | null
  centered?: boolean
}) {
  const canvasRef = useRef<HTMLCanvasElement>(null)

  useEffect(() => {
    const canvas = canvasRef.current
    if (!canvas) return
    const ctx = canvas.getContext('2d')
    if (!ctx) return

    const levels = new Float32Array(CAP)
    let written = 0
    // Resolved from the element's own `color`, so the bars follow the theme
    // through the cascade instead of hard-coding light and dark values here.
    let ink = getComputedStyle(canvas).color

    const render = () => draw(ctx, levels, written, ink)

    // Kept apart from `syncBox`: the hero/docked move is a CSS transition, so
    // the observer fires every frame for its duration and does not need to
    // re-resolve a colour that only a theme change can alter.
    const syncInk = () => {
      ink = getComputedStyle(canvas).color
      render()
    }

    const syncBox = () => {
      sizeToBox(canvas)
      render()
    }

    syncBox()

    const observer = new ResizeObserver(syncBox)
    observer.observe(canvas)

    const scheme = window.matchMedia('(prefers-color-scheme: dark)')
    scheme.addEventListener('change', syncInk)

    let frame = 0
    let audio: AudioContext | null = null
    let source: MediaStreamAudioSourceNode | null = null

    if (stream && stream.getAudioTracks().length > 0) {
      audio = new AudioContext()
      const analyser = audio.createAnalyser()
      // 1024 samples is ~21 ms at 48 kHz: enough to average honestly, small
      // enough to walk every frame.
      analyser.fftSize = 1024
      // Smoothing only applies to the frequency data we never ask for.
      analyser.smoothingTimeConstant = 0

      source = audio.createMediaStreamSource(stream)
      source.connect(analyser)
      // Deliberately not connected to `audio.destination`: that would play the
      // microphone back out of the speakers.

      // Autoplay policies can hand back a suspended context even with the mic
      // already granted.
      void audio.resume().catch(() => {})

      const samples = new Uint8Array(analyser.fftSize)
      let peak = PEAK_FLOOR
      let slotMax = 0
      let nextPush = performance.now() + BAR_MS

      const tick = (now: number) => {
        frame = requestAnimationFrame(tick)

        // Sampled every frame even though we draw far less often, so a
        // consonant landing between two bars still registers.
        analyser.getByteTimeDomainData(samples)
        let sum = 0
        for (let i = 0; i < samples.length; i++) {
          const v = (samples[i] - 128) / 128
          sum += v * v
        }
        // RMS, not peak: peak slams to full height on any transient, while RMS
        // tracks loudness as it is heard and gives the bars their shape.
        const rms = Math.sqrt(sum / samples.length)
        if (rms > slotMax) slotMax = rms

        if (now < nextPush) return
        // Set from `now` rather than advanced by BAR_MS, so a stalled tab
        // resumes instead of firing a burst of catch-up bars.
        nextPush = now + BAR_MS

        peak = Math.max(slotMax, peak * PEAK_DECAY, PEAK_FLOOR)
        // Square root opens up the bottom of the range: speech sits low on a
        // linear scale, so without it nearly every bar would be a stub.
        levels[written % CAP] = Math.sqrt(Math.min(slotMax / peak, 1))
        written++
        slotMax = 0
        render()
      }

      frame = requestAnimationFrame(tick)
    }

    return () => {
      cancelAnimationFrame(frame)
      observer.disconnect()
      scheme.removeEventListener('change', syncInk)
      // The stream belongs to `useMicrophone` — tear down our own graph only,
      // and leave its tracks running.
      source?.disconnect()
      void audio?.close().catch(() => {})
    }
  }, [stream])

  return (
    <canvas
      ref={canvasRef}
      className={`waveform ${centered ? 'waveform--hero' : 'waveform--docked'}`}
      aria-hidden="true"
    />
  )
}
