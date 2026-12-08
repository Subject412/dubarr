import { useEffect, useState } from 'react'

/** Tailwind's `md` breakpoint (48rem = 768px) as a media query. */
export const DESKTOP_NAV_QUERY = '(min-width: 48rem)'

/**
 * Tracks a media query. jsdom has no `matchMedia`; the guarded fallback keeps
 * the desktop layout (and every existing test's geometry) when it is missing.
 * Window width is never read directly — the CSS breakpoint is the authority.
 */
export function useMediaQuery(query: string, fallback = true): boolean {
  const read = (): boolean => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return fallback
    try {
      return window.matchMedia(query).matches
    } catch {
      return fallback
    }
  }

  const [matches, setMatches] = useState<boolean>(read)

  useEffect(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return
    const media = window.matchMedia(query)
    // The listener re-reads `matches` rather than trusting the event payload:
    // the query object is the single source of truth.
    const onChange = () => setMatches(media.matches)
    media.addEventListener('change', onChange)
    return () => media.removeEventListener('change', onChange)
  }, [query])

  return matches
}
