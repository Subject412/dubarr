import { useMemo } from 'react'
import { useSearchParams } from 'react-router-dom'
import {
  ExtractionHistoryRow,
  HistoryTable,
  MuxHistoryRow,
} from '../components/history/HistoryTables'
import {
  EXTRACTION_HISTORY_COLUMNS,
  MUX_HISTORY_COLUMNS,
} from '../components/history/historyColumns'
import { Alert, PageHeader, Spinner, badgeTones, type Tone } from '../components/ui'
import { cn } from '../lib/cn'
import type { HistorySource } from '../lib/api'
import { useExtractionHistory, useMuxHistory } from '../lib/hooks'

type HistoryTab = 'extractions' | 'muxes'

const tabs: { key: HistoryTab; label: string }[] = [
  { key: 'extractions', label: 'Audio extraction' },
  { key: 'muxes', label: 'Media muxing' },
]

type SourceFilter = 'all' | HistorySource

const sourceFilters: { key: SourceFilter; label: string }[] = [
  { key: 'all', label: 'All' },
  { key: 'automatic', label: 'Automatic' },
  { key: 'manual', label: 'Manual' },
]

/** Chip tone; the origin is a label, not a severity, so every chip is neutral. */
const sourceTones: Record<SourceFilter, Tone> = {
  all: 'neutral',
  automatic: 'neutral',
  manual: 'neutral',
}

/** Only a `source` value the mux route accepts is honoured; anything else is
 * ignored rather than sent back as a 400. */
function parseSource(value: string | null): HistorySource | undefined {
  return value === 'automatic' || value === 'manual' ? value : undefined
}

/**
 * History (#199): what Dubarr itself did, as a read-only ledger in two tabs.
 *
 * Audio extraction lists finished or failed donor files; Media muxing lists
 * terminal sync jobs. Renames and file moves are not Dubarr history — they live
 * in Radarr/Sonarr's own History, and #343 removed the base-URL link cards
 * that used to point there.
 *
 * The view is linkable (#342): `?tab=` selects the panel and `?source=manual`
 * or `?source=automatic` narrows Media muxing to one origin, which is the URL
 * the Sync Studio links to. A `source` implies the mux tab, and leaving that
 * tab clears it, so the URL never names a filter the visible panel cannot show.
 *
 * Both tab queries stay mounted (the inactive panel is `hidden`) so switching
 * tabs keeps each keyset page instead of refetching it from the first page.
 */
export function HistoryPage() {
  const [params, setParams] = useSearchParams()
  const source = parseSource(params.get('source'))
  const tab: HistoryTab = source || params.get('tab') === 'muxes' ? 'muxes' : 'extractions'

  const filters = useMemo(() => (source ? { source } : {}), [source])
  const extraction = useExtractionHistory()
  const muxes = useMuxHistory(filters)

  const extractionItems = extraction.data?.pages.flatMap((page) => page.items) ?? []
  const muxItems = muxes.data?.pages.flatMap((page) => page.items) ?? []

  const selectTab = (next: HistoryTab) => {
    const draft = new URLSearchParams(params)
    draft.set('tab', next)
    // A retained `source` would derive the mux tab, so leaving it clears it.
    if (next === 'extractions') draft.delete('source')
    setParams(draft)
  }

  const selectSource = (next: SourceFilter) => {
    const draft = new URLSearchParams(params)
    draft.set('tab', 'muxes')
    if (next === 'all') draft.delete('source')
    else draft.set('source', next)
    setParams(draft)
  }

  return (
    <div className="space-y-4">
      <PageHeader
        title="History"
        description="What Dubarr did: finished audio extractions and media muxings. Renames and file moves are recorded in Radarr's and Sonarr's own History."
      />

      <div role="tablist" aria-label="History views" className="flex gap-1 border-b border-ink-800">
        {tabs.map((entry) => (
          <button
            key={entry.key}
            id={`history-tab-${entry.key}`}
            type="button"
            role="tab"
            aria-selected={tab === entry.key}
            aria-controls={`history-panel-${entry.key}`}
            onClick={() => selectTab(entry.key)}
            className={
              tab === entry.key
                ? 'rounded-t-lg border-b-2 border-accent-500 px-3 py-2 text-sm font-medium text-accent-400'
                : 'rounded-t-lg border-b-2 border-transparent px-3 py-2 text-sm text-zinc-400 hover:text-zinc-100'
            }
          >
            {entry.label}
          </button>
        ))}
      </div>

      <div
        id="history-panel-extractions"
        role="tabpanel"
        aria-labelledby="history-tab-extractions"
        hidden={tab !== 'extractions'}
      >
        {extraction.isLoading && <Spinner label="Loading extraction history" />}
        {extraction.error && (
          <Alert>Could not load extraction history: {extraction.error.message}</Alert>
        )}
        {!extraction.isLoading && !extraction.error && (
          <HistoryTable
            label="Audio extraction history"
            testId="extraction-history-empty"
            columns={EXTRACTION_HISTORY_COLUMNS}
            isEmpty={extractionItems.length === 0}
            emptyTitle="No extractions yet"
            emptyHint="A donor file appears here once its extraction finishes or fails. Live candidates stay in the Donor Queue."
            hasMore={extraction.hasNextPage}
            loadingMore={extraction.isFetchingNextPage}
            onLoadMore={() => void extraction.fetchNextPage()}
          >
            {extractionItems.map((item) => (
              <ExtractionHistoryRow key={item.id} item={item} />
            ))}
          </HistoryTable>
        )}
      </div>

      <div
        id="history-panel-muxes"
        role="tabpanel"
        aria-labelledby="history-tab-muxes"
        hidden={tab !== 'muxes'}
      >
        <div
          role="group"
          aria-label="Mux source filter"
          className="mb-3 flex flex-wrap items-center gap-1"
        >
          {sourceFilters.map((entry) => {
            const selected = (source ?? 'all') === entry.key
            return (
              <button
                key={entry.key}
                type="button"
                aria-pressed={selected}
                onClick={() => selectSource(entry.key)}
                className={cn(
                  'rounded-full border px-3 py-1 text-xs font-medium transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-400',
                  selected
                    ? 'border-accent-500 bg-accent-500 text-ink-950'
                    : cn('hover:brightness-110', badgeTones[sourceTones[entry.key]]),
                )}
              >
                {entry.label}
              </button>
            )
          })}
        </div>
        {muxes.isLoading && <Spinner label="Loading mux history" />}
        {muxes.error && <Alert>Could not load mux history: {muxes.error.message}</Alert>}
        {!muxes.isLoading && !muxes.error && (
          <HistoryTable
            label="Media muxing history"
            testId="mux-history-empty"
            columns={MUX_HISTORY_COLUMNS}
            isEmpty={muxItems.length === 0}
            emptyTitle="No muxes yet"
            emptyHint="A sync job appears here once it completes, fails or is cancelled. Live jobs stay in the Mux Queue."
            hasMore={muxes.hasNextPage}
            loadingMore={muxes.isFetchingNextPage}
            onLoadMore={() => void muxes.fetchNextPage()}
          >
            {muxItems.map((item) => (
              <MuxHistoryRow key={item.id} item={item} />
            ))}
          </HistoryTable>
        )}
      </div>
    </div>
  )
}
