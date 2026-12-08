import { useEffect, useState, type RefObject } from 'react'
import type { VaultLanguageTagApplyResponse, VaultLanguageTagRow } from '../../lib/api'
import { useLanguageTagApply, useLanguageTagPreview } from '../../lib/hooks'
import { settingsHelp } from '../../lib/settings-help'
import { ConfirmDialog } from '../ConfirmDialog'
import { Drawer } from '../Drawer'
import { Alert, Badge, Button, Spinner } from '../ui'

/**
 * The server's closed skip vocabulary, in the operator's words. An unknown
 * reason is shown raw rather than guessed at.
 */
function reasonLabel(reason: string): string {
  switch (reason) {
    case 'already_tagged':
      return 'Already carries this language and title'
    case 'unmappable_language':
      return 'The Vault language is not in the vocabulary'
    case 'missing_file':
      return 'The file is missing from the vault'
    case 'not_regular_file':
      return 'The path is not a regular file'
    case 'legacy_path':
      return 'Stored as a legacy absolute path; run Reorganise first'
    case 'needs_organise':
      return 'Not at its canonical vault path; run Reorganise first'
    case 'plan_changed':
      return 'Changed since the preview; left untouched'
    case 'path_outside_vault':
      return 'The path resolves outside the vault'
    case 'set_not_active':
      return 'The Vault Set is not active'
    case 'job_in_flight':
      return 'A sync job is analysing or muxing this track'
    case 'file_changed':
      return 'The file digest does not match the Vault row'
    case 'probe_failed':
      return 'The file could not be read'
    case 'failed':
      return 'The rewrite failed'
    default:
      return reason || 'Skipped'
  }
}

function currentTag(row: VaultLanguageTagRow): string {
  return row.current_language || row.current_title || 'untagged'
}

/** One preview/result row: track, current tag/title, desired tag/title, action. */
function TagRow({ row }: { row: VaultLanguageTagRow }) {
  const failed = row.reason === 'failed'
  const action = failed ? row.detail || 'Failed' : row.skip ? reasonLabel(row.reason) : 'Will write'
  return (
    <tr
      data-testid={`language-tag-row-${row.track_id}`}
      className="border-b border-ink-800/70 align-top"
    >
      <td className="px-4 py-3">
        <p className="font-mono text-xs text-zinc-300">
          #{row.track_id} {row.path}
        </p>
        <p className="mt-0.5 text-[11px] text-zinc-500">{row.language || 'no language'}</p>
      </td>
      <td className="px-4 py-3 text-xs text-zinc-400">
        <span className="font-mono text-zinc-300">{currentTag(row)}</span>
        {row.current_title && <span className="block text-zinc-500">{row.current_title}</span>}
      </td>
      <td className="px-4 py-3 text-xs text-zinc-400">
        <span className="font-mono text-zinc-300">{row.desired_language || '—'}</span>
        {row.desired_title && <span className="block text-zinc-500">{row.desired_title}</span>}
      </td>
      <td className="px-4 py-3 text-xs text-zinc-400">
        <span className={failed ? 'text-red-300' : undefined}>{action}</span>
        {row.wrap && (
          <span className="mt-1 block">
            <Badge tone="warning">wrapped as Matroska</Badge>
          </span>
        )}
      </td>
    </tr>
  )
}

/** One failed file of the apply result, with the server's error. */
function FailedRow({ row }: { row: VaultLanguageTagRow }) {
  return (
    <li className="text-xs text-red-300">
      <span className="break-all font-mono">{row.path}</span>
      <span className="block text-red-400/80">{row.detail || reasonLabel(row.reason) || 'failed'}</span>
    </li>
  )
}

export type LanguageTagBackfillDialogProps = {
  open: boolean
  onClose: () => void
  returnFocusRef?: RefObject<HTMLElement | null>
}

/**
 * Previewed backfill of archived language tags (#324). Opening probes the vault
 * read-only and renders one row per track with the reason every skip stays put;
 * nothing is written until the operator confirms the plan. Focus, Escape and
 * focus restoration come from the Drawer and ConfirmDialog primitives.
 */
export function LanguageTagBackfillDialog({
  open,
  onClose,
  returnFocusRef,
}: LanguageTagBackfillDialogProps) {
  const preview = useLanguageTagPreview()
  const apply = useLanguageTagApply()
  const [confirming, setConfirming] = useState(false)
  const [result, setResult] = useState<VaultLanguageTagApplyResponse | null>(null)
  // `mutate` is stable in TanStack Query, so opening the drawer previews once
  // and a re-render while it is open does not re-probe the vault.
  const runPreview = preview.mutate

  // oxlint-disable react/set-state-in-effect
  useEffect(() => {
    if (!open) return
    setConfirming(false)
    setResult(null)
    runPreview()
  }, [open, runPreview])
  // oxlint-enable react/set-state-in-effect

  const plan = preview.data
  const planId = plan?.plan_id
  const planHash = plan?.plan_hash
  const applicable =
    planId !== undefined && planHash !== undefined && plan !== undefined && plan.candidates > 0
  const staleRows = (result?.skipped ?? []).filter((row) => row.reason === 'plan_changed')

  const confirmApply = () => {
    if (!applicable) return
    setConfirming(false)
    apply.mutate(
      { planId: planId as string, planHash: planHash as string },
      { onSuccess: (data) => setResult(data) },
    )
  }

  return (
    <>
      <Drawer
        open={open}
        onClose={onClose}
        title="Write language tags"
        description={settingsHelp('vault.options', 'language_backfill')}
        size="xl"
        returnFocusRef={returnFocusRef}
        footer={
          <div className="flex flex-wrap items-center justify-between gap-3">
            <p className="text-xs text-zinc-500">
              {result !== null
                ? `${result.changed.length} written, ${result.failed.length} failed, ${result.skipped.length} skipped`
                : plan !== undefined
                  ? `${plan.candidates} to write, ${plan.skipped} skipped`
                  : 'Nothing written yet'}
            </p>
            <Button
              type="button"
              disabled={!applicable || apply.isPending || result !== null}
              onClick={() => setConfirming(true)}
            >
              {apply.isPending ? 'Writing…' : 'Apply plan'}
            </Button>
          </div>
        }
      >
        <div className="space-y-4">
          {preview.isPending && (
            <p className="flex items-center gap-2 text-sm text-zinc-400">
              <Spinner label="Probing the vault" /> Probing the vault read-only…
            </p>
          )}
          {preview.isError && <Alert>{preview.error.message}</Alert>}
          {apply.isError && <Alert>Nothing was changed: {apply.error.message}</Alert>}

          {result !== null && (
            <Alert tone={result.failed.length > 0 ? 'warning' : 'success'}>
              Wrote the language tag into {result.changed.length}{' '}
              {result.changed.length === 1 ? 'file' : 'files'}; {result.failed.length} failed.
            </Alert>
          )}
          {staleRows.length > 0 && (
            <Alert tone="warning">
              The vault changed since the preview; {staleRows.length}{' '}
              {staleRows.length === 1 ? 'file was' : 'files were'} left untouched. Preview again to
              include {staleRows.length === 1 ? 'it' : 'them'}.
            </Alert>
          )}
          {staleRows.length > 0 && (
            <ul className="space-y-2">
              {staleRows.map((row) => (
                <FailedRow key={`stale-${row.track_id}`} row={row} />
              ))}
            </ul>
          )}

          {result !== null && result.failed.length > 0 && (
            <ul className="space-y-2">
              {result.failed.map((row) => (
                <FailedRow key={`failed-${row.track_id}`} row={row} />
              ))}
            </ul>
          )}

          {plan !== undefined && plan.candidates === 0 && (
            <p className="text-sm text-zinc-400">
              Every archived track already carries its language tag and title; there is nothing to
              write.
            </p>
          )}

          {plan !== undefined && plan.rows.length > 0 && (
            <div className="overflow-x-auto rounded-lg border border-ink-800">
              <table aria-label="Language-tag preview" className="w-full min-w-[40rem] border-collapse text-left">
                <thead>
                  <tr className="border-b border-ink-800 bg-ink-900/60 text-[11px] uppercase tracking-wider text-zinc-500">
                    <th scope="col" className="px-4 py-3 font-medium">Track</th>
                    <th scope="col" className="px-4 py-3 font-medium">Now</th>
                    <th scope="col" className="px-4 py-3 font-medium">After</th>
                    <th scope="col" className="px-4 py-3 font-medium">Action</th>
                  </tr>
                </thead>
                <tbody>
                  {plan.rows.map((row) => (
                    <TagRow key={row.track_id} row={row} />
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </div>
      </Drawer>

      <ConfirmDialog
        open={confirming && applicable}
        title={`Write language tags to ${plan?.candidates ?? 0} ${
          plan?.candidates === 1 ? 'file' : 'files'
        }?`}
        description="The audio is copied with new Matroska tags, the old file moves to the Vault Trash, and each changed file gets one audit row. Identity and codec are untouched. This cannot be undone from the UI."
        confirmLabel="Write tags"
        tone="default"
        busy={apply.isPending}
        onConfirm={confirmApply}
        onCancel={() => setConfirming(false)}
      />
    </>
  )
}
