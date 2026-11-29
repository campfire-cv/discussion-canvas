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
  requesting: 'Stop recording',
  listening: 'Stop recording',
  off: 'Start recording',
  denied: 'Start recording',
  unavailable: 'Start recording',
}

/**
 * Top-right status light, and the switch for the microphone: red and pulsing
 * while the mic is live, a still red circle when it is off (a record button
 * waiting to be pressed), a flat grey dot while it is being asked for.
 * Clicking it starts or stops recording. No visible text — the status is
 * announced to screen readers only.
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
      title={`${LABELS[status]} — click to ${live ? 'stop' : 'start'}`}
    >
      <span className="mic-ring" />
      <span className="mic-dot" />
      <span className="sr-only" role="status">
        {LABELS[status]}
      </span>
    </button>
  )
}
