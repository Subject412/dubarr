import { useEffect, useState, type RefObject } from 'react'
import type { VaultReferenceCompressApplyResponse, VaultReferenceCompressRow } from '../../lib/api'
import { useReferenceCompressApply, useReferenceCompressPreview } from '../../lib/hooks'
import { settingsHelp } from '../../lib/settings-help'
import { ConfirmDialog } from '../ConfirmDialog'
import { Drawer } from '../Drawer'
import { Alert, Badge, Button, Spinner } from '../ui'

/**
 * The server's closed skip vocabulary, in the operator's words. The file-state
 * codes are shared with the language-tag backfill; the estimate's codes come
 * from the ingest guard (#327). An unknown reason is shown raw.
 */
function reasonLabel(reason: string): string {
  switch (reason) {
    case 'already_opus':
      return 'Already Opus; no encode is needed'
    case 'unknown_duration':
      return 'Duration unknown; the saving cannot be predicted'
    case 'unknown_size':
      return 'File size unknown; the saving cannot be predicted'
    case 'would_grow':
      return 'The 96 kbps target would grow the file'
    case 'saving_too_small':
      return 'Saving below 5% and 256 KiB'
    case 'no_saving':
      return 'The measured encode did not save enough; original kept'
    case 'missing_file':
      return 'The file is missing from the vault'
    case 'not_regular_file':
      return 'The path is not a regular file'
    case 'legacy_path':
      return 'Stored as a legacy absolute path; run Reorganise first'
    case 'needs_organise':
      return 'Not at its canonical vault path; run Reorganise first'
    case 'path_outside_vault':
      return 'The path resolves outside the vault'
    case 'unmappable_language':
      return 'The Vault language is not in the vocabulary; replace or re-extract it'
    case 'set_not_active':
      return 'The Vault Set is not active'
    case 'job_in_flight':
      return 'A sync job is analysing or muxing this track'
    case 'file_changed':
      return 'The file digest does not match the Vault row'
    case 'probe_failed':
      return 'The file could not be read'
    case 'plan_changed':
      return 'Changed since the preview; left untouched'
    case 'failed':
      return 'The encode failed'
    default:
      return reason || 'Skipped'
  }
}

function fmtBytes(bytes: number): string {
  if (bytes <= 0) return '—'
  if (bytes >= 1 << 20) return `${(bytes / (1 << 20)).toFixed(1)} MB`
  return `${Math.round(bytes / (1 << 10))} KB`
}

function fmtKbps(bps: number): string {
  return bps > 0 ? `${Math.round(bps / 1000)} kbps` : 'bitrate unknown'
}

/** One preview/result row: track, current numbers, estimate, action. */
function CompressRow({ row }: { row: VaultReferenceCompressRow }) {
  const failed = row.reason === 'failed'
  const action = failed ? row.detail || 'Failed' : row.skip ? reasonLabel(row.reason) : 'Will compress'
  return (
    <tr
      data-testid={`reference-compress-row-${row.track_id}`}
      className="border-b border-ink-800/70 align-top"
    >
      <td className="px-4 py-3">
        <p className="font-mono text-xs text-zinc-300">
          #{row.track_id} {row.path}
        </p>
        <p className="mt-0.5 text-[11px] text-zinc-500">
          {row.codec || 'unknown codec'} · {fmtBytes(row.size_bytes)}
        </p>
      </td>
      <td className="px-4 py-3 text-xs text-zinc-400">
        <span className="font-mono text-zinc-300">{row.codec || '—'}</span>
        <span className="block text-zinc-500">
          {fmtKbps(row.bitrate_bps)} · {row.channel_count || '?'} channels
        </span>
      </td>
      <td className="px-4 py-3 text-xs text-zinc-400">
        <span className="font-mono text-zinc-300">{fmtBytes(row.estimated_bytes)}</span>
        {row.saving_bytes > 0 && (
          <span className="block text-zinc-500">
            saves {fmtBytes(row.saving_bytes)} ({row.saving_pct.toFixed(1)}%)
          </span>
        )}
        {row.channel_change && (
          <span className="mt-1 block">
            <Badge tone={row.channel_count === 2 ? 'neutral' : 'warning'}>{row.channel_change}</Badge>
          </span>
        )}
      </td>
      <td className="px-4 py-3 text-xs text-zinc-400">
        <span className={failed ? 'text-red-300' : undefined}>{action}</span>
        {row.skip && row.message && <span className="mt-1 block text-zinc-500">{row.message}</span>}
      </td>
    </tr>
  )
}

/** One failed or stale result row, with the server's error. */
function FailedRow({ row }: { row: VaultReferenceCompressRow }) {
  return (
    <li className="text-xs text-red-300">
      <span className="break-all font-mono">{row.path}</span>
      <span className="block text-red-400/80">{row.detail || reasonLabel(row.reason) || 'failed'}</span>
    </li>
  )
}

export type ReferenceCompressionDialogProps = {
  open: boolean
  onClose: () => void
  returnFocusRef?: RefObject<HTMLElement | null>
}

/**
 * Previewed compression of archived reference-only tracks (#327 B/C/D).
 * Opening stats and probes the vault read-only and renders one row per
 * reference with the estimated size, the saving and the channel change;
 * nothing is written until the operator confirms the plan.
 */
export function ReferenceCompressionDialog({
  open,
  onClose,
  returnFocusRef,
}: ReferenceCompressionDialogProps) {
  const preview = useReferenceCompressPreview()
  const apply = useReferenceCompressApply()
  const [confirming, setConfirming] = useState(false)
  const [result, setResult] = useState<VaultReferenceCompressApplyResponse | null>(null)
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
        title="Compress existing references"
        description={settingsHelp('vault.options', 'reference_compression')}
        size="xl"
        returnFocusRef={returnFocusRef}
        footer={
          <div className="flex flex-wrap items-center justify-between gap-3">
            <p className="text-xs text-zinc-500">
              {result !== null
                ? `${result.changed.length} compressed, ${result.failed.length} failed, ${result.skipped.length} skipped`
                : plan !== undefined
                  ? `${plan.candidates} to compress, ${plan.skipped} skipped`
                  : 'Nothing written yet'}
            </p>
            <Button
              type="button"
              disabled={!applicable || apply.isPending || result !== null}
              onClick={() => setConfirming(true)}
            >
              {apply.isPending ? 'Compressing…' : 'Apply plan'}
            </Button>
          </div>
        }
      >
        <div className="space-y-4">
          {preview.isPending && (
            <p className="flex items-center gap-2 text-sm text-zinc-400">
              <Spinner label="Reading the vault" /> Reading the vault read-only…
            </p>
          )}
          {preview.isError && <Alert>{preview.error.message}</Alert>}
          {apply.isError && <Alert>Nothing was changed: {apply.error.message}</Alert>}

          {result !== null && (
            <Alert tone={result.failed.length > 0 ? 'warning' : 'success'}>
              Compressed {result.changed.length}{' '}
              {result.changed.length === 1 ? 'reference track' : 'reference tracks'} to Opus 96
              kbps; {result.failed.length} failed, {result.skipped.length} skipped.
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
              Every reference-only track is already Opus or would not save enough; there is nothing
              to compress.
            </p>
          )}

          {plan !== undefined && plan.rows.length > 0 && (
            <div className="overflow-x-auto rounded-lg border border-ink-800">
              <table aria-label="Reference compression preview" className="w-full min-w-[44rem] border-collapse text-left">
                <thead>
                  <tr className="border-b border-ink-800 bg-ink-900/60 text-[11px] uppercase tracking-wider text-zinc-500">
                    <th scope="col" className="px-4 py-3 font-medium">Track</th>
                    <th scope="col" className="px-4 py-3 font-medium">Now</th>
                    <th scope="col" className="px-4 py-3 font-medium">Estimate</th>
                    <th scope="col" className="px-4 py-3 font-medium">Action</th>
                  </tr>
                </thead>
                <tbody>
                  {plan.rows.map((row) => (
                    <CompressRow key={row.track_id} row={row} />
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </div>
      </Drawer>

      <ConfirmDialog
        open={confirming && applicable}
        title={`Compress ${plan?.candidates ?? 0} reference ${
          plan?.candidates === 1 ? 'track' : 'tracks'
        } to Opus 96 kbps?`}
        description="Each reference is re-encoded once to the same Opus 96 kbps stereo target new ingests use. A 5.1 reference becomes stereo. The original moves to the Vault Trash and each changed file gets one audit row. This cannot be undone from the UI."
        confirmLabel="Compress references"
        tone="default"
        busy={apply.isPending}
        onConfirm={confirmApply}
        onCancel={() => setConfirming(false)}
      />
    </>
  )
}
