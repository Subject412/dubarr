import { useId, useRef, type KeyboardEvent } from 'react'
import { cn } from '../lib/cn'

export type SegmentedOption<T extends string> = {
  value: T
  label: string
  disabled?: boolean
}

export type SegmentedControlProps<T extends string> = {
  /** Visible label and accessible name, e.g. "Auto-approve". */
  label: string
  value: T
  options: readonly SegmentedOption<T>[]
  onChange: (value: T) => void
  disabled?: boolean
  /** id of the explanatory text/tooltip, wired as aria-describedby. */
  describedBy?: string
  className?: string
}

/**
 * A labelled single-choice segment strip (`role="group"`, `aria-pressed`).
 * Roving tabindex: only the selected segment is tabbable. Arrows and Home/End
 * move focus only — selection happens on Space/Enter/click — because every
 * change writes settings and a held arrow key must not fire a burst of saves.
 */
export function SegmentedControl<T extends string>({
  label,
  value,
  options,
  onChange,
  disabled = false,
  describedBy,
  className,
}: SegmentedControlProps<T>) {
  const labelId = useId()
  const refs = useRef<Array<HTMLButtonElement | null>>([])

  const enabledIndexes = options.reduce<number[]>((indexes, option, index) => {
    if (!disabled && !option.disabled) indexes.push(index)
    return indexes
  }, [])
  const selectedIndex = options.findIndex((option) => option.value === value)
  const tabbableIndex = enabledIndexes.includes(selectedIndex)
    ? selectedIndex
    : (enabledIndexes[0] ?? -1)

  const focusIndex = (index: number) => refs.current[index]?.focus()

  const onKeyDown = (event: KeyboardEvent<HTMLButtonElement>, index: number) => {
    const position = enabledIndexes.indexOf(index)
    if (position === -1) return
    const last = enabledIndexes.length - 1

    switch (event.key) {
      case 'ArrowRight':
      case 'ArrowDown':
        event.preventDefault()
        focusIndex(enabledIndexes[position === last ? 0 : position + 1])
        return
      case 'ArrowLeft':
      case 'ArrowUp':
        event.preventDefault()
        focusIndex(enabledIndexes[position === 0 ? last : position - 1])
        return
      case 'Home':
        event.preventDefault()
        focusIndex(enabledIndexes[0])
        return
      case 'End':
        event.preventDefault()
        focusIndex(enabledIndexes[last])
        return
      default:
        return
    }
  }

  return (
    <div className={cn('flex flex-wrap items-center gap-2', className)}>
      <span id={labelId} className="text-xs font-medium text-zinc-400">
        {label}
      </span>
      <div
        role="group"
        aria-labelledby={labelId}
        aria-describedby={describedBy}
        className="flex rounded-lg border border-ink-700 p-0.5"
      >
        {options.map((option, index) => {
          const selected = option.value === value
          return (
            <button
              key={option.value}
              ref={(element) => {
                refs.current[index] = element
              }}
              type="button"
              aria-pressed={selected}
              disabled={disabled || option.disabled}
              tabIndex={index === tabbableIndex ? 0 : -1}
              onClick={() => {
                if (!selected) onChange(option.value)
              }}
              onKeyDown={(event) => onKeyDown(event, index)}
              className={cn(
                'rounded-md px-3 py-1 text-xs transition-colors disabled:opacity-60',
                selected
                  ? 'bg-accent-500/15 text-accent-300'
                  : 'text-zinc-400 hover:bg-ink-800 hover:text-zinc-100',
              )}
            >
              {option.label}
            </button>
          )
        })}
      </div>
    </div>
  )
}
