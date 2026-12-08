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
})
