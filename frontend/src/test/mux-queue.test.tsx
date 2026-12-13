import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import App from '../App'
import type { MuxQueueItem, PreviewManifest } from '../lib/api'
import { MuxQueuePage } from '../pages/MuxQueue'
import { isMethod, jsonResponse, renderWithProviders } from '../test/helpers'

/** One queue row; overrides keep each fixture about the field it pins. */
function queueItem(overrides: Partial<MuxQueueItem> = {}): MuxQueueItem {
  return {
    id: 7,
    state: 'ready_for_review',
    media_title: 'Minions and Monsters',
    media_year: 2026,
    media_type: 'movie',
    target_filename: 'Minions and Monsters (2026) [ArcA310].mkv',
    target_path: '/media/Movies/Minions and Monsters (2026) [ArcA310].mkv',
    donor_filename: '',
    arr_instance_id: 0,
    arr_instance_name: '',
    root_folder: '',
    language: 'pl',
    language_name: 'Polish',
    calculated_offset_ms: 120,
    verdict: 'ok',
    precision_ms: 10,
    state_reason: 'Analysis is ready; start the mux when you want it.',
    can_start: true,
    can_dismiss: false,
    can_hint: false,
    can_cancel: false,
    anchor_film_time_ms: 0,
    hint_count: 0,
    requested: false,
    manual: false,
    ...overrides,
  }
}

const readyItem = queueItem()
const muxingEpisode = queueItem({
  id: 8,
  state: 'muxing',
  media_title: 'The Office',
  media_year: 2005,
  media_type: 'series',
  season_number: 1,
  episode_number: 2,
  calculated_offset_ms: -1250,
  verdict: 'drifting',
  precision_ms: 0.5,
  state_reason: 'Muxing into the target.',
  can_start: false,
})
const failedItem = queueItem({
  id: 9,
  state: 'failed',
  calculated_offset_ms: 0,
  verdict: '',
  precision_ms: 0,
  state_reason: 'mkvmerge: boom',
  error_message: 'mkvmerge: boom',
  can_start: false,
  can_dismiss: true,
})
const heldItem = queueItem({
  id: 10,
  state: 'held',
  calculated_offset_ms: 0,
  verdict: '',
  precision_ms: 0,
  state_reason:
    'Waiting for tags — the job starts by itself once the target carries the required filename tags.',
  can_start: false,
  can_cancel: true,
})
/** A queued row in Automatic: the worker claims it without a click. */
const queuedItem = queueItem({
  id: 11,
  state: 'queued',
  calculated_offset_ms: 0,
  verdict: '',
  precision_ms: 0,
  state_reason: 'Waiting to be analysed.',
  can_start: false,
  can_cancel: true,
})
/** A queued row in Manual (#311): it waits for Start analysis. */
const manualQueuedItem = queueItem({
  id: 14,
  state: 'queued',
  calculated_offset_ms: 0,
  verdict: '',
  precision_ms: 0,
  state_reason: 'Not started. Start the sync when you are ready.',
  can_start: true,
  can_cancel: true,
  manual: true,
})
/**
 * A manual (Studio) row whose analysis is ready (#341): the mux is the Studio's
 * Publish, so the queue offers no Start and points at the Studio instead.
 */
const manualReadyItem = queueItem({
  id: 15,
  state: 'ready_for_review',
  manual: true,
  can_start: false,
  state_reason: 'Analysis is ready. Publish it from the Studio when you want it.',
})
const analyzingItem = queueItem({
  id: 12,
  state: 'analyzing',
  calculated_offset_ms: 0,
  verdict: '',
  precision_ms: 0,
  state_reason: 'Analysing the track.',
  can_start: false,
})

/** A low-confidence job parked for a human hint (#253). */
const reviewItem = queueItem({
  id: 13,
  state: 'needs_review',
  calculated_offset_ms: 1200,
  verdict: 'unreliable',
  precision_ms: 10,
  state_reason:
    'The engine is not confident. Align the donor by ear and submit a hint.',
  can_start: false,
  can_hint: true,
  can_cancel: true,
  anchor_film_time_ms: 1_842_000,
  hint_count: 2,
  preview_state: 'ready',
})

/**
 * A review row the server says cannot move to cancelled. The flag is the gate:
 * without it the row offers neither Dismiss nor Cancel.
 */
const reviewUncancellableItem = queueItem({
  id: 33,
  state: 'needs_review',
  calculated_offset_ms: 1200,
  verdict: 'unreliable',
  precision_ms: 10,
  state_reason:
    'The engine is not confident. Align the donor by ear and submit a hint.',
  can_start: false,
  can_hint: true,
  can_cancel: false,
})

/** A range miss parks like any other unsure verdict (#334). */
const outOfRangeItem = queueItem({
  id: 32,
  state: 'needs_review',
  calculated_offset_ms: 5000,
  verdict: 'out_of_range',
  precision_ms: 0,
  state_reason:
    'The engine is not confident. Align the donor by ear and submit a hint.',
  can_start: false,
  can_hint: true,
  can_cancel: true,
})

/** One scene's manifest, enough for the bench to mount its media elements. */
const previewManifest: PreviewManifest = {
  schema_version: 1,
  job_id: 13,
  scene: 0,
  window_start_ms: 1_842_000,
  window_len_ms: 360_000,
  film_duration_ms: 5_400_000,
  scenes: [],
  video: { url: '/api/sync/jobs/13/preview/0/video.mp4' },
  target_tracks: [
    {
      stream_index: 1,
      language: 'pl',
      url: '/api/sync/jobs/13/preview/0/target-1.m4a',
      offset_ms: 0,
    },
  ],
  donor_tracks: [
    {
      track_id: 501,
      language: 'pl',
      url: '/api/sync/jobs/13/preview/0/donor-501.m4a',
      len_ms: 740_000,
    },
  ],
  donor_lead_ms: 190_000,
  donor_len_ms: 740_000,
  engine_offset_ms: 1200,
  checkpoints: [],
}

const emptySettings = { settings: { 'mux.options': { output_mode: 'replace' } } }

type HintRequestBody = { film_time_ms: number; donor_shift_ms: number }

type MuxFetchOptions = {
  items?: MuxQueueItem[]
  settings?: Record<string, unknown>
  /** How a start or dismiss changes the listing the next GET serves. */
  onMutation?: (url: string, items: MuxQueueItem[]) => MuxQueueItem[]
  /** The hint answer: a status and body, so a 409 can be pinned. */
  onHint?: (body: HintRequestBody) => { status?: number; body: unknown }
  /** The cancel answer; a 409 is how a competing tab's move surfaces here. */
  onCancel?: () => { status?: number; body: unknown }
  /**
   * The bulk answer; the function sees the path and ids so a test can pin
   * per-row outcomes. Absent, every id is applied.
   */
  onBulk?: (path: string, ids: number[]) => { status?: number; body: unknown }
  /** The preview answer; absent means the bench route was not reached. */
  onPreview?: () => { status?: number; body: unknown }
  /** Rejects the queue read, so the page never learns the waiting rows. */
  queueFails?: boolean
  /** Rewrites the listing before each read, so a test can sequence states. */
  onQueueRead?: (items: MuxQueueItem[]) => MuxQueueItem[]
  /** Holds the start-gate write until releaseGate(), to pin the busy guard. */
  holdGate?: boolean
}

/**
 * One fetch mock for the page: the queue read, the settings the switch reads,
 * and every write. `calls` records the write requests in order, `postBodies`
 * their JSON bodies, and `queueReads` how often the listing was fetched.
 */
function muxFetch(options: MuxFetchOptions = {}) {
  let items = options.items ?? []
  const calls: string[] = []
  const putBodies: Record<string, unknown>[] = []
  const postBodies: Array<{ url: string; body: unknown }> = []
  let queueReads = 0
  let previewReads = 0
  let releaseGate: (() => void) | undefined
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    if (url.includes('/api/sync/queue') && isMethod(init, 'GET')) {
      if (options.queueFails) return jsonResponse({ error: 'queue unavailable' }, 500)
      queueReads += 1
      if (options.onQueueRead) items = options.onQueueRead(items)
      return jsonResponse({ items })
    }
    // The switch-time start-gate stamp is checked before the generic job POST:
    // it is a queue route, not a per-job one.
    if (url.includes('/api/sync/queue/start-gate') && isMethod(init, 'POST')) {
      const body = init?.body ? JSON.parse(String(init.body)) : {}
      calls.push(`POST ${url}`)
      postBodies.push({ url, body })
      const response = { gated: (body as { gated?: boolean }).gated, updated: 0 }
      if (options.holdGate) {
        return new Promise<Response>((resolve) => {
          releaseGate = () => resolve(jsonResponse(response))
        })
      }
      return jsonResponse(response)
    }
    if (url.includes('/preview') && isMethod(init, 'GET')) {
      previewReads += 1
      const answer = options.onPreview?.() ?? { status: 404, body: { error: 'not found' } }
      return jsonResponse(answer.body, answer.status)
    }
    if (url.includes('/api/settings') && isMethod(init, 'GET')) {
      return jsonResponse(options.settings ?? emptySettings)
    }
    if (url.includes('/api/settings') && isMethod(init, 'PUT')) {
      const body = JSON.parse(String(init?.body)) as {
        settings: Record<string, unknown>
      }
      putBodies.push(body.settings)
      calls.push(`PUT ${url}`)
      return jsonResponse({ settings: body.settings })
    }
    if (url.includes('/api/sync/jobs/bulk/') && isMethod(init, 'POST')) {
      calls.push(`POST ${url}`)
      const body = init?.body ? (JSON.parse(String(init.body)) as { ids: number[] }) : { ids: [] }
      postBodies.push({ url, body })
      if (options.onBulk) {
        const answer = options.onBulk(new URL(url, 'http://localhost').pathname, body.ids)
        return jsonResponse(answer.body, answer.status ?? 200)
      }
      return jsonResponse({
        results: body.ids.map((id) => ({ id, outcome: 'applied' })),
      })
    }
    if (url.includes('/api/sync/jobs/') && isMethod(init, 'POST')) {
      calls.push(`POST ${url}`)
      const body = init?.body ? JSON.parse(String(init.body)) : undefined
      postBodies.push({ url, body })
      if (options.onMutation) items = options.onMutation(url, items)
      if (url.endsWith('/hint') && options.onHint) {
        const answer = options.onHint(body as HintRequestBody)
        return jsonResponse(answer.body, answer.status)
      }
      if (url.endsWith('/cancel') && options.onCancel) {
        const answer = options.onCancel()
        return jsonResponse(answer.body, answer.status)
      }
      return jsonResponse({ id: 0, ok: true })
    }
    return jsonResponse({ error: 'not found' }, 404)
  })
  return {
    fetchMock,
    calls,
    putBodies,
    postBodies,
    queueReads: () => queueReads,
    previewReads: () => previewReads,
    releaseGate: () => releaseGate?.(),
  }
}

/** The full shell's probes plus the two pages a route test can land on. */
function appFetch() {
  return vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    if (url.includes('/api/auth/status')) {
      return jsonResponse({ initialized: true, authenticated: true, keyring_available: true })
    }
    if (url.includes('/api/auth/me')) {
      return jsonResponse({ id: 1, username: 'admin', is_admin: true })
    }
    if (url.includes('/api/sync/queue') && isMethod(init, 'GET')) {
      return jsonResponse({ items: [] })
    }
    if (url.includes('/api/sync/jobs') && isMethod(init, 'GET')) {
      return jsonResponse({ items: [] })
    }
    if (url.includes('/api/settings') && isMethod(init, 'GET')) {
      return jsonResponse(emptySettings)
    }
    if (url.includes('/api/vault') && isMethod(init, 'GET')) {
      return jsonResponse({
        items: [],
        needs_organise: 0,
        no_arr_target: 0,
        outside_media_roots: 0,
      })
    }
    return jsonResponse({ error: 'not found' }, 404)
  })
}

describe('Mux Queue navigation and routes', () => {
  it('puts Mux Queue directly after Donor Queue, renders it at /mux and keeps /sync the Studio', async () => {
    vi.stubGlobal('fetch', appFetch())
    const mux = renderWithProviders(<App />, { route: '/mux' })

    expect(await screen.findByRole('heading', { name: 'Mux Queue' })).toBeInTheDocument()
    const aside = screen.getByRole('complementary')
    const links = within(aside).getAllByRole('link')
    const labels = links.map((link) => link.textContent ?? '')
    const donor = labels.findIndex((label) => label.includes('Donor Queue'))
    expect(donor).toBeGreaterThanOrEqual(0)
    expect(labels[donor + 1]).toContain('Mux Queue')
    expect(within(aside).getByRole('link', { name: /Mux Queue/ })).toHaveAttribute(
      'href',
      '/mux',
    )

    mux.unmount()
    renderWithProviders(<App />, { route: '/sync' })
    expect(await screen.findByRole('heading', { name: 'Sync Studio' })).toBeInTheDocument()
  })
})

describe('Mux Queue frame', () => {
  it('renders the title, description and waiting count as the header status', async () => {
    const { fetchMock } = muxFetch({ items: [readyItem, muxingEpisode] })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const heading = await screen.findByRole('heading', { name: 'Mux Queue' })
    expect(
      screen.getByText(/Every sync job that has not finished, plus any failed job/),
    ).toBeInTheDocument()
    const status = await screen.findByText('2 waiting')
    expect(status).toHaveAttribute('data-tone', 'accent')
    // The count belongs to the title cluster, not the right-hand actions.
    expect(heading.parentElement).toContainElement(status)
  })

  it('renders a neutral count when nothing is waiting', async () => {
    const { fetchMock } = muxFetch({ items: [] })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    await screen.findByTestId('mux-empty')
    expect(screen.getByText('0 waiting')).toHaveAttribute('data-tone', 'neutral')
  })

  it('puts the Auto-mux switch and Refresh in the header actions, with one Refresh', async () => {
    const { fetchMock } = muxFetch({ items: [readyItem] })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    await screen.findByTestId('mux-row-7')
    const mode = screen.getByRole('group', { name: 'Auto-mux' })
    const refresh = screen.getByRole('button', { name: 'Refresh' })
    expect(screen.getAllByRole('button', { name: 'Refresh' })).toHaveLength(1)
    // mode and the primary action share the header's right-hand cluster.
    expect(refresh.parentElement).toContainElement(mode)
    expect(refresh.parentElement).not.toContainElement(screen.getByText('1 waiting'))
  })
})

describe('Mux Queue rows', () => {
  it('renders the media identity, offset and state with one primary action by state', async () => {
    const { fetchMock } = muxFetch({
      items: [readyItem, muxingEpisode, failedItem, heldItem, queuedItem, analyzingItem],
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const readyRow = await screen.findByTestId('mux-row-7')
    expect(within(readyRow).getByText('Minions and Monsters (2026)')).toBeInTheDocument()
    expect(within(readyRow).getByText('Polish (pl)')).toBeInTheDocument()
    expect(within(readyRow).getByTestId('mux-offset-7')).toHaveTextContent('+120 ms ± 10 ms')
    expect(within(readyRow).getByText('Ready to mux')).toBeInTheDocument()
    // A ready start runs only the mux, so its label is Mux now.
    expect(within(readyRow).getByRole('button', { name: 'Mux now' })).toBeInTheDocument()
    expect(within(readyRow).getByRole('button', { name: 'More actions' })).toBeInTheDocument()
    expect(within(readyRow).queryByRole('button', { name: 'Dismiss' })).toBeNull()
    // The target filename is in the menu, never inline (#344).
    expect(within(readyRow).queryByText(readyItem.target_filename)).toBeNull()

    const episodeRow = screen.getByTestId('mux-row-8')
    expect(within(episodeRow).getByText('The Office S1E2')).toBeInTheDocument()
    expect(within(episodeRow).getByTestId('mux-offset-8')).toHaveTextContent(
      '−1250 ms ± 0.5 ms',
    )
    expect(within(episodeRow).getByText('Muxing')).toBeInTheDocument()
    // No primary, but the menu is always there.
    expect(
      within(episodeRow).queryByRole('button', { name: /Start sync|Mux now|Open bench|Dismiss/ }),
    ).toBeNull()
    expect(within(episodeRow).getByRole('button', { name: 'More actions' })).toBeInTheDocument()

    const failedRow = screen.getByTestId('mux-row-9')
    expect(within(failedRow).getByRole('button', { name: 'Dismiss' })).toBeInTheDocument()
    expect(within(failedRow).queryByRole('button', { name: /Start sync|Mux now/ })).toBeNull()
    expect(within(failedRow).getByText('mkvmerge: boom')).toBeInTheDocument()

    const heldRow = screen.getByTestId('mux-row-10')
    expect(within(heldRow).getByText(/Waiting for tags/)).toBeInTheDocument()
    expect(
      within(heldRow).queryByRole('button', { name: /Start sync|Mux now|Open bench|Dismiss/ }),
    ).toBeNull()

    // Queued in Automatic and analysing are the worker's: badge plus menu only.
    for (const id of [11, 12]) {
      expect(
        within(screen.getByTestId(`mux-row-${id}`)).queryByRole('button', {
          name: /Start sync|Mux now|Open bench|Dismiss/,
        }),
      ).toBeNull()
    }
  })

  it('keeps a failed reason truncated with the full sentence on hover', async () => {
    const { fetchMock } = muxFetch({ items: [failedItem] })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const reason = await screen.findByTestId('mux-reason-9')
    expect(reason).toHaveTextContent('mkvmerge: boom')
    expect(reason).toHaveAttribute('title', 'mkvmerge: boom')
    expect(reason).toHaveClass('truncate')
  })
})

describe('Mux Queue actions', () => {
  it('starts a ready job through the mux route and shows the refetched Muxing row', async () => {
    const user = userEvent.setup()
    const { fetchMock, calls } = muxFetch({
      items: [readyItem],
      onMutation: (url, items) =>
        url.endsWith('/mux')
          ? items.map((item) =>
              item.id === 7
                ? {
                    ...item,
                    state: 'muxing',
                    can_start: false,
                    state_reason: 'Muxing into the target.',
                  }
                : item,
            )
          : items,
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-7')
    await user.click(within(row).getByRole('button', { name: 'Mux now' }))

    await waitFor(() => {
      expect(within(screen.getByTestId('mux-row-7')).getByText('Muxing')).toBeInTheDocument()
    })
    expect(
      within(screen.getByTestId('mux-row-7')).queryByRole('button', { name: 'Mux now' }),
    ).toBeNull()
    expect(calls).toEqual(['POST /api/sync/jobs/7/mux'])
  })

  it('shows elapsed time while muxing and analysing, and no percentage anywhere', async () => {
    const muxing = {
      ...muxingEpisode,
      updated_at: new Date(Date.now() - 65_000).toISOString(),
    }
    const analyzing = queueItem({
      id: 16,
      state: 'analyzing',
      can_start: false,
      updated_at: new Date(Date.now() - 5_000).toISOString(),
    })
    const { fetchMock } = muxFetch({ items: [readyItem, muxing, analyzing] })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    expect(
      within(await screen.findByTestId('mux-row-8')).getByTestId('mux-elapsed-8'),
    ).toHaveTextContent(/^1:0\d$/)
    expect(within(screen.getByTestId('mux-row-16')).getByTestId('mux-elapsed-16')).toHaveTextContent(
      /^0:0\d$/,
    )
    expect(within(screen.getByTestId('mux-row-7')).queryByTestId('mux-elapsed-7')).toBeNull()
    expect(document.body.textContent).not.toMatch(/\d+\s*%/)
  })

  it('keeps the row through requested and muxing and only drops it when the server reports it done', async () => {
    const user = userEvent.setup()
    let reads = 0
    const { fetchMock } = muxFetch({
      items: [readyItem],
      onMutation: (url, items) =>
        url.endsWith('/mux')
          ? items.map((item) => ({ ...item, requested: true }))
          : items,
      // ready → requested → muxing → completed (the row leaves the listing).
      onQueueRead: (items) => {
        reads += 1
        if (reads === 1) return items
        if (reads === 2) return items.map((item) => ({ ...item, requested: true }))
        if (reads === 3) {
          return items.map((item) => ({
            ...item,
            state: 'muxing',
            requested: true,
            can_start: false,
            state_reason: 'Muxing into the target.',
            updated_at: new Date(Date.now() - 65_000).toISOString(),
          }))
        }
        return []
      },
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-7')
    await user.click(within(row).getByRole('button', { name: 'Mux now' }))

    // The refetch after the start must not blank the list: the row survives as
    // Requested until the server claims it.
    await waitFor(() =>
      expect(
        within(screen.getByTestId('mux-row-7')).getByRole('button', { name: 'Requested' }),
      ).toBeDisabled(),
    )
    expect(screen.getByTestId('mux-row-7')).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: 'Refresh' }))
    await waitFor(() =>
      expect(within(screen.getByTestId('mux-row-7')).getByText('Muxing')).toBeInTheDocument(),
    )
    expect(
      within(screen.getByTestId('mux-row-7')).getByTestId('mux-elapsed-7'),
    ).toHaveTextContent(/^1:0\d$/)

    await user.click(screen.getByRole('button', { name: 'Refresh' }))
    await waitFor(() => expect(screen.queryByTestId('mux-row-7')).not.toBeInTheDocument())
    expect(screen.getByTestId('mux-empty')).toBeInTheDocument()
  })

  it('does not offer a second Start when the server still lists the row ready_for_review', async () => {
    const user = userEvent.setup()
    // The start request is durable: the listing keeps the row ready until the
    // worker claims it, so the refetch must not resurrect the button.
    const { fetchMock, calls } = muxFetch({ items: [readyItem] })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-7')
    await user.click(within(row).getByRole('button', { name: 'Mux now' }))

    await waitFor(() => {
      expect(
        within(screen.getByTestId('mux-row-7')).getByRole('button', { name: 'Requested' }),
      ).toBeDisabled()
    })
    expect(
      within(screen.getByTestId('mux-row-7')).queryByRole('button', { name: 'Mux now' }),
    ).toBeNull()
    expect(calls).toEqual(['POST /api/sync/jobs/7/mux'])
  })

  it('does not offer a Start for a fetched item the server already reports as requested', async () => {
    // The request is durable and survives a reload or a second tab: the server
    // says `requested` and the page must not re-offer the button.
    const requestedItem = queueItem({ requested: true })
    const { fetchMock, calls } = muxFetch({ items: [requestedItem] })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-7')
    expect(within(row).getByRole('button', { name: 'Requested' })).toBeDisabled()
    expect(within(row).queryByRole('button', { name: 'Mux now' })).toBeNull()
    expect(calls).toEqual([])
  })

  it('points a ready manual row at Publish in the Studio instead of a Start', async () => {
    // #341: a manual job's mux is the Studio's Publish. The queue may not offer
    // a Start the server would refuse; it sends the operator to the dialog.
    const { fetchMock, calls } = muxFetch({ items: [manualReadyItem] })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-15')
    expect(
      within(row).queryByRole('button', { name: /Start sync|Start analysis|Mux now/ }),
    ).toBeNull()
    const link = within(row).getByRole('link', { name: 'Publish in Sync Studio' })
    expect(link).toHaveAttribute('href', '/sync?job=15')
    expect(calls).toEqual([])
  })

  it('shows a Manual queued row as Not started and Start analysis analyses it', async () => {
    const user = userEvent.setup()
    // In Manual a queued row is genuine waiting work: the server advertises
    // can_start, so the page offers the analysis Start and a not-yet-started
    // badge instead of implying the worker is already busy. A manual row never
    // muxes from the queue (#341), so the label names only the analysis.
    const { fetchMock, calls } = muxFetch({ items: [manualQueuedItem] })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-14')
    expect(within(row).getByText('Not started')).toBeInTheDocument()
    expect(within(row).queryByText('Queued')).toBeNull()
    await user.click(within(row).getByRole('button', { name: 'Start analysis' }))

    await waitFor(() => {
      expect(
        within(screen.getByTestId('mux-row-14')).getByRole('button', { name: 'Requested' }),
      ).toBeDisabled()
    })
    expect(calls).toEqual(['POST /api/sync/jobs/14/mux'])
  })

  it('keeps a queued row as Queued without a Start in Automatic', async () => {
    // The same state in Automatic is not the operator's to start: the worker
    // claims it, so can_start is false and only the badge shows.
    const { fetchMock, calls } = muxFetch({ items: [queuedItem] })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-11')
    expect(within(row).getByText('Queued')).toBeInTheDocument()
    expect(within(row).queryByText('Not started')).toBeNull()
    expect(within(row).queryByRole('button', { name: 'Start sync' })).toBeNull()
    expect(calls).toEqual([])
  })

  it('keeps Requested on a queued row while the refetch still reports it queued', async () => {
    const user = userEvent.setup()
    // A requested queued row keeps reading `queued` until the worker claims it;
    // the optimistic Requested must survive that refetch rather than vanishing
    // and re-offering Start on the same unclaimed row.
    const { fetchMock, calls } = muxFetch({ items: [manualQueuedItem] })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-14')
    await user.click(within(row).getByRole('button', { name: 'Start analysis' }))

    await waitFor(() => {
      expect(
        within(screen.getByTestId('mux-row-14')).getByRole('button', { name: 'Requested' }),
      ).toBeDisabled()
    })
    expect(within(screen.getByTestId('mux-row-14')).getByText('Not started')).toBeInTheDocument()
    expect(
      within(screen.getByTestId('mux-row-14')).queryByRole('button', { name: 'Start analysis' }),
    ).toBeNull()
    expect(calls).toEqual(['POST /api/sync/jobs/14/mux'])
  })

  it('hands a queued manual job to Publish once its analysis parks it ready', async () => {
    const user = userEvent.setup()
    // #341: Start analysis on a queued manual row is a request the worker
    // consumes. When the analysis finishes and parks ready, the page's local
    // `requested` marker is stale — the server cleared it for the park — so the
    // row must show the Studio's Publish link, not a disabled "Requested".
    const readyFor14 = queueItem({
      id: 14,
      state: 'ready_for_review',
      manual: true,
      can_start: false,
      state_reason: 'Analysis is ready. Publish it from the Studio when you want it.',
    })
    const { fetchMock, calls } = muxFetch({
      items: [manualQueuedItem],
      onMutation: (url, items) =>
        url.endsWith('/mux') ? items.map((item) => (item.id === 14 ? readyFor14 : item)) : items,
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-14')
    await user.click(within(row).getByRole('button', { name: 'Start analysis' }))

    const parked = await screen.findByTestId('mux-row-14')
    const link = await within(parked).findByRole('link', { name: 'Publish in Sync Studio' })
    expect(link).toHaveAttribute('href', '/sync?job=14')
    expect(within(parked).queryByRole('button', { name: 'Requested' })).toBeNull()
    expect(calls).toEqual(['POST /api/sync/jobs/14/mux'])
  })

  it('dismisses a failed job through the dismiss route and drops the row', async () => {
    const user = userEvent.setup()
    const { fetchMock, calls } = muxFetch({
      items: [failedItem],
      onMutation: (url, items) =>
        url.endsWith('/dismiss') ? items.filter((item) => item.id !== 9) : items,
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-9')
    await user.click(within(row).getByRole('button', { name: 'Dismiss' }))

    await waitFor(() => {
      expect(screen.queryByTestId('mux-row-9')).toBeNull()
    })
    expect(await screen.findByTestId('mux-empty')).toBeInTheDocument()
    expect(calls).toEqual(['POST /api/sync/jobs/9/dismiss'])
  })
})

describe('Mux Queue review rows (#253)', () => {
  it('keeps the row compact and hosts the bench, its number and the reason in the drawer', async () => {
    const user = userEvent.setup()
    const { fetchMock, previewReads } = muxFetch({
      items: [reviewItem],
      onPreview: () => ({ body: previewManifest }),
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-13')
    expect(within(row).getByText('Needs a hand')).toBeInTheDocument()
    expect(within(row).getByText('Unreliable')).toBeInTheDocument()
    expect(within(row).getByTestId('mux-offset-13')).toHaveTextContent('+1200 ms ± 10 ms')
    expect(within(row).getByRole('button', { name: 'Open bench' })).toBeInTheDocument()
    expect(within(row).queryByRole('button', { name: /Start sync|Mux now/ })).toBeNull()
    // Nothing numeric or verbose lives in the list (#344).
    expect(within(row).queryByLabelText('Donor shift (ms) for job 13')).toBeNull()
    expect(within(row).queryByText(/The engine is not confident/)).toBeNull()
    expect(screen.queryByTestId('sync-bench-13')).toBeNull()
    expect(previewReads()).toBe(0)

    await user.click(within(row).getByRole('button', { name: 'Open bench' }))

    const drawer = await screen.findByRole('dialog')
    expect(within(drawer).getByText('Minions and Monsters (2026) · job #13')).toBeInTheDocument()
    expect(within(drawer).getByText(/The engine is not confident/)).toBeInTheDocument()
    expect(within(drawer).getByTestId('mux-hints-13')).toHaveTextContent('2 hints so far')
    expect(await within(drawer).findByTestId('sync-bench-13')).toBeInTheDocument()
    expect(previewReads()).toBeGreaterThan(0)
    // A ready sample hides the numeric fallback behind a disclosure.
    expect(within(drawer).queryByLabelText('Donor shift (ms) for job 13')).toBeNull()
    await user.click(within(drawer).getByRole('button', { name: 'Use a number instead' }))
    expect(within(drawer).getByLabelText('Donor shift (ms) for job 13')).toHaveValue(1200)
    expect(
      within(drawer).getByRole('button', { name: 'Submit hint at playhead' }),
    ).toBeInTheDocument()
    expect(
      within(drawer).getByRole('button', { name: 'Submit hint at engine anchor' }),
    ).toBeInTheDocument()
  })

  it('traps focus, closes on Escape and returns focus to the Open bench button', async () => {
    const user = userEvent.setup()
    const { fetchMock } = muxFetch({
      items: [reviewItem],
      onPreview: () => ({ body: previewManifest }),
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-13')
    const opener = within(row).getByRole('button', { name: 'Open bench' })
    await user.click(opener)
    const drawer = await screen.findByRole('dialog')
    await within(drawer).findByTestId('sync-bench-13')
    expect(drawer.contains(document.activeElement)).toBe(true)

    await user.keyboard('{Escape}')
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    await waitFor(() => expect(opener).toHaveFocus())
  })

  it('shows the preparing state in the drawer and keeps the number usable', async () => {
    const user = userEvent.setup()
    const { fetchMock } = muxFetch({
      items: [{ ...reviewItem, preview_state: 'generating' }],
      onPreview: () => ({ status: 202, body: { state: 'generating' } }),
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-13')
    expect(within(row).queryByTestId('mux-preparing-13')).toBeNull()
    await user.click(within(row).getByRole('button', { name: 'Open bench' }))

    const drawer = await screen.findByRole('dialog')
    expect(within(drawer).getByTestId('mux-preparing-13')).toHaveTextContent('Preparing sample…')
    expect(await within(drawer).findByTestId('sync-bench-preparing-13')).toHaveTextContent(
      'Preparing sample…',
    )
    expect(within(drawer).getByLabelText('Donor shift (ms) for job 13')).toBeInTheDocument()
  })

  it('keeps the numeric form when the sample failed and shows the sentence', async () => {
    const user = userEvent.setup()
    const { fetchMock } = muxFetch({
      items: [{ ...reviewItem, preview_state: 'failed' }],
      onPreview: () => ({ status: 409, body: { error: 'ffmpeg exploded' } }),
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-13')
    await user.click(within(row).getByRole('button', { name: 'Open bench' }))
    const drawer = await screen.findByRole('dialog')
    expect(within(drawer).getByTestId('mux-preview-failed-13')).toHaveTextContent(
      'could not be prepared',
    )
    expect(await within(drawer).findByTestId('sync-bench-failed-13')).toHaveTextContent(
      'ffmpeg exploded',
    )
    expect(within(drawer).getByLabelText('Donor shift (ms) for job 13')).toHaveValue(1200)
    expect(
      within(drawer).getByRole('button', { name: 'Submit hint at engine anchor' }),
    ).toBeInTheDocument()
    expect(within(drawer).queryByRole('button', { name: 'Use a number instead' })).toBeNull()
  })

  it('reopens the number when a ready row manifest fails and clears the notice on recovery', async () => {
    const user = userEvent.setup()
    let reads = 0
    const { fetchMock } = muxFetch({
      items: [reviewItem],
      onPreview: () => {
        reads += 1
        return reads === 1
          ? { status: 503, body: { error: 'preview samples are not configured' } }
          : { body: previewManifest }
      },
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-13')
    await user.click(within(row).getByRole('button', { name: 'Open bench' }))
    const drawer = await screen.findByRole('dialog')

    expect(await screen.findByTestId('mux-preview-notice-13')).toHaveTextContent(
      'preview samples are not configured',
    )
    // The ready-state row had hidden the number; the failure brings it back.
    expect(within(drawer).getByLabelText('Donor shift (ms) for job 13')).toBeInTheDocument()

    await user.click(within(drawer).getByRole('button', { name: 'Retry preview' }))
    expect(await within(drawer).findByTestId('sync-bench-video-13')).toBeInTheDocument()
    await waitFor(() => expect(screen.queryByTestId('mux-preview-notice-13')).toBeNull())
  })

  it('sends a bench submit through the page feedback path, then closes and returns focus', async () => {
    const user = userEvent.setup()
    const { fetchMock, postBodies } = muxFetch({
      items: [reviewItem],
      onPreview: () => ({ body: previewManifest }),
      onMutation: (url, items) =>
        url.endsWith('/hint')
          ? items.map((item) =>
              item.id === 13
                ? { ...item, state: 'queued', can_hint: false, can_cancel: false }
                : item,
            )
          : items,
      onHint: () => ({
        body: {
          hint_id: 41,
          state: 'queued',
          local: { offset_ms: 1271, quality: 0.62, match_z: 12.3, precision_ms: 0.5, locked: true },
        },
      }),
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-13')
    await user.click(within(row).getByRole('button', { name: 'Open bench' }))
    const video = (await screen.findByTestId('sync-bench-video-13')) as HTMLVideoElement
    fireEvent.loadedMetadata(video)
    await user.click(screen.getByRole('button', { name: 'Submit hint at playhead' }))

    expect(await screen.findByTestId('mux-local-13')).toHaveTextContent(
      'Local lock +1271 ms · z 12.3 · q 0.62',
    )
    // One feedback line only: the bench does not render its own copy.
    expect(screen.queryByTestId('sync-bench-local-13')).toBeNull()
    // The job left review, so the drawer closes and focus falls back to the
    // queue region: the Open-bench opener unmounted with the review row.
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(within(screen.getByTestId('mux-row-13')).getByText('Queued')).toBeInTheDocument()
    await waitFor(() => expect(screen.getByTestId('mux-queue-region')).toHaveFocus())
    expect(postBodies).toEqual([
      { url: '/api/sync/jobs/13/hint', body: { film_time_ms: 1_842_000, donor_shift_ms: 1200 } },
    ])
  })

  it('shows a page notice and restores the number when the sample cannot play', async () => {
    const user = userEvent.setup()
    const { fetchMock } = muxFetch({
      items: [reviewItem],
      onPreview: () => ({ body: previewManifest }),
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-13')
    await user.click(within(row).getByRole('button', { name: 'Open bench' }))
    fireEvent.loadedMetadata(await screen.findByTestId('sync-bench-video-13'))
    fireEvent.error(screen.getByTestId('sync-bench-donor-501'))

    expect(await screen.findByTestId('mux-preview-notice-13')).toHaveTextContent(
      'could not be played',
    )
    // The dead sample must not strand the operator: the number is back.
    const drawer = screen.getByRole('dialog')
    expect(within(drawer).getByLabelText('Donor shift (ms) for job 13')).toBeInTheDocument()

    // A successful Retry clears the stale page notice.
    await user.click(within(drawer).getByRole('button', { name: 'Retry preview' }))
    await waitFor(() => expect(screen.queryByTestId('mux-preview-notice-13')).toBeNull())
  })

  it('submits the anchor film time and the shift, and keeps the local lock after the row queues', async () => {
    const user = userEvent.setup()
    const { fetchMock, calls, postBodies, queueReads } = muxFetch({
      items: [reviewItem],
      onPreview: () => ({ body: previewManifest }),
      // The hint queues the job, so the refetch removes the review row: the
      // lock must still be readable on the page.
      onMutation: (url, items) =>
        url.endsWith('/hint')
          ? items.map((item) =>
              item.id === 13
                ? { ...item, state: 'queued', can_hint: false, can_cancel: false }
                : item,
            )
          : items,
      onHint: () => ({
        body: {
          hint_id: 41,
          state: 'queued',
          local: { offset_ms: 1271, quality: 0.62, match_z: 12.3, precision_ms: 0.5, locked: true },
        },
      }),
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-13')
    await user.click(within(row).getByRole('button', { name: 'Open bench' }))
    const drawer = await screen.findByRole('dialog')
    await user.click(within(drawer).getByRole('button', { name: 'Use a number instead' }))
    const input = within(drawer).getByLabelText('Donor shift (ms) for job 13')
    await user.clear(input)
    await user.type(input, '1270')
    await user.click(within(drawer).getByRole('button', { name: 'Submit hint at engine anchor' }))

    expect(await screen.findByTestId('mux-local-13')).toHaveTextContent(
      'Local lock +1271 ms · z 12.3 · q 0.62',
    )
    // The row itself has moved on; the feedback outlives it.
    await waitFor(() =>
      expect(within(screen.getByTestId('mux-row-13')).getByText('Queued')).toBeInTheDocument(),
    )
    expect(within(screen.getByTestId('mux-row-13')).queryByText('Needs a hand')).toBeNull()
    expect(postBodies).toEqual([
      { url: '/api/sync/jobs/13/hint', body: { film_time_ms: 1_842_000, donor_shift_ms: 1270 } },
    ])
    expect(calls).toEqual(['POST /api/sync/jobs/13/hint'])
    await waitFor(() => expect(queueReads()).toBeGreaterThan(1))
  })

  it('shows a 409 verbatim and keeps it after the refetch moves the row on', async () => {
    const user = userEvent.setup()
    const message = 'the job is no longer waiting for a hint'
    const { fetchMock, queueReads } = muxFetch({
      items: [reviewItem],
      onPreview: () => ({ body: previewManifest }),
      // The competing tab's hint queued the job, so the refetch no longer lists
      // a review row; the refusal must outlive it.
      onMutation: (url, items) =>
        url.endsWith('/hint')
          ? items.map((item) =>
              item.id === 13
                ? { ...item, state: 'queued', can_hint: false, can_cancel: false }
                : item,
            )
          : items,
      onHint: () => ({ status: 409, body: { error: message } }),
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-13')
    await user.click(within(row).getByRole('button', { name: 'Open bench' }))
    const drawer = await screen.findByRole('dialog')
    await user.click(within(drawer).getByRole('button', { name: 'Use a number instead' }))
    await user.click(
      within(drawer).getByRole('button', { name: 'Submit hint at engine anchor' }),
    )

    expect(await screen.findByTestId('mux-review-error-13')).toHaveTextContent(message)
    await waitFor(() =>
      expect(within(screen.getByTestId('mux-row-13')).getByText('Queued')).toBeInTheDocument(),
    )
    expect(screen.getByTestId('mux-review-error-13')).toHaveTextContent(message)
    expect(screen.queryByRole('button', { name: /Submit hint/ })).toBeNull()
    await waitFor(() => expect(queueReads()).toBeGreaterThan(1))
  })

  it('withdraws the review job from the drawer after a confirm', async () => {
    const user = userEvent.setup()
    const { fetchMock, calls } = muxFetch({
      items: [reviewItem],
      onPreview: () => ({ body: previewManifest }),
      onMutation: (url, items) =>
        url.endsWith('/cancel') ? items.filter((item) => item.id !== 13) : items,
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-13')
    await user.click(within(row).getByRole('button', { name: 'Open bench' }))
    const drawer = await screen.findByRole('dialog')
    await user.click(within(drawer).getByRole('button', { name: 'Dismiss' }))

    // Withdrawing a live job is a confirm, not a bare click.
    const confirm = await screen.findByRole('dialog', { name: /Withdraw/ })
    expect(within(confirm).getByText(/its audio is not muxed/i)).toBeInTheDocument()
    expect(calls).toEqual([])
    await user.click(within(confirm).getByRole('button', { name: 'Dismiss' }))

    await waitFor(() => expect(screen.queryByTestId('mux-row-13')).toBeNull())
    expect(calls).toEqual(['POST /api/sync/jobs/13/cancel'])
  })

  it('withdraws the review job from the row menu after a confirm', async () => {
    const user = userEvent.setup()
    const { fetchMock, calls } = muxFetch({
      items: [reviewItem],
      onMutation: (url, items) =>
        url.endsWith('/cancel') ? items.filter((item) => item.id !== 13) : items,
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-13')
    await user.click(within(row).getByRole('button', { name: 'More actions' }))
    const menu = await screen.findByRole('menu')
    await user.click(within(menu).getByRole('menuitem', { name: 'Dismiss' }))

    const confirm = await screen.findByRole('dialog', { name: /Withdraw/ })
    await user.click(within(confirm).getByRole('button', { name: 'Dismiss' }))

    await waitFor(() => expect(screen.queryByTestId('mux-row-13')).toBeNull())
    expect(calls).toEqual(['POST /api/sync/jobs/13/cancel'])
  })

  it('refetches after a 409 cancel so a stale review row keeps no buttons', async () => {
    const user = userEvent.setup()
    const { fetchMock, calls, queueReads } = muxFetch({
      items: [reviewItem],
      // The competing tab already moved the job on, so the queue this tab reads
      // next has no review row: only a refetch can drop the dead buttons.
      onMutation: (url, items) =>
        url.endsWith('/cancel')
          ? items.map((item) =>
              item.id === 13
                ? { ...item, state: 'queued', can_hint: false, can_cancel: false }
                : item,
            )
          : items,
      onCancel: () => ({
        status: 409,
        body: { error: 'the job changed state before it could be cancelled' },
      }),
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-13')
    await user.click(within(row).getByRole('button', { name: 'More actions' }))
    await user.click(
      within(await screen.findByRole('menu')).getByRole('menuitem', { name: 'Dismiss' }),
    )
    const confirm = await screen.findByRole('dialog', { name: /Withdraw/ })
    await user.click(within(confirm).getByRole('button', { name: 'Dismiss' }))

    await waitFor(() => expect(queueReads()).toBeGreaterThan(1))
    expect(
      within(await screen.findByTestId('mux-row-13')).getByText('Queued'),
    ).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Open bench' })).toBeNull()
    expect(screen.queryByRole('button', { name: /Submit hint/ })).toBeNull()
    expect(calls).toEqual(['POST /api/sync/jobs/13/cancel'])
  })

  it('shows Muxing shortly instead of Mux now for a ready row that already has a hint', async () => {
    const { fetchMock } = muxFetch({ items: [queueItem({ hint_count: 1 })] })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-7')
    expect(within(row).getByText('Muxing shortly')).toBeInTheDocument()
    expect(within(row).queryByRole('button', { name: 'Mux now' })).toBeNull()
  })
})

describe('Mux Queue cancel for queued and held (#500 #508)', () => {
  it('cancels a held job from the row menu after a confirm', async () => {
    const user = userEvent.setup()
    const { fetchMock, calls } = muxFetch({
      items: [heldItem],
      onMutation: (url, items) =>
        url.endsWith('/cancel') ? items.filter((item) => item.id !== 10) : items,
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-10')
    await user.click(within(row).getByRole('button', { name: 'More actions' }))
    await user.click(within(await screen.findByRole('menu')).getByRole('menuitem', { name: 'Cancel' }))

    const confirm = await screen.findByRole('dialog', { name: /Cancel Minions and Monsters/ })
    expect(
      within(confirm).getByText('The job leaves the queue and its audio is not muxed.'),
    ).toBeInTheDocument()
    // Nothing is sent until the operator confirms.
    expect(calls).toEqual([])
    await user.click(within(confirm).getByRole('button', { name: 'Cancel job' }))

    await waitFor(() => expect(screen.queryByTestId('mux-row-10')).toBeNull())
    expect(calls).toEqual(['POST /api/sync/jobs/10/cancel'])
  })

  it('cancels an automatic queued job and keeps Start beside Cancel in Manual', async () => {
    const user = userEvent.setup()
    const { fetchMock, calls } = muxFetch({
      items: [queuedItem, manualQueuedItem],
      onMutation: (url, items) =>
        url.endsWith('/cancel') ? items.filter((item) => item.id !== 11) : items,
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    // Automatic: the worker claims it, so no Start — but the operator can still
    // withdraw it.
    const auto = await screen.findByTestId('mux-row-11')
    expect(
      within(auto).queryByRole('button', { name: /Start sync|Start analysis/ }),
    ).toBeNull()
    await user.click(within(auto).getByRole('button', { name: 'More actions' }))
    await user.click(within(await screen.findByRole('menu')).getByRole('menuitem', { name: 'Cancel' }))
    const confirm = await screen.findByRole('dialog', { name: /Cancel Minions and Monsters/ })
    expect(calls).toEqual([])
    await user.click(within(confirm).getByRole('button', { name: 'Cancel job' }))
    await waitFor(() => expect(screen.queryByTestId('mux-row-11')).toBeNull())
    expect(calls).toEqual(['POST /api/sync/jobs/11/cancel'])

    // Manual (#508): the Start primary stays, and the menu still offers Cancel.
    const manual = screen.getByTestId('mux-row-14')
    expect(within(manual).getByRole('button', { name: 'Start analysis' })).toBeInTheDocument()
    await user.click(within(manual).getByRole('button', { name: 'More actions' }))
    expect(
      within(await screen.findByRole('menu')).getByRole('menuitem', { name: 'Cancel' }),
    ).toBeInTheDocument()
  })

  it('offers no Cancel where the status has no move to cancelled, and review keeps Dismiss', async () => {
    const user = userEvent.setup()
    const { fetchMock } = muxFetch({
      items: [
        analyzingItem,
        muxingEpisode,
        readyItem,
        failedItem,
        reviewItem,
        reviewUncancellableItem,
      ],
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    for (const id of [12, 8, 7, 9]) {
      const row = await screen.findByTestId(`mux-row-${id}`)
      await user.click(within(row).getByRole('button', { name: 'More actions' }))
      const menu = await screen.findByRole('menu')
      expect(within(menu).queryByRole('menuitem', { name: 'Cancel' })).toBeNull()
      await user.keyboard('{Escape}')
      await waitFor(() => expect(screen.queryByRole('menu')).toBeNull())
    }

    const review = screen.getByTestId('mux-row-13')
    await user.click(within(review).getByRole('button', { name: 'More actions' }))
    const menu = await screen.findByRole('menu')
    expect(within(menu).getByRole('menuitem', { name: 'Dismiss' })).toBeInTheDocument()
    expect(within(menu).queryByRole('menuitem', { name: 'Cancel' })).toBeNull()
    await user.keyboard('{Escape}')
    await waitFor(() => expect(screen.queryByRole('menu')).toBeNull())

    // A review row the server refuses to cancel offers no destructive action at
    // all: Dismiss is gated on `can_cancel`, not on the state alone.
    const blocked = screen.getByTestId('mux-row-33')
    await user.click(within(blocked).getByRole('button', { name: 'More actions' }))
    const blockedMenu = await screen.findByRole('menu')
    expect(within(blockedMenu).queryByRole('menuitem', { name: 'Dismiss' })).toBeNull()
    expect(within(blockedMenu).queryByRole('menuitem', { name: 'Cancel' })).toBeNull()
  })
})

describe('Mux Queue row menu (#344)', () => {
  it('copies the target path and the raw donor shift from the menu', async () => {
    const user = userEvent.setup()
    const writeText = vi.spyOn(navigator.clipboard, 'writeText')
    const { fetchMock } = muxFetch({ items: [reviewItem] })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-13')
    await user.click(within(row).getByRole('button', { name: 'More actions' }))
    await user.click(
      within(await screen.findByRole('menu')).getByRole('menuitem', {
        name: 'Copy target path',
      }),
    )
    await waitFor(() =>
      expect(writeText).toHaveBeenCalledWith(
        '/media/Movies/Minions and Monsters (2026) [ArcA310].mkv',
      ),
    )

    await user.click(within(row).getByRole('button', { name: 'More actions' }))
    await user.click(
      within(await screen.findByRole('menu')).getByRole('menuitem', {
        name: 'Copy donor shift',
      }),
    )
    await waitFor(() => expect(writeText).toHaveBeenCalledWith('1200'))
    expect(writeText).toHaveBeenCalledTimes(2)
  })

  it('shows a page notice when the clipboard refuses', async () => {
    const user = userEvent.setup()
    const writeText = vi.spyOn(navigator.clipboard, 'writeText')
    writeText.mockRejectedValueOnce(new Error('denied'))
    const { fetchMock } = muxFetch({ items: [reviewItem] })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-13')
    await user.click(within(row).getByRole('button', { name: 'More actions' }))
    await user.click(
      within(await screen.findByRole('menu')).getByRole('menuitem', {
        name: 'Copy target path',
      }),
    )

    expect(await screen.findByTestId('mux-copy-error')).toHaveTextContent(
      'Could not copy the target path to the clipboard.',
    )
  })

  it('offers Sync Studio everywhere and no destructive Dismiss on a failed row', async () => {
    const user = userEvent.setup()
    const { fetchMock } = muxFetch({ items: [failedItem] })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-9')
    await user.click(within(row).getByRole('button', { name: 'More actions' }))
    const menu = await screen.findByRole('menu')
    expect(within(menu).getByRole('menuitem', { name: 'Copy target path' })).toBeInTheDocument()
    expect(within(menu).getByRole('menuitem', { name: 'Open in Sync Studio' })).toBeInTheDocument()
    // The failed row's acknowledgement is the primary button, not the menu.
    expect(within(menu).queryByRole('menuitem', { name: 'Dismiss' })).toBeNull()
  })

  it('opens the job in Sync Studio', async () => {
    const user = userEvent.setup()
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.includes('/api/auth/status')) {
        return jsonResponse({ initialized: true, authenticated: true, keyring_available: true })
      }
      if (url.includes('/api/auth/me')) {
        return jsonResponse({ id: 1, username: 'admin', is_admin: true })
      }
      if (url.includes('/api/sync/queue') && isMethod(init, 'GET')) {
        return jsonResponse({ items: [reviewItem] })
      }
      if (url.includes('/api/sync/jobs') && isMethod(init, 'GET')) {
        return jsonResponse({ items: [] })
      }
      if (url.includes('/api/settings') && isMethod(init, 'GET')) {
        return jsonResponse(emptySettings)
      }
      if (url.includes('/api/vault') && isMethod(init, 'GET')) {
        return jsonResponse({
          items: [],
          needs_organise: 0,
          no_arr_target: 0,
          outside_media_roots: 0,
        })
      }
      return jsonResponse({ error: 'not found' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<App />, { route: '/mux' })

    const row = await screen.findByTestId('mux-row-13')
    await user.click(within(row).getByRole('button', { name: 'More actions' }))
    await user.click(
      within(await screen.findByRole('menu')).getByRole('menuitem', {
        name: 'Open in Sync Studio',
      }),
    )

    expect(await screen.findByRole('heading', { name: 'Sync Studio' })).toBeInTheDocument()
  })
})

describe('Mux Queue process mode', () => {
  it('defaults to Off, saves mux.options.process_mode and explains On', async () => {
    const user = userEvent.setup()
    const { fetchMock, putBodies } = muxFetch()
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const off = await screen.findByRole('button', { name: 'Off' })
    await waitFor(() => expect(off).toBeEnabled())
    expect(off).toHaveAttribute('aria-pressed', 'true')
    expect(screen.getByRole('button', { name: 'On' })).toHaveAttribute('aria-pressed', 'false')
    // The sentence is always in the accessibility tree, describing the group.
    expect(screen.getByTestId('process-mode-notice')).toHaveTextContent(
      'Automatic analyses and muxes each job as soon as it is approved. Manual waits for Start sync.',
    )
    expect(screen.getByRole('group', { name: 'Auto-mux' })).toHaveAttribute(
      'aria-describedby',
      'help-auto-mux',
    )

    await user.click(screen.getByRole('button', { name: 'On' }))

    expect(putBodies.at(-1)?.['mux.options']).toMatchObject({
      output_mode: 'replace',
      process_mode: 'automatic',
    })
    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'On' })).toHaveAttribute(
        'aria-pressed',
        'true',
      ),
    )
  })
  it('asks before switching if waiting rows would start, and Start them now releases them first', async () => {
    const user = userEvent.setup()
    const { fetchMock, calls, putBodies, postBodies } = muxFetch({
      items: [
        manualQueuedItem,
        readyItem,
        // Neither of these would be claimed by the flip: one already carries the
        // operator's request, the other is assisted by a hint.
        queueItem({ id: 15, state: 'ready_for_review', requested: true }),
        queueItem({ id: 16, state: 'ready_for_review', hint_count: 2 }),
        queuedItem,
        muxingEpisode,
      ],
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    // Wait for the queue read, because that is what the count is derived from.
    await screen.findByTestId('mux-row-14')
    await user.click(await screen.findByRole('button', { name: 'On' }))

    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText('Start 2 waiting job(s) now?')).toBeInTheDocument()
    expect(dialog).toHaveTextContent(
      'Automatic muxes each job as soon as it is approved. These 2 jobs were approved while Manual was on.',
    )
    // Nothing is saved and nothing is stamped until the operator decides.
    expect(putBodies).toHaveLength(0)
    expect(postBodies).toHaveLength(0)

    await user.click(within(dialog).getByRole('button', { name: 'Start them now' }))

    await waitFor(() =>
      expect(postBodies.at(-1)).toMatchObject({
        url: expect.stringContaining('/api/sync/queue/start-gate'),
        body: { gated: false },
      }),
    )
    await waitFor(() =>
      expect(putBodies.at(-1)?.['mux.options']).toMatchObject({
        output_mode: 'replace',
        process_mode: 'automatic',
      }),
    )
    // The stamp precedes the setting save, so the worker cannot claim a row
    // between the two writes.
    const gateIndex = calls.findIndex((call) => call.includes('/start-gate'))
    const saveIndex = calls.findIndex((call) => call.startsWith('PUT '))
    expect(gateIndex).toBeGreaterThanOrEqual(0)
    expect(saveIndex).toBeGreaterThan(gateIndex)
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('Leave them waiting keeps the rows gated but still switches the mode', async () => {
    const user = userEvent.setup()
    const { fetchMock, putBodies, postBodies } = muxFetch({
      items: [manualQueuedItem, readyItem],
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    await screen.findByTestId('mux-row-14')
    await user.click(await screen.findByRole('button', { name: 'On' }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText('Start 2 waiting job(s) now?')).toBeInTheDocument()

    await user.click(within(dialog).getByRole('button', { name: 'Leave them waiting' }))

    await waitFor(() =>
      expect(postBodies.at(-1)).toMatchObject({
        url: expect.stringContaining('/api/sync/queue/start-gate'),
        body: { gated: true },
      }),
    )
    await waitFor(() =>
      expect(putBodies.at(-1)?.['mux.options']).toMatchObject({
        process_mode: 'automatic',
      }),
    )
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('disables the switch until the queue is known, so a failed read cannot start rows', async () => {
    const user = userEvent.setup()
    const { fetchMock, putBodies, postBodies } = muxFetch({ queueFails: true })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    expect(await screen.findByText(/Could not load the mux queue/)).toBeInTheDocument()
    const on = await screen.findByRole('button', { name: 'On' })
    await waitFor(() => expect(on).toBeDisabled())

    await user.click(on)
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(postBodies).toHaveLength(0)
    expect(putBodies).toHaveLength(0)
  })

  it('does not issue a second gate write when Leave is repeated while busy', async () => {
    const user = userEvent.setup()
    const { fetchMock, putBodies, postBodies, releaseGate } = muxFetch({
      items: [manualQueuedItem, readyItem],
      holdGate: true,
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    await screen.findByTestId('mux-row-14')
    await user.click(await screen.findByRole('button', { name: 'On' }))
    const dialog = await screen.findByRole('dialog')
    await user.click(within(dialog).getByRole('button', { name: 'Leave them waiting' }))
    await waitFor(() => expect(postBodies).toHaveLength(1))
    await waitFor(() =>
      expect(within(dialog).getByRole('button', { name: 'Start them now' })).toHaveAttribute(
        'aria-busy',
        'true',
      ),
    )

    // Cancel and Escape stay live while busy; neither may race the first write.
    await user.click(within(dialog).getByRole('button', { name: 'Leave them waiting' }))
    await user.keyboard('{Escape}')
    expect(postBodies).toHaveLength(1)
    expect(putBodies).toHaveLength(0)

    releaseGate()
    await waitFor(() =>
      expect(putBodies.at(-1)?.['mux.options']).toMatchObject({ process_mode: 'automatic' }),
    )
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(postBodies).toHaveLength(1)
  })
})

describe('Mux Queue empty state', () => {
  it('says Nothing waiting, names the five live states, and offers no history', async () => {
    const { fetchMock } = muxFetch({ items: [] })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const empty = await screen.findByTestId('mux-empty')
    expect(within(empty).getByText('Nothing waiting')).toBeInTheDocument()
    for (const state of ['queued', 'held', 'analysing', 'ready to mux', 'muxing']) {
      expect(empty).toHaveTextContent(state)
    }
    expect(screen.queryByText(/show finished/i)).toBeNull()
    expect(screen.queryByRole('table')).toBeNull()
  })
})

describe('Mux Queue verdict labels (#334)', () => {
  it('names each verdict, explains what was measured, and carries the legend', async () => {
    const { fetchMock } = muxFetch({
      items: [readyItem, muxingEpisode, reviewItem, outOfRangeItem],
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    expect(await screen.findByTestId('mux-verdict-legend')).toHaveTextContent(
      'Verdict is what the checkpoints measured · ± is the offset precision · State is where the job is · Button is what happens next.',
    )

    const cases = [
      [readyItem.id, 'Sync verified', /cross-correlation/i],
      [muxingEpisode.id, 'Drifts', /sloped line/i],
      [reviewItem.id, 'Unreliable', /too weak/i],
      [outOfRangeItem.id, 'Out of range', /search range/i],
    ] as const
    for (const [id, label, measurement] of cases) {
      const row = await screen.findByTestId(`mux-row-${id}`)
      const pill = within(row).getByTestId('mux-verdict-pill')
      expect(pill).toHaveTextContent(label)
      expect(pill.getAttribute('title')).toMatch(measurement)
    }

    // The raw engine word never reaches the row.
    expect(screen.queryByText('ok')).toBeNull()
  })
})

describe('Mux Queue badge column (#331)', () => {
  const longTitle =
    'An Extremely Long Media Title Whose Name Alone Could Push The Badge Out Of Its Column'
  const longTarget =
    'An Extremely Long Target Filename That Would Push Every Badge Off The Row If It Could (2026) [Director Cut] [2160p] [HDR] [ArcA310].mkv'
  const longItem = queueItem({
    id: 31,
    media_title: longTitle,
    target_filename: longTarget,
  })

  it('truncates a long title and keeps the badge in a fixed column with no inline filename', async () => {
    const { fetchMock } = muxFetch({ items: [longItem] })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-31')
    const label = `${longTitle} (2026)`
    const title = within(row).getByText(label)
    expect(title).toHaveAttribute('title', label)
    expect(title).toHaveClass('truncate')

    // #344 removes the filename from the row; the menu carries its full path.
    expect(within(row).queryByText(longTarget)).toBeNull()

    // The badge sits in its own shrink-0 column to the right of the flexible
    // text block, so no content can move it.
    const column = within(row).getByText('Ready to mux').closest('.shrink-0')
    expect(column).not.toBeNull()
    expect(column).toHaveClass('justify-end')

    const outer = row.querySelector(':scope > div')
    expect(outer).toHaveClass('items-center')
    expect(row.querySelector('.min-w-0.flex-1')).not.toBeNull()
  })
})

describe('dub shortfall (#536)', () => {
  it('shows the warning on a live muxing row whose dub ends early', async () => {
    const { fetchMock } = muxFetch({
      items: [queueItem({ id: 60, state: 'muxing', dub_shortfall_ms: 241000 })],
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-60')
    expect(within(row).getByTestId('mux-shortfall-60')).toHaveTextContent(
      'The dub ends 4:01 before the film',
    )
  })

  it('says nothing on a covering row', async () => {
    const { fetchMock } = muxFetch({ items: [queueItem({ id: 61, state: 'muxing' })] })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-61')
    expect(within(row).queryByTestId('mux-shortfall-61')).toBeNull()
    expect(within(row).queryByText(/The dub ends/)).toBeNull()
  })

  it('treats a zero field as covering the film, like an absent one', async () => {
    const { fetchMock } = muxFetch({
      items: [queueItem({ id: 62, state: 'muxing', dub_shortfall_ms: 0 })],
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-62')
    expect(within(row).queryByTestId('mux-shortfall-62')).toBeNull()
    expect(within(row).queryByText(/The dub ends/)).toBeNull()
  })
})

describe('Mux Queue filters (#543)', () => {
  const dubbed = queueItem({
    id: 40,
    media_title: 'Smurfs',
    donor_filename: 'Smurfs.PLDUB.avi',
  })
  const studio = queueItem({
    id: 41,
    media_title: 'Smurfs',
    donor_filename: '',
    manual: true,
  })
  const other = queueItem({
    id: 42,
    media_title: 'The Office',
    media_type: 'series',
    donor_filename: 'The.Office.PLDUB.mkv',
  })

  it('filters target title separately from donor filename', async () => {
    // The target field keeps both Smurfs rows, Studio included, and drops the
    // other film.
    const first = muxFetch({ items: [dubbed, studio, other] })
    vi.stubGlobal('fetch', first.fetchMock)
    const target = renderWithProviders(<MuxQueuePage />, { route: '/mux?target=smurfs' })

    await screen.findByTestId('mux-row-40')
    expect(screen.getByTestId('mux-row-41')).toBeInTheDocument()
    await waitFor(() => expect(screen.queryByTestId('mux-row-42')).not.toBeInTheDocument())
    target.unmount()

    // The donor filename field drops the Studio row, which has no donor file,
    // while keeping both rows that carry the token.
    const second = muxFetch({ items: [dubbed, studio, other] })
    vi.stubGlobal('fetch', second.fetchMock)
    renderWithProviders(<MuxQueuePage />, { route: '/mux?donor=PLDUB' })

    await screen.findByTestId('mux-row-40')
    expect(screen.getByTestId('mux-row-42')).toBeInTheDocument()
    await waitFor(() => expect(screen.queryByTestId('mux-row-41')).not.toBeInTheDocument())
    expect(screen.getByTestId('queue-filter-count')).toHaveTextContent('Showing 2 of 3')
  })

  it('keeps a space typed into the target title field', async () => {
    const { fetchMock } = muxFetch({ items: [dubbed, studio, other] })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<MuxQueuePage />, { route: '/mux' })

    await screen.findByTestId('mux-row-42')
    const field = screen.getByLabelText('Target title')
    await user.type(field, 'The Office')

    // The space survives the URL round trip, so the field is not reset to
    // "TheOffice"...
    expect(field).toHaveValue('The Office')
    // ...and only the two-word title matches.
    await waitFor(() => expect(screen.queryByTestId('mux-row-40')).not.toBeInTheDocument())
    expect(screen.queryByTestId('mux-row-41')).not.toBeInTheDocument()
    expect(screen.getByTestId('mux-row-42')).toBeInTheDocument()
    expect(screen.getByTestId('queue-filter-count')).toHaveTextContent('Showing 1 of 3')
  })

  it('sorts by state in the declared order', async () => {
    const { fetchMock } = muxFetch({
      items: [
        queueItem({ id: 50, state: 'failed', can_start: false, can_dismiss: true }),
        queueItem({ id: 51, state: 'ready_for_review' }),
        queueItem({ id: 52, state: 'queued', can_start: false, can_cancel: true }),
        queueItem({ id: 53, state: 'held', can_start: false, can_cancel: true }),
      ],
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />, { route: '/mux?sort=state' })

    await screen.findByTestId('mux-row-50')
    const list = screen.getByTestId('mux-queue-list')
    await waitFor(() =>
      expect(
        within(list)
          .getAllByTestId(/^mux-row-/)
          .map((row) => row.getAttribute('data-testid')),
      ).toEqual(['mux-row-52', 'mux-row-53', 'mux-row-51', 'mux-row-50']),
    )
  })
})

describe('Mux Queue selection and bulk actions', () => {
  it('mux bulk start skips a manual row and marks the rest requested', async () => {
    // A manual ready row the server still reports as startable: the page sends
    // it and reports the server's skip rather than silently dropping it.
    const manualStartable = queueItem({
      id: 15,
      state: 'ready_for_review',
      manual: true,
      can_start: true,
    })
    const { fetchMock, postBodies } = muxFetch({
      items: [readyItem, manualStartable],
      onBulk: (_path, ids) => ({
        body: {
          results: ids.map((id) =>
            id === 15
              ? {
                  id,
                  outcome: 'skipped',
                  reason: 'this is a manual job: Publish it from the Studio instead',
                }
              : { id, outcome: 'applied', status: 'ready_for_review' },
          ),
        },
      }),
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<MuxQueuePage />, { route: '/mux' })

    await screen.findByTestId('mux-row-7')
    await user.click(screen.getByTestId('queue-select-all'))
    await user.click(screen.getByTestId('bulk-action-start'))

    const posts = postBodies.filter((entry) => entry.url.includes('/api/sync/jobs/bulk/mux'))
    expect(posts).toHaveLength(1)
    expect(posts[0].body).toEqual({ ids: [7, 15] })

    // One outcome per row, the manual refusal carrying the server's sentence.
    await waitFor(() =>
      expect(screen.getByTestId('bulk-result-summary')).toHaveTextContent(
        'Start: 1 applied, 1 skipped, 0 failed.',
      ),
    )
    expect(screen.getByTestId('bulk-result-15')).toHaveTextContent(
      'this is a manual job: Publish it from the Studio instead',
    )

    // The applied row reads Requested at once (optimistic), and its id left the
    // selection; the skipped manual row stayed selected.
    expect(
      within(screen.getByTestId('mux-row-7')).getByRole('button', { name: 'Requested' }),
    ).toBeDisabled()
    expect(
      within(screen.getByTestId('mux-row-15')).getByRole('link', {
        name: 'Publish in Sync Studio',
      }),
    ).toBeInTheDocument()
    await waitFor(() =>
      expect(screen.getByTestId('bulk-selection-count')).toHaveTextContent('1 selected job'),
    )
  })
})
