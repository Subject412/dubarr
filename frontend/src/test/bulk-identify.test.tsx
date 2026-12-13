import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { DonorsPage } from '../pages/Donors'
import { isMethod, jsonResponse, renderWithProviders } from '../test/helpers'

/** One donor track, so the row's own Approve logic stays out of the way. */
const track = {
  stream_index: 1,
  language: 'pl',
  language_raw: 'pol',
  title: 'Polski dubbing',
  codec: 'eac3',
  channels: 6,
  channel_layout: '5.1',
  wanted: true,
  mux: true,
  reuse_vault_track_id: 0,
  target_has: true,
  vault_has: false,
  reason: 'wanted_vault_only',
}

const readyCandidate = {
  id: 7,
  status: 'pending_approval',
  matched: true,
  state: 'ready',
  state_reason: '1 of 1 donor track is wanted.',
  library_title: 'Minions and Monsters',
  year: 2026,
  media_type: 'movie',
  season_number: null,
  episode_number: null,
  target_filename: 'Minions and Monsters (2026) [ArcA310].mkv',
  target_path: '/media/Movies/Minions and Monsters (2026) [ArcA310].mkv',
  arr_instance_id: 1,
  arr_instance_name: 'Radarr',
  root_folder: '/media/Movies',
  parse_confidence: 'exact',
  matched_by: 'tmdb',
  parsed_title: 'Minions and Monsters',
  parsed_year: 2026,
  target_languages: ['pl'],
  target_languages_known: true,
  vault_languages: [],
  tracks: [track],
}

const readyFile = {
  path: '/watch/Minions and Monsters 2026 1080p.mp4',
  filename: 'Minions and Monsters 2026 1080p.mp4',
  file_size: 1024,
  modified_at: '2026-11-29T10:11:12Z',
  candidate: readyCandidate,
}

/** An unmatched row arr can still be asked about: it is inside the match gate. */
const notIdentifiedFile = {
  path: '/watch/Unknown Release 2024.mkv',
  filename: 'Unknown Release 2024.mkv',
  file_size: 300,
  modified_at: '2026-11-29T10:15:00Z',
  candidate: {
    ...readyCandidate,
    id: 4,
    matched: false,
    state: 'not_identified',
    state_reason: 'arr has not proved a title; identify it or match it manually.',
    library_title: '',
    year: 0,
    target_filename: '',
    target_path: '',
    arr_instance_id: 0,
    arr_instance_name: '',
    root_folder: '',
    parse_confidence: '',
    matched_by: '',
    parsed_title: '',
    parsed_year: 0,
    target_languages: [],
    target_languages_known: false,
    tracks: [],
    arr_status: 'reachable',
  },
}

const needsMatchFile = {
  path: '/watch/psig-encanto.2021.multi.1080p.br.x264.mkv',
  filename: 'psig-encanto.2021.multi.1080p.br.x264.mkv',
  file_size: 400,
  modified_at: '2026-11-29T10:15:30Z',
  candidate: {
    ...readyCandidate,
    id: 9,
    matched: false,
    state: 'needs_match',
    state_reason: 'The filename could not be read as a title.',
    library_title: '',
    year: 0,
    media_type: 'episode',
    target_filename: '',
    target_path: '',
    tracks: [],
  },
}

/** A failed row has left `pending_approval`: the drawer must never look it up. */
const failedFile = {
  path: '/watch/Failed 2022.mkv',
  filename: 'Failed 2022.mkv',
  file_size: 100,
  modified_at: '2026-11-28T09:00:00Z',
  candidate: {
    ...readyCandidate,
    id: 14,
    status: 'failed',
    state: 'failed',
    state_reason: 'no donor tracks were recorded for this approval',
    tracks: [],
  },
}

const candidatesFor = (id: number) =>
  id === 4
    ? {
        parse: { parsed: true, title: 'Kraina Lodu', year: 2013, quality: '', confidence: 1 },
        candidates: [
          {
            library_cache_id: 21,
            title: 'Kraina Lodu',
            year: 2013,
            media_type: 'movie',
            external_item_id: 812,
            confidence: 1,
            matched_by: 'parse',
          },
        ],
      }
    : {
        parse: { parsed: true, title: 'Minions and Monsters', year: 2026, quality: '', confidence: 1 },
        candidates: [
          {
            library_cache_id: 42,
            title: 'Minions & Monsters',
            year: 2026,
            media_type: 'movie',
            external_item_id: 912,
            confidence: 1,
            matched_by: 'parse_id',
          },
        ],
      }

const LANGUAGE_VOCABULARY = {
  languages: [
    { code: 'en', iso3: 'eng', iso2b: 'eng', name: 'English' },
    { code: 'pl', iso3: 'pol', iso2b: 'pol', name: 'Polish' },
  ],
}

const SETTINGS = {
  settings: {
    'watch.options': { scan_interval_sec: 10, stability_check_interval_sec: 5, process_mode: 'manual' },
    'security.options': { allow_force_tag_override: false },
  },
}

type IdentifyAnswer = { body: unknown; status?: number }

/**
 * One mock for the drawer's page: the listing, the settings/languages reads, a
 * per-id identify answer (a function can vary it across calls) and the match
 * route. `hold` leaves a request pending until its signal aborts, which is how
 * a close-in-flight test observes the AbortController.
 */
function identifyFetch(options: {
  files: unknown[]
  identify: (id: number, call: number) => IdentifyAnswer | 'hold'
}) {
  const identifyCalls = new Map<number, number>()
  const signals: AbortSignal[] = []

  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    if (url.includes('/api/watch/files') && isMethod(init, 'GET')) {
      return jsonResponse({
        watch_dir: '/watch',
        configured: true,
        scan_error: '',
        policy_error: '',
        items: options.files,
      })
    }
    if (url.includes('/api/languages')) return jsonResponse(LANGUAGE_VOCABULARY)
    if (url.includes('/api/settings') && isMethod(init, 'GET')) return jsonResponse(SETTINGS)
    const identify = /\/api\/queue\/(\d+)\/identify/.exec(url)
    if (identify && isMethod(init, 'POST')) {
      const id = Number(identify[1])
      const signal = init?.signal
      if (signal) signals.push(signal)
      const call = (identifyCalls.get(id) ?? 0) + 1
      identifyCalls.set(id, call)
      const answer = options.identify(id, call)
      if (answer === 'hold') {
        return new Promise<Response>((_resolve, reject) => {
          signal?.addEventListener('abort', () =>
            reject(new DOMException('Aborted', 'AbortError')),
          )
        })
      }
      return jsonResponse(answer.body, answer.status ?? 200)
    }
    if (/\/api\/queue\/\d+\/match/.test(url) && isMethod(init, 'POST')) {
      return jsonResponse({ state: 'ready', state_reason: '1 of 1 donor track is wanted.' })
    }
    return jsonResponse({ error: 'unexpected' }, 404)
  })

  return { fetchMock, signals }
}

function calls(fetchMock: ReturnType<typeof vi.fn>, fragment: string, method: string) {
  return fetchMock.mock.calls.filter(
    ([url, init]) => String(url).includes(fragment) && isMethod(init as RequestInit | undefined, method),
  )
}

async function openIdentifyDrawer(user: ReturnType<typeof userEvent.setup>) {
  await screen.findByTestId('queue-select-all')
  await user.click(screen.getByTestId('queue-select-all'))
  await user.click(screen.getByTestId('bulk-action-identify'))
  return screen.findByRole('heading', { name: 'Identify donors' })
}

describe('bulk Identify', () => {
  it('looks up each selected row, skips the rest and never matches on its own', async () => {
    const { fetchMock } = identifyFetch({
      files: [readyFile, notIdentifiedFile, failedFile],
      identify: (id) => ({ body: candidatesFor(id) }),
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })


    await screen.findByTestId('donor-item-7')
    await openIdentifyDrawer(user)
    // Two of the three selected rows are inside the match gate.
    expect(screen.getByTestId('bulk-action-identify')).toHaveTextContent(
      'Identify 2 filtered rows',
    )

    // One POST per eligible row, and the failed row is not requested at all.
    await waitFor(() => {
      expect(calls(fetchMock, '/api/queue/7/identify', 'POST')).toHaveLength(1)
      expect(calls(fetchMock, '/api/queue/4/identify', 'POST')).toHaveLength(1)
    })
    expect(calls(fetchMock, '/api/queue/14/identify', 'POST')).toHaveLength(0)

    // Lookup alone writes nothing: no /match before an operator pick.
    expect(fetchMock.mock.calls.filter(([url]) => String(url).includes('/match'))).toHaveLength(0)

    const readyRow = screen.getByTestId('bulk-identify-row-7')
    const unmatchedRow = screen.getByTestId('bulk-identify-row-4')
    expect(await within(readyRow).findByRole('button', { name: /Minions & Monsters \(2026\)/ })).toBeInTheDocument()
    expect(await within(unmatchedRow).findByRole('button', { name: /Kraina Lodu \(2013\)/ })).toBeInTheDocument()

    const skippedRow = screen.getByTestId('bulk-identify-row-14')
    expect(within(skippedRow).getByText('This row is not waiting for a match.')).toBeInTheDocument()
  })

  it('reports a failure on that row only and retries it independently', async () => {
    const { fetchMock } = identifyFetch({
      files: [readyFile, notIdentifiedFile],
      identify: (id, call) => {
        if (id === 4 && call === 1) {
          return { body: { error: 'arr could not be reached' }, status: 500 }
        }
        return { body: candidatesFor(id) }
      },
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    await screen.findByTestId('donor-item-7')
    await openIdentifyDrawer(user)

    const failedRow = screen.getByTestId('bulk-identify-row-4')
    expect(await within(failedRow).findByText(/Identify failed: arr could not be reached/)).
      toBeInTheDocument()
    // The other row still rendered its candidates.
    expect(
      await within(screen.getByTestId('bulk-identify-row-7')).findByRole('button', { name: /Minions & Monsters \(2026\)/ }),
    ).toBeInTheDocument()

    await user.click(within(failedRow).getByRole('button', { name: 'Retry' }))

    expect(
      await within(failedRow).findByRole('button', { name: /Kraina Lodu \(2013\)/ }),
    ).toBeInTheDocument()
    expect(calls(fetchMock, '/api/queue/4/identify', 'POST')).toHaveLength(2)
    // The retry never re-runs the healthy row.
    expect(calls(fetchMock, '/api/queue/7/identify', 'POST')).toHaveLength(1)
  })

  it('ambiguous kind offers the kind buttons for that row', async () => {
    const { fetchMock } = identifyFetch({
      files: [notIdentifiedFile],
      identify: () => ({
        body: {
          error: 'Two arr libraries are configured; choose one.',
          code: 'ambiguous_kind',
          kinds: ['radarr', 'sonarr'],
        },
        status: 409,
      }),
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    await screen.findByTestId('donor-item-4')
    await openIdentifyDrawer(user)

    const row = screen.getByTestId('bulk-identify-row-4')
    expect(await within(row).findByTestId('identify-ambiguous')).toBeInTheDocument()
    expect(within(row).getByRole('button', { name: 'Radarr' })).toBeInTheDocument()
    expect(within(row).getByRole('button', { name: 'Sonarr' })).toBeInTheDocument()
  })

  it('picking a candidate matches that row only', async () => {
    const { fetchMock } = identifyFetch({
      files: [readyFile, notIdentifiedFile],
      identify: (id) => ({ body: candidatesFor(id) }),
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    await screen.findByTestId('donor-item-7')
    await openIdentifyDrawer(user)

    const unmatchedRow = screen.getByTestId('bulk-identify-row-4')
    await user.click(await within(unmatchedRow).findByRole('button', { name: /Kraina Lodu/ }))

    await waitFor(() =>
      expect(within(unmatchedRow).getByTestId('bulk-identify-matched-4')).toHaveTextContent(
        'Match set — Kraina Lodu',
      ),
    )
    const matches = calls(fetchMock, '/api/queue/4/match', 'POST')
    expect(matches).toHaveLength(1)
    expect(JSON.parse(String((matches[0][1] as RequestInit | undefined)?.body))).toEqual({
      library_cache_id: 21,
      confidence: 1,
    })
    // The other row was never picked for.
    expect(calls(fetchMock, '/api/queue/7/match', 'POST')).toHaveLength(0)
  })

  it('closing the drawer aborts the lookups still in flight', async () => {
    const { fetchMock, signals } = identifyFetch({
      files: [readyFile, notIdentifiedFile, needsMatchFile],
      identify: () => 'hold',
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    await screen.findByTestId('donor-item-7')
    await openIdentifyDrawer(user)

    // Concurrency 2: two lookups are open and the third is still queued.
    await waitFor(() => expect(signals).toHaveLength(2))

    await user.click(screen.getByRole('button', { name: 'Close' }))

    await waitFor(() => {
      expect(signals.every((signal) => signal.aborted)).toBe(true)
    })
    expect(calls(fetchMock, '/api/queue/9/identify', 'POST')).toHaveLength(0)
    expect(screen.queryByRole('heading', { name: 'Identify donors' })).not.toBeInTheDocument()
  })
})
