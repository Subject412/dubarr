import { describe, expect, it } from 'vitest'
import { elapsedLabel } from '../lib/library'

// The label is pure, so a fixed `now` pins every row of the table.
describe('elapsed time label', () => {
  const now = Date.parse('2026-01-02T03:05:00Z')

  it('formats whole seconds as m:ss', () => {
    expect(elapsedLabel('2026-01-02T03:05:00Z', now)).toBe('0:00')
    expect(elapsedLabel('2026-01-02T03:04:01Z', now)).toBe('0:59')
    expect(elapsedLabel('2026-01-02T03:04:00Z', now)).toBe('1:00')
    expect(elapsedLabel('2026-01-02T03:03:00Z', now)).toBe('2:00')
  })

  it('parses the server space-separated UTC form', () => {
    expect(elapsedLabel('2026-01-02 03:04:00', now)).toBe('1:00')
  })

  it('clamps a future timestamp to zero and omits an invalid or absent one', () => {
    expect(elapsedLabel('2026-01-02T03:06:00Z', now)).toBe('0:00')
    expect(elapsedLabel('not a time', now)).toBeNull()
    expect(elapsedLabel('', now)).toBeNull()
    expect(elapsedLabel(null, now)).toBeNull()
    expect(elapsedLabel(undefined, now)).toBeNull()
  })
})
