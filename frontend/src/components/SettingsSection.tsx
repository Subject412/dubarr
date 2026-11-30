import { useEffect, useRef, useState, type ReactNode } from 'react'
import type { SettingsKey } from '../lib/api'
import { settingsSection } from '../lib/settings-sections'
import { Alert, Badge, Button, Field, Input } from './ui'

export type SectionFormProps<T extends object> = {
  sectionKey: SettingsKey
  value: T
  save: (key: SettingsKey, value: T) => Promise<unknown>
  /** Runs after a successful save with the saved and pre-save values. */
  onSaved?: (saved: T, previous: T) => void
  /**
   * Reports the form's dirty transitions to the page, which aggregates them
   * into one unsaved-changes flag. Only real transitions are reported — never a
   * mirrored `dirty` effect — so a save elsewhere cannot clear this form's key.
   */
  onDirtyChange?: (sectionKey: SettingsKey, dirty: boolean) => void
  /**
   * Hand the save error to the form body (a third `children` argument) instead
   * of rendering the generic alert below the form, for editors that place the
   * server's message beside the control it rejected.
   */
  errorInBody?: boolean
  /** Visible and accessible label of the Save control; defaults to the card. */
  saveLabel?: string
  children: (draft: T, update: (patch: Partial<T>) => void, error: string) => ReactNode
}

type SectionChrome = { actions: ReactNode; body: ReactNode }

/**
 * The draft/save/dirty state of one settings section, with no Card of its own.
 * `Section` wraps it in the one Card a registry entry owns; the Radarr and
 * Sonarr cards host a second form inside their existing Card (their options
 * section), so one card can carry two independently saved sections without a
 * nested card or a second title.
 */
export function SectionForm<T extends object>({
  sectionKey,
  value,
  save,
  onSaved,
  onDirtyChange,
  errorInBody = false,
  saveLabel,
  children,
  renderChrome,
}: SectionFormProps<T> & {
  /** Places the actions and the body; without it both render inline. */
  renderChrome?: (chrome: SectionChrome) => ReactNode
}) {
  const [draft, setDraft] = useState<T>(value)
  const { title } = settingsSection(sectionKey)
  const [status, setStatus] = useState<'idle' | 'saving' | 'saved' | 'error'>('idle')
  const [error, setError] = useState('')
  const [dirty, setDirty] = useState(false)
  const lastValue = useRef(value)

  // A save elsewhere replaces the whole settings envelope, handing every card
  // a fresh object identity. Adopt new server values, but never clobber a card
  // that still has unsaved edits.
  // oxlint-disable react/set-state-in-effect
  useEffect(() => {
    if (lastValue.current === value) return
    lastValue.current = value
    if (!dirty) setDraft(value)
  }, [value, dirty])
  // oxlint-enable react/set-state-in-effect

  const update = (patch: Partial<T>) => {
    setDirty(true)
    onDirtyChange?.(sectionKey, true)
    setDraft((current) => ({ ...current, ...patch }))
  }

  const onSave = async () => {
    setStatus('saving')
    setError('')
    try {
      await save(sectionKey, draft)
      setDirty(false)
      onDirtyChange?.(sectionKey, false)
      setStatus('saved')
      onSaved?.(draft, value)
    } catch (err) {
      setStatus('error')
      setError(err instanceof Error ? err.message : 'could not save section')
    }
  }

  const actions = (
    <>
      {status === 'saved' && <Badge tone="success">saved</Badge>}
      <Button
        size="sm"
        variant="secondary"
        onClick={() => void onSave()}
        disabled={status === 'saving'}
        aria-label={saveLabel ?? `Save ${title}`}
      >
        {status === 'saving' ? 'Saving…' : (saveLabel ?? 'Save section')}
      </Button>
    </>
  )

  const body = (
    <div className="space-y-4">
      {children(draft, update, status === 'error' ? error : '')}
      {status === 'error' && !errorInBody && <Alert>{error}</Alert>}
    </div>
  )

  if (renderChrome) return renderChrome({ actions, body })

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-end gap-2">{actions}</div>
      {body}
    </div>
  )
}

export function NumberField({
  label,
  value,
  onChange,
  hint,
  help,
  min,
  max,
  boundsMessage,
}: {
  label: string
  value: number
  onChange: (next: number) => void
  hint?: string
  help?: string
  /** Inclusive bounds. Set one to make the field refuse an out-of-range entry. */
  min?: number
  max?: number
  /** Shown when an entry is outside min..max; the draft keeps its last valid value. */
  boundsMessage?: string
}) {
  const bounded = min !== undefined || max !== undefined
  const low = min ?? Number.NEGATIVE_INFINITY
  const high = max ?? Number.POSITIVE_INFINITY
  // A bounded field keeps the operator's keystrokes locally so a partly typed
  // or refused value stays visible (clearing the box must not snap back to the
  // previous number); only a value inside the bounds reaches the draft.
  const [text, setText] = useState(String(value))
  const [error, setError] = useState('')

  // oxlint-disable react/set-state-in-effect
  useEffect(() => {
    if (bounded) setText(String(value))
  }, [bounded, value])
  // oxlint-enable react/set-state-in-effect

  const commit = (raw: string) => {
    setText(raw)
    if (raw.trim() === '') {
      setError('')
      return
    }
    const next = Number.parseInt(raw, 10)
    if (Number.isNaN(next)) {
      setError('')
      return
    }
    if (next < low || next > high) {
      setError(boundsMessage ?? `${label} is out of range`)
      return
    }
    setError('')
    onChange(next)
  }

  return (
    <Field
      label={label}
      hint={hint}
      help={help}
      htmlFor={undefined}
      error={bounded ? error : undefined}
    >
      <Input
        type="number"
        aria-label={label}
        min={min}
        max={max}
        value={bounded ? text : Number.isFinite(value) ? value : 0}
        onChange={(event) =>
          bounded
            ? commit(event.target.value)
            : onChange(Number.parseInt(event.target.value, 10) || 0)
        }
      />
    </Field>
  )
}
