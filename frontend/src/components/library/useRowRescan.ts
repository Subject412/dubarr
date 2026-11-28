import { useEffect, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { LibraryRescanError, type LibraryRescanResponse } from '../../lib/library'

/**
 * Per-row rescan state shared by the Movies tab and the TV tree: which rows are
 * in flight, the inline verdict per row, and the invalidation every rescan
 * triggers. Rows are independent — one slow arr must not block rescanning
 * another — so the state is keyed by the caller's row id (a number for movies,
 * a kind-prefixed string for the TV tree).
 *
 * Every key in `invalidateKeys` is invalidated once the request settles, on a
 * 202 and on a refusal alike: the rescan may have changed what arr holds either
 * way. The verdict text is the one the rescan routes report: an accepted
 * command whose re-read failed is a note, not an error, and a refused request
 * names its reason.
 */
export function useRowRescan(invalidateKeys: readonly (readonly unknown[])[]) {
  const queryClient = useQueryClient()
  const mountedRef = useRef(true)
  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
    }
  }, [])

  const [inFlight, setInFlight] = useState<ReadonlySet<string | number>>(
    () => new Set<string | number>(),
  )
  const [notes, setNotes] = useState<Record<string | number, string>>({})

  const start = async (
    key: string | number,
    request: () => Promise<LibraryRescanResponse>,
  ) => {
    if (inFlight.has(key)) return
    setInFlight((prev) => new Set(prev).add(key))
    setNotes((prev) => {
      if (!(key in prev)) return prev
      const next = { ...prev }
      delete next[key]
      return next
    })
    try {
      const result = await request()
      // Accepted or not, what the page shows may now be stale: arr was asked to
      // look at the item again, so re-read every affected query either way.
      await Promise.all(
        invalidateKeys.map((queryKey) => queryClient.invalidateQueries({ queryKey })),
      )
      if (!mountedRef.current) return
      if (result.reread === 'failed') {
        const cause = result.reread_error || 'unknown error'
        setNotes((prev) => ({
          ...prev,
          [key]: `The rescan was accepted, but re-reading the item failed: ${cause}`,
        }))
      }
    } catch (error) {
      if (!mountedRef.current) return
      const message =
        error instanceof LibraryRescanError || error instanceof Error
          ? error.message
          : 'unknown error'
      setNotes((prev) => ({ ...prev, [key]: `Could not rescan: ${message}` }))
    } finally {
      if (mountedRef.current) {
        setInFlight((prev) => {
          const next = new Set(prev)
          next.delete(key)
          return next
        })
      }
    }
  }

  return { inFlight, notes, start }
}
