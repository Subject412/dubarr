import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { DonorsPage } from '../pages/Donors'
import { isMethod, jsonResponse, renderWithProviders } from '../test/helpers'

/** The language vocabulary these tests choose from. */
const LANGUAGE_VOCABULARY = {
  languages: [
    { code: 'en', iso3: 'eng', iso2b: 'eng', name: 'English' },
    { code: 'fr', iso3: 'fra', iso2b: 'fre', name: 'French' },
    { code: 'pl', iso3: 'pol', iso2b: 'pol', name: 'Polish' },
  ],
}

const SETTINGS = {
  settings: {
    'watch.options': {
      scan_interval_sec: 10,
      stability_check_interval_sec: 5,
      process_mode: 'manual',
    },
    'security.options': { allow_force_tag_override: false },
  },
}

const track = (overrides: Record<string, unknown> = {}) => ({
  stream_index: 1,
  language: '',
  language_raw: 'und',
  title: 'Surround',
  codec: 'eac3',
  channels: 6,
  channel_layout: '5.1',
  wanted: false,
  mux: false,
  reuse_vault_track_id: 0,
  target_has: false,
  vault_has: false,
  reason: 'untagged',
  ...overrides,
})

const candidate = (id: number, overrides: Record<string, unknown> = {}) => ({
  id,
  status: 'pending_approval',
  matched: true,
  state: 'nothing_wanted',
  state_reason: 'Nothing to take: the donor track has no language tag.',
  library_title: `Donor ${id}`,
  year: 2026,
  media_type: 'movie',
  season_number: null,
  episode_number: null,
  target_filename: `Donor ${id} (2026).mkv`,
  target_path: `/media/Movies/Donor ${id} (2026).mkv`,
  arr_instance_id: 1,
  arr_instance_name: 'Radarr',
  root_folder: '/media/Movies',
  parse_confidence: 'exact',
  matched_by: 'tmdb',
  parsed_title: `Donor ${id}`,
  parsed_year: 2026,
  target_languages: ['en'],
  target_languages_known: true,
  vault_languages: [],
  tracks: [track()],
  language_assignments: [],
  ...overrides,
})

const file = (candidateValue: ReturnType<typeof candidate>) => ({
  path: `/watch/${candidateValue.library_title}.mkv`,
  filename: `${candidateValue.library_title}.mkv`,
  file_size: 1024,
  modified_at: '2026-12-01T10:00:00Z',
  candidate: candidateValue,
})

const untaggedFile = file(candidate(21))
/**
 * The same row after the server recorded the bulk assignment: the persisted
 * code is explicit, so the listing merges it into the track as well.
 */
const persistedFile = file(
  candidate(21, {
    state: 'ready',
    state_reason: '1 of 1 donor track is wanted.',
    tracks: [
      track({
        language: 'pl',
        language_raw: 'pol',
        wanted: true,
        mux: true,
        reason: 'wanted_vault_only',
      }),
    ],
    language_assignments: [{ stream_index: 1, language: 'pl' }],
  }),
)
/**
 * The same row answered for `?assign=21:1:fr`: the server merges the request
 * into `language_assignments`, so the operator's own pick comes back looking
 * persisted even though the stored assignment is still Polish.
 */
const echoedFile = file(
  candidate(21, {
    state: 'ready',
    state_reason: '1 of 1 donor track is wanted.',
    tracks: [
      track({
        language: 'fr',
        language_raw: 'fre',
        wanted: true,
        mux: true,
        reason: 'wanted_vault_only',
      }),
    ],
    language_assignments: [{ stream_index: 1, language: 'fr' }],
  }),
)
/** A third untagged row, so the Track union is pinned across three donors. */
const untaggedSecondFile = file(candidate(22))
/** A track that already carries its tag: the plan must never write it. */
const taggedFile = file(
  candidate(7, {
    state: 'ready',
    state_reason: '1 of 1 donor track is wanted.',
    tracks: [
      track({
        language: 'en',
        language_raw: 'eng',
        wanted: true,
        mux: true,
        target_has: true,
        vault_has: true,
        reason: 'wanted_target_and_vault',
      }),
    ],
  }),
)

type PreviewAnswer = { body: unknown; status?: number }

/**
 * One mock for the bulk language dialog: the listing, the settings/language
 * reads and the preview/apply pair. A test supplies the server's per-row plan
 * and the apply refusal it wants to observe.
 */
function languageFetch(options: {
  files: unknown[]
  /** The listing served after a successful apply, so the new persisted value shows. */
  filesAfterApply?: unknown[]
  /** The listing served for a `?assign=` read, so the query echo is modelled. */
  filesAfterAssign?: unknown[]
  preview: (body: { ids: number[]; stream_index: number; language: string }) => PreviewAnswer
  apply?: (body: { plan_id: string; plan_hash: string; confirm: boolean }) => PreviewAnswer
}) {
  // A successful apply changes the row, exactly as the server recording the
  // assignment does; a stale-plan refusal does not.
  let applied = false
  return vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    if (url.includes('/api/watch/files') && isMethod(init, 'GET')) {
      // `?assign=` is answered with the same code merged into the row, the way
      // the server reports a request it has just been given.
      const items = url.includes('assign=')
        ? (options.filesAfterAssign ?? options.files)
        : applied && options.filesAfterApply
          ? options.filesAfterApply
          : options.files
      return jsonResponse({
        watch_dir: '/watch',
        configured: true,
        scan_error: '',
        policy_error: '',
        items,
      })
    }
    if (url.includes('/api/languages')) return jsonResponse(LANGUAGE_VOCABULARY)
    if (url.includes('/api/settings') && isMethod(init, 'GET')) return jsonResponse(SETTINGS)
    if (/\/api\/queue\/bulk\/language\/preview/.test(url)) {
      const body = JSON.parse(String(init?.body)) as {
        ids: number[]
        stream_index: number
        language: string
      }
      const answer = options.preview(body)
      return jsonResponse(answer.body, answer.status ?? 200)
    }
    if (/\/api\/queue\/bulk\/language\/apply/.test(url)) {
      const body = JSON.parse(String(init?.body)) as {
        plan_id: string
        plan_hash: string
        confirm: boolean
      }
      const answer = options.apply?.(body) ?? {
        body: { results: [{ id: 21, outcome: 'applied', status: 'pending_approval' }] },
      }
      if ((answer.status ?? 200) < 300) applied = true
      return jsonResponse(answer.body, answer.status ?? 200)
    }
    return jsonResponse({ error: 'unexpected' }, 404)
  })
}

function calls(fetchMock: ReturnType<typeof vi.fn>, fragment: string, method: string) {
  return fetchMock.mock.calls.filter(
    ([url, init]) =>
      String(url).includes(fragment) && isMethod(init as RequestInit | undefined, method),
  )
}

/** Opens the dialog over the whole listing and picks Polish for track 1. */
async function openPlan(
  user: ReturnType<typeof userEvent.setup>,
  fetchMock: ReturnType<typeof vi.fn>,
  firstId = 7,
) {
  await screen.findByTestId(`donor-item-${firstId}`)
  await user.click(screen.getByTestId('queue-select-all'))
  await user.click(screen.getByTestId('bulk-action-language'))
  await user.click(screen.getByRole('combobox', { name: 'Language for the bulk set' }))
  await user.click(await screen.findByRole('option', { name: 'Polish (pol)' }))
  await user.click(screen.getByRole('button', { name: 'Preview' }))
  await waitFor(() =>
    expect(calls(fetchMock, '/api/queue/bulk/language/preview', 'POST')).toHaveLength(1),
  )
}

describe('bulk language dialog', () => {
  it('previews track 1 as Polish and skips an already tagged row', async () => {
    const fetchMock = languageFetch({
      files: [taggedFile, untaggedFile, untaggedSecondFile],
      preview: (body) => ({
        body: {
          rows: [
            {
              id: 7,
              title: 'Donor 7',
              filename: taggedFile.filename,
              stream_index: body.stream_index,
              current_language: 'en',
              language: body.language,
              apply: false,
              code: 'already_tagged',
              detail: 'track 1 is already tagged en',
            },
            {
              id: 21,
              title: 'Donor 21',
              filename: untaggedFile.filename,
              stream_index: body.stream_index,
              current_language: '',
              language: body.language,
              apply: true,
            },
            {
              id: 22,
              title: 'Donor 22',
              filename: untaggedSecondFile.filename,
              stream_index: body.stream_index,
              current_language: '',
              language: body.language,
              apply: true,
            },
          ],
          apply: 2,
          skip: 1,
          plan_id: 'bl-preview',
          plan_hash: 'sha256:preview',
        },
      }),
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    await openPlan(user, fetchMock)

    // The Track control is the union of the selection's audio tracks: stream 1
    // is present on every selected row, so it is the default and says so.
    const trackSelect = screen.getByRole('combobox', { name: 'Track' })
    expect(trackSelect).toHaveValue('1')
    expect(
      within(trackSelect).getByRole('option', { name: 'Track 1 — 3 of 3 rows' }),
    ).toBeInTheDocument()

    expect(JSON.parse(String(calls(fetchMock, '/api/queue/bulk/language/preview', 'POST')[0][1]?.body))).toEqual({
      ids: [7, 21, 22],
      stream_index: 1,
      language: 'pl',
    })
    expect(screen.getByTestId('bulk-language-row-7')).toHaveTextContent(
      'Skipped — track 1 is already tagged en',
    )
    expect(screen.getByTestId('bulk-language-row-21')).toHaveTextContent('Will apply')
    expect(screen.getByTestId('bulk-language-row-22')).toHaveTextContent('Will apply')
    expect(screen.getByTestId('bulk-language-summary')).toHaveTextContent('2 will apply, 1 skipped')
  })

  it('applies the plan and reports per-row outcomes', async () => {
    const fetchMock = languageFetch({
      files: [untaggedFile],
      preview: (body) => ({
        body: {
          rows: [
            {
              id: 21,
              title: 'Donor 21',
              filename: untaggedFile.filename,
              stream_index: body.stream_index,
              current_language: '',
              language: body.language,
              apply: true,
            },
          ],
          apply: 1,
          skip: 0,
          plan_id: 'bl-apply',
          plan_hash: 'sha256:apply',
        },
      }),
      apply: () => ({
        body: { results: [{ id: 21, outcome: 'applied', status: 'pending_approval' }] },
      }),
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    await openPlan(user, fetchMock, 21)
    await user.click(screen.getByRole('button', { name: 'Apply plan' }))
    expect(
      screen.getByRole('heading', { name: 'Set track 1 to Polish on 1 donor?' }),
    ).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Set language' }))

    const applies = calls(fetchMock, '/api/queue/bulk/language/apply', 'POST')
    expect(applies).toHaveLength(1)
    expect(JSON.parse(String(applies[0][1]?.body))).toEqual({
      plan_id: 'bl-apply',
      plan_hash: 'sha256:apply',
      confirm: true,
    })
    await waitFor(() =>
      expect(screen.getByTestId('bulk-result-summary')).toHaveTextContent(
        'Set language: 1 applied, 0 skipped, 0 failed.',
      ),
    )
    // The dialog closes; the result panel keeps the outcome.
    expect(screen.queryByRole('heading', { name: 'Set a donor language' })).not.toBeInTheDocument()
  })

  it('a stale plan re-previews instead of writing', async () => {
    const fetchMock = languageFetch({
      files: [untaggedFile],
      preview: (body) => ({
        body: {
          rows: [
            {
              id: 21,
              title: 'Donor 21',
              filename: untaggedFile.filename,
              stream_index: body.stream_index,
              current_language: '',
              language: body.language,
              apply: true,
            },
          ],
          apply: 1,
          skip: 0,
          plan_id: 'bl-stale',
          plan_hash: 'sha256:stale',
        },
      }),
      apply: () => ({
        body: {
          error: 'the queue changed since the preview; preview again',
          code: 'stale_plan',
        },
        status: 409,
      }),
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    await openPlan(user, fetchMock, 21)
    await user.click(screen.getByRole('button', { name: 'Apply plan' }))
    await user.click(screen.getByRole('button', { name: 'Set language' }))

    await waitFor(() =>
      expect(calls(fetchMock, '/api/queue/bulk/language/preview', 'POST')).toHaveLength(2),
    )
    expect(
      screen.getByText(/the queue changed since the preview; preview again/),
    ).toBeInTheDocument()
    expect(screen.queryByTestId('bulk-result-panel')).not.toBeInTheDocument()
    expect(
      screen.queryByRole('heading', { name: /Set track 1 to Polish/ }),
    ).not.toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Set a donor language' })).toBeInTheDocument()
  })

  it('offers Clear only when a local pick differs from the persisted assignment', async () => {
    const fetchMock = languageFetch({
      files: [persistedFile],
      preview: () => ({ body: {} }),
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-21')
    const input = within(row).getByLabelText('Language for track 1')
    await waitFor(() => expect(input).toHaveValue('Polish (pol)'))

    // The value comes from the server's own assignment: Clear would change
    // nothing and the next approval would lose its confirmation.
    await user.click(input)
    expect(screen.queryByRole('option', { name: 'Any language' })).not.toBeInTheDocument()
    await user.keyboard('{Escape}')

    // A local override is clearable, and clearing returns to the persisted one.
    await user.click(input)
    await user.click(await screen.findByRole('option', { name: 'French (fra)' }))
    await waitFor(() => expect(input).toHaveValue('French (fra)'))
    await user.click(input)
    await user.click(await screen.findByRole('option', { name: 'Any language' }))
    await waitFor(() => expect(input).toHaveValue('Polish (pol)'))

    await user.click(within(row).getByRole('button', { name: 'Approve' }))
    await waitFor(() => {
      const [call] = calls(fetchMock, '/api/queue/21/approve', 'POST')
      expect(call).toBeTruthy()
      expect(JSON.parse(String(call?.[1]?.body))).toEqual({
        tracks: [{ stream_index: 1, lang_iso2: 'pl', language_confirmed: true }],
      })
    })
  })

  it('keeps Clear when the server echoes the local pick back as an assignment', async () => {
    const fetchMock = languageFetch({
      files: [persistedFile],
      filesAfterAssign: [echoedFile],
      preview: () => ({ body: {} }),
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-21')
    const input = within(row).getByLabelText('Language for track 1')
    await waitFor(() => expect(input).toHaveValue('Polish (pol)'))

    await user.click(input)
    await user.click(await screen.findByRole('option', { name: 'French (fra)' }))
    await waitFor(() => expect(input).toHaveValue('French (fra)'))
    // The debounced read answers with the same code in `language_assignments`
    // (#537): the local pick is still the only thing Clear can undo.
    await waitFor(() =>
      expect(calls(fetchMock, '/api/watch/files?assign=21:1:fr', 'GET')).toHaveLength(1),
    )
    const echoedInput = within(row).getByLabelText('Language for track 1')
    await waitFor(() => expect(echoedInput).toHaveValue('French (fra)'))
    await user.click(echoedInput)
    expect(await screen.findByRole('option', { name: 'Any language' })).toBeInTheDocument()
    await user.click(screen.getByRole('option', { name: 'Any language' }))

    // Clearing drops the request, so the next read serves the stored Polish.
    await waitFor(() =>
      expect(within(row).getByLabelText('Language for track 1')).toHaveValue('Polish (pol)'),
    )
  })

  it('lets a bulk apply replace an older local pick for the applied row', async () => {
    const fetchMock = languageFetch({
      files: [untaggedFile],
      filesAfterApply: [persistedFile],
      preview: (body) => ({
        body: {
          rows: [
            {
              id: 21,
              title: 'Donor 21',
              filename: untaggedFile.filename,
              stream_index: body.stream_index,
              current_language: '',
              language: body.language,
              apply: true,
            },
          ],
          apply: 1,
          skip: 0,
          plan_id: 'bl-local',
          plan_hash: 'sha256:local',
        },
      }),
      apply: () => ({
        body: { results: [{ id: 21, outcome: 'applied', status: 'pending_approval' }] },
      }),
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-21')
    const input = within(row).getByLabelText('Language for track 1')
    await user.click(input)
    await user.click(await screen.findByRole('option', { name: 'French (fra)' }))
    await waitFor(() => expect(input).toHaveValue('French (fra)'))

    await openPlan(user, fetchMock, 21)
    await user.click(screen.getByRole('button', { name: 'Apply plan' }))
    await user.click(screen.getByRole('button', { name: 'Set language' }))

    await waitFor(() =>
      expect(screen.getByTestId('bulk-result-summary')).toHaveTextContent(
        'Set language: 1 applied, 0 skipped, 0 failed.',
      ),
    )
    // The local French pick must not outlive the persisted Polish assignment.
    await waitFor(() =>
      expect(within(row).getByLabelText('Language for track 1')).toHaveValue('Polish (pol)'),
    )

    await user.click(within(row).getByRole('button', { name: 'Approve' }))
    await waitFor(() => {
      const [call] = calls(fetchMock, '/api/queue/21/approve', 'POST')
      expect(call).toBeTruthy()
      expect(JSON.parse(String(call?.[1]?.body))).toEqual({
        tracks: [{ stream_index: 1, lang_iso2: 'pl', language_confirmed: true }],
      })
    })
  })
})
