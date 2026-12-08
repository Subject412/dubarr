import { act, renderHook } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { DESKTOP_NAV_QUERY, useMediaQuery } from '../lib/use-media-query'

type Listener = () => void

/** Minimal matchMedia stand-in with a controllable match value. */
function stubMediaQuery(initialMatches: boolean) {
  const listeners = new Set<Listener>()
  let matches = initialMatches
  vi.stubGlobal(
    'matchMedia',
    vi.fn(() => ({
      get matches() {
        return matches
      },
      media: DESKTOP_NAV_QUERY,
      onchange: null,
      dispatchEvent: () => false,
      addEventListener: (_: string, listener: Listener) => {
        listeners.add(listener)
      },
      removeEventListener: (_: string, listener: Listener) => {
        listeners.delete(listener)
      },
      addListener: () => {},
      removeListener: () => {},
    })),
  )
  return {
    listenerCount: () => listeners.size,
    setMatches(next: boolean) {
      matches = next
      listeners.forEach((listener) => listener())
    },
  }
}

/**
 * Stand-in whose match value is looked up per `query`, so a hook that changes
 * its query re-reads a different answer without any event being dispatched.
 */
function stubMediaQueryByQuery(initial: Record<string, boolean>) {
  const matchesByQuery = { ...initial }
  vi.stubGlobal(
    'matchMedia',
    vi.fn((query: string) => ({
      get matches() {
        return matchesByQuery[query] ?? false
      },
      media: query,
      onchange: null,
      dispatchEvent: () => false,
      addEventListener: () => {},
      removeEventListener: () => {},
      addListener: () => {},
      removeListener: () => {},
    })),
  )
}

describe('useMediaQuery', () => {
  it('falls back to desktop when matchMedia is unavailable (jsdom)', () => {
    vi.stubGlobal('matchMedia', undefined)
    const { result } = renderHook(() => useMediaQuery(DESKTOP_NAV_QUERY))
    expect(result.current).toBe(true)
  })

  it('reads the initial matches value synchronously', () => {
    stubMediaQuery(false)
    const { result } = renderHook(() => useMediaQuery(DESKTOP_NAV_QUERY))
    expect(result.current).toBe(false)
  })

  it('updates on a change event and removes the listener on unmount', () => {
    const media = stubMediaQuery(false)
    const { result, unmount } = renderHook(() => useMediaQuery(DESKTOP_NAV_QUERY))
    expect(result.current).toBe(false)
    expect(media.listenerCount()).toBe(1)

    act(() => media.setMatches(true))
    expect(result.current).toBe(true)

    unmount()
    expect(media.listenerCount()).toBe(0)
  })

  it('re-syncs when the query flips between first render and the effect attaching', () => {
    // First call is the `useState` read at render, second is the effect's.
    // The `md` crossing in between is never delivered as an event.
    const values = [false, true]
    let call = 0
    vi.stubGlobal(
      'matchMedia',
      vi.fn(() => {
        const matches = values[Math.min(call, values.length - 1)]
        call += 1
        return {
          get matches() {
            return matches
          },
          media: DESKTOP_NAV_QUERY,
          onchange: null,
          dispatchEvent: () => false,
          addEventListener: () => {},
          removeEventListener: () => {},
          addListener: () => {},
          removeListener: () => {},
        }
      }),
    )

    const { result } = renderHook(() => useMediaQuery(DESKTOP_NAV_QUERY))
    expect(result.current).toBe(true)
  })

  it('re-syncs when the query changes after mount', () => {
    stubMediaQueryByQuery({
      '(min-width: 30rem)': false,
      '(min-width: 60rem)': true,
    })
    const { result, rerender } = renderHook(({ query }) => useMediaQuery(query), {
      initialProps: { query: '(min-width: 30rem)' },
    })
    expect(result.current).toBe(false)

    rerender({ query: '(min-width: 60rem)' })
    expect(result.current).toBe(true)
  })
})
