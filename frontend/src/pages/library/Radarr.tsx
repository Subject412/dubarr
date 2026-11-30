import { Link, useSearchParams } from 'react-router-dom'
import { Alert, PageHeader, Spinner } from '../../components/ui'
import { HealthStrip } from '../../components/library/HealthStrip'
import { RootTabs } from '../../components/library/RootTabs'
import { MoviesTab } from '../../components/library/MoviesTab'
import { useLibraryHealth, useLibraryRoots } from '../../lib/hooks'
import {
  arrSettingsHref,
  defaultRootIndex,
  invisibleRootMessage,
  noConnectionMessage,
  noRootsMessage,
  OUTSIDE_ROOTS_LABEL,
  outsideRootsMessage,
  rootsUnavailableMessage,
} from '../../lib/library'

/**
 * The Radarr page (#193): the Radarr mirror as one tab per root folder. Read
 * only — a tab is a filter on the cache, never an arr write.
 *
 * The tab is the `?root=` query parameter because a root is an absolute path; an
 * unknown value falls back to the first tab instead of an error page.
 */
export function RadarrPage() {
  const roots = useLibraryRoots('radarr')
  // The tab below reads the same cache entry for its empty states; one query.
  const health = useLibraryHealth()
  const [params, setParams] = useSearchParams()

  const instance = roots.data
  // An outside-roots bucket with no titles is noise: it names no folder and
  // offers no row. A real root keeps its tab even at zero titles, because an
  // empty root is a fact the operator may need to see.
  const rootList = (instance?.roots ?? []).filter((root) => root.path !== '' || root.titles > 0)
  const requested = params.get('root')
  const active = rootList[defaultRootIndex(rootList, requested)]

  const selectRoot = (path: string) => {
    const next = new URLSearchParams(params)
    next.set('root', path)
    setParams(next, { replace: true })
  }

  const header = (
    <PageHeader
      title="Radarr"
      description="Movies from Radarr, one tab per root folder. Dubarr mirrors this library read-only."
    />
  )

  if (roots.isLoading) {
    return (
      <div>
        {header}
        <Spinner label="Loading Radarr root folders" />
      </div>
    )
  }

  if (roots.error) {
    return (
      <div>
        {header}
        <Alert>Could not read the Radarr root folders: {roots.error.message}</Alert>
      </div>
    )
  }

  if (!instance) {
    return (
      <div>
        {header}
        <Alert>Could not read the Radarr root folders.</Alert>
      </div>
    )
  }

  if (!instance.configured) {
    return (
      <div>
        {header}
        <div className="rounded-xl border border-ink-800 bg-ink-900 px-4 py-3 text-sm text-zinc-400">
          <p className="font-medium text-zinc-200">{noConnectionMessage('radarr')}</p>
          <p className="mt-1">
            <Link to={arrSettingsHref('radarr')} className="text-accent-400 hover:text-accent-300">
              Add a Radarr connection in Settings
            </Link>{' '}
            to mirror the library.
          </p>
        </div>
      </div>
    )
  }

  const unreachable = !instance.reachable

  return (
    <div>
      {header}
      <HealthStrip kind="radarr" />

      {unreachable && (
        <div className="mb-4">
          <Alert tone="warning">
            {rootsUnavailableMessage(instance)}. Showing the root folders recorded at the last
            sync.
          </Alert>
        </div>
      )}

      {instance.reachable && rootList.length === 0 ? (
        <div className="rounded-xl border border-ink-800 bg-ink-900 px-4 py-3 text-sm text-zinc-400">
          <p className="font-medium text-zinc-200">{noRootsMessage('radarr')}</p>
          <p className="mt-1">Dubarr reads the list on the next sync; it never edits it.</p>
        </div>
      ) : (
        rootList.length > 0 && (
          <>
            <RootTabs roots={rootList} selected={active?.path ?? ''} onSelect={selectRoot} />
            <div role="tabpanel" aria-label={`Radarr root folder ${active?.path || OUTSIDE_ROOTS_LABEL}`}>
              {active && active.path === '' && (
                <div className="mb-4 rounded-xl border border-ink-800 bg-ink-900 px-4 py-3 text-sm text-zinc-400">
                  {outsideRootsMessage('radarr', active.titles)}
                </div>
              )}
              {active && active.path !== '' && !active.visible && (
                <div className="mb-4">
                  <Alert tone="warning">{invisibleRootMessage('radarr')}</Alert>
                </div>
              )}
              <MoviesTab
                health={health.data}
                root={active?.path ?? ''}
                configured={instance.configured}
              />
            </div>
          </>
        )
      )}
    </div>
  )
}
