import { useRef, type ReactNode, type RefObject } from 'react'
import { createPortal } from 'react-dom'
import { useFocusTrap } from './useFocusTrap'

export type NavDrawerProps = {
  open: boolean
  onClose: () => void
  children: ReactNode
  /** Focus returns here on close; normally the header hamburger. */
  returnFocusRef?: RefObject<HTMLElement | null>
}

/**
 * Left-hand navigation overlay for widths below `md` (#465). Focus trapping,
 * Escape, focus return and the reference-counted body scroll lock all come
 * from `useFocusTrap`; this component owns only the panel and its backdrop.
 * It is a dedicated surface, not the right-hand record `Drawer`, which has
 * mandatory title/description semantics.
 */
export function NavDrawer({ open, onClose, children, returnFocusRef }: NavDrawerProps) {
  const panelRef = useRef<HTMLDivElement>(null)

  useFocusTrap(open, panelRef, { onEscape: onClose, returnFocusRef })

  if (!open) return null

  return createPortal(
    <>
      <div
        data-testid="nav-backdrop"
        aria-hidden="true"
        className="fixed inset-0 z-40 bg-black/60"
        onClick={onClose}
      />
      <div
        ref={panelRef}
        role="dialog"
        aria-modal="true"
        aria-label="Navigation"
        tabIndex={-1}
        className="fixed inset-y-0 left-0 z-50 flex w-72 max-w-[85vw] flex-col border-r border-ink-700 bg-ink-900 shadow-2xl outline-none"
      >
        <header className="flex h-16 items-center justify-between border-b border-ink-800 px-5">
          <p className="text-sm font-semibold tracking-wide text-zinc-100">Navigation</p>
          <button
            type="button"
            aria-label="Close"
            onClick={onClose}
            className="rounded-md px-2 py-1 text-zinc-400 hover:bg-ink-800 hover:text-zinc-100 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-400"
          >
            <span aria-hidden="true">×</span>
          </button>
        </header>
        <div className="flex min-h-0 flex-1 flex-col">{children}</div>
      </div>
    </>,
    document.body,
  )
}
