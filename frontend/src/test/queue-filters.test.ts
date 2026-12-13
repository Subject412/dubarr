import { describe, expect, it } from 'vitest'
import {
  DONOR_FILTER_KEYS,
  MUX_FILTER_KEYS,
  type DonorFilterFile,
  type MuxFilterItem,
  type QueueFilters,
  donorFilterRow,
  matchesQueueFilters,
  muxFilterRow,
  parseQueueFilters,
  parseQueueSort,
  queueFilterChips,
  sortQueueItems,
  withQueueFilter,
  withQueueSort,
  withoutQueueFilters,
} from '../lib/queue-filters'

type DonorCandidate = NonNullable<DonorFilterFile['candidate']>

/** One matched/unmatched donor row; overrides keep each test about its field. */
function candidate(overrides: Partial<DonorCandidate> = {}): DonorCandidate {
  return {
    matched: true,
    media_type: 'movie',
    library_title: '',
    parsed_title: '',
    state: 'ready',
    arr_instance_id: 1,
    root_folder: '/media/Movies',
    season_number: null,
    episode_number: null,
    tracks: [{ language: 'pl' }],
    ...overrides,
  }
}

function donor(filename: string, overrides: Partial<DonorCandidate> = {}): DonorFilterFile {
  return { filename, candidate: candidate(overrides) }
}

function mux(overrides: Partial<MuxFilterItem> = {}): MuxFilterItem {
  return {
    media_title: 'Smurfs',
    media_type: 'movie',
    state: 'ready_for_review',
    language: 'pl',
    donor_filename: '',
    arr_instance_id: 1,
    root_folder: '/media/Movies',
    ...overrides,
  }
}

function donorMatches(filters: QueueFilters, ...files: DonorFilterFile[]): string[] {
  return files
    .filter((file) => matchesQueueFilters(donorFilterRow(file), filters))
    .map((file) => file.filename)
}

function muxMatches(filters: QueueFilters, ...items: MuxFilterItem[]): string[] {
  return items
    .filter((item) => matchesQueueFilters(muxFilterRow(item), filters))
    .map((item) => item.media_title + '|' + item.donor_filename)
}

describe('queue filters', () => {
  it('composes media and title filters and keeps unmatched rows reachable', () => {
    const movie = donor('Shrek 2001.mkv', {
      media_type: 'movie',
      library_title: 'Shrek',
    })
    const series = donor('Gumisie S01E01.avi', {
      media_type: 'episode',
      library_title: 'Gumisie',
    })
    const unmatched = donor('Gumisie unknown.avi', {
      matched: false,
      media_type: 'movie',
      parsed_title: 'Gumisie',
      arr_instance_id: 0,
      root_folder: '',
    })

    expect(donorMatches({ media: 'series', title: 'gumisie' }, movie, series, unmatched)).toEqual([
      'Gumisie S01E01.avi',
    ])
    // The parked row is not lost: its own explicit bucket is the way to it,
    // and an unmatched row never answers the series filter.
    expect(donorMatches({ media: 'unmatched' }, movie, series, unmatched)).toEqual([
      'Gumisie unknown.avi',
    ])
    expect(donorMatches({ media: 'series' }, unmatched)).toEqual([])
    // AND across dimensions regardless of the order they were added.
    expect(donorMatches({ title: 'shrek', arr: '2' }, movie, series)).toEqual([])
    expect(donorMatches({ title: 'shrek', root: '/media/Movies' }, movie, series)).toEqual([
      'Shrek 2001.mkv',
    ])
  })

  it('serialises and restores filter params', () => {
    let params = withQueueSort(new URLSearchParams(), 'title')
    params = withQueueFilter(params, 'media', 'series')
    params = withQueueFilter(params, 'title', '  Gumisie ')

    expect(params.get('media')).toBe('series')
    // The URL keeps the field's text verbatim, spaces included: the controlled
    // input is rendered from this state, so trimming would reset it.
    expect(params.get('title')).toBe('  Gumisie ')
    expect(parseQueueFilters(params, DONOR_FILTER_KEYS)).toEqual({
      media: 'series',
      title: '  Gumisie ',
    })
    expect(parseQueueSort(params.get('sort'))).toBe('title')
    // The mux page's own dimension set does not invent a `title` it never wrote.
    expect(parseQueueFilters(params, MUX_FILTER_KEYS)).toEqual({ media: 'series' })

    // Clear all removes only the filter keys; the sort survives.
    const cleared = withoutQueueFilters(params, DONOR_FILTER_KEYS)
    expect(cleared.get('media')).toBeNull()
    expect(cleared.get('title')).toBeNull()
    expect(cleared.get('sort')).toBe('title')
    // An empty value is the same as removing the key.
    expect(withQueueFilter(params, 'media', '').get('media')).toBeNull()
    expect(parseQueueSort('nonsense')).toBe('')
  })

  it('keeps typed spaces in the URL and treats a blank value as no filter', () => {
    // A two-word value survives a round trip, trailing space included, so the
    // field never sees React reset it to the trimmed text.
    const params = withQueueFilter(new URLSearchParams(), 'title', 'The Office ')
    expect(params.get('title')).toBe('The Office ')
    expect(parseQueueFilters(params, DONOR_FILTER_KEYS)).toEqual({ title: 'The Office ' })

    const row = donorFilterRow(donor('office.mkv', { library_title: 'The Office' }))
    expect(matchesQueueFilters(row, { title: 'The Office ' })).toBe(true)
    expect(matchesQueueFilters(row, { title: 'The Office' })).toBe(true)
    // Whitespace only is not a filter: the predicate matches everything and no
    // chip is drawn for it.
    expect(matchesQueueFilters(row, { title: '   ' })).toBe(true)
    expect(queueFilterChips({ title: '   ' }, DONOR_FILTER_KEYS)).toEqual([])
    expect(queueFilterChips({ title: 'The Office ' }, DONOR_FILTER_KEYS)[0].display).toBe(
      'The Office',
    )
  })

  it('sorts titles with missing seasons last', () => {
    const rows = [
      donor('b.mkv', { media_type: 'episode', library_title: 'B', season_number: 2, episode_number: 1 }),
      donor('no-season.mkv', { media_type: 'episode', library_title: 'No Season' }),
      donor('a.mkv', { media_type: 'episode', library_title: 'A', season_number: 1, episode_number: 2 }),
    ]
    const stateOrder = ['ready', 'failed']
    const bySeason = sortQueueItems(rows, 'season', stateOrder, (file) => ({
      title: file.candidate?.library_title ?? '',
      season: file.candidate?.season_number ?? null,
      episode: file.candidate?.episode_number ?? null,
      state: file.candidate?.state ?? '',
    }))
    expect(bySeason.map((file) => file.filename)).toEqual(['a.mkv', 'b.mkv', 'no-season.mkv'])

    const byTitle = sortQueueItems(
      [...rows].reverse(),
      'title',
      stateOrder,
      (file) => ({ title: file.candidate?.library_title ?? '', state: file.candidate?.state ?? '' }),
    )
    expect(byTitle.map((file) => file.filename)).toEqual(['a.mkv', 'b.mkv', 'no-season.mkv'])

    // No sort keeps the server's order.
    expect(
      sortQueueItems(rows, '', stateOrder, () => ({ title: '', state: '' })).map(
        (file) => file.filename,
      ),
    ).toEqual(['b.mkv', 'no-season.mkv', 'a.mkv'])
  })

  it('keeps the two mux title fields independent', () => {
    const dubbed = mux({ media_title: 'Smurfs', donor_filename: 'Smurfs.PLDUB.avi' })
    const studio = mux({ media_title: 'Smurfs', donor_filename: '' })
    const other = mux({ media_title: 'The Office', donor_filename: 'The.Office.PLDUB.mkv' })

    expect(muxMatches({ target: 'smurfs' }, dubbed, studio, other)).toEqual([
      'Smurfs|Smurfs.PLDUB.avi',
      'Smurfs|',
    ])
    // A non-empty donor filter deliberately excludes a Studio job.
    expect(muxMatches({ donor: 'pldub' }, dubbed, studio, other)).toEqual([
      'Smurfs|Smurfs.PLDUB.avi',
      'The Office|The.Office.PLDUB.mkv',
    ])
    expect(muxMatches({ target: 'smurfs', donor: 'pldub' }, dubbed, studio, other)).toEqual([
      'Smurfs|Smurfs.PLDUB.avi',
    ])
    // The mux media dimension reads the vault vocabulary, and `none` reaches a
    // row with no arr match.
    expect(muxMatches({ media: 'series' }, mux({ media_type: 'series' }), studio)).toHaveLength(1)
    expect(muxMatches({ arr: 'none' }, mux({ arr_instance_id: 0 }), studio)).toEqual(['Smurfs|'])
    expect(muxMatches({ lang: 'untagged' }, mux({ language: '' }), studio)).toEqual(['Smurfs|'])
  })

  it('describes every active filter as a removable chip', () => {
    const filters: QueueFilters = {
      media: 'unmatched',
      root: '/media/tv',
      lang: 'pl',
    }
    const chips = queueFilterChips(filters, DONOR_FILTER_KEYS, {
      media: () => 'Unmatched / no arr target',
      root: (value) => (value === 'none' ? 'No root folder' : value),
      lang: () => 'Polish',
    })
    expect(chips.map((chip) => `${chip.label}: ${chip.display}`)).toEqual([
      'Media: Unmatched / no arr target',
      'Root folder: /media/tv',
      'Language: Polish',
    ])
    // The root path is truncated in the chip but kept whole in its title.
    expect(chips[1].title).toBe('/media/tv')
  })
})
