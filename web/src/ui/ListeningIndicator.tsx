import type { MicStatus } from '../audio/useMicStream'
import './indicator.css'

const LABELS: Record<MicStatus, string> = {
  requesting: 'Waiting for microphone access',
  listening: 'Listening',
  denied: 'Microphone access denied',
  unavailable: 'No microphone',
}

/**
 * Top-right status light. Red and pulsing while the mic is live, a flat grey
 * dot otherwise. No visible text — the label is for screen readers only.
 */
export function ListeningIndicator({ status }: { status: MicStatus }) {
  return (
    <div
      className={`mic mic--${status}`}
      role="status"
      aria-label={LABELS[status]}
    >
      <span className="mic-ring" />
      <span className="mic-dot" />
    </div>
  )
}
