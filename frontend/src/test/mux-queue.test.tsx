import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import App from '../App'
import type { MuxQueueItem } from '../lib/api'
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
    language: 'pl',
    language_name: 'Polish',
    calculated_offset_ms: 120,
    verdict: 'ok',
    precision_ms: 10,
    state_reason: 'Analysis is ready; start the mux when you want it.',
    can_start: true,
    can_dismiss: false,
    requested: false,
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
})
const queuedItem = queueItem({
  id: 11,
  state: 'queued',
  calculated_offset_ms: 0,
  verdict: '',
  precision_ms: 0,
  state_reason: 'Waiting to be analysed.',
  can_start: false,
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

const emptySettings = { settings: { 'mux.options': { output_mode: 'replace' } } }

type MuxFetchOptions = {
  items?: MuxQueueItem[]
  settings?: Record<string, unknown>
  /** How a start or dismiss changes the listing the next GET serves. */
  onMutation?: (url: string, items: MuxQueueItem[]) => MuxQueueItem[]
}

/**
 * One fetch mock for the page: the queue read, the settings the switch reads,
 * and both actions. `calls` records the write requests in order.
 */
function muxFetch(options: MuxFetchOptions = {}) {
  let items = options.items ?? []
  const calls: string[] = []
  const putBodies: Record<string, unknown>[] = []
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    if (url.includes('/api/sync/queue') && isMethod(init, 'GET')) {
      return jsonResponse({ items })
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
    if (url.includes('/api/sync/jobs/') && isMethod(init, 'POST')) {
      calls.push(`POST ${url}`)
      if (options.onMutation) items = options.onMutation(url, items)
      return jsonResponse({ id: 0, ok: true })
    }
    return jsonResponse({ error: 'not found' }, 404)
  })
  return { fetchMock, calls, putBodies }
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

describe('Mux Queue rows', () => {
  it('renders the media identity, offset and state, and only the actions each row allows', async () => {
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
    expect(within(readyRow).getByRole('button', { name: 'Start mux' })).toBeInTheDocument()
    expect(within(readyRow).queryByRole('button', { name: 'Dismiss' })).toBeNull()

    const episodeRow = screen.getByTestId('mux-row-8')
    expect(within(episodeRow).getByText('The Office S1E2')).toBeInTheDocument()
    expect(within(episodeRow).getByTestId('mux-offset-8')).toHaveTextContent(
      '−1250 ms ± 0.5 ms',
    )
    expect(within(episodeRow).getByText('Muxing')).toBeInTheDocument()
    expect(within(episodeRow).queryByRole('button')).toBeNull()

    const failedRow = screen.getByTestId('mux-row-9')
    expect(within(failedRow).getByRole('button', { name: 'Dismiss' })).toBeInTheDocument()
    expect(within(failedRow).queryByRole('button', { name: 'Start mux' })).toBeNull()
    expect(within(failedRow).getByText('mkvmerge: boom')).toBeInTheDocument()

    const heldRow = screen.getByTestId('mux-row-10')
    expect(within(heldRow).getByText(/Waiting for tags/)).toBeInTheDocument()
    expect(within(heldRow).queryByRole('button')).toBeNull()

    expect(within(screen.getByTestId('mux-row-11')).queryByRole('button')).toBeNull()
    expect(within(screen.getByTestId('mux-row-12')).queryByRole('button')).toBeNull()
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
    await user.click(within(row).getByRole('button', { name: 'Start mux' }))

    await waitFor(() => {
      expect(within(screen.getByTestId('mux-row-7')).getByText('Muxing')).toBeInTheDocument()
    })
    expect(
      within(screen.getByTestId('mux-row-7')).queryByRole('button', { name: 'Start mux' }),
    ).toBeNull()
    expect(calls).toEqual(['POST /api/sync/jobs/7/mux'])
  })

  it('does not offer a second Start when the server still lists the row ready_for_review', async () => {
    const user = userEvent.setup()
    // The start request is durable: the listing keeps the row ready until the
    // worker claims it, so the refetch must not resurrect the button.
    const { fetchMock, calls } = muxFetch({ items: [readyItem] })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const row = await screen.findByTestId('mux-row-7')
    await user.click(within(row).getByRole('button', { name: 'Start mux' }))

    await waitFor(() => {
      expect(
        within(screen.getByTestId('mux-row-7')).getByRole('button', { name: 'Requested' }),
      ).toBeDisabled()
    })
    expect(
      within(screen.getByTestId('mux-row-7')).queryByRole('button', { name: 'Start mux' }),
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
    expect(within(row).queryByRole('button', { name: 'Start mux' })).toBeNull()
    expect(calls).toEqual([])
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

describe('Mux Queue process mode', () => {
  it('defaults to Manual, saves mux.options.process_mode and explains Automatic', async () => {
    const user = userEvent.setup()
    const { fetchMock, putBodies } = muxFetch()
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<MuxQueuePage />)

    const manual = await screen.findByRole('button', { name: 'manual' })
    expect(manual).toHaveAttribute('aria-pressed', 'true')
    expect(screen.getByRole('button', { name: 'automatic' })).toHaveAttribute(
      'aria-pressed',
      'false',
    )
    expect(screen.queryByTestId('process-mode-notice')).toBeNull()

    await user.click(screen.getByRole('button', { name: 'automatic' }))

    expect(await screen.findByTestId('process-mode-notice')).toHaveTextContent(
      'Automatic starts each mux as soon as its analysis is ready.',
    )
    expect(putBodies.at(-1)?.['mux.options']).toMatchObject({
      output_mode: 'replace',
      process_mode: 'automatic',
    })
    expect(screen.getByRole('button', { name: 'automatic' })).toHaveAttribute(
      'aria-pressed',
      'true',
    )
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
