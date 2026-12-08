import {
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent,
} from 'react'
import { createPortal } from 'react-dom'
import type { LanguageOption } from '../lib/api'
import { cn } from '../lib/cn'
import { useLanguages } from '../lib/hooks'

const ANY_LANGUAGE: LanguageOption = { code: '', iso3: '', iso2b: '', name: 'Any language' }
const NO_LANGUAGES: LanguageOption[] = []

const GAP = 4
const MARGIN = 8
/** Matches the list's `max-h-56`; the cap is lowered when the viewport is shorter. */
const LIST_MAX_HEIGHT = 224
const MIN_WIDTH = 160

export type LanguageComboboxProps = {
  /** The selected ISO 639-1 code; `''` means no selection. */
  value: string
  /** Called only when an option is chosen, never with typed text. */
  onChange: (code: string) => void
  ariaLabel: string
  placeholder?: string
  /** Offer the empty "Any language" row, so the operator can clear the value. */
  allowClear?: boolean
  /**
   * When set, the open list is limited to these ISO 639-1 codes. The clear row
   * ("Any language") is still offered when `allowClear` is set, and the current
   * value is always displayed even when it is outside the list.
   */
  allowedCodes?: string[]
  /** Field-level refusal: red border + `aria-invalid`. */
  invalid?: boolean
  disabled?: boolean
  className?: string
  /** `Field` forwards its help id here so the info popover still describes the input. */
  'aria-describedby'?: string
}

type Position = {
  top?: number
  bottom?: number
  left: number
  width: number
  maxHeight?: number
}

function optionLabel(option: LanguageOption): string {
  return option.code === '' ? option.name : `${option.name} (${option.iso3})`
}

function clamp(value: number, min: number, max: number): number {
  return Math.min(Math.max(value, min), max)
}

function samePosition(current: Position | null, next: Position): boolean {
  return (
    current != null &&
    current.top === next.top &&
    current.bottom === next.bottom &&
    current.left === next.left &&
    current.width === next.width &&
    current.maxHeight === next.maxHeight
  )
}

/** Apply the measured geometry to the node before React re-renders with it. */
function applyGeometry(node: HTMLElement, position: Position): void {
  node.style.top = position.top == null ? '' : `${position.top}px`
  node.style.bottom = position.bottom == null ? '' : `${position.bottom}px`
  node.style.left = `${position.left}px`
  node.style.width = `${position.width}px`
  node.style.maxHeight = position.maxHeight == null ? '' : `${position.maxHeight}px`
}

/**
 * Anchor the popup to the input: below it unless the space below is short and
 * there is more room above, capped to the space it has, and clamped so it never
 * leaves the viewport horizontally.
 */
function measurePosition(input: HTMLInputElement): Position {
  const rect = input.getBoundingClientRect()
  const viewportWidth = window.innerWidth || 1024
  const viewportHeight = window.innerHeight || 768
  const width = clamp(
    Math.max(rect.width, MIN_WIDTH),
    MIN_WIDTH,
    Math.max(MIN_WIDTH, viewportWidth - MARGIN * 2),
  )
  const left = clamp(rect.left, MARGIN, Math.max(MARGIN, viewportWidth - width - MARGIN))
  const below = viewportHeight - MARGIN - rect.bottom - GAP
  const above = rect.top - GAP - MARGIN
  const placeAbove = below < LIST_MAX_HEIGHT && above > below
  const space = Math.max(placeAbove ? above : below, 0)
  const next: Position = placeAbove
    ? { bottom: viewportHeight - rect.top + GAP, left, width }
    : { top: rect.bottom + GAP, left, width }
  if (space < LIST_MAX_HEIGHT) next.maxHeight = space
  return next
}

/**
 * A searchable language control fed by `GET /api/languages` (#322). Typing
 * only narrows the list; the value changes when an option is chosen, so no
 * free text can reach `lang_iso2`. Blur or Escape reverts the query to the
 * selected language, and the list is the full vocabulary rather than whatever
 * languages the current row happens to carry.
 *
 * Each row reads `Name (iso3)` and the search matches the display name, the
 * ISO 639-1 code and both 3-letter codes (639-3 and 639-2/B), but choosing an
 * option still stores the canonical two-letter `code`.
 *
 * The list is portalled to `document.body` and fixed-positioned to the input,
 * so a card's `overflow-hidden` or a scrolling table cannot clip it.
 */
export function LanguageCombobox({
  value,
  onChange,
  ariaLabel,
  placeholder,
  allowClear = false,
  allowedCodes,
  invalid = false,
  disabled = false,
  className,
  'aria-describedby': describedBy,
}: LanguageComboboxProps) {
  const baseId = useId()
  const listId = `${baseId}-listbox`
  const languages = useLanguages()
  const [open, setOpen] = useState(false)
  const [query, setQuery] = useState('')
  const [active, setActive] = useState(0)
  const [position, setPosition] = useState<Position | null>(null)
  const wrapperRef = useRef<HTMLDivElement>(null)
  const inputRef = useRef<HTMLInputElement>(null)
  const listRef = useRef<HTMLUListElement>(null)
  const optionRefs = useRef<Array<HTMLLIElement | null>>([])

  const vocabulary = languages.data?.languages ?? NO_LANGUAGES
  const selected = vocabulary.find((option) => option.code === value)
  const selectedLabel = selected ? optionLabel(selected) : value

  // A policy-limited list keeps the vocabulary's order; the selected label is
  // still resolved from the full vocabulary above, so an outside value reads
  // "Albanian (sq)" even when the open list does not offer it.
  const admittedVocabulary = useMemo(() => {
    if (!allowedCodes) return vocabulary
    const allowed = new Set(allowedCodes.map((code) => code.trim().toLowerCase()))
    return vocabulary.filter((option) => allowed.has(option.code.toLowerCase()))
  }, [allowedCodes, vocabulary])

  const options = useMemo(() => {
    const needle = query.trim().toLowerCase()
    const matches = admittedVocabulary.filter(
      (option) =>
        needle === '' ||
        option.code.toLowerCase().includes(needle) ||
        option.iso3.toLowerCase().includes(needle) ||
        option.iso2b.toLowerCase().includes(needle) ||
        option.name.toLowerCase().includes(needle),
    )
    if (!allowClear) return matches
    // "Any language" (empty) is always reachable while nothing has been typed.
    if (needle === '' || 'any language'.includes(needle)) return [ANY_LANGUAGE, ...matches]
    return matches
  }, [allowClear, admittedVocabulary, query])

  const boundedActive = Math.min(active, Math.max(options.length - 1, 0))

  const close = useCallback(() => {
    setOpen(false)
    setQuery('')
  }, [])

  const remeasure = useCallback(() => {
    const input = inputRef.current
    if (!input) return
    const next = measurePosition(input)
    setPosition((current) => (samePosition(current, next) ? current : next))
  }, [])

  // Measure as soon as the popup node exists: its real width/positions drive
  // the clamped geometry, written before the first paint.
  const setListNode = useCallback((node: HTMLUListElement | null) => {
    listRef.current = node
    if (!node) return
    const input = inputRef.current
    if (!input) return
    const next = measurePosition(input)
    applyGeometry(node, next)
    setPosition((current) => (samePosition(current, next) ? current : next))
  }, [])

  const openList = () => {
    if (disabled) return
    const input = inputRef.current
    if (input) setPosition(measurePosition(input))
    setOpen(true)
    setQuery('')
    setActive(0)
  }

  const choose = (option: LanguageOption) => {
    onChange(option.code)
    close()
  }

  const optionId = (index: number) => `${baseId}-option-${index}`

  // Outside pointerdown closes without stealing focus from whatever was hit.
  useEffect(() => {
    if (!open) return
    function onPointerDown(event: PointerEvent) {
      const target = event.target as Node
      if (wrapperRef.current?.contains(target) || listRef.current?.contains(target)) return
      close()
    }
    document.addEventListener('pointerdown', onPointerDown)
    return () => document.removeEventListener('pointerdown', onPointerDown)
  }, [open, close])

  // The card and the track table scroll under a fixed popup: re-anchor both.
  // The popup scrolls itself, so ignore events that start inside it.
  useEffect(() => {
    if (!open) return
    const update = (event: Event) => {
      const target = event.target
      if (target instanceof Node && listRef.current?.contains(target)) return
      remeasure()
    }
    window.addEventListener('scroll', update, { capture: true, passive: true })
    window.addEventListener('resize', update, { passive: true })
    return () => {
      window.removeEventListener('scroll', update, { capture: true })
      window.removeEventListener('resize', update)
    }
  }, [open, remeasure])

  // Keep the highlighted option inside the capped list (~75 languages).
  useLayoutEffect(() => {
    if (!open) return
    optionRefs.current[boundedActive]?.scrollIntoView?.({ block: 'nearest' })
  }, [open, boundedActive])

  const onKeyDown = (event: KeyboardEvent<HTMLInputElement>) => {
    if (disabled) return
    if (!open && (event.key === 'ArrowDown' || event.key === 'ArrowUp' || event.key === 'Enter')) {
      openList()
      return
    }
    switch (event.key) {
      case 'ArrowDown':
        event.preventDefault()
        setActive((index) => Math.min(index + 1, options.length - 1))
        break
      case 'ArrowUp':
        event.preventDefault()
        setActive((index) => Math.max(index - 1, 0))
        break
      case 'Home':
        event.preventDefault()
        setActive(0)
        break
      case 'End':
        event.preventDefault()
        setActive(Math.max(options.length - 1, 0))
        break
      case 'Enter': {
        event.preventDefault()
        const option = options[boundedActive]
        if (option) choose(option)
        break
      }
      case 'Escape':
        event.preventDefault()
        close()
        break
      case 'Tab':
        close()
        break
    }
  }

  const failed = languages.isError

  return (
    <div ref={wrapperRef} className={cn('relative', className)} data-testid="language-combobox">
      <input
        ref={inputRef}
        role="combobox"
        aria-label={ariaLabel}
        aria-describedby={describedBy}
        aria-expanded={open && !failed}
        aria-controls={listId}
        aria-autocomplete="list"
        aria-activedescendant={open && options.length > 0 ? optionId(boundedActive) : undefined}
        aria-invalid={failed || invalid || undefined}
        autoComplete="off"
        disabled={disabled}
        value={open ? query : selectedLabel}
        placeholder={open && selectedLabel ? selectedLabel : (placeholder ?? 'Choose a language')}
        onChange={(event) => {
          setQuery(event.target.value)
          setActive(0)
          if (!open) {
            setPosition(measurePosition(event.currentTarget))
            setOpen(true)
          }
        }}
        onFocus={openList}
        onClick={() => {
          if (!open) openList()
        }}
        onBlur={close}
        onKeyDown={onKeyDown}
        className={cn(
          'w-full rounded-md border border-ink-700 bg-ink-950 px-2 py-1 text-xs text-zinc-100',
          'placeholder:text-zinc-500 focus:border-accent-500 focus:outline-none disabled:opacity-60',
          (failed || invalid) && 'border-red-500/70',
        )}
      />
      {open &&
        !failed &&
        createPortal(
          <ul
            ref={setListNode}
            id={listId}
            role="listbox"
            aria-label={ariaLabel}
            // Keep focus in the input so a click on an option is not a blur first.
            onMouseDown={(event) => event.preventDefault()}
            className="fixed z-[55] max-h-56 overflow-y-auto rounded-md border border-ink-700 bg-ink-950 py-1 shadow-xl"
            style={{ position: 'fixed', ...(position ?? {}) }}
          >
            {options.length === 0 && (
              <li className="px-2 py-1 text-xs text-zinc-500">No matching language</li>
            )}
            {options.map((option, index) => (
              <li
                key={option.code || 'any'}
                ref={(node) => {
                  optionRefs.current[index] = node
                }}
                id={optionId(index)}
                role="option"
                aria-selected={option.code === value}
                onMouseEnter={() => setActive(index)}
                onClick={() => choose(option)}
                className={cn(
                  'cursor-pointer px-2 py-1 text-xs',
                  index === boundedActive ? 'bg-accent-500/20 text-zinc-100' : 'text-zinc-300',
                )}
              >
                {optionLabel(option)}
              </li>
            ))}
          </ul>,
          document.body,
        )}
      {failed && (
        <p role="alert" data-testid="language-combobox-error" className="mt-1 text-[11px] text-red-400">
          Could not load languages.{' '}
          <button
            type="button"
            className="underline underline-offset-2 hover:text-red-300"
            onClick={() => void languages.refetch()}
          >
            Retry
          </button>
        </p>
      )}
    </div>
  )
}
