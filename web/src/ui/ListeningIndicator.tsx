import type { MicStatus } from '../audio/useMicStream'
import './indicator.css'

const LABELS: Record<MicStatus, string> = {
  requesting: 'Waiting for microphone access',
  listening: 'Listening',
  off: 'Microphone off',
  denied: 'Microphone access denied',
  unavailable: 'No microphone',
}

const ACTIONS: Record<MicStatus, string> = {
  requesting: 'Pause recording',
  listening: 'Pause recording',
  off: 'Start recording',
  denied: 'Start recording',
  unavailable: 'Start recording',
}

/**
 * Top-right status light, and the switch for the microphone. Two states that
 * look nothing alike, because they are a toggle and a glance has to tell them
 * apart: a red dot breathing inside an expanding halo while the mic is live,
 * and a pause glyph in ink — two bars, nothing moving behind them — when it is
 * off. Shape, colour and motion all change together, so neither state leans on
 * the animation alone. A faint, flat dot while access is being asked for.
 * Clicking it starts or pauses recording on the same session. No visible text
 * — the status is announced to screen readers only.
 */
export function ListeningIndicator({
  status,
  onToggle,
}: {
  status: MicStatus
  onToggle: () => void
}) {
  const live = status === 'listening' || status === 'requesting'
  return (
    <button
      type="button"
      className={`mic mic--${status}`}
      onClick={onToggle}
      aria-pressed={live}
      aria-label={ACTIONS[status]}
      title={`${LABELS[status]} — click to ${live ? 'pause' : 'start'}`}
    >
      <span className="mic-ring" />
      <span className="mic-dot" />
      <span className="sr-only" role="status">
        {LABELS[status]}
      </span>
    </button>
  )
}
