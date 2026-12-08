/**
 * The verdict table (#334). One place names what the checkpoints measured, so a
 * row never renders the raw engine code and every label carries the measurement
 * behind it as a tooltip. `stateBadge` in the queue page stays the separate
 * vocabulary for where the job is; this table is only the verdict.
 */

import type { SyncVerdict } from './api'

export type VerdictTone = 'neutral' | 'success' | 'warning' | 'danger'

export type VerdictLabel = {
  tone: VerdictTone
  /** The human name for the verdict; never the raw engine code. */
  label: string
  /** What was measured, shown on hover. */
  tooltip: string
}

export const VERDICT_LABELS = {
  ok: {
    tone: 'success',
    label: 'Sync verified',
    tooltip: 'Checkpoint cross-correlation across the film found a stable offset.',
  },
  drifting: {
    tone: 'warning',
    label: 'Drifts',
    tooltip:
      'Checkpoint offsets form a sloped line: donor and target run at different speeds.',
  },
  unreliable: {
    tone: 'warning',
    label: 'Unreliable',
    tooltip: 'Checkpoint correlation was too weak to confirm a stable offset.',
  },
  out_of_range: {
    tone: 'danger',
    label: 'Out of range',
    tooltip: 'A checkpoint offset falls outside the configured search range.',
  },
} as const satisfies Record<SyncVerdict, VerdictLabel>

/**
 * Every verdict the engine writes. The `Record<SyncVerdict, …>` above is what
 * makes a new constant fail the build until it gains a label here; this list is
 * the runtime view the table test checks.
 */
export const VERDICT_CODES = Object.keys(VERDICT_LABELS) as SyncVerdict[]

const unknownVerdict: VerdictLabel = {
  tone: 'neutral',
  label: 'Unknown verdict',
  tooltip: 'The engine returned a verdict this build does not recognise.',
}

/** A verdict's label and tone; an unrecognised code reads as unknown, not raw. */
export function verdictLabel(verdict: string): VerdictLabel {
  // Own keys only: `constructor`/`toString`/`__proto__` are inherited members,
  // not verdicts, and indexing without this guard yields a blank pill.
  if (!Object.hasOwn(VERDICT_LABELS, verdict)) return unknownVerdict
  return (VERDICT_LABELS as Record<string, VerdictLabel>)[verdict]
}
