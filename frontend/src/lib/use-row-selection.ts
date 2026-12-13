import { useCallback, useMemo, useState } from 'react'

/**
 * The ephemeral row selection both queues share (#537).
 *
 * The set holds candidate ids / job ids only: a watch-folder file the scanner
 * has not recorded has no id and is never selectable. The selection is page
 * state, not URL state — a reload clears it, while the filters survive because
 * they live in the URL. Selecting "all filtered" is a union, so a manual pick
 * hidden by a later filter is kept rather than silently dropped; the page is
 * what compares the set with the filtered ids to decide whether an action reads
 * "filtered" or "selected".
 */
export type RowSelection = {
  selected: ReadonlySet<number>
  toggle(id: number): void
  /** Union the current filtered selectable ids into the selection. */
  selectFiltered(ids: number[]): void
  /** Remove only those ids; a filter change never calls this. */
  clearFiltered(ids: number[]): void
  clear(): void
  has(id: number): boolean
}

export function useRowSelection(): RowSelection {
  const [selected, setSelected] = useState<ReadonlySet<number>>(() => new Set<number>())

  const toggle = useCallback((id: number) => {
    setSelected((current) => {
      const next = new Set(current)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  }, [])

  const selectFiltered = useCallback((ids: number[]) => {
    setSelected((current) => {
      let next: Set<number> | null = null
      for (const id of ids) {
        if (current.has(id)) continue
        next ??= new Set(current)
        next.add(id)
      }
      return next ?? current
    })
  }, [])

  const clearFiltered = useCallback((ids: number[]) => {
    setSelected((current) => {
      let next: Set<number> | null = null
      for (const id of ids) {
        if (!current.has(id)) continue
        next ??= new Set(current)
        next.delete(id)
      }
      return next ?? current
    })
  }, [])

  const clear = useCallback(() => setSelected(new Set<number>()), [])

  const has = useCallback((id: number) => selected.has(id), [selected])

  return useMemo(
    () => ({ selected, toggle, selectFiltered, clearFiltered, clear, has }),
    [selected, toggle, selectFiltered, clearFiltered, clear, has],
  )
}
