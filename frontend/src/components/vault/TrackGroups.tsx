import { useId, useState } from 'react'
import type { VaultItem, VaultSetItem } from '../../lib/api'
import {
  attentionLabel,
  createdLabel,
  groupVaultTree,
  mediaHeading,
  setStateTone,
  type VaultGroup,
  type VaultSeriesNode,
  type VaultSetGroup,
} from '../../lib/vault'
import { Badge, Button } from '../ui'
import { TrackHistoryModal } from './TrackHistoryModal'

/** Human bytes; an unknown size (null on the wire) is an em dash, not "0 B". */
function formatBytes(bytes: number | null): string {
  if (bytes === null) return '—'
  if (bytes < 1024) return `${bytes} B`
  const units = ['KiB', 'MiB', 'GiB', 'TiB']
  let value = bytes / 1024
  let unit = 0
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024
    unit += 1
  }
  return `${value.toFixed(1)} ${units[unit]}`
}

/**
 * Why a row carries its badge, shown on hover. The badge word is the summary;
 * this is the sentence behind it, never the server's raw code.
 */
const ATTENTION_REASON: Record<string, string> = {
  needs_organise: 'The projected path differs from where this file is.',
  no_arr_target: 'The library has no file for this track, so it will not be moved.',
  outside_media_roots:
    'The library target is outside the Library folders. Add the folder in Settings → Radarr.',
}

function attentionReason(state: string | undefined): string {
  return (state ? ATTENTION_REASON[state] : undefined) ?? 'This track needs attention.'
}

function TrackRow({
  item,
  attentionColumn,
  onHistory,
}: {
  item: VaultItem
  attentionColumn: boolean
  onHistory: (item: VaultItem) => void
}) {
  const label = attentionLabel(item.location_state)
  const storedPath = item.path ?? ''
  return (
    <tr
      data-testid={`vault-item-${item.id}`}
      className="border-b border-ink-800/70 last:border-0 hover:bg-ink-800/40"
    >
      <td className="max-w-[22rem] px-4 py-3 align-top">
        <p className="truncate font-mono text-xs text-zinc-200" title={item.filename}>
          {item.filename}
        </p>
        {storedPath !== '' && storedPath !== item.filename && (
          <p className="mt-0.5 truncate font-mono text-[11px] text-zinc-500" title={storedPath}>
            {storedPath}
          </p>
        )}
        {item.source_release_name && (
          <p className="mt-1 truncate text-[11px] text-zinc-500" title={item.source_release_name}>
            donor {item.source_release_name}
          </p>
        )}
        {item.missing && (
          <p className="mt-1">
            <span title="The archived file is missing from disk.">
              <Badge tone="danger">File missing</Badge>
            </span>
          </p>
        )}
      </td>
      <td className="px-4 py-3 align-top">
        <p className="truncate text-sm text-zinc-200" title={item.title}>
          {item.title}
        </p>
        <p className="mt-0.5 text-[11px] uppercase tracking-wider text-zinc-500">
          {mediaHeading(item)}
        </p>
      </td>
      <td className="px-4 py-3 align-top">
        <div className="flex flex-wrap gap-1">
          <Badge tone="accent">{item.language}</Badge>
          {item.variant !== 'standard' && <Badge tone="neutral">{item.variant}</Badge>}
          {item.track_role === 'reference' && (
            <span title="Kept only as a timing reference; it is never a mux source.">
              <Badge tone="neutral">Reference only</Badge>
            </span>
          )}
        </div>
      </td>
      <td className="px-4 py-3 align-top">
        <p className="text-sm text-zinc-200">
          <span>{item.codec}</span> <span className="text-zinc-500">·</span>{' '}
          <span>{item.channels}</span>
        </p>
        <p className="mt-0.5 text-[11px] text-zinc-500">{item.channel_count} ch</p>
      </td>
      <td className="whitespace-nowrap px-4 py-3 align-top text-sm text-zinc-300">
        {formatBytes(item.file_size)}
      </td>
      <td className="whitespace-nowrap px-4 py-3 align-top text-xs text-zinc-500">
        {createdLabel(item.created_at)}
      </td>
      {attentionColumn && (
        <td className="whitespace-nowrap px-4 py-3 align-top">
          {label && (
            <span title={attentionReason(item.location_state)}>
              <Badge tone={item.location_state === 'needs_organise' ? 'warning' : 'neutral'}>
                {label}
              </Badge>
            </span>
          )}
        </td>
      )}
      <td className="whitespace-nowrap px-4 py-3 align-top">
        <Button
          variant="ghost"
          size="sm"
          data-testid={`history-${item.id}`}
          aria-label={`History for ${item.filename}`}
          onClick={() => onHistory(item)}
        >
          History
        </Button>
      </td>
    </tr>
  )
}

/** "1 member" / "3 members" — the set header's own count, never mixed with tracks. */
function memberCount(count: number): string {
  return `${count} ${count === 1 ? 'member' : 'members'}`
}

/**
 * One set's header row inside a folder's table: the donor release, the set
 * state and how many tracks it holds. The legacy bucket says plainly that its
 * rows belong to no set and are never reused.
 */
function SetHeaderRow({
  group,
  folder,
  columns,
}: {
  group: VaultSetGroup
  folder: string
  columns: number
}) {
  const missing = group.items.filter((item) => item.missing).length
  return (
    <tr
      data-testid={`vault-set-${folder === '' ? 'root' : folder}::${group.key}`}
      className="border-b border-ink-800 bg-ink-950/60"
    >
      <th scope="rowgroup" colSpan={columns} className="px-4 py-2 text-left font-normal">
        <div className="flex flex-wrap items-center gap-2">
          <span
            className={
              group.legacy
                ? 'text-xs font-semibold text-zinc-400'
                : 'text-xs font-semibold text-zinc-200'
            }
          >
            {group.label}
          </span>
          {group.legacy ? (
            <Badge tone="neutral">No set</Badge>
          ) : (
            <Badge tone={setStateTone(group.state)}>{group.stateLabel || group.state}</Badge>
          )}
          <span className="text-[11px] text-zinc-500">{memberCount(group.items.length)}</span>
          {missing > 0 && (
            <span title="These files are missing from disk and cannot be muxed.">
              <Badge tone="warning">{missing} missing</Badge>
            </span>
          )}
          {group.mixed && (
            <span title={group.mixedDimensions.join(', ')}>
              <Badge tone="warning">Mixed set</Badge>
            </span>
          )}
        </div>
        {group.legacy && (
          <p className="mt-0.5 text-[11px] text-zinc-500">
            Pre-set rows from before Vault Sets; they are shown but never reused or upgraded.
          </p>
        )}
        {group.mixed && !group.legacy && (
          <p className="mt-0.5 text-[11px] text-amber-300/80">
            {group.mixedDimensions.length > 0
              ? `The members disagree on ${group.mixedDimensions.join(', ')}. Re-extract the donor to clean it up.`
              : 'A recorded conflict names this set even though its members agree. Re-extract the donor to clean it up.'}
          </p>
        )}
      </th>
    </tr>
  )
}

function FolderGroup({
  group,
  onHistory,
  headingLevel = 2,
  seriesName,
  label,
}: {
  group: VaultGroup
  onHistory: (item: VaultItem) => void
  /** 2 for a top-level group; 3 for a season nested under a series. */
  headingLevel?: 2 | 3
  /** The series this folder belongs to, when it is a season under one. */
  seriesName?: string
  /**
   * The heading text when it is not the leaf name: a nested season keeps the
   * folder remainder (`Season 1/Extras`), never just `Extras`.
   */
  label?: string
}) {
  const [open, setOpen] = useState(false)
  const bodyID = useId()
  const name = label ?? group.name
  const Heading = headingLevel === 3 ? 'h3' : 'h2'
  // The attention column exists only for a group that has something to say, so
  // a healthy group's table has no empty trailing cells.
  const attentionColumn = group.items.some(
    (item) => attentionLabel(item.location_state) !== null,
  )
  const count = group.items.length
  const columns = attentionColumn ? 8 : 7
  return (
    <section
      data-testid={`vault-group-${group.folder === '' ? 'root' : group.folder}`}
      className="overflow-hidden rounded-xl border border-ink-800 bg-ink-900 shadow-sm"
    >
      <Heading>
        <button
          type="button"
          aria-expanded={open}
          aria-controls={bodyID}
          onClick={() => setOpen((value) => !value)}
          className="flex w-full flex-wrap items-center gap-3 px-4 py-3 text-left hover:bg-ink-800/40 focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-accent-500"
        >
          <span aria-hidden="true" className="text-zinc-500">
            {open ? '▾' : '▸'}
          </span>
          {/* Visible text stays the leaf name (or the season remainder); the
              series prefix only names the toggle for keyboard and
              screen-reader users. */}
          {seriesName && <span className="sr-only">{seriesName} · </span>}
          <span className="text-sm font-semibold text-zinc-100">{name}</span>
          {group.folder !== name && (
            <span className="font-mono text-xs text-zinc-500">{group.folder}</span>
          )}
          <span className="text-xs text-zinc-500">
            {count} {count === 1 ? 'track' : 'tracks'}
          </span>
          {group.attention.length > 0 && (
            <span className="ml-auto flex flex-wrap items-center gap-1.5">
              {group.attention.map((entry) => (
                <Badge
                  key={entry.state}
                  tone={entry.state === 'needs_organise' ? 'warning' : 'neutral'}
                >
                  {entry.label} ({entry.count})
                </Badge>
              ))}
            </span>
          )}
        </button>
      </Heading>
      {/* Collapsed, the set summary is the only way to see the donor and state. */}
      {!open && group.sets.length > 0 && (
        <div className="flex flex-wrap gap-1.5 border-t border-ink-800 px-4 py-2">
          {group.sets.map((set) => (
            <span
              key={set.key}
              data-testid={`vault-set-chip-${group.folder === '' ? 'root' : group.folder}::${set.key}`}
              className="flex items-center gap-1.5 rounded-md border border-ink-800 px-2 py-0.5 text-[11px] text-zinc-400"
            >
              <span className={set.legacy ? 'text-zinc-500' : 'text-zinc-300'}>{set.label}</span>
              {!set.legacy && <span className="text-zinc-500">{set.stateLabel || set.state}</span>}
              <span className="text-zinc-500">{memberCount(set.items.length)}</span>
            </span>
          ))}
        </div>
      )}
      {open && (
        <div id={bodyID} className="overflow-x-auto border-t border-ink-800">
          <table
            aria-label={
              seriesName
                ? `Archived tracks in ${seriesName} · ${name}`
                : `Archived tracks in ${name}`
            }
            className="w-full min-w-[52rem] border-collapse text-left"
          >
            <thead>
              <tr className="border-b border-ink-800 bg-ink-900/60 text-[11px] uppercase tracking-wider text-zinc-500">
                <th scope="col" className="px-4 py-3 font-medium">File</th>
                <th scope="col" className="px-4 py-3 font-medium">Media</th>
                <th scope="col" className="px-4 py-3 font-medium">Language</th>
                <th scope="col" className="px-4 py-3 font-medium">Audio</th>
                <th scope="col" className="px-4 py-3 font-medium">Size</th>
                <th scope="col" className="px-4 py-3 font-medium">Added</th>
                {attentionColumn && (
                  <th scope="col" className="px-4 py-3 font-medium">Attention</th>
                )}
                <th scope="col" className="px-4 py-3 font-medium">History</th>
              </tr>
            </thead>
            <tbody>
              {group.sets.map((set) => (
                <SetTableRows
                  key={set.key}
                  set={set}
                  folder={group.folder}
                  columns={columns}
                  attentionColumn={attentionColumn}
                  onHistory={onHistory}
                />
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  )
}

/** One set's header row followed by its tracks, so the table reads set by set. */
function SetTableRows({
  set,
  folder,
  columns,
  attentionColumn,
  onHistory,
}: {
  set: VaultSetGroup
  folder: string
  columns: number
  attentionColumn: boolean
  onHistory: (item: VaultItem) => void
}) {
  return (
    <>
      <SetHeaderRow group={set} folder={folder} columns={columns} />
      {set.items.map((item) => (
        <TrackRow
          key={item.id}
          item={item}
          attentionColumn={attentionColumn}
          onHistory={onHistory}
        />
      ))}
    </>
  )
}

/**
 * One arr title folder and the seasons beneath it. The heading is the series
 * folder's own text, so two series' first seasons are distinguishable without
 * reading the path. Collapsed by default, like every group; the header still
 * carries the season/track counts and the attention roll-up.
 */
function SeriesGroup({
  node,
  onHistory,
}: {
  node: VaultSeriesNode
  onHistory: (item: VaultItem) => void
}) {
  const [open, setOpen] = useState(false)
  const bodyID = useId()
  const count = node.items.length
  const seasons = node.seasons.length
  return (
    <section
      data-testid={`vault-series-${node.folder}`}
      className="overflow-hidden rounded-xl border border-ink-800 bg-ink-900 shadow-sm"
    >
      <h2>
        <button
          type="button"
          aria-expanded={open}
          aria-controls={bodyID}
          onClick={() => setOpen((value) => !value)}
          className="flex w-full flex-wrap items-center gap-3 px-4 py-3 text-left hover:bg-ink-800/40 focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-accent-500"
        >
          <span aria-hidden="true" className="text-zinc-500">
            {open ? '▾' : '▸'}
          </span>
          <span className="text-sm font-semibold text-zinc-100">{node.name}</span>
          <span className="font-mono text-xs text-zinc-500">{node.folder}</span>
          <span className="text-xs text-zinc-500">
            {`${seasons} ${seasons === 1 ? 'season' : 'seasons'} · ${count} ${
              count === 1 ? 'track' : 'tracks'
            }`}
          </span>
          {node.attention.length > 0 && (
            <span className="ml-auto flex flex-wrap items-center gap-1.5">
              {node.attention.map((entry) => (
                <Badge
                  key={entry.state}
                  tone={entry.state === 'needs_organise' ? 'warning' : 'neutral'}
                >
                  {entry.label} ({entry.count})
                </Badge>
              ))}
            </span>
          )}
        </button>
      </h2>
      {open && (
        <div
          id={bodyID}
          className="space-y-2 border-t border-ink-800 bg-ink-950/30 p-3"
        >
          {node.seasons.map((season) => (
            <FolderGroup
              key={season.group.folder}
              group={season.group}
              headingLevel={3}
              seriesName={node.name}
              label={season.name}
              onHistory={onHistory}
            />
          ))}
        </div>
      )}
    </section>
  )
}

/**
 * The audio Library's archive, grouped by the vault folder each file is in and
 * by Vault Set within that folder. A series gets its own heading with its
 * season folders nested beneath it (display-only: the folders and files are
 * untouched); movies, the vault root, and folders that do not follow the
 * projected `root/series/season…` shape keep the flat leaf grouping. Every
 * group starts collapsed so a large vault opens as a list of titles; a header
 * carries the folder path, the track count, any attention roll-up and
 * (collapsed) each set with its donor and state. `sets` is the
 * `GET /api/vault/sets` answer when the page has loaded it.
 */
export function TrackGroups({ items, sets }: { items: VaultItem[]; sets?: VaultSetItem[] }) {
  const nodes = groupVaultTree(items, sets)
  const [historyTrack, setHistoryTrack] = useState<VaultItem | null>(null)
  return (
    <div className="space-y-3">
      {nodes.map((node) =>
        node.kind === 'series' ? (
          <SeriesGroup key={`series:${node.folder}`} node={node} onHistory={setHistoryTrack} />
        ) : (
          <FolderGroup
            key={`folder:${node.group.folder}`}
            group={node.group}
            onHistory={setHistoryTrack}
          />
        ),
      )}
      <TrackHistoryModal item={historyTrack} onClose={() => setHistoryTrack(null)} />
    </div>
  )
}
