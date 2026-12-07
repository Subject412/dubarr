import { useEffect, useRef, type RefObject } from 'react'

export type FocusTrapOptions = {
  onEscape?: () => void
  /** Focused on activation; default: first focusable in the container. */
  initialFocusRef?: RefObject<HTMLElement | null>
  /** Restored on deactivation; default: document.activeElement at activation. */
  returnFocusRef?: RefObject<HTMLElement | null>
  /** Disable background scroll while active; default true. */
  lockScroll?: boolean
}

/**
 * Focusable candidates. Layout cannot be consulted: jsdom has none, and the
 * tests run there. `disabled`, `hidden` and `aria-hidden` are filtered after
 * the query instead.
 */
const FOCUSABLE_SELECTOR = [
  'a[href]',
  'area[href]',
  'button',
  'input:not([type="hidden"])',
  'select',
  'textarea',
  'iframe',
  'object',
  'embed',
  'audio[controls]',
  'video[controls]',
  '[contenteditable="true"]',
  '[tabindex]',
].join(',')

type TrapEntry = { container: HTMLElement }

/** Active traps, oldest first. Only the last entry handles Escape and Tab. */
const trapStack: TrapEntry[] = []

let scrollLockCount = 0
let scrollLockPreviousOverflow = ''

function focusableElements(container: HTMLElement): HTMLElement[] {
  return Array.from(container.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR)).filter(
    (element) => {
      if (element.hasAttribute('disabled')) return false
      if (element.tabIndex < 0) return false
      if (element.closest('[hidden]')) return false
      if (element.closest('[aria-hidden="true"]')) return false
      return true
    },
  )
}

function acquireScrollLock(): void {
  if (scrollLockCount === 0) {
    scrollLockPreviousOverflow = document.body.style.overflow
    document.body.style.overflow = 'hidden'
  }
  scrollLockCount += 1
}

function releaseScrollLock(): void {
  scrollLockCount = Math.max(0, scrollLockCount - 1)
  if (scrollLockCount === 0) {
    document.body.style.overflow = scrollLockPreviousOverflow
  }
}

/** First focusable after `from` in document order, if any. */
function focusableAfter(
  focusables: readonly HTMLElement[],
  from: Element | null,
): HTMLElement | undefined {
  if (!from) return focusables[0]
  return focusables.find(
    (element) => (from.compareDocumentPosition(element) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0,
  )
}

/** Last focusable before `from` in document order, if any. */
function focusableBefore(
  focusables: readonly HTMLElement[],
  from: Element | null,
): HTMLElement | undefined {
  if (!from) return focusables[focusables.length - 1]
  for (let index = focusables.length - 1; index >= 0; index -= 1) {
    const element = focusables[index]
    if ((from.compareDocumentPosition(element) & Node.DOCUMENT_POSITION_PRECEDING) !== 0) {
      return element
    }
  }
  return undefined
}

/**
 * Traps focus inside `containerRef` while `active` is true. Shared by Drawer
 * and ConfirmDialog: it owns the Tab/Shift+Tab wrap, Escape handling, focus
 * restoration and the reference-counted body scroll lock, so those primitives
 * never reimplement them.
 *
 * Traps stack. A ConfirmDialog over a Drawer pushes a second trap; only the
 * newest handles Escape and Tab, and closing it leaves the lower one active.
 * Escape is read on the document bubble phase, so a Menu inside a Drawer can
 * `stopPropagation()` and close before the Drawer does.
 */
export function useFocusTrap(
  active: boolean,
  containerRef: RefObject<HTMLElement | null>,
  options: FocusTrapOptions = {},
): void {
  // Options are usually inline objects; keeping them in a ref lets the trap
  // effect depend only on `active` without tearing down on every parent
  // render. The sync effect is declared first so it runs before the trap
  // effect after a commit.
  const optionsRef = useRef(options)
  useEffect(() => {
    optionsRef.current = options
  })

  useEffect(() => {
    if (!active) return
    const container = containerRef.current
    if (!container) return

    const entry: TrapEntry = { container }
    trapStack.push(entry)

    const { initialFocusRef, returnFocusRef, lockScroll: lockScrollOption } = optionsRef.current
    const lockScroll = lockScrollOption !== false
    if (lockScroll) acquireScrollLock()

    const previousActive =
      document.activeElement instanceof HTMLElement ? document.activeElement : null

    const initial = initialFocusRef?.current
    if (initial) {
      initial.focus()
    } else {
      const [first] = focusableElements(container)
      ;(first ?? container).focus()
    }

    const onKeyDown = (event: KeyboardEvent) => {
      if (event.defaultPrevented) return
      if (trapStack[trapStack.length - 1] !== entry) return

      if (event.key === 'Escape') {
        optionsRef.current.onEscape?.()
        return
      }
      if (event.key !== 'Tab') return

      const focusables = focusableElements(container)
      if (focusables.length === 0) {
        event.preventDefault()
        container.focus()
        return
      }

      const first = focusables[0]
      const last = focusables[focusables.length - 1]
      const current = document.activeElement
      // Focus can rest on a node the filter excludes: the container itself, or
      // an `initialFocusRef` title carrying tabIndex={-1}. Such a node is
      // outside the focusable sequence; move to its directional neighbour in
      // document order, wrapping only when none remains in that direction.
      const outside =
        current === null ||
        !container.contains(current) ||
        !focusables.includes(current as HTMLElement)

      if (event.shiftKey) {
        if (current === first) {
          event.preventDefault()
          last.focus()
        } else if (outside) {
          event.preventDefault()
          ;(focusableBefore(focusables, current) ?? last).focus()
        }
      } else if (current === last) {
        event.preventDefault()
        first.focus()
      } else if (outside) {
        event.preventDefault()
        ;(focusableAfter(focusables, current) ?? first).focus()
      }
    }

    document.addEventListener('keydown', onKeyDown)

    return () => {
      document.removeEventListener('keydown', onKeyDown)
      const wasTop = trapStack[trapStack.length - 1] === entry
      const index = trapStack.indexOf(entry)
      if (index !== -1) trapStack.splice(index, 1)
      if (lockScroll) releaseScrollLock()

      if (!wasTop) return
      const target = returnFocusRef?.current ?? previousActive
      if (target?.isConnected) target.focus()
    }
  }, [active, containerRef])
}
