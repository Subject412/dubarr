import { useId, useRef, type ReactNode, type RefObject } from 'react'
import { createPortal } from 'react-dom'
import { cn } from '../lib/cn'
import { useFocusTrap } from './useFocusTrap'
import { Button } from './ui'

export type DrawerProps = {
  open: boolean
  onClose: () => void
  title: string
  description?: ReactNode
  children: ReactNode
  footer?: ReactNode
  /** Optional controls before the close button (e.g. a job-actions Menu). */
  headerActions?: ReactNode
  /** md = max-w-md, lg = max-w-2xl, xl = max-w-4xl; default “lg”. */
  size?: 'md' | 'lg' | 'xl'
  /** Backdrop click; default false (a bench must not close by a stray click). */
  closeOnBackdrop?: boolean
  initialFocusRef?: RefObject<HTMLElement | null>
  returnFocusRef?: RefObject<HTMLElement | null>
  /** Body class; default “px-5 py-4”. P4 passes “p-0” for edge-to-edge video. */
  bodyClassName?: string
}

const sizeClasses = {
  md: 'max-w-md',
  lg: 'max-w-2xl',
  xl: 'max-w-4xl',
} as const

/**
 * Right-hand modal panel. Focus, Escape and scroll lock come from
 * `useFocusTrap`; this component owns only the layout and the close controls.
 * Closing unmounts the content — P4 is responsible for bench state that must
 * survive a close.
 */
export function Drawer({
  open,
  onClose,
  title,
  description,
  children,
  footer,
  headerActions,
  size = 'lg',
  closeOnBackdrop = false,
  initialFocusRef,
  returnFocusRef,
  bodyClassName,
}: DrawerProps) {
  const panelRef = useRef<HTMLDivElement>(null)
  const titleId = useId()
  const descriptionId = useId()

  useFocusTrap(open, panelRef, { onEscape: onClose, initialFocusRef, returnFocusRef })

  if (!open) return null

  return createPortal(
    <>
      <div
        data-testid="drawer-backdrop"
        aria-hidden="true"
        className="fixed inset-0 z-40 bg-black/60"
        onClick={closeOnBackdrop ? onClose : undefined}
      />
      <div
        ref={panelRef}
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        aria-describedby={description ? descriptionId : undefined}
        tabIndex={-1}
        className={cn(
          'fixed inset-y-0 right-0 z-50 flex w-full flex-col border-l border-ink-700 bg-ink-900 shadow-2xl outline-none',
          sizeClasses[size],
        )}
      >
        <header className="flex items-start justify-between gap-3 border-b border-ink-800 px-5 py-4">
          <div className="min-w-0">
            <h2 id={titleId} className="text-lg font-semibold text-zinc-100">
              {title}
            </h2>
            {description && (
              <div id={descriptionId} className="mt-1 text-sm text-zinc-400">
                {description}
              </div>
            )}
          </div>
          <div className="flex shrink-0 items-center gap-2">
            {headerActions}
            <Button type="button" variant="ghost" size="sm" aria-label="Close" onClick={onClose}>
              <span aria-hidden="true">×</span>
            </Button>
          </div>
        </header>

        <div
          data-testid="drawer-body"
          className={cn('min-h-0 flex-1 overflow-y-auto', bodyClassName ?? 'px-5 py-4')}
        >
          {children}
        </div>

        {footer && (
          <footer className="border-t border-ink-800 px-5 py-3">{footer}</footer>
        )}
      </div>
    </>,
    document.body,
  )
}
