import { Fragment, useEffect, useMemo, useRef, useState } from "react";
import { LEAD_MS, WORD_MS } from "./titleMoment";
import "./canvasheading.css";

/** What stands in the corner before the conversation has a subject. */

/**
 * The page's title, and the two places it lives.
 *
 * The canvas has three states and this is the one thing that reads them all:
 *
 * 1. **Nothing yet.** The app's own name, a watermark in the corner, with the
 *    waveform holding the middle of the page.
 * 2. **A subject, nothing drawn.** The agent has worked out what is being
 *    talked about. The waveform leaves and the topic writes itself across the
 *    middle, word by word, where the strip was — the whole page is that one
 *    sentence, because it is the only thing the app has to say yet. The app
 *    name keeps the corner, so it is on screen for as long as the canvas is
 *    empty rather than being evicted by the first thing the agent hears.
 *    The campfire mark opens the corner line in every one of them — it is the
 *    app, not the subject, so it neither writes itself out nor flies anywhere.
 * 3. **Something drawn.** `docked`: the visualizations are the content now, so
 *    the title shrinks and flies to the corner, taking it over from the app
 *    name as it fades. Those visualizations pan freely under the corner, so the
 *    docked heading carries a translucent blurred backdrop (`canvasheading.css`)
 *    behind the mark and title so slides drifting past don't wash them out.
 *    Not the instant the first one arrives — the agent
 *    starts the page in the same breath as the topic, so `App.tsx` holds the
 *    canvas back until the title's moment is up (`titleMoment.ts`).
 */
export function CanvasHeading({
  title,
  docked,
}: {
  title: string;
  docked: boolean;
}) {
  return (
    <>
      {/* Ahead of whichever word holds the corner. It only ever shifts up a
          little, to stay level with the line beside it. */}
      <CampfireMark docked={docked} />
      {/* Kept mounted at zero opacity once the title takes the corner, so it
          fades out under the arriving title instead of blinking away. */}
      <p className={`canvas-mark${docked ? " canvas-mark--gone" : ""}`}>
        camp<span className="text-(--logo-flame)">fire</span>
      </p>
      {/* Keyed by the title, so a new topic is a new element and writes itself
          out from the first word. `docked` changing is not a new title, so the
          flight to the corner happens on the one node — a CSS transition
          rather than a cut. */}
      {title && <StreamedTitle key={title} title={title} docked={docked} />}
    </>
  );
}

/**
 * The app's mark: five flame bars over two crossed logs.
 *
 * The lockup's wordmark is left out on purpose. What sits beside the mark here
 * is already either the app's name or the topic, so drawing "campfire" into
 * the glyph would print it twice; the corner is also the tightest space on the
 * page, and the full lockup is five times as wide.
 *
 * One drawing serves both schemes: the flame is `--logo-flame` (`index.css`,
 * a value per scheme) and the logs are `currentColor`, so they match the ink
 * of the line they open. `aria-hidden` because the app's name is already in
 * the text next to it.
 */
function CampfireMark({ docked }: { docked: boolean }) {
  return (
    <svg
      className={`canvas-logo${docked ? " canvas-logo--corner" : ""}`}
      // The lockup's own coordinates, cropped to the glyph: the bars' box
      // widened by the logs' half stroke (2.1) at each end.
      viewBox="5.9 7.1 36.2 37"
      aria-hidden="true"
      focusable="false"
    >
      <g fill="var(--logo-flame)">
        <rect x="8.6" y="22.94" width="4.4" height="14.19" rx="2.2" />
        <rect x="15.2" y="14.14" width="4.4" height="24.22" rx="2.2" />
        <rect x="21.8" y="7.1" width="4.4" height="32.5" rx="2.2" />
        <rect x="28.4" y="15.9" width="4.4" height="22.46" rx="2.2" />
        <rect x="35" y="23.82" width="4.4" height="13.3" rx="2.2" />
      </g>
      <path
        d="M8 42L40 36M8 36L40 42"
        fill="none"
        stroke="currentColor"
        strokeWidth="4.2"
        strokeLinecap="round"
      />
    </svg>
  );
}

/**
 * One title, revealed a word at a time — the way a model streams it.
 *
 * `docked` prints the whole thing at once instead, for the two cases where the
 * reveal would be a lie: a session reopened onto a canvas that already has
 * visualizations (the title is old news, not an arrival), and a title still
 * mid-reveal when the first visualization lands, where the heading has a
 * corner to fly to and should not be half-written on the way.
 */
function StreamedTitle({ title, docked }: { title: string; docked: boolean }) {
  const words = useMemo(() => title.split(/\s+/).filter(Boolean), [title]);
  const [shown, setShown] = useState(0);
  // The reveal only ever moves forwards. Removing the last visualization sends
  // `docked` back to false, which restarts the effect below; without this it
  // would restart the *reveal*, re-typing a title that has been up for
  // minutes.
  const reached = useRef(0);

  useEffect(() => {
    // Nothing to run: the render below prints every word while docked.
    if (docked) return;

    // A chain of one-shot timers rather than an interval, since the first gap
    // is longer than the rest and a cancelled chain cannot leave a tick queued.
    let timer = 0;
    let next = reached.current;
    const step = () => {
      next++;
      reached.current = next;
      setShown(next);
      if (next < words.length) timer = window.setTimeout(step, WORD_MS);
    };
    if (next < words.length)
      timer = window.setTimeout(step, next === 0 ? LEAD_MS : WORD_MS);
    return () => window.clearTimeout(timer);
  }, [docked, words]);

  return (
    <h1
      className={`canvas-heading canvas-heading--${docked ? "corner" : "hero"}`}
      // The words are decoration as far as assistive tech goes: announcing a
      // heading that grows by a word every 120 ms would be six announcements
      // of the same title. The label carries the whole thing and `aria-live`
      // says it once.
      aria-live="polite"
      aria-label={title}
    >
      {(docked ? words : words.slice(0, shown)).map((word, i) => (
        <Fragment key={i}>
          {/* A real text node, outside the span: leading whitespace inside an
              inline-block is dropped, which would run the words together. */}
          {i > 0 && " "}
          <span className="canvas-heading__word" aria-hidden="true">
            {word}
          </span>
        </Fragment>
      ))}
    </h1>
  );
}
