import { useId, useState } from 'react'
import { Checkbox, Input, Select } from '../ui'
import {
  QUEUE_FILTER_LABELS,
  type QueueFilterChip,
  type QueueFilterKey,
  type QueueFilters,
  type QueueSort,
} from '../../lib/queue-filters'

/** One filter control: a text field or a closed set of values. */
export type QueueFilterField =
  | {
      key: QueueFilterKey
      kind: 'text'
      placeholder?: string
      /** A sentence under the field, e.g. that Studio jobs have no donor file. */
      hint?: string
    }
  | {
      key: QueueFilterKey
      kind: 'select'
      options: Array<{ value: string; label: string }>
    }

/** One sort option; `title`, `season`, `episode` and `state` are the contract. */
export type QueueSortOption = { value: QueueSort | ''; label: string }

/** The header select-all (#537): the filtered selectable set, never the page. */
export type QueueSelectAll = {
  /** The accessible name including the count, e.g. "Select all 41 …". */
  label: string
  checked: boolean
  indeterminate: boolean
  disabled: boolean
  onChange: (checked: boolean) => void
}

export type QueueFilterBarProps = {
  /** The page's own dimensions, in display order. */
  fields: readonly QueueFilterField[]
  values: QueueFilters
  sort: QueueSort | ''
  sortOptions: readonly QueueSortOption[]
  chips: readonly QueueFilterChip[]
  /** Rows surviving the filters. */
  shown: number
  /** Every row the page holds, filtered or not. */
  total: number
  /** Present when the page has a row selection; absent on a page without one. */
  selection?: QueueSelectAll
  onChange: (key: QueueFilterKey, value: string) => void
  onSort: (sort: QueueSort | '') => void
  onRemoveChip: (key: QueueFilterKey) => void
  onClearAll: () => void
}

/**
 * The filter bar both queues share (#543): one control per dimension, a sort
 * control, the "Showing N of M" count, and every active filter as a removable
 * chip. It is presentational: the page owns the URL state and the rows.
 */
export function QueueFilterBar({
  fields,
  values,
  sort,
  sortOptions,
  chips,
  shown,
  total,
  selection,
  onChange,
  onSort,
  onRemoveChip,
  onClearAll,
}: QueueFilterBarProps) {
  const id = useId()
  // The chip removal is announced in the count's polite status region; the
  // next filter change replaces the sentence with the plain count.
  const [removed, setRemoved] = useState<string | null>(null)

  const change = (key: QueueFilterKey, value: string) => {
    setRemoved(null)
    onChange(key, value)
  }
  const removeChip = (chip: QueueFilterChip) => {
    setRemoved(chip.label)
    onRemoveChip(chip.key)
  }
  const clearAll = () => {
    setRemoved(null)
    onClearAll()
  }

  return (
    <section
      data-testid="queue-filter-bar"
      aria-label="Queue filters"
      className="space-y-3 rounded-xl border border-ink-800 bg-ink-900 px-5 py-4"
    >
      <div className="grid gap-3 sm:grid-cols-2 xl:grid-cols-4">
        {fields.map((field) => {
          const controlId = `${id}-${field.key}`
          const label = QUEUE_FILTER_LABELS[field.key]
          const value = values[field.key] ?? ''
          return (
            <div key={field.key} className="space-y-1">
              <label
                htmlFor={controlId}
                className="block text-[11px] font-medium uppercase tracking-wider text-zinc-500"
              >
                {label}
              </label>
              {field.kind === 'text' ? (
                <Input
                  id={controlId}
                  type="search"
                  value={value}
                  placeholder={field.placeholder}
                  onChange={(event) => change(field.key, event.target.value)}
                />
              ) : (
                <Select
                  id={controlId}
                  value={value}
                  onChange={(event) => change(field.key, event.target.value)}
                >
                  <option value="">All</option>
                  {field.options.map((option) => (
                    <option key={option.value} value={option.value}>
                      {option.label}
                    </option>
                  ))}
                </Select>
              )}
              {field.kind === 'text' && field.hint && (
                <p className="text-[11px] text-zinc-500">{field.hint}</p>
              )}
            </div>
          )
        })}

        <div className="space-y-1">
          <label
            htmlFor={`${id}-sort`}
            className="block text-[11px] font-medium uppercase tracking-wider text-zinc-500"
          >
            Sort
          </label>
          <Select
            id={`${id}-sort`}
            value={sort}
            onChange={(event) => {
              setRemoved(null)
              onSort(event.target.value as QueueSort | '')
            }}
          >
            {sortOptions.map((option) => (
              <option key={option.value || 'server'} value={option.value}>
                {option.label}
              </option>
            ))}
          </Select>
        </div>
      </div>

      <div className="flex flex-wrap items-center gap-2">
        {selection && (
          <Checkbox
            label={selection.label}
            checked={selection.checked}
            indeterminate={selection.indeterminate}
            disabled={selection.disabled}
            title={
              selection.disabled
                ? 'No selectable rows match the current filters.'
                : 'Select every selectable row matching the current filters.'
            }
            onChange={(event) => selection.onChange(event.target.checked)}
            data-testid="queue-select-all"
          />
        )}
        <p
          role="status"
          data-testid="queue-filter-count"
          className="text-[11px] text-zinc-400"
        >
          {removed
            ? `Removed ${removed} filter. Showing ${shown} of ${total}.`
            : `Showing ${shown} of ${total}`}
        </p>
        {chips.map((chip) => (
          <button
            key={chip.key}
            type="button"
            title={chip.title}
            aria-label={`Remove filter ${chip.label}: ${chip.display}`}
            onClick={() => removeChip(chip)}
            className="inline-flex items-center gap-1.5 rounded-full border border-ink-600 bg-ink-800 px-2.5 py-0.5 text-xs text-zinc-200 hover:border-accent-500/60 hover:text-zinc-100 focus-visible:outline-2 focus-visible:outline-offset-2"
          >
            <span className="text-zinc-500">{chip.label}:</span>
            <span className="max-w-48 truncate">{chip.display}</span>
            <span aria-hidden="true">×</span>
          </button>
        ))}
        {chips.length > 0 && (
          <button
            type="button"
            aria-label={`Clear all ${chips.length} filters`}
            onClick={clearAll}
            className="text-[11px] font-medium text-accent-400 underline-offset-2 hover:underline focus-visible:outline-2 focus-visible:outline-offset-2"
          >
            Clear all
          </button>
        )}
      </div>
    </section>
  )
}
