import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { VaultPage } from '../pages/Vault'
import { isMethod, jsonResponse, renderWithProviders } from '../test/helpers'
import type { VaultTrackHistoryEvent } from '../lib/api'

const ITEM = {
  id: 7,
  title: 'Shrek',
  media_type: 'movie' as const,
  season_number: null,
  episode_number: null,
  filename: 'Shrek.2001.pl.mka',
  file_size: 1024,
  sha256: '0123456789abcdef',
  language: 'pl',
  variant: 'dubbing',
  codec: 'eac3',
  channels: '5.1',
  channel_count: 6,
  source_release_name: 'Shrek.2001.PL.DUB.mkv',
  created_at: '2026-11-22 10:00:00',
  folder: 'Shrek (2001)',
  path: 'Shrek (2001)/Shrek.2001.pl.mka',
  expected_path: 'movies/Shrek (2001)/Shrek (2001) [Dubbing EAC3 5.1].pl.mka',
  location_state: 'in_place' as const,
  path_shape: 'relative' as const,
}

const TRACKS = { items: [ITEM], needs_organise: 0, no_arr_target: 0, outside_media_roots: 0 }

const EVENTS: VaultTrackHistoryEvent[] = [
  {
    kind: 'muxed',
    id: 5,
    at: '2026-12-04 12:00:00',
    status: 'completed',
    related_path: 'Film.mkv',
    ref_id: 5,
  },
  {
    kind: 'replaced',
    id: 4,
    at: '2026-12-03 11:00:00',
    status: 'needs_attention',
    reason: 'the new audio has fewer channels',
    old_sha256: 'aaaaaaaaaaaaaaaa',
    new_sha256: 'bbbbbbbbbbbbbbbb',
    ref_id: 4,
  },
  {
    kind: 'organised',
    id: 3,
    at: '2026-12-02 10:00:00',
    status: 'renamed',
    path: 'Shrek.2001.pl.mka',
    related_path: 'Shrek (2001)/Shrek (2001) [Dubbing EAC3 5.1].pl.mka',
    actor: 'alice',
    ref_id: 12,
  },
  {
    kind: 'archived',
    id: 2,
    at: '2026-12-01 09:00:00',
    status: 'completed',
    donor: 'Shrek.2001.PL.DUB.mkv',
    ref_id: 9,
  },
]

type HistoryAnswer = Response | Promise<Response>

function historyBody(items: VaultTrackHistoryEvent[], truncated = false) {
  return jsonResponse({ items, truncated })
}

function mockHistory(answer: (call: number) => HistoryAnswer) {
  let calls = 0
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    if (url.includes('/api/vault/tracks/7/history') && isMethod(init, 'GET')) {
      calls += 1
      return answer(calls)
    }
    if (url.endsWith('/api/vault') && isMethod(init, 'GET')) {
      return jsonResponse(TRACKS)
    }
    if (url.includes('/api/vault/organise/runs') && isMethod(init, 'GET')) {
      return jsonResponse({ items: [] })
    }
    return jsonResponse({ error: 'unexpected' }, 404)
  })
  vi.stubGlobal('fetch', fetchMock)
  return {
    fetchMock,
    historyCalls: () => calls,
    requests: () =>
      fetchMock.mock.calls.filter(([url]) => String(url).includes('/tracks/7/history')),
  }
}

async function openHistory(user: ReturnType<typeof userEvent.setup>) {
  renderWithProviders(<VaultPage />, { route: '/vault' })
  const group = await screen.findByTestId('vault-group-Shrek (2001)')
  await user.click(within(group).getAllByRole('button')[0]!)
  await user.click(within(group).getByRole('button', { name: 'History for Shrek.2001.pl.mka' }))
  return screen.findByRole('dialog', { name: 'Shrek.2001.pl.mka' })
}

describe('per-track vault history (#325)', () => {
  it('renders labels and facts in the server order, one request per open', async () => {
    const user = userEvent.setup()
    const mock = mockHistory(() => historyBody(EVENTS))
    const dialog = await openHistory(user)

    // The path and the language/variant badges describe the track.
    expect(within(dialog).getByText('Shrek (2001)/Shrek.2001.pl.mka')).toBeInTheDocument()
    expect(within(dialog).getByText('pl')).toBeInTheDocument()
    expect(within(dialog).getByText('dubbing')).toBeInTheDocument()

    await within(dialog).findByText('Muxed')
    expect(within(dialog).getByText('Into')).toBeInTheDocument()
    expect(within(dialog).getByText('Film.mkv')).toBeInTheDocument()
    expect(within(dialog).getByText('Job #5')).toBeInTheDocument()

    expect(within(dialog).getByText('Replacement needs attention')).toBeInTheDocument()
    expect(within(dialog).getByText('the new audio has fewer channels')).toBeInTheDocument()
    expect(within(dialog).getByText(/aaaaaaaaaaaa…/)).toBeInTheDocument()
    expect(within(dialog).getByText(/bbbbbbbbbbbb…/)).toBeInTheDocument()

    expect(within(dialog).getByText('Reorganised')).toBeInTheDocument()
    expect(within(dialog).getByText(/Shrek \(2001\)\/Shrek \(2001\)/)).toBeInTheDocument()
    expect(within(dialog).getByText('Run #12 · by alice')).toBeInTheDocument()

    expect(within(dialog).getByText('Archived')).toBeInTheDocument()
    expect(within(dialog).getByText('Shrek.2001.PL.DUB.mkv')).toBeInTheDocument()

    // The server's newest-first order is rendered as-is.
    const rows = within(dialog)
      .getAllByRole('listitem')
      .map((row) => row.textContent ?? '')
    expect(rows).toHaveLength(4)
    expect(rows[0]).toContain('Muxed')
    expect(rows[1]).toContain('Replacement needs attention')
    expect(rows[2]).toContain('Reorganised')
    expect(rows[3]).toContain('Archived')

    // The endpoint's default limit applies: the client sends no limit.
    expect(mock.historyCalls()).toBe(1)
    expect(mock.requests()).toHaveLength(1)
    expect(String(mock.requests()[0]![0])).toContain('/api/vault/tracks/7/history')
    expect(String(mock.requests()[0]![0])).not.toContain('limit=')

    // Closing and opening the modal again is a second, fresh request.
    await user.click(within(dialog).getByRole('button', { name: 'Close' }))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    const group = screen.getByTestId('vault-group-Shrek (2001)')
    await user.click(within(group).getByRole('button', { name: 'History for Shrek.2001.pl.mka' }))
    await screen.findByRole('dialog', { name: 'Shrek.2001.pl.mka' })
    await waitFor(() => expect(mock.historyCalls()).toBe(2))
  })

  it('labels a failed and a cancelled mux, an unrecorded donor, and unknown values raw', async () => {
    const user = userEvent.setup()
    mockHistory(() =>
      historyBody([
        {
          kind: 'replaced',
          id: 9,
          at: '2026-12-05 13:00:00',
          status: 'completed',
          old_sha256: 'cccccccccccccccc',
          new_sha256: 'dddddddddddddddd',
          ref_id: 9,
        },
        {
          kind: 'muxed',
          id: 8,
          at: '2026-12-05 12:00:00',
          status: 'failed',
          related_path: 'Broken.mkv',
          reason: 'mkvmerge refused the stream',
          ref_id: 8,
        },
        {
          kind: 'muxed',
          id: 7,
          at: '2026-12-05 11:00:00',
          status: 'cancelled',
          related_path: 'Stopped.mkv',
          ref_id: 7,
        },
        {
          kind: 'archived',
          id: 6,
          at: '2026-12-05 10:00:00',
          status: 'completed',
          donor: '',
          ref_id: 6,
        },
        {
          kind: 'mystery',
          id: 5,
          at: '2026-12-05 09:00:00',
          status: 'weird',
          ref_id: 5,
        },
      ]),
    )
    const dialog = await openHistory(user)

    expect(await within(dialog).findByText('Audio replaced')).toBeInTheDocument()
    expect(within(dialog).getByText('Mux failed')).toBeInTheDocument()
    expect(within(dialog).getByText('mkvmerge refused the stream')).toBeInTheDocument()
    expect(within(dialog).getByText('Mux cancelled')).toBeInTheDocument()
    expect(within(dialog).getByText('an unrecorded donor')).toBeInTheDocument()
    // An unknown kind/status is shown raw instead of crashing or guessing.
    expect(within(dialog).getByText('mystery')).toBeInTheDocument()
    expect(within(dialog).getByText(/weird/)).toBeInTheDocument()
  })

  it('shows a spinner while loading', async () => {
    const user = userEvent.setup()
    let release = () => {}
    const gate = new Promise<void>((resolve) => {
      release = resolve
    })
    mockHistory(async () => {
      await gate
      return historyBody(EVENTS)
    })
    const dialog = await openHistory(user)

    expect(within(dialog).getByRole('status')).toHaveTextContent('Loading history')
    release()
    expect(await within(dialog).findByText('Archived')).toBeInTheDocument()
  })

  it('offers Try again on an error and renders the events once the retry lands', async () => {
    const user = userEvent.setup()
    mockHistory((call) =>
      call === 1
        ? jsonResponse({ error: 'history unavailable' }, 500)
        : historyBody([EVENTS[3]!]),
    )
    const dialog = await openHistory(user)

    expect(await within(dialog).findByText('history unavailable')).toBeInTheDocument()
    await user.click(within(dialog).getByRole('button', { name: 'Try again' }))
    expect(await within(dialog).findByText('Archived')).toBeInTheDocument()
    expect(within(dialog).queryByText('history unavailable')).toBeNull()
  })

  it('shows the empty sentence when the track has no events', async () => {
    const user = userEvent.setup()
    mockHistory(() => historyBody([]))
    const dialog = await openHistory(user)

    expect(
      await within(dialog).findByText('No recorded history for this file yet.'),
    ).toBeInTheDocument()
    expect(within(dialog).queryByRole('list')).toBeNull()
  })

  it('notes how many events the server truncated to', async () => {
    const user = userEvent.setup()
    mockHistory(() => historyBody(EVENTS.slice(0, 2), true))
    const dialog = await openHistory(user)

    expect(
      await within(dialog).findByText('Showing the most recent 2 events.'),
    ).toBeInTheDocument()
  })
})
