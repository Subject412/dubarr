import { useCallback, useEffect, useRef, useState, type ReactNode } from 'react'
import type { SettingsKey } from '../lib/api'
import {
  diffSettings,
  type SettingsChangeReport,
  type SettingsFieldDiff,
} from '../lib/settings-diff'
import { settingsSection } from '../lib/settings-sections'
import { Alert, Badge, Button, Field, Input } from './ui'

export type SectionFormProps<T extends object> = {
  sectionKey: SettingsKey
  value: T
  save: (key: SettingsKey, value: T) => Promise<unknown>
  /** Runs after a successful save with the saved and pre-save values. */
  onSaved?: (saved: T, previous: T) => void
  /**
   * Reports this form's dirty state and change report to the page, which
   * aggregates them into the unsaved dialog. Reported on every edit, so a
   * reverted field turns the flag off again; the report carries the diff and a
   * `save` that rejects on failure (see `SettingsChangeReport`).
   */
  onDirtyChange?: (
    sectionKey: SettingsKey,
    dirty: boolean,
    report?: SettingsChangeReport,
  ) => void
  /**
   * Restricts the diff to the fields this form owns. A card can carry fields it
   * does not render (the Storage and Mux cards share `storage.paths`; the Mux
   * card owns `mux.options`), and those must never become dialog rows.
   */
  diff?: (before: T, after: T) => SettingsFieldDiff[]
  /**
   * Hand the save error to the form body (a third `children` argument) instead
   * of rendering the generic alert below the form, for editors that place the
   * server's message beside the control it rejected.
   */
  errorInBody?: boolean
  /**
   * Visible label of the Save control and the subject of its accessible name;
   * defaults to the card.
   */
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
  diff,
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
  // Mirrors the diff against the last saved values, so the Save control can read
  // `Save` or `No Changes` without touching a ref during render.
  const [dirty, setDirty] = useState(false)
  // The last saved (or server-adopted) values. Dirty is derived from these, so
  // a reverted edit is clean again; the old boolean flag could not say that.
  const lastValue = useRef(value)
  const draftRef = useRef<T>(draft)
  const baselineRef = useRef<T>(value)

  // Callers pass inline callbacks and save closures (`Settings.tsx` builds a
  // fresh one per render), so they live in a ref: the report must fire when the
  // draft changes, not on every parent render, and the `save` handed to a
  // save-and-leave collector must always call the latest one.
  const propsRef = useRef({ save, sectionKey, onSaved, onDirtyChange, diff })
  useEffect(() => {
    propsRef.current = { save, sectionKey, onSaved, onDirtyChange, diff }
  })

  const computeDiff = useCallback(
    (before: T, after: T) => (propsRef.current.diff ?? diffSettings)(before, after),
    [],
  )

  // A save elsewhere replaces the whole settings envelope, handing every card
  // a fresh object identity. Adopt new server values, but never clobber a card
  // that still has unsaved edits.
  // oxlint-disable react/set-state-in-effect
  useEffect(() => {
    if (lastValue.current === value) return
    lastValue.current = value
    if (computeDiff(baselineRef.current, draftRef.current).length > 0) return
    baselineRef.current = value
    draftRef.current = value
    setDraft(value)
  }, [value, computeDiff])
  // oxlint-enable react/set-state-in-effect

  /**
   * Saves the current draft through the caller's own save path. Rejects on
   * failure: the Save button swallows that (it renders the error), while the
   * dialog's save-and-leave loop needs the rejection to stop and name the card.
   */
  const performSave = useCallback(async function performSave() {
    const snapshot = draftRef.current
    const { save, sectionKey, onSaved, onDirtyChange } = propsRef.current
    setStatus('saving')
    setError('')
    try {
      await save(sectionKey, snapshot)
    } catch (err) {
      setStatus('error')
      setError(err instanceof Error ? err.message : 'could not save section')
      throw err
    }
    const previous = baselineRef.current
    baselineRef.current = snapshot
    setStatus('saved')
    // Edits made while the save was in flight are still unsaved, so the flag
    // is derived from the new baseline, not just turned off.
    const remaining = computeDiff(snapshot, draftRef.current)
    setDirty(remaining.length > 0)
    onDirtyChange?.(sectionKey, remaining.length > 0, {
      key: sectionKey,
      diff: remaining,
      save: performSave,
    })
    onSaved?.(snapshot, previous)
  }, [computeDiff])

  const report = useCallback(
    (next: T) => {
      const { sectionKey, onDirtyChange } = propsRef.current
      const changes = computeDiff(baselineRef.current, next)
      onDirtyChange?.(sectionKey, changes.length > 0, {
        key: sectionKey,
        diff: changes,
        // Reads the ref, not a captured draft: the second save of a
        // save-and-leave loop must see the latest committed draft.
        save: performSave,
      })
    },
    [computeDiff, performSave],
  )

  // Report every draft change, including the one that turns the flag off
  // again: the old imperative flag could not notice a reverted edit. This
  // notifies the page about this form's own draft only; it never mirrors the
  // page's aggregate flag back into another form's key.
  useEffect(() => {
    draftRef.current = draft
    setDirty(computeDiff(baselineRef.current, draft).length > 0)
    report(draft)
  }, [draft, computeDiff, report])

  const update = (patch: Partial<T>) => {
    setDraft((current) => ({ ...current, ...patch }))
  }

  const onSave = () => {
    // The button renders the failure itself; only the report's caller needs
    // the rejection.
    void performSave().catch(() => {})
  }

  const saveText = saveLabel ?? (dirty ? 'Save' : 'No Changes')
  // The name must contain what is on screen (WCAG 2.5.3); the card title keeps the
  // control distinguishable from the other Save buttons on the page.
  const saveName =
    status === 'saving'
      ? `Saving ${saveLabel ?? title}`
      : (saveLabel ?? (dirty ? `Save ${title}` : `No Changes — ${title}`))

  const actions = (
    <>
      {status === 'saved' && <Badge tone="success">saved</Badge>}
      <Button
        size="sm"
        variant="secondary"
        onClick={onSave}
        disabled={status === 'saving'}
        aria-label={saveName}
      >
        {status === 'saving' ? 'Saving…' : saveText}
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
  unit,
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
  /** Rendered after the spinner; the accessible name carries it as `label (unit)`. */
  unit?: string
}) {
  const low = min ?? Number.NEGATIVE_INFINITY
  const high = max ?? Number.POSITIVE_INFINITY
  // The box keeps the operator's keystrokes locally so a partly typed, cleared
  // or refused value stays visible (clearing the box must not snap back to the
  // previous number); only a value inside the bounds reaches the draft. There
  // is no unchecked parse fallback: an empty box never becomes a silent 0.
  const [text, setText] = useState(String(value))
  const [error, setError] = useState('')

  // oxlint-disable react/set-state-in-effect
  useEffect(() => {
    setText(String(value))
  }, [value])
  // oxlint-enable react/set-state-in-effect

  const commit = (raw: string) => {
    setText(raw)
    if (raw.trim() === '') {
      setError(`${label} is required`)
      return
    }
    const next = Number.parseInt(raw, 10)
    if (Number.isNaN(next)) {
      setError(`${label} must be a number`)
      return
    }
    if (next < low || next > high) {
      setError(boundsMessage ?? `${label} is out of range`)
      return
    }
    setError('')
    onChange(next)
  }

  // Save's mousedown blurs this box before its click is handled, so restoring
  // here re-renders the value the appliance holds before the draft is sent
  // (#492). A parseable entry keeps the existing out-of-range UX untouched.
  const restore = () => {
    if (text.trim() === '' || Number.isNaN(Number.parseInt(text, 10))) {
      setText(String(value))
      setError('')
    }
  }

  return (
    <Field
      label={label}
      hint={hint}
      help={help}
      htmlFor={undefined}
      error={error}
      trailing={unit ? <span className="text-sm text-zinc-400">{unit}</span> : undefined}
    >
      <Input
        type="number"
        aria-label={unit ? `${label} (${unit})` : label}
        min={min}
        max={max}
        value={text}
        onChange={(event) => commit(event.target.value)}
        onBlur={restore}
      />
    </Field>
  )
}
