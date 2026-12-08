import { useState } from 'react'
import {
  ExtractionHistoryRow,
  HistoryTable,
  MuxHistoryRow,
} from '../components/history/HistoryTables'
import { Alert, PageHeader, Spinner } from '../components/ui'
import { useExtractionHistory, useMuxHistory } from '../lib/hooks'

type HistoryTab = 'extractions' | 'muxes'

const tabs: { key: HistoryTab; label: string }[] = [
  { key: 'extractions', label: 'Audio extraction' },
  { key: 'muxes', label: 'Media muxing' },
]

/**
 * History (#199): what Dubarr itself did, as a read-only ledger in two tabs.
 *
 * Audio extraction lists finished or failed donor files; Media muxing lists
 * terminal sync jobs. Renames and file moves are not Dubarr history — they live
 * in Radarr/Sonarr's own History, and #343 removed the base-URL link cards
 * that used to point there.
 *
 * Both tab queries stay mounted (the inactive panel is `hidden`) so switching
 * tabs keeps each keyset page instead of refetching it from the first page.
 */
export function HistoryPage() {
  const [tab, setTab] = useState<HistoryTab>('extractions')
  const extraction = useExtractionHistory()
  const muxes = useMuxHistory()

  const extractionItems = extraction.data?.pages.flatMap((page) => page.items) ?? []
  const muxItems = muxes.data?.pages.flatMap((page) => page.items) ?? []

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
            onClick={() => setTab(entry.key)}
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
            columns={['Donor file', 'Languages', 'Status', 'Finished']}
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
        {muxes.isLoading && <Spinner label="Loading mux history" />}
        {muxes.error && <Alert>Could not load mux history: {muxes.error.message}</Alert>}
        {!muxes.isLoading && !muxes.error && (
          <HistoryTable
            label="Media muxing history"
            testId="mux-history-empty"
            columns={['Target file', 'Language', 'Offset', 'Verdict', 'Status', 'Finished']}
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
