import { useCallback, useEffect, useId, useLayoutEffect, useRef, useState } from 'react'
import type { KeyboardEvent as ReactKeyboardEvent, ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { cn } from '../lib/cn'

export type MenuItem = {
  id: string
  label: string
  /** Optional leading icon; decorative, rendered aria-hidden. */
  icon?: ReactNode
  /** Optional hover title on the item. */
  title?: string
  onSelect: () => void
  destructive?: boolean
  disabled?: boolean
}

export type MenuProps = {
  /** Accessible name of both the trigger and the menu, e.g. “More actions”. */
  label: string
  items: readonly MenuItem[]
  /** Popover alignment; default “end”. */
  align?: 'start' | 'end'
  /**
   * Render the popover in a portal on `document.body`, fixed-positioned to the
   * trigger and re-measured while the page scrolls or resizes. Use for a menu
   * inside a scroll container or a drawer body. Default false: inline absolute
   * popover.
   */
  portal?: boolean
  className?: string
}

type Position = {
  top?: number
  bottom?: number
  left?: number
  right?: number
  maxHeight?: number
}

const GAP = 4
const MARGIN = 8

/** The shell's content column; #464 keeps a portalled menu out of the nav. */
export const MENU_BOUNDARY_SELECTOR = '[data-menu-boundary]'

const ITEM_CLASS =
  'flex w-full items-center gap-2 rounded-md px-3 py-2 text-left text-sm text-zinc-300 hover:bg-ink-700 hover:text-zinc-100 focus-visible:bg-ink-700 focus-visible:outline-none disabled:cursor-not-allowed disabled:opacity-60'

function clamp(value: number, min: number, max: number): number {
  return Math.min(Math.max(value, min), max)
}

function samePosition(current: Position | null, next: Position): boolean {
  return (
    current != null &&
    current.top === next.top &&
    current.bottom === next.bottom &&
    current.left === next.left &&
    current.right === next.right &&
    current.maxHeight === next.maxHeight
  )
}

/** Apply the measured geometry to the node before React re-renders with it. */
function applyGeometry(node: HTMLElement, position: Position): void {
  node.style.top = position.top == null ? '' : `${position.top}px`
  node.style.bottom = position.bottom == null ? '' : `${position.bottom}px`
  node.style.left = position.left == null ? '' : `${position.left}px`
  node.style.right = position.right == null ? '' : `${position.right}px`
  node.style.maxHeight = position.maxHeight == null ? '' : `${position.maxHeight}px`
}

function firstEnabled(items: readonly MenuItem[], direction: 1 | -1): number {
  if (direction === 1) {
    const index = items.findIndex((item) => !item.disabled)
    return index === -1 ? 0 : index
  }
  for (let index = items.length - 1; index >= 0; index -= 1) {
    if (!items[index]!.disabled) return index
  }
  return Math.max(items.length - 1, 0)
}

function nextEnabled(items: readonly MenuItem[], from: number, step: 1 | -1): number {
  const count = items.length
  if (count === 0) return 0
  let index = from
  for (let attempt = 0; attempt < count; attempt += 1) {
    index = (index + step + count) % count
    if (!items[index]!.disabled) return index
  }
  return from
}

/**
 * A keyboard-operable “…” menu: one trigger, one popover, roving focus on the
 * items. Enter/Space activate, Arrows wrap, Home/End jump, Escape closes and
 * returns focus to the trigger, Tab closes and lets the browser move on.
 * Activating an item focuses the trigger *before* `onSelect`, so a confirm
 * dialog opened from the item restores focus to the menu's trigger.
 */
export function Menu({ label, items, align = 'end', portal = false, className }: MenuProps) {
  const [open, setOpen] = useState(false)
  const [activeIndex, setActiveIndex] = useState(0)
  const [position, setPosition] = useState<Position | null>(null)
  const triggerRef = useRef<HTMLButtonElement>(null)
  const menuRef = useRef<HTMLDivElement>(null)
  const itemRefs = useRef<Array<HTMLButtonElement | null>>([])
  const menuId = useId()

  /**
   * Anchor the portalled popover to the trigger. When the menu would run past
   * the viewport bottom it flips above the trigger; either way its height is
   * capped to the space it has, and the horizontal edge is clamped so the
   * popover never leaves the viewport. Height comes from `scrollHeight`: the
   * natural height survives a `max-height` cap, so a capped menu cannot drop
   * and regain its cap while the page scrolls.
   */
  const measure = useCallback(
    (menu: HTMLDivElement | null): Position | null => {
      const trigger = triggerRef.current
      if (!trigger) return null
      const rect = trigger.getBoundingClientRect()
      const width = menu?.offsetWidth ?? 0
      // `scrollHeight` is the natural height and survives a `max-height` cap;
      // 0 means "not measured yet" (jsdom included), never a clamped fallback.
      const height = menu?.scrollHeight ?? 0
      const viewportWidth = window.innerWidth || 1024
      const viewportHeight = window.innerHeight || 768
      // #464: never let a row menu slide under the sticky nav. The shell marks
      // its content column with `data-menu-boundary`; query the document (not
      // `closest`) so a menu whose trigger lives in a portal still finds it.
      // A zero-width rect means "not measured yet" (jsdom has no layout): fall
      // back to the viewport, never clamp to 0.
      const boundary = document.querySelector<HTMLElement>(MENU_BOUNDARY_SELECTOR)
      const boundaryRect = boundary?.getBoundingClientRect()
      const bounds =
        boundaryRect && boundaryRect.width > 0 && boundaryRect.right > boundaryRect.left
          ? boundaryRect
          : null
      const minLeft = (bounds?.left ?? 0) + MARGIN
      const maxLeft = Math.max(minLeft, (bounds?.right ?? viewportWidth) - width - MARGIN)
      const below = viewportHeight - MARGIN - rect.bottom - GAP
      const above = rect.top - GAP - MARGIN
      const placeAbove = height > below && above > below
      const space = Math.max(placeAbove ? above : below, 0)
      const next: Position = placeAbove
        ? { bottom: viewportHeight - rect.top + GAP }
        : { top: rect.bottom + GAP }
      if (height > space) next.maxHeight = space
      if (align === 'start') {
        next.left = clamp(rect.left, minLeft, maxLeft)
      } else {
        next.right = clamp(
          viewportWidth - rect.right,
          viewportWidth - maxLeft - width,
          viewportWidth - minLeft - width,
        )
      }
      return next
    },
    [align],
  )

  /** Re-measure, skipping writes that would only churn state (and focus). */
  const remeasure = useCallback(() => {
    const next = measure(menuRef.current)
    if (!next) return
    setPosition((current) => (samePosition(current, next) ? current : next))
  }, [measure])

  // Measure as soon as the popover node exists: its real size drives flip/cap.
  // The first commit still carries the pre-mount (below, uncapped) placement, so
  // write the corrected geometry to the node here, before the focus layout
  // effect runs. Otherwise an ArrowUp open can focus an item that sits outside
  // the popover once the cap applies, scrolling the page behind the fixed menu.
  const setMenuNode = useCallback(
    (node: HTMLDivElement | null) => {
      menuRef.current = node
      if (!node || !portal) return
      const next = measure(node)
      if (!next) return
      applyGeometry(node, next)
      setPosition((current) => (samePosition(current, next) ? current : next))
    },
    [measure, portal],
  )

  const openAt = useCallback(
    (index: number) => {
      setPosition(portal ? measure(menuRef.current) : null)
      setActiveIndex(index)
      setOpen(true)
    },
    [measure, portal],
  )

  const close = useCallback((returnFocus: boolean) => {
    setOpen(false)
    if (returnFocus) triggerRef.current?.focus()
  }, [])

  // Outside pointerdown closes without stealing focus from whatever was hit.
  useEffect(() => {
    if (!open) return
    function onPointerDown(event: PointerEvent) {
      const target = event.target as Node
      if (triggerRef.current?.contains(target) || menuRef.current?.contains(target)) return
      setOpen(false)
    }
    document.addEventListener('pointerdown', onPointerDown)
    return () => document.removeEventListener('pointerdown', onPointerDown)
  }, [open])

  // A row menu lives inside scrolling content and a drawer body resizes under
  // the popover: track both while the portalled menu is open. The capped
  // popover scrolls itself, so ignore events that start inside it.
  useEffect(() => {
    if (!open || !portal) return
    const update = (event: Event) => {
      const target = event.target
      if (target instanceof Node && menuRef.current?.contains(target)) return
      remeasure()
    }
    window.addEventListener('scroll', update, { capture: true, passive: true })
    window.addEventListener('resize', update, { passive: true })
    return () => {
      window.removeEventListener('scroll', update, { capture: true })
      window.removeEventListener('resize', update)
    }
  }, [open, portal, remeasure])

  // Move focus into the popover once it is on screen (or when the active item changes).
  useLayoutEffect(() => {
    if (!open) return
    itemRefs.current[activeIndex]?.focus()
  }, [open, activeIndex])

  // An empty list removes the trigger; if the list empties while open, close so
  // the scroll/resize listeners detach and a later non-empty render opens fresh.
  // A render-phase reset (not an effect) unmounts the popover in the same pass.
  if (items.length === 0 && open) setOpen(false)

  if (items.length === 0) return null

  function onTriggerClick() {
    if (open) close(false)
    else openAt(firstEnabled(items, 1))
  }

  function onTriggerKeyDown(event: ReactKeyboardEvent<HTMLButtonElement>) {
    if (event.key === 'ArrowDown') {
      event.preventDefault()
      openAt(firstEnabled(items, 1))
    } else if (event.key === 'ArrowUp') {
      event.preventDefault()
      openAt(firstEnabled(items, -1))
    }
  }

  function select(item: MenuItem) {
    if (item.disabled) return
    close(true)
    item.onSelect()
  }

  function onMenuKeyDown(event: ReactKeyboardEvent<HTMLDivElement>) {
    if (event.key === 'ArrowDown') {
      event.preventDefault()
      setActiveIndex((index) => nextEnabled(items, index, 1))
    } else if (event.key === 'ArrowUp') {
      event.preventDefault()
      setActiveIndex((index) => nextEnabled(items, index, -1))
    } else if (event.key === 'Home') {
      event.preventDefault()
      setActiveIndex(firstEnabled(items, 1))
    } else if (event.key === 'End') {
      event.preventDefault()
      setActiveIndex(firstEnabled(items, -1))
    }
  }

  // Escape and Tab live on the wrapper so they also work when every item is
  // disabled and focus never enters the popover. Escape stops propagation so a
  // surrounding Drawer does not react to the same key; Tab focuses the trigger
  // first and lets the browser's focus move continue from there, never
  // preventing it.
  function onWrapperKeyDown(event: ReactKeyboardEvent<HTMLDivElement>) {
    if (!open) return
    if (event.key === 'Escape') {
      event.preventDefault()
      event.stopPropagation()
      close(true)
    } else if (event.key === 'Tab') {
      close(true)
    }
  }

  const popover = (
    <div
      ref={setMenuNode}
      id={menuId}
      role="menu"
      aria-label={label}
      onKeyDown={onMenuKeyDown}
      onBlur={(event) => {
        // Focus left the popover (Shift+Tab, click elsewhere): close after the
        // browser has already moved focus, never by cancelling the move.
        const related = event.relatedTarget as Node | null
        if (event.currentTarget.contains(related)) return
        // Clicking the trigger moves focus there first; the click handler owns
        // the toggle, so closing here would let the click reopen the menu.
        if (related === triggerRef.current) return
        setOpen(false)
      }}
      className={cn(
        'w-56 rounded-lg border border-ink-700 bg-ink-800 p-1 shadow-2xl',
        // The portal is a direct child of `document.body` (the root stacking
        // context: `#root` has no transform/filter), so `z-[55]` reliably
        // paints above the nav's explicit `z-30` and the drawer's 40/50.
        portal
          ? 'fixed z-[55] overflow-y-auto'
          : cn('absolute z-40 mt-1', align === 'end' ? 'right-0' : 'left-0'),
      )}
      style={portal ? { position: 'fixed', ...(position ?? {}) } : undefined}
    >
      {items.map((item, index) => (
        <button
          key={item.id}
          ref={(node) => {
            itemRefs.current[index] = node
          }}
          type="button"
          role="menuitem"
          tabIndex={index === activeIndex ? 0 : -1}
          disabled={item.disabled}
          title={item.title}
          onClick={() => select(item)}
          className={cn(ITEM_CLASS, item.destructive && 'text-red-400 hover:text-red-300')}
        >
          {item.icon != null && (
            <span aria-hidden="true" className="shrink-0 text-zinc-500">
              {item.icon}
            </span>
          )}
          <span className="min-w-0 truncate">{item.label}</span>
        </button>
      ))}
    </div>
  )

  return (
    <div className={cn('relative inline-block', className)} onKeyDown={onWrapperKeyDown}>
      <button
        ref={triggerRef}
        type="button"
        aria-haspopup="menu"
        aria-expanded={open}
        aria-controls={open ? menuId : undefined}
        aria-label={label}
        onClick={onTriggerClick}
        onKeyDown={onTriggerKeyDown}
        className="inline-flex h-8 w-8 items-center justify-center rounded-md bg-transparent text-zinc-400 hover:bg-ink-800 hover:text-zinc-100 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-400"
      >
        <span aria-hidden="true" className="text-base leading-none">
          …
        </span>
      </button>
      {open && (portal ? position && createPortal(popover, document.body) : popover)}
    </div>
  )
}
