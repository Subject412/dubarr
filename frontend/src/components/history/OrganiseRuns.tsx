import { Link } from 'react-router-dom'
import type { VaultOrganiseRun, VaultOrganiseRunFile } from '../../lib/api'
import { useOrganiseRuns } from '../../lib/hooks'
import { createdLabel } from '../../lib/vault'
import { Alert, Badge, Spinner } from '../ui'
import { HistoryTable } from './HistoryTables'

const RUN_STATUS: Record<string, { label: string; tone: 'success' | 'warning' | 'danger' }> = {
  applied: { label: 'Files moved', tone: 'success' },
  rolled_back: { label: 'Put back — nothing changed', tone: 'warning' },
  needs_attention: { label: 'Needs your attention', tone: 'danger' },
}

/**
 * What one audited file of a needs_attention run means, in the operator's
 * words. Keyed by the closed `result` vocabulary the server sends (#127); an
 * unknown result is shown as-is rather than crashing or being guessed at.
 */
const RUN_FILE_RESULT: Record<string, string> = {
  reconciled: 'moved, database pointed at the new path',
  failed: 'never moved',
}
// `failed` also names the destination: the row means the database could not be
// pointed at the file even though the move had already happened.

/** The path to inspect for one audited file row, plus what happened to it. */
function runFileOutcome(file: VaultOrganiseRunFile): {
  path: string
  outcome: string
  /**
   * A second path worth checking when the recorded outcome cannot pin one down
   * — absent when it would just repeat `path`.
   */
  fallback?: string
} {
  // A failed move left the file where it started; every other recorded outcome
  // leaves it at the destination, which is what the database now points at.
  const path =
    file.result === 'failed'
      ? file.source_path
      : file.destination_path !== ''
        ? file.destination_path
        : file.source_path
  // A `failed` row only says the database update did not land, so the file may
  // still sit at its destination; skip a missing or identical destination.
  const fallback =
    file.result === 'failed' &&
    file.destination_path !== '' &&
    file.destination_path !== file.source_path
      ? file.destination_path
      : undefined
  return { path, outcome: RUN_FILE_RESULT[file.result] ?? file.result, fallback }
}

/**
 * The paths a needs_attention run needs a human to look at (#127). Each row is
 * a path with its outcome in plain words — the same shape as the apply-refusal
 * list on Library, never a retelling of the run's `detail` prose.
 */
export function RunFileList({ runID, files }: { runID: number; files: VaultOrganiseRunFile[] }) {
  return (
    <div data-testid={`organise-run-files-${runID}`} className="mt-1 max-w-md text-xs text-red-300">
      <p>
        The rename stopped part-way and could not be put back. The library now lists whatever is on
        disk — check these paths:
      </p>
      <ul className="mt-2 space-y-1 font-mono text-[11px]">
        {files.map((file, index) => {
          const row = runFileOutcome(file)
          return (
            <li key={`${file.source_path}-${index}`} className="break-all">
              <span className="text-red-200">{row.path}</span>
              <span className="block text-red-400/80">{row.outcome}</span>
              {row.fallback !== undefined && (
                <span className="block text-red-400/80">
                  or already at <span className="text-red-200">{row.fallback}</span> if the move
                  happened but the database update failed
                </span>
              )}
            </li>
          )
        })}
      </ul>
    </div>
  )
}

/** The organise-run table's columns, in the order each row renders them. */
const ORGANISE_RUN_COLUMNS = ['Started', 'Result', 'Files', 'Details']

/** One audited organise run: when it started, how it ended, and what to fix. */
export function OrganiseRunRow({ run }: { run: VaultOrganiseRun }) {
  const status = RUN_STATUS[run.status]
  const needsAttention = run.status === 'needs_attention'
  const filesToInspect = run.files ?? []
  return (
    <tr
      data-testid={`organise-run-${run.status}-${run.id}`}
      className={needsAttention ? 'bg-red-950/20' : undefined}
    >
      <td className="whitespace-nowrap px-4 py-3 align-top text-xs text-zinc-400">
        {createdLabel(run.started_at)}
      </td>
      <td className="px-4 py-3 align-top">
        <Badge tone={status?.tone ?? 'neutral'}>{status?.label ?? run.status}</Badge>
        {needsAttention &&
          (filesToInspect.length > 0 ? (
            <RunFileList runID={run.id} files={filesToInspect} />
          ) : (
            <p className="mt-1 max-w-md text-xs text-red-300">
              The rename stopped part-way and could not be put back. The library now lists whatever
              is on disk — check the file paths this run logged on the Logs page before the next
              preview.
            </p>
          ))}
        {run.status === 'rolled_back' && (
          <p className="mt-1 max-w-md text-xs text-zinc-500">
            Every file was put back where it was, so nothing changed.
          </p>
        )}
      </td>
      <td className="whitespace-nowrap px-4 py-3 align-top text-sm text-zinc-300">
        {run.file_count}
      </td>
      <td className="max-w-[18rem] px-4 py-3 align-top">
        <span className="block break-all font-mono text-[11px] text-zinc-500">
          {run.detail ?? '—'}
        </span>
      </td>
    </tr>
  )
}

/**
 * History's Organise runs panel (#539): the same audited run table Library used
 * to carry, reading the one shared `organiseRuns` query. The endpoint's own
 * 50-row cap is the contract, so there is no keyset "Load more" here.
 *
 * An error with no cached answer is the panel's empty failure state. A failed
 * background refetch keeps the cached rows and adds the warning above them —
 * the same non-masking rule as the Library alarm (#539 review).
 */
export function OrganiseRunsPanel() {
  const runs = useOrganiseRuns()
  const rows = runs.data?.items ?? []

  if (runs.isLoading) return <Spinner label="Loading organise runs" />
  if (runs.error && !runs.data) {
    return <Alert>Could not load organise runs: {runs.error.message}</Alert>
  }

  return (
    <div className="space-y-3">
      {runs.error && (
        <Alert tone="warning">Could not refresh organise runs: {runs.error.message}</Alert>
      )}
      <HistoryTable
        label="Organise history"
        testId="organise-runs-empty"
        columns={ORGANISE_RUN_COLUMNS}
        isEmpty={rows.length === 0}
        emptyTitle="No organise runs yet"
        emptyHint="A rename applied from Library appears here. A run that needs attention is also flagged at the top of Library."
        hasMore={false}
        onLoadMore={() => {}}
      >
        {rows.map((run) => (
          <OrganiseRunRow key={run.id} run={run} />
        ))}
      </HistoryTable>
    </div>
  )
}

/**
 * Library's only organise-run surface (#539): nothing for loading, zero runs or
 * completed runs, and one danger alert per needs_attention run — the state means
 * the database may not match disk, so it is raised above the page, never hidden
 * behind a section.
 *
 * A failed check with no cached answer keeps its own warning rather than looking
 * like "no alarm". A failed *background* refetch keeps the cached alarm and adds
 * the warning above it: the known run must not be traded for a generic message
 * (#539 review).
 */
export function OrganiseAttentionAlert() {
  const runs = useOrganiseRuns()

  if (runs.isLoading) return null

  const attention = (runs.data?.items ?? []).filter((run) => run.status === 'needs_attention')
  if (!runs.error && attention.length === 0) return null

  return (
    <div className="mt-5 space-y-2">
      {runs.error && (
        <div data-testid="organise-runs-error">
          <Alert tone="warning">Could not check organise runs: {runs.error.message}</Alert>
        </div>
      )}
      {attention.length > 0 && (
        <div data-testid="organise-run-alert" className="space-y-2">
          {attention.map((run) => {
            const files = run.files ?? []
            return (
              <div key={run.id} data-testid={`organise-run-alert-${run.id}`}>
                <Alert>
                  <p className="font-medium">
                    Organise run #{run.id} · {createdLabel(run.started_at)} needs your attention.
                  </p>
                  {run.detail != null && run.detail !== '' && (
                    <p className="mt-1 break-all font-mono text-[11px] text-red-400/80">
                      {run.detail}
                    </p>
                  )}
                  {files.length > 0 ? (
                    <RunFileList runID={run.id} files={files} />
                  ) : (
                    <p className="mt-1 max-w-md text-xs text-red-300">
                      The rename stopped part-way and could not be put back. The library now lists
                      whatever is on disk — check the file paths this run logged on the Logs page
                      before the next preview.
                    </p>
                  )}
                  <p className="mt-2 text-xs">
                    <Link to="/history?tab=organise" className="underline">
                      See the run in History
                    </Link>
                  </p>
                </Alert>
              </div>
            )
          })}
        </div>
      )}
    </div>
  )
}
