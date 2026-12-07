import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { VaultPage } from '../pages/Vault'
import { isMethod, jsonResponse, renderWithProviders } from '../test/helpers'

const ITEMS = {
  items: [
    {
      id: 1,
      title: 'Shrek',
      media_type: 'movie',
      season_number: null,
      episode_number: null,
      filename: 'Shrek.2001.pl.mka',
      file_size: 1024,
      sha256: 'aaaa1111',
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
      location_state: 'needs_organise',
      path_shape: 'legacy_absolute',
    },
    {
      id: 2,
      title: 'Untargeted',
      media_type: 'movie',
      season_number: null,
      episode_number: null,
      filename: 'x.pl.mka',
      file_size: 1024,
      sha256: 'bbbb2222',
      language: 'pl',
      variant: 'dubbing',
      codec: 'eac3',
      channels: '5.1',
      channel_count: 6,
      source_release_name: '',
      created_at: '2026-11-22 09:00:00',
      folder: 'movies/Untargeted (1999)',
      path: 'movies/Untargeted (1999)/x.pl.mka',
      expected_path: '',
      location_state: 'no_arr_target',
      path_shape: 'relative',
    },
    {
      id: 3,
      title: 'Elsewhere',
      media_type: 'movie',
      season_number: null,
      episode_number: null,
      filename: 'x.pl.mka',
      file_size: 1024,
      sha256: 'cccc3333',
      language: 'pl',
      variant: 'dubbing',
      codec: 'eac3',
      channels: '5.1',
      channel_count: 6,
      source_release_name: '',
      created_at: '2026-11-22 08:00:00',
      folder: 'Elsewhere (2020)',
      path: 'Elsewhere (2020)/x.pl.mka',
      expected_path: '',
      location_state: 'outside_media_roots',
      path_shape: 'relative',
    },
  ],
  needs_organise: 1,
  no_arr_target: 1,
  outside_media_roots: 1,
}

const PLAN = {
  plan_id: 'sha256:abc123',
  expires_at: '2026-11-29T20:15:00Z',
  files: [
    {
      track_id: 7,
      media_id: 3,
      source: 'tvseries/Show/one.pl.mka',
      destination: 'tvseries/Show/Season 01/Show - S01E01.pl.mka',
      changed: true,
      skip: false,
      reason: 'folder_moved',
      conflict: null,
    },
    {
      track_id: 8,
      media_id: 4,
      source: 'movies/Untargeted (1999)/x.pl.mka',
      destination: '',
      changed: false,
      skip: true,
      reason: 'no_arr_target',
      conflict: null,
    },
    {
      track_id: 9,
      media_id: 5,
      source: 'Elsewhere (2020)/x.pl.mka',
      destination: '',
      changed: false,
      skip: true,
      reason: 'outside_media_roots',
      conflict: null,
    },
    {
      track_id: 10,
      media_id: 6,
      source: 'movies/Both (1999)/Both.pl.mka',
      destination: 'movies/Both (1999)/Both.pl.mka',
      changed: false,
      skip: false,
      reason: 'path_shape',
      conflict: null,
    },
  ],
  titles: [
    {
      media_id: 3,
      title: 'Show',
      media_type: 'series',
      from_folder: 'tvseries/Show',
      to_folder: 'tvseries/Show/Season 01',
      track_ids: [7],
      state: 'folder_moved',
    },
  ],
  warnings: [
    { kind: 'shared_folder', folder: 'movies/Twin (2000)', media_ids: [11, 12] },
  ],
  conflicts: [],
  impact: {
    renamed: 1,
    unchanged: 0,
    skipped: 2,
    rewritten_paths: 1,
    jobs_referencing_tracks: 0,
    jobs_blocked: 0,
    library_rows_affected: 0,
  },
}

function mockVault(itemsBody: unknown = ITEMS, plan: unknown = PLAN) {
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    if (url.includes('/api/vault/organise/preview') && isMethod(init, 'POST')) {
      return jsonResponse(plan)
    }
    if (url.includes('/api/vault/organise/runs') && isMethod(init, 'GET')) {
      return jsonResponse({ items: [] })
    }
    if (url.endsWith('/api/vault') && isMethod(init, 'GET')) {
      return jsonResponse(itemsBody)
    }
    return jsonResponse({ error: 'unexpected' }, 404)
  })
  vi.stubGlobal('fetch', fetchMock)
  return fetchMock
}

describe('vault arr layout (P4)', () => {
  it('groups each track under its folder and badges only what needs attention', async () => {
    const user = userEvent.setup()
    mockVault()
    renderWithProviders(<VaultPage />, { route: '/vault' })

    const summary = await screen.findByTestId('vault-location-summary')
    expect(within(summary).getByText('1 track needs organising.')).toBeInTheDocument()
    expect(within(summary).getByText('1 track has no arr target and will not be moved.')).toBeInTheDocument()
    expect(within(summary).getByText('1 track is outside your media roots.')).toBeInTheDocument()

    // Groups start collapsed; the header carries the folder path and the roll-up.
    const shrekGroup = screen.getByTestId('vault-group-Shrek (2001)')
    const shrekHeader = within(shrekGroup).getByRole('button')
    expect(shrekHeader).toHaveAttribute('aria-expanded', 'false')
    expect(within(shrekGroup).getByText('Needs organising (1)')).toBeInTheDocument()
    await user.click(shrekHeader)
    expect(shrekHeader).toHaveAttribute('aria-expanded', 'true')

    const needsOrganise = within(shrekGroup).getByTestId('vault-item-1')
    expect(within(needsOrganise).getByText('Needs organising')).toBeInTheDocument()
    expect(within(needsOrganise).getByTitle(/projected path differs/)).toBeInTheDocument()
    expect(within(needsOrganise).getByText('Shrek (2001)/Shrek.2001.pl.mka')).toBeInTheDocument()
    // The table shows the vault-relative path, never the absolute one.
    expect(within(needsOrganise).queryByText(/^\/vault\//)).toBeNull()

    const noTargetGroup = screen.getByTestId('vault-group-movies/Untargeted (1999)')
    expect(within(noTargetGroup).getByText('No library match (1)')).toBeInTheDocument()
    await user.click(within(noTargetGroup).getByRole('button'))
    const noTarget = within(noTargetGroup).getByTestId('vault-item-2')
    expect(within(noTarget).getByText('No library match')).toBeInTheDocument()
    expect(within(noTarget).getByTitle(/no file for this track/)).toBeInTheDocument()

    const outsideGroup = screen.getByTestId('vault-group-Elsewhere (2020)')
    expect(within(outsideGroup).getByText('Outside the library folders (1)')).toBeInTheDocument()
    await user.click(within(outsideGroup).getByRole('button'))
    const outside = within(outsideGroup).getByTestId('vault-item-3')
    expect(within(outside).getByText('Outside the library folders')).toBeInTheDocument()
    expect(within(outside).getByTitle(/Settings → Radarr/)).toBeInTheDocument()
  })

  it('renders a skipped row, a title group and the path_shape note in a plan', async () => {
    const user = userEvent.setup()
    mockVault()
    renderWithProviders(<VaultPage />, { route: '/vault' })

    await user.click(await screen.findByRole('button', { name: 'More vault actions' }))
    const actions = await screen.findByRole('menu', { name: 'More vault actions' })
    await user.click(within(actions).getByRole('menuitem', { name: 'Preview changes' }))
    await screen.findByRole('table', { name: 'Planned renames' })

    // The folder-level move is grouped by title, with the folder line.
    const group = screen.getByTestId('plan-title-3')
    expect(within(group).getByText('tvseries/Show')).toBeInTheDocument()
    expect(within(group).getByText('tvseries/Show/Season 01')).toBeInTheDocument()
    expect(within(group).getByText(/folder moves/i)).toBeInTheDocument()
    expect(within(group).getByText(/Tracks 7/)).toBeInTheDocument()

    // A skipped row is visible and says why it will not move.
    const skipped = screen.getByTestId('plan-row-8')
    expect(within(skipped).getByText('No arr target')).toBeInTheDocument()
    expect(within(skipped).getByText(/has no file for this track/)).toBeInTheDocument()

    const outside = screen.getByTestId('plan-row-9')
    expect(within(outside).getByText('Outside media roots')).toBeInTheDocument()
    expect(within(outside).getByText(/outside your media roots/i)).toBeInTheDocument()

    // A path-shape row is not a move: its file stays and its stored path is
    // rewritten relative.
    const pathOnly = screen.getByTestId('plan-row-10')
    expect(within(pathOnly).getByText('Path only')).toBeInTheDocument()
    expect(within(pathOnly).getByText(/only the stored path is rewritten/)).toBeInTheDocument()

    // The summary counts skipped rows and rewrites; the warning is advisory.
    expect(screen.getByText(/2 tracks are skipped/)).toBeInTheDocument()
    expect(screen.getByText(/1 stored path will be rewritten/)).toBeInTheDocument()
    const warnings = screen.getByTestId('organise-warnings')
    expect(within(warnings).getByText(/movies\/Twin \(2000\)/)).toBeInTheDocument()
    expect(within(warnings).getByText(/11, 12/)).toBeInTheDocument()

    // The single move makes the plan applicable.
    await user.click(await screen.findByRole('button', { name: 'More vault actions' }))
    const applyMenu = await screen.findByRole('menu', { name: 'More vault actions' })
    expect(within(applyMenu).getByRole('menuitem', { name: 'Apply 1 rename' })).toBeEnabled()
  })
})
