import type { VaultItem, VaultTrackHistoryEvent } from '../../lib/api'
import { useVaultTrackHistory } from '../../lib/hooks'
import { createdLabel, mediaHeading } from '../../lib/vault'
import { Drawer } from '../Drawer'
import { Alert, Badge, Button, Spinner, type Tone } from '../ui'

/** A hash is shown short enough to compare by eye, never truncated silently. */
function shortDigest(value: string | undefined): string {
  if (!value) return '—'
  return value.length > 12 ? `${value.slice(0, 12)}…` : value
}

/**
 * The event's client-side label. The server owns the vocabulary, not the
 * sentence: an unknown kind or mux status is shown raw rather than guessed at.
 */
function eventView(event: VaultTrackHistoryEvent): { label: string; tone: Tone } {
  switch (event.kind) {
    case 'archived':
      return { label: 'Archived', tone: 'neutral' }
    case 'organised':
      return { label: 'Reorganised', tone: 'accent' }
    case 'replaced':
      if (event.status === 'needs_attention') {
        return { label: 'Replacement needs attention', tone: 'warning' }
      }
      if (event.status === 'completed' || event.status === '') {
        return { label: 'Audio replaced', tone: 'accent' }
      }
      return { label: event.status, tone: 'neutral' }
    case 'muxed':
      switch (event.status) {
        case 'completed':
          return { label: 'Muxed', tone: 'success' }
        case 'failed':
          return { label: 'Mux failed', tone: 'danger' }
        case 'cancelled':
          return { label: 'Mux cancelled', tone: 'warning' }
        default:
          return { label: event.status || 'Muxed', tone: 'neutral' }
      }
    default:
      return { label: event.kind || event.status || 'Event', tone: 'neutral' }
  }
}

/** The kind-specific facts, each in the operator's words (#325). */
function EventDetail({ event }: { event: VaultTrackHistoryEvent }) {
  switch (event.kind) {
    case 'archived':
      return (
        <p className="text-xs text-zinc-400">
          Extracted from{' '}
          <span className="break-all font-mono text-zinc-300">
            {event.donor || 'an unrecorded donor'}
          </span>
        </p>
      )
    case 'organised':
      return (
        <div className="space-y-1 text-xs text-zinc-400">
          <p className="break-all font-mono text-zinc-300">
            {event.path || '—'} <span className="text-zinc-500">→</span>{' '}
            {event.related_path || '—'}
          </p>
          <p>
            Run #{event.ref_id}
            {event.actor ? ` · by ${event.actor}` : ''}
          </p>
        </div>
      )
    case 'replaced':
      return (
        <div className="space-y-1 text-xs text-zinc-400">
          <p className="break-all font-mono text-zinc-300">
            {shortDigest(event.old_sha256)} <span className="text-zinc-500">→</span>{' '}
            {shortDigest(event.new_sha256)}
          </p>
          {event.reason && <p className="break-words">{event.reason}</p>}
        </div>
      )
    case 'muxed':
      return (
        <div className="space-y-1 text-xs text-zinc-400">
          {event.related_path && (
            <p className="break-all">
              Into <span className="font-mono text-zinc-300">{event.related_path}</span>
            </p>
          )}
          {event.status === 'failed' && event.reason && (
            <p className="break-words text-red-300">{event.reason}</p>
          )}
          <p>Job #{event.ref_id}</p>
        </div>
      )
    default:
      return (
        <p className="break-words font-mono text-xs text-zinc-400">
          {event.kind} · {event.status || 'unknown status'}
        </p>
      )
  }
}

/**
 * One archived track's recorded history (#325), in a P1 Drawer modal. The
 * server sends the events newest first; this component renders that order and
 * never re-sorts. Data is loaded once per open (`enabled` follows the selected
 * track), and the modal owns loading, error/retry, empty and truncation states.
 */
export function TrackHistoryModal({
  item,
  onClose,
}: {
  item: VaultItem | null
  onClose: () => void
}) {
  const history = useVaultTrackHistory(item?.id ?? null)
  const events = history.data?.items ?? []
  const truncated = history.data?.truncated ?? false
  const storedPath = item?.path || item?.filename || ''

  return (
    <Drawer
      open={item !== null}
      onClose={onClose}
      title={item?.filename ?? ''}
      description={
        item ? (
          <div className="flex flex-wrap items-center gap-2">
            <Badge tone="accent">{item.language}</Badge>
            {item.variant !== 'standard' && <Badge tone="neutral">{item.variant}</Badge>}
            <span>{item.title}</span>
            <span className="text-zinc-500">{mediaHeading(item)}</span>
          </div>
        ) : undefined
      }
      size="xl"
      closeOnBackdrop
      footer={
        truncated ? (
          <p className="text-xs text-zinc-500">
            Showing the most recent {events.length} events.
          </p>
        ) : undefined
      }
    >
      <p className="mb-4 break-all font-mono text-xs text-zinc-400" title={storedPath}>
        {storedPath}
      </p>

      {history.isLoading && <Spinner label="Loading history" />}

      {history.error && (
        <div className="space-y-3">
          <Alert tone="danger">{history.error.message}</Alert>
          <Button variant="secondary" size="sm" onClick={() => void history.refetch()}>
            Try again
          </Button>
        </div>
      )}

      {!history.isLoading && !history.error && events.length === 0 && (
        <p className="text-sm text-zinc-500">No recorded history for this file yet.</p>
      )}

      {events.length > 0 && (
        <ol data-testid="track-history-events" className="space-y-3">
          {events.map((event) => {
            const view = eventView(event)
            return (
              <li
                key={`${event.kind}-${event.id}`}
                data-testid={`track-history-${event.kind}-${event.id}`}
                className="rounded-lg border border-ink-800 bg-ink-950/40 px-3 py-2"
              >
                <div className="flex flex-wrap items-center gap-2">
                  <Badge tone={view.tone}>{view.label}</Badge>
                  <time dateTime={event.at.replace(' ', 'T')} className="text-[11px] text-zinc-500">
                    {createdLabel(event.at)}
                  </time>
                </div>
                <div className="mt-1">
                  <EventDetail event={event} />
                </div>
              </li>
            )
          })}
        </ol>
      )}
    </Drawer>
  )
}
