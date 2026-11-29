import { type CSSProperties, useEffect, useRef, useState } from 'react'
import './waveform.css'

/*
 * Tuning, all by hand — the constants below plus two values in
 * `waveform.css`, and nothing derives from anything else except the drift:
 *
 * Shape and motion
 *   PITCH      how far apart the bars sit, so how fat they look
 *   BAR_MS     how long each bar listens for, so how fast the strip travels
 *   INK        how much of a bar's slot is filled vs. gap
 *   FLOOR_PX   how tall a bar is when the room is silent
 *
 * Sensitivity — in the order to reach for them. All relative to the measured
 * noise floor, never absolute RMS, so they carry across microphones
 *   LIVE       how tall room tone draws; the "is it even on" knob
 *   GATE_MULT  how far above the floor counts as speech
 *   CURVE      1 is linear, lower lifts quiet sound; raise to flatten noise
 *   NOISE_RISE how fast the floor follows a room getting louder
 *   PEAK_DECAY how quickly the auto-gain reopens after a loud passage
 *
 *   .waveform `width`          how many bars fit, so how much history is
 *                              on screen
 *   `--wave-ink` in index.css  the colour, per light/dark theme
 *
 * The one coupling to keep in mind: the bars travel PITCH / BAR_MS px per
 * second (now 10 / 0.06 = ~165 px/s). Raising PITCH alone speeds it up,
 * raising BAR_MS alone slows it down, and raising both in proportion leaves
 * the speed alone and only makes the stepping coarser. Width affects none of
 * it.
 */

/**
 * Distance between bars, in CSS px. The count follows the width instead of
 * being fixed, so the bars keep their weight whether the widget is the centred
 * hero or the docked strip — only the span of time on screen changes.
 */
const PITCH = 10

/** Ring buffer size, so the widest sensible widget still has history to show. */
const CAP = 512

/**
 * How often a bar is pushed, in ms. `requestAnimationFrame` runs at the
 * display's refresh rate — 60 Hz on most screens, 120 Hz on a ProMotion Mac —
 * so a bar per frame would scroll twice as fast on the better hardware. A
 * fixed cadence keeps the speed identical everywhere. Drawing still happens
 * every frame, interpolated between pushes (see `draw`); only the data behind
 * it advances at this rate.
 *
 * It also sets the drift: the strip travels `PITCH / BAR_MS` px per second.
 * With the bars this wide the motion wants to be quick — a wide bar crossing
 * slowly reads as a sluggish block, where the same bar moving at ~165 px/s
 * reads as a live trace. That makes the window fairly short — at 40vw on a
 * 1440 px display, somewhere around three and a half seconds: this is a "what
 * is the microphone hearing right now" instrument, not a record of the
 * conversation.
 *
 * A bar keeps the loudest frame in its slot rather than the mean, so at 60 ms
 * — roughly a third of a syllable — the gaps between words still read as gaps.
 */
const BAR_MS = 60

/** Share of a bar's slot that is ink; the rest is the gap beside it. */
const INK = 0.4

/**
 * Height of a bar at silence, in CSS px — deliberately *not* tied to the bar
 * width. A floor of one bar-width makes every silent bar as tall as it is
 * wide, which at this ink weight reads as a row of dots rather than a quiet
 * line; keeping it low and constant means silence stays a dashed baseline
 * however wide the bars get.
 */
const FLOOR_PX = 2

/**
 * Auto-gain. Live audio has no "loudest moment" to normalise against the way a
 * finished recording does, so the loudest recent bar stands in for it and
 * fades by this factor each push — loud passages shrink back, quiet rooms open
 * up again over a couple of seconds.
 */
const PEAK_DECAY = 0.94

/**
 * Noise floor tracking. The gate cannot be an absolute RMS number: the browser
 * applies its own gain control and noise suppression to a `getUserMedia`
 * stream, so the level a quiet room reads at differs by more than an order of
 * magnitude between machines, and any constant picked here is either deaf on
 * one of them or useless on another. So the floor is measured instead.
 *
 * Asymmetric on purpose — it follows a quieter room quickly and a louder one
 * slowly, which is what separates "the room got quieter" from "someone is
 * talking": a few seconds of speech barely lifts it, while a pause drops it to
 * the true floor within a second.
 */
const NOISE_FALL = 0.25
const NOISE_RISE = 0.004

/** How far above the measured floor counts as sound rather than room. */
const GATE_MULT = 1.8

/**
 * Absolute backstop for the gate, for a muted or digitally silent input where
 * the measured floor is a true zero and every multiple of it is also zero.
 */
const GATE_MIN = 0.002

/**
 * Headroom the auto-gain keeps in a quiet room, as a multiple of the gate.
 * Without it the peak collapses onto the gate and the first word after a
 * silence slams to full height. Relative to the gate, not absolute, for the
 * same hardware reason as above.
 */
const PEAK_HEADROOM = 2

/**
 * Proof of life. A hard gate draws a dead-flat line in a quiet room, which
 * reads as a broken microphone rather than a quiet one, so the ungated reading
 * keeps this much of the height to itself — room tone becomes a low ripple
 * that is visibly moving and visibly *low*. Raise it if the strip looks dead,
 * lower it if idle noise draws attention.
 */
const LIVE = 0.12

/**
 * Exponent on the normalised level. 1 is linear; below that lifts the bottom
 * of the range, since speech sits low and a linear scale makes nearly every
 * bar a stub. This was `Math.sqrt` (0.5), which lifted it hard enough that
 * noise and speech looked alike — 0.7 keeps quiet passages visible while
 * leaving room above them.
 */
const CURVE = 0.7

/**
 * How long the strip takes to leave once the conversation has a subject, in ms.
 * Declared here rather than in the stylesheet because both sides need it: CSS
 * runs the fade (through `--wave-leave-ms`, set on the element below) and the
 * component waits it out before it stops drawing and lets go of the audio
 * graph, so nothing is torn down mid-fade.
 */
const FADE_MS = 520

/**
 * Replay mode has no microphone, but the blank page still wants the strip that
 * fills it on the live canvas — so the level is played rather than heard.
 *
 * It is built to come out of the same pipeline as the real thing: an amplitude
 * in the range a `getUserMedia` stream reads at, left to the gate, the noise
 * tracking and the auto-gain below exactly as a microphone would be. What it
 * draws is speech shaped: phrases of a second and a half to three seconds
 * separated by short pauses, syllables inside them at 3.6–5.8 Hz (the bar
 * cadence is 60 ms, so the dip between two syllables still reads as a dip),
 * each syllable a different height, and room tone under the pauses so the
 * floor has something to settle on.
 *
 * Deliberately not seeded: it is scenery, and nothing compares two runs of it.
 */
function speechStandIn() {
  /** Room tone, and the loudest a syllable gets — both plain RMS. */
  const ROOM = 0.03
  const VOICE = 0.26

  // `until` behind the first frame's timestamp, so the first call flips this
  // to speaking: the strip is alive from the moment the page opens rather than
  // after an opening pause.
  let speaking = false
  let until = 0
  let rate = 4.5
  // Phrase loudness: some sentences are said harder than others.
  let force = 1

  return (now: number) => {
    if (now >= until) {
      speaking = !speaking
      until = now + (speaking ? 1500 + Math.random() * 1700 : 350 + Math.random() * 700)
      rate = 3.6 + Math.random() * 2.2
      force = 0.7 + Math.random() * 0.45
    }
    // Breathing room tone, so the pauses are not digitally silent.
    const room = ROOM * (0.7 + 0.3 * Math.sin(now / 900))
    if (!speaking) return room

    // One hump per syllable: the fractional part of the count is the envelope,
    // and the whole part picks the height, which keeps it steady for the whole
    // of that syllable instead of flickering frame to frame.
    const count = (rate * now) / 1000
    const nth = Math.floor(count)
    const wobble = Math.abs(Math.sin(nth * 12.9898) * 43758.5453) % 1
    const height = 0.45 + 0.55 * wobble
    const envelope = Math.pow(Math.sin(Math.PI * (count - nth)), 0.65)
    return room + VOICE * force * height * envelope
  }
}

/**
 * Mirrored bars, oldest on the left. Everything is integer device pixels: a
 * few-px bar on a half-pixel boundary turns into two blurred columns.
 *
 * `shift` is how far through the current slot we are, 0–1, and slides the whole
 * strip left by that fraction of a pitch. Without it the bars sit still for a
 * slot and then jump a whole pitch, and a jump that size is read as speed — the
 * strip looked much faster than its ~165 px/s. Drawn continuously it is the
 * same velocity and a calmer picture, which is why this is drawn every frame
 * rather than once per push. `head` is the level of the slot still filling, so
 * the leading bar grows as it slides in instead of popping to full height.
 */
function draw(
  ctx: CanvasRenderingContext2D,
  levels: Float32Array,
  written: number,
  ink: string,
  shift: number,
  head: number,
) {
  const { width, height } = ctx.canvas
  if (width === 0 || height === 0) return

  ctx.clearRect(0, 0, width, height)

  const mid = Math.round(height / 2)
  const span = height - 2
  // The backing store is scaled by devicePixelRatio, so CSS-px constants have
  // to be converted before they can be used as coordinates.
  const dpr = width / Math.max(1, ctx.canvas.clientWidth)
  const floor = Math.max(1, Math.round(FLOOR_PX * dpr))

  // A *whole* number of device pixels, which is what makes the glide work.
  // Derived from the width, the pitch is fractional, and rounding each bar's x
  // against a moving offset makes neighbouring bars round at different moments
  // — the gaps between them shimmer. With an integer pitch every bar sits at an
  // integer multiple of it, the strip moves by one integer offset, and the gaps
  // are fixed for good.
  const pitch = Math.max(2, Math.round(PITCH * dpr))
  const bars = Math.min(CAP, Math.max(8, Math.floor(width / pitch)))
  const barW = Math.max(1, Math.round(pitch * INK))
  const pad = Math.round((pitch - barW) / 2)
  // An integer pitch rarely divides the width exactly. Put the remainder on
  // the left, under the fade, so the newest bar stays flush with the right.
  const slack = width - bars * pitch
  // The strip's one offset, in whole pixels: 0 at the start of a slot and a
  // full pitch at the end, where it lines up exactly with the next push.
  const off = Math.round(shift * pitch)

  // One path, one fill, for all of the bars: far cheaper than a `fillRect`
  // apiece, and it keeps the canvas state untouched inside the loop.
  ctx.fillStyle = ink
  ctx.beginPath()
  // `<= bars`, so the extra slot off the right edge is the one still filling:
  // it slides into view as `shift` runs, and the oldest bar slides off the
  // left in the same motion. The canvas clips both.
  for (let i = 0; i <= bars; i++) {
    // `written` counts every bar ever pushed, so the last `bars` of them are
    // the window — and the count can change on resize without disturbing the
    // history the way a head index would.
    const age = written - bars + i
    const level = i === bars ? head : age < 0 ? 0 : levels[age % CAP]
    // All integers, so nothing is re-rounded as `off` moves.
    const x = slack + i * pitch + pad - off
    // Centred on the midline, and never thinner than the silence floor.
    const h = Math.max(floor, Math.round(level * span))
    // Half the *shorter* side, so a tall bar gets pill-shaped caps and a bar
    // at the silence floor — wider than it is tall — rounds into a lozenge
    // rather than having its radius silently clamped.
    ctx.roundRect(x, mid - Math.round(h / 2), barW, h, Math.min(barW, h) / 2)
  }
  ctx.fill()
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
 * while the permission prompt is up. With `simulate` it draws a stand-in level
 * instead of a heard one, which is how replay mode — no microphone, same blank
 * page — gets the same strip.
 *
 * It only ever has the one placement, the middle of an empty canvas: the strip
 * is what fills the blank page while the conversation has nothing to show yet,
 * and the moment it does — `retire`, set when the first topic title arrives —
 * it fades out and does not come back. There is no docked second life, because
 * a canvas with visualizations on it does not need a microphone meter; the
 * title that replaces it says the listening is working.
 *
 * Retirement is one-way, so the fade is also the teardown: once it has run,
 * the canvas comes off the page, the loop stops and the `AudioContext` closes.
 * The microphone stream itself belongs to `useMicrophone` and keeps running.
 */
export function Waveform({
  stream,
  retire = false,
  simulate = false,
}: {
  stream: MediaStream | null
  retire?: boolean
  /**
   * Draw a stand-in level instead of listening (`speechStandIn`). Replay mode,
   * where there is no microphone to read but the same blank page to fill.
   */
  simulate?: boolean
}) {
  const canvasRef = useRef<HTMLCanvasElement>(null)
  // Set when the fade has finished. Separate from `retire` because the element
  // has to stay on the page for the length of the transition — unmounting on
  // the prop alone would snap it away instead of fading it.
  const [gone, setGone] = useState(false)

  useEffect(() => {
    if (!retire) return
    const timer = setTimeout(() => setGone(true), FADE_MS)
    return () => clearTimeout(timer)
  }, [retire])

  useEffect(() => {
    // Null once retired, since the canvas is no longer rendered: that also
    // runs this effect's cleanup, which is what stops the loop.
    const canvas = canvasRef.current
    if (!canvas) return
    const ctx = canvas.getContext('2d')
    if (!ctx) return

    const levels = new Float32Array(CAP)
    let written = 0
    // Resolved from the element's own `color`, so the bars follow the theme
    // through the cascade instead of hard-coding light and dark values here.
    let ink = getComputedStyle(canvas).color

    // Held outside `render` so the resize and theme paths can redraw the
    // current picture without needing to know anything about slot timing.
    let shift = 0
    let head = 0
    const render = () => draw(ctx, levels, written, ink, shift, head)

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

    // The one reading everything below works from: amplitude right now, on the
    // scale a `getUserMedia` stream delivers. Null means there is nothing to
    // read and the strip stays on its idle row of dots.
    let amplitude: ((now: number) => number) | null = null

    if (simulate) {
      amplitude = speechStandIn()
    } else if (stream && stream.getAudioTracks().length > 0) {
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
      amplitude = () => {
        analyser.getByteTimeDomainData(samples)
        let sum = 0
        for (let i = 0; i < samples.length; i++) {
          const v = (samples[i] - 128) / 128
          sum += v * v
        }
        // RMS, not peak: peak slams to full height on any transient, while RMS
        // tracks loudness as it is heard and gives the bars their shape.
        return Math.sqrt(sum / samples.length)
      }
    }

    if (amplitude) {
      const read = amplitude
      let peak = GATE_MIN * PEAK_HEADROOM
      // Negative until the first bar seeds it, so the floor starts from a real
      // reading of this microphone rather than a guess. Seeding on speech is
      // self-correcting: NOISE_FALL pulls it down within a few bars.
      let noise = -1
      let gate = GATE_MIN
      let slotMax = 0
      let lastPush = performance.now()
      let nextPush = lastPush + BAR_MS

      /**
       * Reading → bar height, against the gain state as it stands. Shared by
       * the completed bar and the one still filling, so the leading bar grows
       * on the same scale it will settle at.
       */
      const levelAt = (v: number) => {
        const excess = Math.max(0, v - gate)
        const voice = Math.pow(Math.min(excess / peak, 1), CURVE)
        // The ungated reading keeps `LIVE` of the height, so room tone still
        // moves the bars a little even though the gate calls it silence.
        const alive = LIVE * Math.min(v / gate, 1)
        return Math.min(1, voice + alive)
      }

      const tick = (now: number) => {
        frame = requestAnimationFrame(tick)

        // Sampled every frame, so a consonant landing between two bars still
        // registers in the one that is filling.
        const rms = read(now)
        if (rms > slotMax) slotMax = rms

        if (now >= nextPush) {
          // Set from `now` rather than advanced by BAR_MS, so a stalled tab
          // resumes instead of firing a burst of catch-up bars.
          lastPush = now
          nextPush = now + BAR_MS

          // Track the room, then gate against it, then normalise what is left:
          // the auto-gain only ever sees how loud things are *above* the
          // noise, so a quiet room cannot scale its own hiss up to fill the
          // widget.
          noise =
            noise < 0
              ? slotMax
              : noise +
                (slotMax - noise) * (slotMax < noise ? NOISE_FALL : NOISE_RISE)
          gate = Math.max(noise * GATE_MULT, GATE_MIN)
          peak = Math.max(
            Math.max(0, slotMax - gate),
            peak * PEAK_DECAY,
            gate * PEAK_HEADROOM,
          )

          levels[written % CAP] = levelAt(slotMax)
          written++
          slotMax = 0
        }

        // Every frame, not just on a push: this is what turns the 10 px jump
        // per slot into a glide. `shift` is clamped because a stalled tab can
        // leave `now` well past the slot it was in.
        shift = Math.min(1, (now - lastPush) / BAR_MS)
        head = levelAt(slotMax)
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
  }, [stream, simulate, gone])

  if (gone) return null

  return (
    <canvas
      ref={canvasRef}
      className={`waveform${retire ? ' waveform--leaving' : ''}`}
      style={{ '--wave-leave-ms': `${FADE_MS}ms` } as CSSProperties}
      aria-hidden="true"
    />
  )
}
