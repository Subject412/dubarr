import { Link, useParams } from 'react-router-dom'
import type { ReactNode } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Alert, Card, PageHeader, Spinner } from '../../components/ui'
import { ArrActions } from '../../components/library/ArrActions'
import { EligibilityBadge } from '../../components/library/EligibilityBadge'
import { PerFileHistory } from '../../components/history/PerFileHistory'
import { ApiError, api } from '../../lib/api'
import { useArrConnections } from '../../lib/hooks'
import {
  eligibilityLabel,
  OUTSIDE_ROOTS_LABEL,
  relativeTime,
  seriesReadiness,
  unmonitoredEpisodesNote,
} from '../../lib/library'

/** One labelled fact of the header; a missing value is a dash, never an empty cell. */
function Fact({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div>
      <dt className="text-[11px] uppercase tracking-wider text-zinc-500">{label}</dt>
      <dd className="mt-0.5 text-sm text-zinc-200">{children}</dd>
    </div>
  )
}

/**
 * One Sonarr series (#193). The id is Sonarr's own series id, which is what the
 * aggregate row and the rescan route address — there is no separate cache id on
 * a series row. "Open in Sonarr" links the connection's base URL plus the
 * series' mirrored titleSlug (`/series/:titleSlug`); a legacy row without one
 * falls back to the base URL.
 *
 * A missing series is a 404 card, never a blank page.
 */
export function SonarrDetailPage() {
  const { id } = useParams()
  const seriesId = Number(id)
  // A non-numeric or zero `:id` addresses nothing, so it is the 404 card (plan
  // edge 12) rather than "Could not load…".
  const validId = Number.isInteger(seriesId) && seriesId > 0
  const series = useQuery({
    queryKey: ['library', 'tv', 'detail', seriesId],
    queryFn: () => api.librarySeriesDetail(seriesId),
    enabled: validId,
    retry: false,
    staleTime: 10_000,
  })
  const connections = useArrConnections()
  const baseUrl =
    connections.data?.instances.find((instance) => instance.kind === 'sonarr')?.base_url ?? ''

  const back = (
    <Link to="/library/sonarr" className="text-sm text-accent-400 hover:text-accent-300">
      ← Sonarr
    </Link>
  )
  const loadError = series.error

  if (series.isLoading) {
    return (
      <div>
        {back}
        <div className="mt-3">
          <Spinner label="Loading series" />
        </div>
      </div>
    )
  }

  if (!validId || (loadError instanceof ApiError && loadError.status === 404)) {
    return (
      <div>
        {back}
        <div className="mt-4">
          <Card>
            <p className="text-sm font-medium text-zinc-200">No series with this id.</p>
            <p className="mt-1 text-sm text-zinc-500">
              It may have been removed from Sonarr since the last sync. Open the Sonarr page and
              pick the series from a root folder.
            </p>
          </Card>
        </div>
      </div>
    )
  }

  if (series.error) {
    return (
      <div>
        {back}
        <div className="mt-4">
          <Alert>Could not load this series: {series.error.message}</Alert>
        </div>
      </div>
    )
  }
  if (!series.data) {
    return (
      <div>
        {back}
        <div className="mt-4">
          <Alert>Could not load this series.</Alert>
        </div>
      </div>
    )
  }

  const data = series.data
  const episodes = `${data.episode_file_count ?? 0} of ${data.episode_count ?? 0}`
  const monitoredCount = data.monitored_episode_count ?? data.episode_count ?? 0
  const readiness = seriesReadiness(data.eligible_count ?? 0, monitoredCount)
  const unmonitoredNote = unmonitoredEpisodesNote(
    data.unmonitored_episode_count ?? 0,
    data.episode_count ?? 0,
    monitoredCount,
  )
  const nothingMonitored = data.eligibility === 'nothing_monitored'

  return (
    <div>
      {back}
      <div className="mt-3">
        <PageHeader
          title={data.title}
          description={[
            data.year ? String(data.year) : '',
            data.instance || '',
            data.updated_at ? `Mirrored ${relativeTime(data.updated_at)}` : '',
          ]
            .filter(Boolean)
            .join(' · ')}
          actions={
            <ArrActions
              kind="sonarr"
              rescanId={data.id}
              baseUrl={baseUrl}
              titleSlug={data.title_slug}
            />
          }
        />
      </div>
      <Card>
        <dl className="grid grid-cols-2 gap-4 sm:grid-cols-3">
          <Fact label="Year">{data.year || '—'}</Fact>
          <Fact label="Monitored">{data.monitored ? 'Monitored' : 'Unmonitored'}</Fact>
          <Fact label="Availability">{data.available ? 'Available' : 'No file'}</Fact>
          <Fact label="Sync status">
            <EligibilityBadge status={data.eligibility} title={readiness} />
            <span className="ml-1 text-zinc-400">{eligibilityLabel(data.eligibility ?? '')}</span>
            {nothingMonitored ? (
              <p className="mt-1 text-xs text-zinc-500">
                No episode of this series is monitored in Sonarr, so Dubarr has no sync status to
                report — change that in{' '}
                <Link
                  to="/settings?section=arr.sonarr"
                  className="text-accent-400 hover:text-accent-300"
                >
                  Sonarr settings
                </Link>
                .
              </p>
            ) : (
              <p className="mt-1 text-xs text-zinc-500">{readiness}</p>
            )}
            {unmonitoredNote && <p className="mt-0.5 text-xs text-zinc-400">{unmonitoredNote}</p>}
          </Fact>
          <Fact label="Episodes with a file">{episodes}</Fact>
          <Fact label="Seasons">{data.season_count ?? 0}</Fact>
          <Fact label="Root folder">
            <span className="break-all font-mono text-xs" title={data.root_folder_path ?? ''}>
              {data.root_folder_path ? data.root_folder_path : OUTSIDE_ROOTS_LABEL}
            </span>
          </Fact>
        </dl>
      </Card>
      <div className="mt-4">
        <PerFileHistory seriesId={seriesId} />
      </div>
    </div>
  )
}
