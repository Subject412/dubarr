/**
 * #364: one Rescan face for every library surface.
 *
 * `RescanGlyph` is the decorative `↻` — the row menu passes it through the P1
 * `MenuItem.icon` slot, where it is rendered aria-hidden, so the accessible
 * name stays the plain label. `RescanLabel` is the visible glyph plus the
 * textual `Rescan` / `Rescanning...` pair used on the detail action button.
 */
export function RescanGlyph() {
  return <span aria-hidden="true">↻</span>
}

export function RescanLabel({ busy = false }: { busy?: boolean }) {
  return (
    <>
      <RescanGlyph /> {busy ? 'Rescanning...' : 'Rescan'}
    </>
  )
}
