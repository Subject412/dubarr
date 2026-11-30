import { Link, useParams } from 'react-router-dom'
import type { ReactNode } from 'react'
import { Alert, Card, PageHeader, Spinner } from '../../components/ui'
import { ArrActions } from '../../components/library/ArrActions'
import { EligibilityBadge } from '../../components/library/EligibilityBadge'
import { PerFileHistory } from '../../components/history/PerFileHistory'
import { ApiError, type LibraryMovieResource } from '../../lib/api'
import { useArrConnections, useLibraryMovie } from '../../lib/hooks'
import { basename, eligibilityLabel, OUTSIDE_ROOTS_LABEL, relativeTime } from '../../lib/library'

/** One labelled fact of the header; a missing value is a dash, never an empty cell. */
function Fact({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div>
      <dt className="text-[11px] uppercase tracking-wider text-zinc-500">{label}</dt>
      <dd className="mt-0.5 text-sm text-zinc-200">{children}</dd>
    </div>
  )
}

function MovieFacts({ movie }: { movie: LibraryMovieResource }) {
  return (
    <dl className="grid grid-cols-2 gap-4 sm:grid-cols-3">
      <Fact label="Year">{movie.year || '—'}</Fact>
      <Fact label="Monitored">{movie.monitored ? 'Monitored' : 'Unmonitored'}</Fact>
      <Fact label="Availability">{movie.available ? 'Available' : 'No file'}</Fact>
      <Fact label="Sync status">
        <EligibilityBadge status={movie.eligibility} />
        <span className="ml-1 text-zinc-400">{eligibilityLabel(movie.eligibility ?? '')}</span>
      </Fact>
      <Fact label="Target file">
        <span className="font-mono text-xs" title={movie.target_file_path || 'No target file'}>
          {basename(movie.target_file_path ?? '') || '—'}
        </span>
      </Fact>
      <Fact label="Root folder">
        <span className="break-all font-mono text-xs" title={movie.root_folder_path ?? ''}>
          {movie.root_folder_path
            ? movie.root_folder_path
            : OUTSIDE_ROOTS_LABEL}
        </span>
      </Fact>
    </dl>
  )
}

/**
 * One Radarr movie (#193): header facts, then the owner-ruled action row —
 * Rescan and Open in Radarr, nothing that writes to the arr.
 *
 * `:id` is the cache row id the list links with, so the route and the row agree;
 * a missing row is a 404 card, never a blank page.
 */
export function RadarrDetailPage() {
  const { id } = useParams()
  const movieId = Number(id)
  // A non-numeric or zero `:id` is not a row that could be missing: it never
  // addresses anything, so it is the 404 card (plan edge 12), never a blank
  // page and never a request.
  const validId = Number.isInteger(movieId) && movieId > 0
  const movie = useLibraryMovie(movieId)
  // The saved connection's base URL is the only source of the deep link, and it
  // is admin-scoped like every library route. A failed read just hides the
  // link: no guess, no dead button.
  const connections = useArrConnections()
  const baseUrl =
    connections.data?.instances.find((instance) => instance.kind === 'radarr')?.base_url ?? ''

  const back = (
    <Link to="/library/radarr" className="text-sm text-accent-400 hover:text-accent-300">
      ← Radarr
    </Link>
  )
  const loadError = movie.error

  if (movie.isLoading) {
    return (
      <div>
        {back}
        <div className="mt-3">
          <Spinner label="Loading movie" />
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
            <p className="text-sm font-medium text-zinc-200">No movie with this id.</p>
            <p className="mt-1 text-sm text-zinc-500">
              It may have been removed from Radarr since the last sync. Open the Radarr page and
              pick the movie from a root folder.
            </p>
          </Card>
        </div>
      </div>
    )
  }

  if (movie.error) {
    return (
      <div>
        {back}
        <div className="mt-4">
          <Alert>Could not load this movie: {movie.error.message}</Alert>
        </div>
      </div>
    )
  }

  if (!movie.data) {
    return (
      <div>
        {back}
        <div className="mt-4">
          <Alert>Could not load this movie.</Alert>
        </div>
      </div>
    )
  }

  const data = movie.data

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
              kind="radarr"
              rescanId={data.id}
              baseUrl={baseUrl}
              titleSlug={data.title_slug}
            />
          }
        />
      </div>
      <Card>
        <MovieFacts movie={data} />
      </Card>
      <div className="mt-4">
        <PerFileHistory libraryCacheId={movieId} />
      </div>
    </div>
  )
}
