import { createElement } from 'react'
import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { VaultItem } from '../lib/api'
import {
  attentionLabel,
  groupName,
  groupVaultTree,
  groupVaultTracks,
  seriesParts,
} from '../lib/vault'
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

/** One archived episode in a projected `root/series/season` folder. */
function episode(
  folder: string,
  filename: string,
  overrides: Partial<VaultItem> = {},
): VaultItem {
  return track({
    media_type: 'series',
    title: 'Show',
    folder,
    path: `${folder}/${filename}`,
    filename,
    ...overrides,
  })
}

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
    // The leaf helper stays the season label; the series split is a separate helper.
    expect(seriesParts('series/Show/Season 01')).toEqual({
      folder: 'series/Show',
      name: 'Show',
      season: 'Season 01',
    })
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

describe('seriesParts', () => {
  it('derives the series folder, series name and season label from a mirrored folder', () => {
    expect(seriesParts('tvseries/The Smurfs 1981/Season 1')).toEqual({
      folder: 'tvseries/The Smurfs 1981',
      name: 'The Smurfs 1981',
      season: 'Season 1',
    })
  })

  it('derives from the root prefix, not a hard-coded tvseries name', () => {
    expect(seriesParts('tv/The Smurfs 1981/Season 2')).toEqual({
      folder: 'tv/The Smurfs 1981',
      name: 'The Smurfs 1981',
      season: 'Season 2',
    })
  })

  it('returns null when the folder has no season level or is a legacy absolute path', () => {
    expect(seriesParts('tvseries/Show')).toBeNull()
    expect(seriesParts('')).toBeNull()
    expect(seriesParts('/mnt/legacy/Show/Season 1')).toBeNull()
  })

  it('keeps the nested remainder in the season label', () => {
    expect(seriesParts('tvseries/Show/Season 1/Extras')?.season).toBe('Season 1/Extras')
  })
})

describe('groupVaultTree', () => {
  it('folds two seasons of one series into one series node in folder order', () => {
    const tree = groupVaultTree([
      episode('tvseries/Show/Season 2', 'Show.S02E01.pl.mka', { season_number: 2 }),
      episode('tvseries/Show/Season 1', 'Show.S01E01.pl.mka', { season_number: 1 }),
    ])

    expect(tree).toHaveLength(1)
    const node = tree[0]
    if (node.kind !== 'series') throw new Error('expected a series node')
    expect(node.folder).toBe('tvseries/Show')
    expect(node.name).toBe('Show')
    expect(node.seasons.map((season) => season.name)).toEqual(['Season 1', 'Season 2'])
    expect(node.seasons.map((season) => season.group.folder)).toEqual([
      'tvseries/Show/Season 1',
      'tvseries/Show/Season 2',
    ])
    expect(node.items).toHaveLength(2)
  })

  it('keeps two different series with a Season 1 as two top-level nodes', () => {
    const tree = groupVaultTree([
      episode('tvseries/The Smurfs 1981/Season 1', 'The.Smurfs.S01E01.pl.mka'),
      episode('tvseries/ALF 1986/Season 1', 'ALF.S01E01.pl.mka'),
    ])

    expect(tree.map((node) => (node.kind === 'series' ? node.folder : node.group.folder))).toEqual([
      'tvseries/ALF 1986',
      'tvseries/The Smurfs 1981',
    ])
    const alf = tree[0]
    const smurfs = tree[1]
    if (alf.kind !== 'series' || smurfs.kind !== 'series') throw new Error('expected two series')
    expect(alf.seasons.map((season) => season.name)).toEqual(['Season 1'])
    expect(smurfs.seasons.map((season) => season.name)).toEqual(['Season 1'])
    expect(alf.seasons[0].group.folder).toBe('tvseries/ALF 1986/Season 1')
    expect(smurfs.seasons[0].group.folder).toBe('tvseries/The Smurfs 1981/Season 1')
  })

  it('keeps movie folders as flat leaf groups', () => {
    const tree = groupVaultTree([track({ folder: 'movies/Shrek (2001)' })])

    expect(tree).toHaveLength(1)
    const node = tree[0]
    expect(node.kind).toBe('folder')
    if (node.kind !== 'folder') throw new Error('expected a folder node')
    expect(node.group.name).toBe('Shrek (2001)')
  })

  it('rolls attention up from the seasons to the series', () => {
    const tree = groupVaultTree([
      episode('tvseries/Show/Season 1', 'Show.S01E01.pl.mka', {
        location_state: 'needs_organise',
      }),
      episode('tvseries/Show/Season 2', 'Show.S02E01.pl.mka', {
        location_state: 'no_arr_target',
      }),
    ])

    const node = tree[0]
    if (node.kind !== 'series') throw new Error('expected a series node')
    expect(node.attention).toEqual([
      { state: 'needs_organise', label: 'Needs organising', count: 1 },
      { state: 'no_arr_target', label: 'No library match', count: 1 },
    ])
  })

  it('leaves a series folder with no season level flat', () => {
    const tree = groupVaultTree([episode('tvseries/Show', 'Show.S01E01.pl.mka')])

    const node = tree[0]
    expect(node.kind).toBe('folder')
    if (node.kind !== 'folder') throw new Error('expected a folder node')
    expect(node.group.name).toBe('Show')
  })

  it('leaves a folder of mixed media types flat', () => {
    const tree = groupVaultTree([
      episode('tvseries/Show/Season 1', 'Show.S01E01.pl.mka'),
      track({ folder: 'tvseries/Show/Season 1' }),
    ])

    const node = tree[0]
    expect(node.kind).toBe('folder')
    if (node.kind !== 'folder') throw new Error('expected a folder node')
    expect(node.group.folder).toBe('tvseries/Show/Season 1')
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
