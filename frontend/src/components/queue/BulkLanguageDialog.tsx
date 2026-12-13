import { useEffect, useMemo, useState, type RefObject } from 'react'
import {
  ApiError,
  type BulkLanguagePreviewRow,
  type BulkRowResult,
  type WatchFile,
} from '../../lib/api'
import { useBulkLanguageApply, useBulkLanguagePreview, useLanguages } from '../../lib/hooks'
import { ConfirmDialog } from '../ConfirmDialog'
import { Drawer } from '../Drawer'
import { LanguageCombobox } from '../LanguageCombobox'
import { Alert, Button, Field, Select, Spinner } from '../ui'

export type BulkLanguageDialogProps = {
  open: boolean
  /**
   * The selection captured when the action was clicked. A later selection
   * change never re-scopes the request: rows that left are reported by the
   * server, not silently dropped here.
   */
  files: readonly WatchFile[]
  onClose: () => void
  /**
   * Hands the apply envelope to the page's result panel. The titles are
   * snapshotted from the preview, because the next listing may have moved the
   * rows on. `streamIndex` names the written track so the page can retire the
   * local picks the new persisted assignment replaces.
   */
  onApplied: (
    results: BulkRowResult[],
    titles: Record<number, string>,
    streamIndex: number,
  ) => void
  returnFocusRef?: RefObject<HTMLElement | null>
}

/** The union of the selected rows' audio tracks, with how many rows carry each. */
function trackUnion(files: readonly WatchFile[]): Array<[number, number]> {
  const counts = new Map<number, number>()
  for (const file of files) {
    const seen = new Set<number>()
    for (const track of file.candidate?.tracks ?? []) {
      if (seen.has(track.stream_index)) continue
      seen.add(track.stream_index)
      counts.set(track.stream_index, (counts.get(track.stream_index) ?? 0) + 1)
    }
  }
  return [...counts.entries()].sort((a, b) => a[0] - b[0])
}

/** One preview row: the donor, its current tag and the server's verdict, verbatim. */
function PlanRow({
  row,
  languageName,
}: {
  row: BulkLanguagePreviewRow
  languageName: (code: string) => string
}) {
  return (
    <tr data-testid={`bulk-language-row-${row.id}`} className="border-b border-ink-800/70 align-top">
      <td className="px-4 py-3">
        <p className="text-xs text-zinc-200">{row.title || row.filename || `Queue row #${row.id}`}</p>
        {row.filename && <p className="mt-0.5 font-mono text-[11px] text-zinc-500">{row.filename}</p>}
      </td>
      <td className="px-4 py-3 text-xs text-zinc-400">
        {row.current_language ? languageName(row.current_language) : 'untagged'}
      </td>
      <td className="px-4 py-3 text-xs text-zinc-400">{languageName(row.language)}</td>
      <td className="px-4 py-3 text-xs">
        {row.apply ? (
          <span className="text-emerald-300">Will apply</span>
        ) : (
          <span className="text-amber-300">
            Skipped — {row.detail || row.code || 'not applicable'}
          </span>
        )}
      </td>
    </tr>
  )
}

/**
 * Bulk language: preview then apply (#537). The server probes every captured
 * donor as it is now and returns one verdict per row; only the rows it says
 * will apply are written, and an existing tag is never overwritten. Focus,
 * Escape and focus restoration come from the Drawer and ConfirmDialog
 * primitives.
 */
export function BulkLanguageDialog({
  open,
  files,
  onClose,
  onApplied,
  returnFocusRef,
}: BulkLanguageDialogProps) {
  const preview = useBulkLanguagePreview()
  const apply = useBulkLanguageApply()
  const languages = useLanguages()
  const [streamIndex, setStreamIndex] = useState<number | null>(null)
  const [language, setLanguage] = useState('')
  const [confirming, setConfirming] = useState(false)

  const ids = useMemo(
    () => files.flatMap((file) => (file.candidate ? [file.candidate.id] : [])),
    [files],
  )
  const tracks = useMemo(() => trackUnion(files), [files])
  const defaultTrack = tracks[0]?.[0] ?? null

  // `mutate`/`reset` are stable in TanStack Query, so opening the drawer resets
  // once and a re-render while it is open does not re-probe the queue.
  const runPreview = preview.mutate
  const resetPreview = preview.reset
  const resetApply = apply.reset

  // oxlint-disable react/set-state-in-effect -- opening is what resets the plan
  useEffect(() => {
    if (!open) return
    setConfirming(false)
    setLanguage('')
    setStreamIndex(defaultTrack)
    resetPreview()
    resetApply()
  }, [open, defaultTrack, resetPreview, resetApply])
  // oxlint-enable react/set-state-in-effect

  const languageName = (code: string) =>
    languages.data?.languages.find((option) => option.code === code)?.name ?? code.toUpperCase()
  const chosenLanguage = streamIndex !== null && language !== ''
  const plan = preview.data
  const planId = plan?.plan_id
  const planHash = plan?.plan_hash
  const applicable =
    plan !== undefined && planId !== undefined && planHash !== undefined && plan.apply > 0
  const titles = useMemo(() => {
    const map: Record<number, string> = {}
    for (const row of plan?.rows ?? []) {
      map[row.id] = row.title || row.filename || `Queue row #${row.id}`
    }
    return map
  }, [plan])

  const requestPreview = () => {
    if (streamIndex === null || language === '') return
    setConfirming(false)
    runPreview({ ids, streamIndex, language })
  }

  const changeTrack = (next: number) => {
    setStreamIndex(next)
    setConfirming(false)
    resetPreview()
    resetApply()
  }

  const changeLanguage = (next: string) => {
    setLanguage(next)
    setConfirming(false)
    resetPreview()
    resetApply()
  }

  const submitApply = () => {
    if (!applicable || streamIndex === null || language === '') return
    setConfirming(false)
    const appliedStream = streamIndex
    apply.mutate(
      { planId: planId as string, planHash: planHash as string },
      {
        onSuccess: (data) => {
          onApplied(data.results, titles, appliedStream)
          onClose()
        },
        onError: (error) => {
          // A spent or superseded plan is not a write: show the server's
          // sentence and preview again in place so the operator sees the queue
          // as it is now.
          if (error instanceof ApiError && error.code === 'stale_plan') {
            runPreview({ ids, streamIndex, language })
          }
        },
      },
    )
  }

  return (
    <>
      <Drawer
        open={open}
        onClose={onClose}
        title="Set a donor language"
        description="Preview a language for one audio track across the selected donors. Only rows whose track is untagged and still waiting for approval are written; an existing tag is never overwritten, and nothing is approved."
        size="xl"
        returnFocusRef={returnFocusRef}
        footer={
          <div className="flex flex-wrap items-center justify-between gap-3">
            <p data-testid="bulk-language-summary" className="text-xs text-zinc-500">
              {plan !== undefined
                ? `${plan.apply} will apply, ${plan.skip} skipped`
                : 'Nothing written yet'}
            </p>
            <Button
              type="button"
              disabled={!applicable || apply.isPending}
              onClick={() => setConfirming(true)}
            >
              {apply.isPending ? 'Applying…' : 'Apply plan'}
            </Button>
          </div>
        }
      >
        <div className="space-y-4">
          <div className="grid gap-3 sm:grid-cols-2">
            <Field label="Track">
              <Select
                aria-label="Track"
                value={streamIndex ?? ''}
                onChange={(event) => changeTrack(Number(event.target.value))}
              >
                {tracks.length === 0 && <option value="">No audio track in the selection</option>}
                {tracks.map(([index, count]) => (
                  <option key={index} value={index}>
                    Track {index} — {count} of {files.length} {files.length === 1 ? 'row' : 'rows'}
                  </option>
                ))}
              </Select>
            </Field>
            <Field label="Language">
              <LanguageCombobox
                value={language}
                onChange={changeLanguage}
                ariaLabel="Language for the bulk set"
                placeholder="Choose a language"
              />
            </Field>
          </div>

          <div>
            <Button
              type="button"
              variant="secondary"
              disabled={!chosenLanguage || preview.isPending}
              onClick={requestPreview}
            >
              {preview.isPending ? 'Previewing…' : 'Preview'}
            </Button>
          </div>

          {preview.isPending && (
            <p className="flex items-center gap-2 text-sm text-zinc-400">
              <Spinner label="Probing the selected donors" /> Probing the selected donors…
            </p>
          )}
          {preview.isError && <Alert>{preview.error.message}</Alert>}
          {apply.isError && <Alert tone="warning">{apply.error.message}</Alert>}

          {plan !== undefined && plan.apply === 0 && (
            <p data-testid="bulk-language-nothing" className="text-sm text-zinc-400">
              Every selected row is skipped; there is nothing to apply.
            </p>
          )}

          {plan !== undefined && plan.rows.length > 0 && (
            <div className="overflow-x-auto rounded-lg border border-ink-800">
              <table
                aria-label="Bulk language preview"
                className="w-full min-w-[36rem] border-collapse text-left"
              >
                <thead>
                  <tr className="border-b border-ink-800 bg-ink-900/60 text-[11px] uppercase tracking-wider text-zinc-500">
                    <th scope="col" className="px-4 py-3 font-medium">Donor</th>
                    <th scope="col" className="px-4 py-3 font-medium">Current</th>
                    <th scope="col" className="px-4 py-3 font-medium">Desired</th>
                    <th scope="col" className="px-4 py-3 font-medium">Verdict</th>
                  </tr>
                </thead>
                <tbody>
                  {plan.rows.map((row) => (
                    <PlanRow key={row.id} row={row} languageName={languageName} />
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </div>
      </Drawer>

      <ConfirmDialog
        open={confirming && applicable}
        title={`Set track ${streamIndex ?? 0} to ${languageName(language)} on ${plan?.apply ?? 0} ${
          plan?.apply === 1 ? 'donor' : 'donors'
        }?`}
        description="Each applicable row records a pending language assignment for the chosen track. It does not approve, extract or overwrite an existing tag; rows that changed since the preview are reported and skipped."
        confirmLabel="Set language"
        tone="default"
        busy={apply.isPending}
        onConfirm={submitApply}
        onCancel={() => setConfirming(false)}
      />
    </>
  )
}
