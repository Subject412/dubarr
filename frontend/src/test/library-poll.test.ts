import { describe, expect, it } from 'vitest'
import { librarySyncPollInterval } from '../lib/library'

// The live-sync poll policy is pure, so it needs no query client or timers.
// If it ever collapses to `false` the syncing expectations below fail, which
// is the point: an idle library must stop polling, a running pass must not.
describe('library sync poll interval', () => {
  it('polls fast, backs off, and stops when idle', () => {
    expect(librarySyncPollInterval(false, 0)).toBe(false)
    expect(librarySyncPollInterval(false, 99)).toBe(false)

    expect(librarySyncPollInterval(true, 0)).toBe(1_500)
    expect(librarySyncPollInterval(true, 9)).toBe(1_500)
    expect(librarySyncPollInterval(true, 10)).toBe(5_000)
    expect(librarySyncPollInterval(true, 10_000)).toBe(5_000)

    expect(librarySyncPollInterval(false, 0)).toBe(false)
  })
})
