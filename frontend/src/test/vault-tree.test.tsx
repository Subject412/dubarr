import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { VaultItem } from '../lib/api'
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

/** One archived episode in a projected `root/series/season` folder. */
function episode(
  folder: string,
  filename: string,
  overrides: Partial<VaultItem> = {},
): VaultItem {
  return track({
    media_type: 'series',
    title: 'Show',
    season_number: 1,
    episode_number: 1,
    folder,
    path: `${folder}/${filename}`,
    filename,
    ...overrides,
  })
}

/**
 * The fixtures the tree is about: two one-season series that both have a
 * `Season 1`, one two-season series, one movie, and a series folder with no
 * season level (Sonarr season folders off) that must stay flat.
 */
const ITEMS: VaultItem[] = [
  episode('tvseries/The Smurfs 1981/Season 1', 'The.Smurfs.S01E01.pl.mka', {
    id: 1,
    title: 'The Smurfs 1981',
  }),
  episode('tvseries/ALF 1986/Season 1', 'ALF.S01E01.pl.mka', {
    id: 2,
    title: 'ALF 1986',
    location_state: 'needs_organise',
  }),
  episode('tvseries/Bluey 2018/Season 1', 'Bluey.S01E01.pl.mka', { id: 3, title: 'Bluey 2018' }),
  episode('tvseries/Bluey 2018/Season 2', 'Bluey.S02E01.pl.mka', {
    id: 4,
    title: 'Bluey 2018',
    season_number: 2,
    location_state: 'no_arr_target',
  }),
  track({
    id: 5,
    title: 'Shrek',
    folder: 'movies/Shrek (2001)',
    path: 'movies/Shrek (2001)/Shrek.2001.pl.mka',
  }),
  episode('tvseries/Show', 'Show.S01E01.pl.mka', { id: 6, title: 'Show' }),
]

function mockVault(items: VaultItem[] = ITEMS) {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.endsWith('/api/vault') && isMethod(init, 'GET')) {
        return jsonResponse({ items, needs_organise: 1, no_arr_target: 1, outside_media_roots: 0 })
      }
      return jsonResponse({ error: 'unexpected' }, 404)
    }),
  )
}

describe('the vault Library tree', () => {
  it('opens as one collapsed heading per series, with no bare Season 1 at the top level', async () => {
    mockVault()
    renderWithProviders(<VaultPage />, { route: '/vault' })

    const series = await screen.findAllByTestId(/^vault-series-/)
    expect(series.map((node) => node.getAttribute('data-testid'))).toEqual([
      'vault-series-tvseries/ALF 1986',
      'vault-series-tvseries/Bluey 2018',
      'vault-series-tvseries/The Smurfs 1981',
    ])
    for (const node of series) {
      expect(within(node).getByRole('button')).toHaveAttribute('aria-expanded', 'false')
    }
    // Both levels default collapsed, so no season heading is rendered yet and a
    // bare "Season 1" can never be confused with the series title.
    expect(screen.queryAllByRole('heading', { level: 3 })).toEqual([])
    expect(screen.queryByText('Season 1')).toBeNull()
    expect(screen.getByRole('heading', { level: 2, name: /The Smurfs 1981/ })).toBeInTheDocument()
  })

  it('expands a series to its seasons and a season to its set rows', async () => {
    const user = userEvent.setup()
    mockVault()
    renderWithProviders(<VaultPage />, { route: '/vault' })

    const series = await screen.findByTestId('vault-series-tvseries/The Smurfs 1981')
    await user.click(within(series).getByRole('button'))

    const season = within(series).getByTestId('vault-group-tvseries/The Smurfs 1981/Season 1')
    expect(within(season).getByRole('heading', { level: 3, name: /Season 1/ })).toBeInTheDocument()
    expect(within(season).getByRole('button')).toHaveAttribute('aria-expanded', 'false')

    await user.click(within(season).getByRole('button'))
    const row = within(season).getByTestId('vault-item-1')
    expect(within(row).getByText('The.Smurfs.S01E01.pl.mka')).toBeInTheDocument()
  })

  it('keeps two series with a Season 1 distinguishable from their series headings', async () => {
    const user = userEvent.setup()
    mockVault()
    renderWithProviders(<VaultPage />, { route: '/vault' })

    const alf = await screen.findByTestId('vault-series-tvseries/ALF 1986')
    const smurfs = screen.getByTestId('vault-series-tvseries/The Smurfs 1981')
    await user.click(within(alf).getByRole('button'))
    await user.click(within(smurfs).getByRole('button'))

    expect(within(alf).getByRole('heading', { level: 2, name: /ALF 1986/ })).toBeInTheDocument()
    expect(within(smurfs).getByRole('heading', { level: 2, name: /The Smurfs 1981/ })).toBeInTheDocument()

    const alfSeason = within(alf).getByTestId('vault-group-tvseries/ALF 1986/Season 1')
    const smurfsSeason = within(smurfs).getByTestId('vault-group-tvseries/The Smurfs 1981/Season 1')
    expect(within(alfSeason).getByText('Season 1')).toBeInTheDocument()
    expect(within(smurfsSeason).getByText('Season 1')).toBeInTheDocument()
    // The season toggle's accessible name carries its series, so it is not an
    // ambiguous "Season 1" when reached directly by keyboard or a screen reader.
    expect(within(alfSeason).getByRole('button').textContent).toContain('ALF 1986')
    expect(within(smurfsSeason).getByRole('button').textContent).toContain('The Smurfs 1981')
    // Neither series contains the other's rows.
    expect(within(alf).queryByText(/The Smurfs 1981/)).toBeNull()
    expect(within(smurfs).queryByText(/ALF 1986/)).toBeNull()
  })

  it('shows the full relative folder path in the series and season headings', async () => {
    const user = userEvent.setup()
    mockVault()
    renderWithProviders(<VaultPage />, { route: '/vault' })

    const smurfs = await screen.findByTestId('vault-series-tvseries/The Smurfs 1981')
    expect(within(smurfs).getByText('tvseries/The Smurfs 1981')).toBeInTheDocument()

    await user.click(within(smurfs).getByRole('button'))
    const season = within(smurfs).getByTestId('vault-group-tvseries/The Smurfs 1981/Season 1')
    expect(within(season).getByText('tvseries/The Smurfs 1981/Season 1')).toBeInTheDocument()
  })

  it('opens and closes a series with the keyboard and wires aria-expanded to aria-controls', async () => {
    const user = userEvent.setup()
    mockVault()
    renderWithProviders(<VaultPage />, { route: '/vault' })

    const series = await screen.findByTestId('vault-series-tvseries/Bluey 2018')
    const toggle = within(series).getByRole('button')
    toggle.focus()
    expect(toggle).toHaveFocus()

    await user.keyboard('{Enter}')
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
    const body = document.getElementById(toggle.getAttribute('aria-controls') ?? '')
    expect(body).not.toBeNull()
    expect(
      body?.contains(within(series).getByTestId('vault-group-tvseries/Bluey 2018/Season 1')),
    ).toBe(true)

    await user.keyboard('{Enter}')
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    expect(document.getElementById(toggle.getAttribute('aria-controls') ?? '')).toBeNull()

    // Space is the other native activation key.
    await user.keyboard(' ')
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
  })

  it('shows the series track count and attention roll-up while collapsed', async () => {
    mockVault()
    renderWithProviders(<VaultPage />, { route: '/vault' })

    const bluey = await screen.findByTestId('vault-series-tvseries/Bluey 2018')
    expect(within(bluey).getByText('2 seasons · 2 tracks')).toBeInTheDocument()
    expect(within(bluey).getByText('No library match (1)')).toBeInTheDocument()

    const alf = screen.getByTestId('vault-series-tvseries/ALF 1986')
    expect(within(alf).getByText('1 season · 1 track')).toBeInTheDocument()
    expect(within(alf).getByText('Needs organising (1)')).toBeInTheDocument()
    // The season badge is not rendered until its series is opened.
    expect(within(bluey).queryByText('Needs organising (1)')).toBeNull()
  })

  it('keeps a movie folder as one flat collapsible heading', async () => {
    const user = userEvent.setup()
    mockVault()
    renderWithProviders(<VaultPage />, { route: '/vault' })

    const movie = await screen.findByTestId('vault-group-movies/Shrek (2001)')
    expect(screen.queryByTestId('vault-series-movies/Shrek (2001)')).toBeNull()
    expect(
      within(movie).getByRole('heading', { level: 2, name: /Shrek \(2001\)/ }),
    ).toBeInTheDocument()
    const toggle = within(movie).getByRole('button')
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    expect(within(movie).getByText('1 track')).toBeInTheDocument()

    await user.click(toggle)
    expect(within(movie).getByTestId('vault-item-5')).toBeInTheDocument()
  })

  it('keeps a series folder with no season level flat', async () => {
    mockVault()
    renderWithProviders(<VaultPage />, { route: '/vault' })

    const flat = await screen.findByTestId('vault-group-tvseries/Show')
    expect(screen.queryByTestId('vault-series-tvseries/Show')).toBeNull()
    expect(within(flat).getByRole('heading', { level: 2, name: /Show/ })).toBeInTheDocument()
    expect(within(flat).queryAllByRole('heading', { level: 3 })).toEqual([])
  })

  it('renders a flat series folder beside a series node with the same folder', async () => {
    const user = userEvent.setup()
    // `tvseries/Show` holds root-level episodes (flat) while
    // `tvseries/Show/Season 2` makes a series node for the same folder prefix;
    // the two siblings must not share a React key.
    mockVault([
      episode('tvseries/Show', 'Show.S01E01.pl.mka', { id: 6, title: 'Show' }),
      episode('tvseries/Show/Season 2', 'Show.S02E01.pl.mka', {
        id: 7,
        title: 'Show',
        season_number: 2,
      }),
    ])
    renderWithProviders(<VaultPage />, { route: '/vault' })

    const flat = await screen.findByTestId('vault-group-tvseries/Show')
    const series = screen.getByTestId('vault-series-tvseries/Show')
    expect(within(flat).queryAllByRole('heading', { level: 3 })).toEqual([])
    const flatToggle = within(flat).getByRole('button')
    const seriesToggle = within(series).getByRole('button')
    expect(flatToggle).toHaveAttribute('aria-expanded', 'false')
    expect(seriesToggle).toHaveAttribute('aria-expanded', 'false')

    await user.click(flatToggle)
    expect(flatToggle).toHaveAttribute('aria-expanded', 'true')
    expect(seriesToggle).toHaveAttribute('aria-expanded', 'false')
    expect(within(flat).getByTestId('vault-item-6')).toBeInTheDocument()

    await user.click(seriesToggle)
    expect(seriesToggle).toHaveAttribute('aria-expanded', 'true')
    expect(within(series).getByTestId('vault-group-tvseries/Show/Season 2')).toBeInTheDocument()
    // The flat node keeps its own row and its own open state.
    expect(within(flat).getByTestId('vault-item-6')).toBeInTheDocument()
    expect(flatToggle).toHaveAttribute('aria-expanded', 'true')
  })

  it('labels a nested season folder with its full remainder, not just the leaf', async () => {
    const user = userEvent.setup()
    mockVault([
      episode('tvseries/Show/Season 1/Extras', 'Show.S01E01.Extras.pl.mka', {
        id: 8,
        title: 'Show',
      }),
    ])
    renderWithProviders(<VaultPage />, { route: '/vault' })

    const series = await screen.findByTestId('vault-series-tvseries/Show')
    await user.click(within(series).getByRole('button'))

    const season = within(series).getByTestId('vault-group-tvseries/Show/Season 1/Extras')
    expect(
      within(season).getByRole('heading', { level: 3, name: /Season 1\/Extras/ }),
    ).toBeInTheDocument()
    // The subtitle still carries the complete folder path.
    expect(within(season).getByText('tvseries/Show/Season 1/Extras')).toBeInTheDocument()
    // The leaf alone never becomes the heading.
    expect(within(season).queryByText('Extras')).toBeNull()
  })
})
