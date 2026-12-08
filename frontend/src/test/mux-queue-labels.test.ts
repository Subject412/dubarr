import { describe, expect, it } from 'vitest'
import type { SyncVerdict } from '../lib/api'
import {
  VERDICT_CODES,
  VERDICT_LABELS,
  verdictLabel,
} from '../lib/mux-queue-labels'

/** The union's members, spelled out so a new constant must be added here too. */
const everyVerdict = {
  ok: true,
  drifting: true,
  unreliable: true,
  out_of_range: true,
} satisfies Record<SyncVerdict, true>

describe('mux queue verdict labels (#334)', () => {
  it('maps the table and its codes to every SyncVerdict constant', () => {
    const expected = Object.keys(everyVerdict).sort()
    expect([...VERDICT_CODES].sort()).toEqual(expected)
    expect(Object.keys(VERDICT_LABELS).sort()).toEqual(expected)
  })

  it('names every verdict constant with a human label and a measured tooltip', () => {
    expect(VERDICT_CODES).toHaveLength(4)
    for (const code of VERDICT_CODES) {
      const view = verdictLabel(code)
      expect(view.label.trim()).not.toBe('')
      expect(view.label).not.toBe(code)
      expect(view.tooltip.trim()).not.toBe('')
      expect(VERDICT_LABELS[code]).toBe(view)
    }
  })

  it('pins the settled labels', () => {
    expect(verdictLabel('ok').label).toBe('Sync verified')
    expect(verdictLabel('drifting').label).toBe('Drifts')
    expect(verdictLabel('unreliable').label).toBe('Unreliable')
    expect(verdictLabel('out_of_range').label).toBe('Out of range')
  })

  it('never renders an unknown code as the label', () => {
    for (const code of ['', 'unambiguous', 'OK', 'constructor', '__proto__', 'toString']) {
      const view = verdictLabel(code)
      expect(view.label).toBe('Unknown verdict')
      expect(view.label).not.toBe(code)
      expect(view.tooltip.trim()).not.toBe('')
    }
  })
})
