import { useState } from 'react'
import { ExtractionHistoryRow, HistoryTable, MuxHistoryRow } from './HistoryTables'
import { EXTRACTION_HISTORY_COLUMNS, MUX_HISTORY_COLUMNS } from './historyColumns'
import { Alert, Card, Spinner } from '../ui'
import { useExtractionHistory, useMuxHistory, type HistoryFilters } from '../../lib/hooks'

type HistoryTab = 'extractions' | 'muxes'

const tabs: { key: HistoryTab; label: string }[] = [
  { key: 'extractions', label: 'Audio extraction' },
  { key: 'muxes', label: 'Media muxing' },
]

/** A route id that can address a row; anything else never reaches the server. */
function addressesId(id: number | undefined): id is number {
  return id != null && Number.isInteger(id) && id > 0
}

/**
 * The per-file slice of History (#199), shown on a media detail page.
 *
 * The same two terminal ledgers as the History page — finished audio
 * extractions and finished media muxings — scoped to one Radarr cache row
 * (`library_cache_id`) or one Sonarr series (`series_id`), each with its own
 * keyset "Load more". Renames and file moves are not Dubarr history: the card
 * says so, and the product's own History is where they live (#343 removed the
 * detail page's "Open in Radarr/Sonarr" link).
 *
 * An id that cannot address a row renders nothing: the detail page's 404 card
 * is the whole answer, and an unfiltered read here would attach another file's
 * history. Exactly one id is passed; `libraryCacheId` wins if both are.
 */
export function PerFileHistory({
  libraryCacheId,
  seriesId,
}: {
  /** One Radarr cache row, i.e. the Radarr detail route's `:id`. */
  libraryCacheId?: number
  /** One Sonarr series id, i.e. the Sonarr detail route's `:id`. */
  seriesId?: number
}) {
  if (addressesId(libraryCacheId)) {
    return <PerFileHistoryBody kind="radarr" id={libraryCacheId} />
  }
  if (addressesId(seriesId)) {
    return <PerFileHistoryBody kind="sonarr" id={seriesId} />
  }
  return null
}

function PerFileHistoryBody({ kind, id }: { kind: 'radarr' | 'sonarr'; id: number }) {
  const [tab, setTab] = useState<HistoryTab>('extractions')
  const filters: HistoryFilters = kind === 'radarr' ? { libraryCacheId: id } : { seriesId: id }
  const extraction = useExtractionHistory(filters)
  const muxes = useMuxHistory(filters)
  const product = kind === 'radarr' ? 'Radarr' : 'Sonarr'

  const extractionItems = extraction.data?.pages.flatMap((page) => page.items) ?? []
  const muxItems = muxes.data?.pages.flatMap((page) => page.items) ?? []

  return (
    <Card
      title="History"
      description={`Renames and file moves are recorded in ${product}'s own History.`}
    >
      <div
        role="tablist"
        aria-label="Dubarr history views"
        className="flex gap-1 border-b border-ink-800"
      >
        {tabs.map((entry) => (
          <button
            key={entry.key}
            id={`per-file-history-tab-${entry.key}`}
            type="button"
            role="tab"
            aria-selected={tab === entry.key}
            aria-controls={`per-file-history-panel-${entry.key}`}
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
        id="per-file-history-panel-extractions"
        role="tabpanel"
        aria-labelledby="per-file-history-tab-extractions"
        hidden={tab !== 'extractions'}
        className="mt-3"
      >
        {extraction.isLoading && <Spinner label="Loading extraction history" />}
        {extraction.error && (
          <Alert>Could not load extraction history: {extraction.error.message}</Alert>
        )}
        {!extraction.isLoading && !extraction.error && (
          <HistoryTable
            label="Audio extraction history"
            testId="per-file-extraction-empty"
            columns={EXTRACTION_HISTORY_COLUMNS}
            isEmpty={extractionItems.length === 0}
            emptyTitle="No Dubarr history for this file yet"
            emptyHint="A donor file appears here once its extraction finishes or fails."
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
        id="per-file-history-panel-muxes"
        role="tabpanel"
        aria-labelledby="per-file-history-tab-muxes"
        hidden={tab !== 'muxes'}
        className="mt-3"
      >
        {muxes.isLoading && <Spinner label="Loading mux history" />}
        {muxes.error && <Alert>Could not load mux history: {muxes.error.message}</Alert>}
        {!muxes.isLoading && !muxes.error && (
          <HistoryTable
            label="Media muxing history"
            testId="per-file-mux-empty"
            columns={MUX_HISTORY_COLUMNS}
            isEmpty={muxItems.length === 0}
            emptyTitle="No Dubarr history for this file yet"
            emptyHint="A mux appears here once it completes, fails or is cancelled."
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
    </Card>
  )
}
