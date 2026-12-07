import { useId, useRef, type KeyboardEvent as ReactKeyboardEvent, type ReactNode, type RefObject } from 'react'
import { createPortal } from 'react-dom'
import { useFocusTrap } from './useFocusTrap'
import { Button } from './ui'

export type ConfirmDialogProps = {
  open: boolean
  title: string
  description?: ReactNode
  confirmLabel: string
  /** Default “Cancel”. */
  cancelLabel?: string
  onConfirm: () => void
  onCancel: () => void
  /** Disables the confirm button; Cancel and Escape stay available. */
  busy?: boolean
  /** Default “danger”. */
  tone?: 'danger' | 'default'
  returnFocusRef?: RefObject<HTMLElement | null>
}

/**
 * Deliberate-action confirm. Cancel is the only close control and receives
 * focus on open; Escape cancels; Enter never confirms. Focus, Escape, Tab and
 * focus restoration come from `useFocusTrap`, so a dialog stacked over a
 * Drawer leaves the drawer open when it cancels.
 *
 * Cancel is rendered first so the trap's default initial focus lands on it.
 */
export function ConfirmDialog({
  open,
  title,
  description,
  confirmLabel,
  cancelLabel = 'Cancel',
  onConfirm,
  onCancel,
  busy = false,
  tone = 'danger',
  returnFocusRef,
}: ConfirmDialogProps) {
  const panelRef = useRef<HTMLDivElement>(null)
  const titleId = useId()
  const descriptionId = useId()

  useFocusTrap(open, panelRef, { onEscape: onCancel, returnFocusRef })

  if (!open) return null

  function confirm() {
    if (busy) return
    onConfirm()
  }

  /**
   * A focused button natively confirms on Enter. The dialog must never do
   * that, so Enter is swallowed and Space is handled here (with its native
   * keyup click suppressed by `preventDefault`).
   */
  function onConfirmKeyDown(event: ReactKeyboardEvent<HTMLButtonElement>) {
    if (event.key === 'Enter') {
      event.preventDefault()
      return
    }
    if (event.key === ' ') {
      event.preventDefault()
      confirm()
    }
  }

  return createPortal(
    <>
      <div
        data-testid="confirm-backdrop"
        aria-hidden="true"
        className="fixed inset-0 z-[60] bg-black/70"
      />
      <div
        ref={panelRef}
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        aria-describedby={description ? descriptionId : undefined}
        tabIndex={-1}
        className="fixed left-1/2 top-1/2 z-[70] w-full max-w-md -translate-x-1/2 -translate-y-1/2 rounded-xl border border-ink-700 bg-ink-900 p-5 shadow-2xl outline-none"
      >
        <h2 id={titleId} className="text-lg font-semibold text-zinc-100">
          {title}
        </h2>
        {description && (
          <div id={descriptionId} className="mt-2 text-sm text-zinc-400">
            {description}
          </div>
        )}

        <div className="mt-5 flex justify-end gap-2">
          <Button type="button" variant="secondary" onClick={onCancel}>
            {cancelLabel}
          </Button>
          <Button
            type="button"
            variant={tone === 'danger' ? 'danger' : 'primary'}
            disabled={busy}
            aria-busy={busy ? true : undefined}
            onClick={confirm}
            onKeyDown={onConfirmKeyDown}
          >
            {confirmLabel}
          </Button>
        </div>
      </div>
    </>,
    document.body,
  )
}
