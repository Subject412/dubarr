import { Menu } from '../Menu'
import { RescanGlyph } from './RescanLabel'

/**
 * One row's trailing action cell: the P1 `…` menu (#343) plus the visible
 * busy/verdict feedback the menu itself cannot show.
 *
 * Rescan is the only item. The menu closes on select, so the inline
 * `role="status"` line is what tells the operator the request is still in
 * flight; reopening the menu shows the item disabled with the same label.
 * The menu is portalled because every caller sits inside a table with
 * `overflow-x-auto` — an inline popover would be clipped.
 */
export function RescanMenu({
  label,
  title,
  rescanning,
  note,
  onRescan,
  cellClassName = 'px-4 py-3',
}: {
  /** Accessible name of the row menu, e.g. “Actions for Dune”. */
  label: string
  /** Explanatory tooltip on the item; native `title`, never the item's name. */
  title: string
  rescanning: boolean
  /** The route's verdict, shown under the menu after a request settles. */
  note?: string
  onRescan: () => void
  cellClassName?: string
}) {
  return (
    <td className={cellClassName}>
      <Menu
        label={label}
        portal
        items={[
          {
            id: 'rescan',
            label: rescanning ? 'Rescanning...' : 'Rescan',
            icon: <RescanGlyph />,
            title,
            disabled: rescanning,
            onSelect: onRescan,
          },
        ]}
      />
      {rescanning && (
        <p role="status" className="mt-1 flex items-center gap-1 text-xs text-zinc-400">
          <span aria-hidden="true" className="inline-block animate-spin">
            ↻
          </span>
          Rescanning...
        </p>
      )}
      {note && (
        <p role="status" className="mt-1 max-w-64 text-xs text-amber-300">
          {note}
        </p>
      )}
    </td>
  )
}
