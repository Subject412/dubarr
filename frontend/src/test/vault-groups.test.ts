import { createElement } from 'react'
import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { VaultItem } from '../lib/api'
import { attentionLabel, groupName, groupVaultTracks } from '../lib/vault'
import { VaultPage } from '../pages/Vault'
import { isMethod, jsonResponse, renderWithProviders } from './helpers'

/** One archived track; tests override only what the case is about. */
function track(overrides: Partial<VaultItem> = {}): VaultItem {
  return {
    id: 1,
    title: 'Shrek',
    media_type: 'movie',
    season_number: null,
    episode_number: null,
    filename: 'Shrek.2001.pl.mka',
    file_size: 1024,
    sha256: 'deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef',
    language: 'pl',
    variant: 'dubbing',
    codec: 'eac3',
    channels: '5.1',
    channel_count: 6,
    source_release_name: 'Shrek.2001.PL.DUB.mkv',
    created_at: '2026-11-22 10:00:00',
    folder: 'Shrek (2001)',
    path: 'Shrek (2001)/Shrek.2001.pl.mka',
    expected_path: '',
    location_state: 'in_place',
    path_shape: 'relative',
    missing: false,
    track_role: 'archival',
    ...overrides,
  }
}

/** The Shrek fixture: one movie folder, a dubbing that needs organising and a healthy subtitle. */
const SHREK = [
  track({ id: 1, filename: 'Shrek.2001.pl.mka' }),
  track({
    id: 2,
    filename: 'Shrek.2001.en.mka',
    language: 'en',
    variant: 'subtitles',
    path: 'Shrek (2001)/Shrek.2001.en.mka',
    expected_path: 'movies/Shrek (2001)/Shrek (2001) [Subtitles EAC3 5.1].en.mka',
    location_state: 'needs_organise',
  }),
]

function mockVault(items: VaultItem[]) {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.endsWith('/api/vault') && isMethod(init, 'GET')) {
        return jsonResponse({ items, needs_organise: 1, no_arr_target: 0, outside_media_roots: 0 })
      }
      if (url.includes('/api/vault/organise/runs') && isMethod(init, 'GET')) {
        return jsonResponse({ items: [] })
      }
      return jsonResponse({ error: 'unexpected' }, 404)
    }),
  )
}

describe('groupVaultTracks', () => {
  it('packs two Shrek tracks into one Shrek (2001) group, sorted by file name', () => {
    const groups = groupVaultTracks(SHREK)

    expect(groups).toHaveLength(1)
    expect(groups[0].folder).toBe('Shrek (2001)')
    expect(groups[0].name).toBe('Shrek (2001)')
    expect(groups[0].items.map((item) => item.filename)).toEqual([
      'Shrek.2001.en.mka',
      'Shrek.2001.pl.mka',
    ])
    // The roll-up names only the attention the group actually carries.
    expect(groups[0].attention).toEqual([
      { state: 'needs_organise', label: 'Needs organising', count: 1 },
    ])
  })

  it('puts folderless tracks in a Vault root group that sorts before every folder', () => {
    const groups = groupVaultTracks([
      track({ id: 1, folder: 'Shrek (2001)' }),
      track({ id: 2, folder: '', path: 'loose.pl.mka' }),
    ])

    expect(groups.map((group) => [group.folder, group.name])).toEqual([
      ['', 'Vault root'],
      ['Shrek (2001)', 'Shrek (2001)'],
    ])
    expect(groupName('series/Show/Season 01')).toBe('Season 01')
    expect(groupName('')).toBe('Vault root')
  })

  it('translates every attention state to a badge word, and in_place to none', () => {
    expect(attentionLabel('needs_organise')).toBe('Needs organising')
    expect(attentionLabel('no_arr_target')).toBe('No library match')
    expect(attentionLabel('outside_media_roots')).toBe('Outside the library folders')
    expect(attentionLabel('in_place')).toBeNull()
    // A newer server's unknown code stays quiet rather than showing a raw value.
    expect(attentionLabel('something_new')).toBeNull()
  })
})

describe('the grouped Library page', () => {
  it('renders one Shrek group with two rows and no digest or retired label', async () => {
    const user = userEvent.setup()
    mockVault(SHREK)
    renderWithProviders(createElement(VaultPage), { route: '/vault' })

    expect(screen.getByRole('heading', { name: 'Library', level: 1 })).toBeInTheDocument()

    const groups = await screen.findAllByTestId(/^vault-group-/)
    expect(groups).toHaveLength(1)
    const group = groups[0]
    expect(within(group).getByText('Shrek (2001)')).toBeInTheDocument()
    expect(within(group).getByText('2 tracks')).toBeInTheDocument()
    expect(within(group).getByText('Needs organising (1)')).toBeInTheDocument()

    await user.click(within(group).getByRole('button'))
    const rows = within(group).getAllByTestId(/^vault-item-/)
    expect(rows).toHaveLength(2)
    // Only the row that needs attention carries a badge (the subtitle sorts first).
    expect(within(rows[0]).getByText('Needs organising')).toBeInTheDocument()
    expect(within(rows[1]).queryByText('Needs organising')).toBeNull()

    expect(screen.queryByText(/sha-?256/i)).toBeNull()
    expect(screen.queryByText(/deadbeef/)).toBeNull()
    expect(screen.queryByText(/in place/i)).toBeNull()
  })
})
