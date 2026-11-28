import { Badge } from '../ui'
import { eligibilityLabel, eligibilityTone } from '../../lib/library'

/**
 * One Processing Gate verdict, shared by the Films and TV shows tabs so a title
 * reads the same wherever it appears (#56). The vocabulary is the owner's —
 * Ready / Partial / Waiting for tag / No file — and the labels and tones come
 * from the same helpers the flat library uses, so the queue page says the same
 * words. Partial is a series-only derived state.
 *
 * A row the server sent without a verdict renders a dash: the badge never
 * guesses a state for a title whose eligibility was not reported.
 */
export function EligibilityBadge({ status, title }: { status?: string; title?: string }) {
  if (!status) {
    return (
      <span className="text-xs text-zinc-500" title="No eligibility verdict reported for this title">
        —
      </span>
    )
  }
  return (
    <span title={title} aria-label={title}>
      <Badge tone={eligibilityTone(status)}>{eligibilityLabel(status)}</Badge>
    </span>
  )
}
