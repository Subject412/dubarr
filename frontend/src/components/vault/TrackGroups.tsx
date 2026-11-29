import { useId, useState } from 'react'
import type { VaultItem } from '../../lib/api'
import { attentionLabel, createdLabel, groupVaultTracks, type VaultGroup } from '../../lib/vault'
import { Badge } from '../ui'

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

function mediaHeading(item: VaultItem): string {
  if (item.season_number != null && item.episode_number != null) {
    const pad = (n: number) => String(n).padStart(2, '0')
    return `S${pad(item.season_number)}E${pad(item.episode_number)}`
  }
  return item.media_type === 'movie' ? 'Movie' : 'Episode'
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

function TrackRow({ item, attentionColumn }: { item: VaultItem; attentionColumn: boolean }) {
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
    </tr>
  )
}

function TrackGroup({ group }: { group: VaultGroup }) {
  const [open, setOpen] = useState(false)
  const bodyID = useId()
  // The attention column exists only for a group that has something to say, so
  // a healthy group's table has no empty trailing cells.
  const attentionColumn = group.items.some(
    (item) => attentionLabel(item.location_state) !== null,
  )
  const count = group.items.length
  return (
    <section
      data-testid={`vault-group-${group.folder === '' ? 'root' : group.folder}`}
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
          <span className="text-sm font-semibold text-zinc-100">{group.name}</span>
          {group.folder !== group.name && (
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
      </h2>
      {open && (
        <div id={bodyID} className="overflow-x-auto border-t border-ink-800">
          <table
            aria-label={`Archived tracks in ${group.name}`}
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
              </tr>
            </thead>
            <tbody>
              {group.items.map((item) => (
                <TrackRow key={item.id} item={item} attentionColumn={attentionColumn} />
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  )
}

/**
 * The audio Library's archive, grouped by the vault folder each file is in.
 * Groups start collapsed so a large vault opens as a list of titles; the group
 * header carries the folder path, the track count and any attention roll-up.
 */
export function TrackGroups({ items }: { items: VaultItem[] }) {
  const groups = groupVaultTracks(items)
  return (
    <div className="space-y-3">
      {groups.map((group) => (
        <TrackGroup key={group.folder} group={group} />
      ))}
    </div>
  )
}
