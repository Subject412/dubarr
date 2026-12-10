import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { SettingsPage } from '../pages/Settings'
import { VAULT_TOKEN_LIST } from '../lib/vault-naming'
import { isMethod, jsonResponse, renderWithProviders } from '../test/helpers'

const NAMING = {
  movie_template: '{Title} ({Year}) [{Variant} {Codec} {Channels}]',
  episode_template: '{Title} - S{Season:00}E{Episode:00} - {Episode Title} [{Variant} {Codec} {Channels}]',
}

const SETTINGS = { 'vault.naming': NAMING }

function mockSettings() {
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    if (url.includes('/api/settings') && isMethod(init, 'PUT')) {
      return jsonResponse({ settings: SETTINGS })
    }
    if (url.includes('/api/settings')) {
      return jsonResponse({ settings: SETTINGS })
    }
    return jsonResponse({ error: 'unexpected' }, 404)
  })
  vi.stubGlobal('fetch', fetchMock)
  return fetchMock
}

async function renderSettings() {
  const fetchMock = mockSettings()
  renderWithProviders(<SettingsPage />, { route: '/settings' })
  expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()
  return fetchMock
}

describe('vault naming settings (#47)', () => {
  it('shows the two patterns and saves them back unchanged', async () => {
    const user = userEvent.setup()
    const fetchMock = await renderSettings()

    const movie = screen.getByLabelText('Movie file name')
    expect(movie).toHaveValue(NAMING.movie_template)
    expect(screen.getByLabelText('Episode file name')).toHaveValue(NAMING.episode_template)
    expect(screen.queryByLabelText('Season folder')).toBeNull()
    expect(screen.getByTestId('vault-naming-preview')).toHaveTextContent(
      'The folder comes from your Radarr or Sonarr library',
    )
    expect(screen.getByLabelText('Naming style')).toHaveValue('arr')

    fireEvent.change(movie, { target: { value: '{Title} ({Year})' } })
    await user.click(screen.getByLabelText('Save Vault naming'))
    await waitFor(() => {
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true)
    })

    const put = fetchMock.mock.calls.find(([, init]) => isMethod(init, 'PUT'))
    const body = JSON.parse(String(put?.[1]?.body))
    expect(body.settings['vault.naming']).toEqual({
      movie_template: '{Title} ({Year})',
      episode_template: NAMING.episode_template,
    })
  })

  it('renders the live sample and updates it as the pattern changes, without a request', async () => {
    const user = userEvent.setup()
    const fetchMock = await renderSettings()

    expect(screen.getByTestId('vault-naming-preview-movie')).toHaveTextContent(
      'Spirited Away (2001) [Dubbing EAC3 5.1].pl.mka',
    )
    expect(screen.getByTestId('vault-naming-preview-episode')).toHaveTextContent(
      'The Office - S02E03 - Office Olympics [Lektor EAC3 2.0].pl.mka',
    )

    fireEvent.change(screen.getByLabelText('Movie file name'), {
      target: { value: '{Title} ({Year}) [{Variant}]' },
    })

    expect(screen.getByTestId('vault-naming-preview-movie')).toHaveTextContent(
      'Spirited Away (2001) [Dubbing].pl.mka',
    )

    // A preset fills both patterns, and the previews follow at once.
    await user.selectOptions(screen.getByLabelText('Naming style'), 'title_year')
    expect(screen.getByLabelText('Movie file name')).toHaveValue('{Title} ({Year})')
    expect(screen.getByTestId('vault-naming-preview-movie')).toHaveTextContent(
      'Spirited Away (2001).pl.mka',
    )
    expect(screen.getByTestId('vault-naming-preview-episode')).toHaveTextContent(
      'The Office - S02E03.pl.mka',
    )

    // The preview is local: it never asks the server for a sample.
    expect(fetchMock.mock.calls.filter(([, init]) => isMethod(init, 'POST'))).toHaveLength(0)
  })

  it('shows the {Language} refusal against the movie field, not the episode field', async () => {
    await renderSettings()

    fireEvent.change(screen.getByLabelText('Movie file name'), {
      target: { value: '{Title} {Language}' },
    })

    const movie = screen.getByTestId('vault-naming-movie')
    const alert = within(movie).getByRole('alert')
    expect(alert).toHaveTextContent('{Language} is not available')
    expect(alert).toHaveTextContent('.<language>.mka')
    expect(within(screen.getByTestId('vault-naming-episode')).queryByRole('alert')).toBeNull()
  })

  it('TestPathTemplateRefused: refuses separators and a bare ".." like the server', async () => {
    await renderSettings()

    const movie = screen.getByLabelText('Movie file name')
    const movieField = screen.getByTestId('vault-naming-movie')

    fireEvent.change(movie, { target: { value: '{Title}/../../etc/x' } })
    expect(within(movieField).getByRole('alert')).toHaveTextContent('file name, not a path')
    expect(screen.getByTestId('vault-naming-preview-movie')).toHaveTextContent(
      'Fix the movie pattern below to see an example.',
    )

    fireEvent.change(movie, { target: { value: 'C:\\{Title}' } })
    expect(within(movieField).getByRole('alert')).toHaveTextContent('file name, not a path')

    const episode = screen.getByLabelText('Episode file name')
    const episodeField = screen.getByTestId('vault-naming-episode')
    fireEvent.change(episode, { target: { value: '..' } })
    expect(within(episodeField).getByRole('alert')).toHaveTextContent('file name, not a path')
    expect(screen.getByTestId('vault-naming-preview-episode')).toHaveTextContent(
      'Fix the episode pattern below to see an example.',
    )

    // A literal ".." inside a longer name is punctuation, not a path shape.
    fireEvent.change(episode, { target: { value: '{Title}..{Year}' } })
    expect(within(episodeField).queryByRole('alert')).toBeNull()

    // Restoring a valid pattern clears the movie alert.
    fireEvent.change(movie, { target: { value: '{Title} ({Year})' } })
    expect(within(movieField).queryByRole('alert')).toBeNull()
  })

  it('TestCustomIsNotASelectablePreset: the default patterns offer exactly the three presets', async () => {
    await renderSettings()

    const select = screen.getByLabelText('Naming style') as HTMLSelectElement
    const options = Array.from(select.options)

    expect(options.map((option) => option.textContent)).toEqual([
      'Arr style (recommended)',
      'Title and year only',
      'Full (all metadata and IDs)',
    ])
    expect(options.map((option) => option.value)).toEqual(['arr', 'title_year', 'full'])
    expect(options.some((option) => option.value === 'custom')).toBe(false)
    expect(select).toHaveValue('arr')
  })

  it('TestEditedPatternsShowCustomAsAStatus: an edited pattern shows a disabled Custom (edited)', async () => {
    const user = userEvent.setup()
    await renderSettings()

    fireEvent.change(screen.getByLabelText('Movie file name'), {
      target: { value: '{Title} ({Year}) [{Variant}]' },
    })

    const select = screen.getByLabelText('Naming style') as HTMLSelectElement
    // The state is displayed, and it is what the control reports as its value.
    expect(select).toHaveValue('custom')
    const status = within(select).getByRole('option', { name: 'Custom (edited)' })
    expect(status).toBeDisabled()
    expect(select.options[select.selectedIndex]).toBe(status)
    // All real presets are still on offer next to it.
    expect(select.options).toHaveLength(4)

    // A real preset still replaces all three patterns and re-selects itself.
    await user.selectOptions(select, 'title_year')
    expect(screen.getByLabelText('Movie file name')).toHaveValue('{Title} ({Year})')
    expect(screen.getByLabelText('Episode file name')).toHaveValue(
      '{Title} - S{Season:00}E{Episode:00}',
    )
    expect(select).toHaveValue('title_year')
    expect(within(select).queryByRole('option', { name: 'Custom (edited)' })).toBeNull()
  })

  it('TestFullPresetFillsAllPatternsAndPreviews: full adds variant and mirrored ids to every pattern', async () => {
    const user = userEvent.setup()
    await renderSettings()

    const select = screen.getByLabelText('Naming style') as HTMLSelectElement
    await user.selectOptions(select, 'full')

    expect(screen.getByLabelText('Movie file name')).toHaveValue(
      '{Title} ({Year}) [{Variant} {Codec} {Channels}] [{TmdbId} {ImdbId}]',
    )
    expect(screen.getByLabelText('Episode file name')).toHaveValue(
      '{Title} - S{Season:00}E{Episode:00} - {Episode Title} [{Variant} {Codec} {Channels}] [{TvdbId} {ImdbId}]',
    )

    // The movie sample carries TMDB and IMDb ids but no TVDB id; the episode
    // sample carries TVDB and IMDb. Both render the ids they have.
    expect(screen.getByTestId('vault-naming-preview-movie').textContent).toBe(
      'Spirited Away (2001) [Dubbing EAC3 5.1] [129 tt0245429].pl.mka',
    )
    const episodePreview = screen.getByTestId('vault-naming-preview-episode')
    expect(episodePreview.textContent).toBe(
      'The Office - S02E03 - Office Olympics [Lektor EAC3 2.0] [81189 tt0386676].pl.mka',
    )

    expect(select).toHaveValue('full')
    expect(within(select).queryByRole('option', { name: 'Custom (edited)' })).toBeNull()
  })

  it('TestEpisodeExampleAboveInput: shows the episode sample above the input and follows the pattern', async () => {
    await renderSettings()

    const example = screen.getByTestId('vault-naming-episode-example')
    const input = screen.getByLabelText('Episode file name')
    expect(example).toHaveTextContent(
      'The Office - S02E03 - Office Olympics [Lektor EAC3 2.0].pl.mka',
    )
    // It sits between the label row and the control, not below the card.
    expect(example.compareDocumentPosition(input) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()

    fireEvent.change(input, { target: { value: '{Title} S{Season:00}E{Episode:00}' } })
    expect(screen.getByTestId('vault-naming-episode-example')).toHaveTextContent(
      'The Office S02E03.pl.mka',
    )
  })

  it('TestEpisodeExampleHiddenWhenInvalid: an invalid episode pattern shows no example line', async () => {
    await renderSettings()

    fireEvent.change(screen.getByLabelText('Episode file name'), {
      target: { value: '{Title} {Language}' },
    })

    expect(screen.queryByTestId('vault-naming-episode-example')).toBeNull()
    // The shared Preview block still carries the fallback.
    expect(screen.getByTestId('vault-naming-preview-episode')).toHaveTextContent(
      'Fix the episode pattern below to see an example.',
    )
  })

  it('TestTokenHelpListsTheIDs: the token list and help name eleven tokens and the preview renders them', async () => {
    const user = userEvent.setup()
    await renderSettings()

    // The picker's list is the closed set: the three ids last, each once.
    expect(VAULT_TOKEN_LIST.split(', ')).toEqual([
      '{Title}',
      '{Year}',
      '{Season:00}',
      '{Episode:00}',
      '{Episode Title}',
      '{Variant}',
      '{Codec}',
      '{Channels}',
      '{TmdbId}',
      '{TvdbId}',
      '{ImdbId}',
    ])

    const trigger = screen.getByRole('button', { name: 'About Movie file name' })
    await user.hover(trigger)
    const tooltip = await screen.findByRole('tooltip')
    for (const token of ['{TmdbId}', '{TvdbId}', '{ImdbId}']) {
      expect(tooltip).toHaveTextContent(token)
    }
    await user.unhover(trigger)

    // The preview accepts the new tokens and renders the bare id.
    fireEvent.change(screen.getByLabelText('Movie file name'), {
      target: { value: '{Title} ({Year}) [{TmdbId}][{ImdbId}]' },
    })
    expect(screen.getByTestId('vault-naming-preview-movie')).toHaveTextContent(
      'Spirited Away (2001) [129][tt0245429].pl.mka',
    )

    // A film has no TVDB id: the token drops its group, never "[]" or 0.
    fireEvent.change(screen.getByLabelText('Movie file name'), {
      target: { value: '{Title} ({Year}) [{TvdbId}]' },
    })
    expect(screen.getByTestId('vault-naming-preview-movie')).toHaveTextContent(
      'Spirited Away (2001).pl.mka',
    )
    expect(within(screen.getByTestId('vault-naming-movie')).queryByRole('alert')).toBeNull()

    // Two ids in one group: the absent TVDB id collapses to a single id, with
    // no empty brackets, no doubled space and no dangling separator. That is
    // why the full preset can spell its groups as bare tokens.
    fireEvent.change(screen.getByLabelText('Movie file name'), {
      target: { value: '{Title} ({Year}) [{TmdbId} {TvdbId}]' },
    })
    expect(screen.getByTestId('vault-naming-preview-movie').textContent).toBe(
      'Spirited Away (2001) [129].pl.mka',
    )

    // The episode sample has no TMDB id, so the same group keeps only TVDB.
    fireEvent.change(screen.getByLabelText('Episode file name'), {
      target: { value: '{Title} - S{Season:00}E{Episode:00} [{TmdbId} {TvdbId}]' },
    })
    const episodePreview = screen.getByTestId('vault-naming-preview-episode')
    expect(episodePreview).toHaveTextContent('The Office - S02E03 [81189].pl.mka')
    expect(episodePreview.textContent).not.toContain('[]')
    expect(episodePreview.textContent).not.toContain('[ ')
    expect(episodePreview.textContent).not.toContain('  ')
  })

  it('TestMovieFieldTokenAffordance: a shared ? tip lists every token beside the i help', async () => {
    const user = userEvent.setup()
    await renderSettings()

    const trigger = screen.getByRole('button', { name: 'About Movie file name tokens' })
    expect(trigger).toHaveTextContent('?')
    await user.hover(trigger)
    const tooltip = await screen.findByRole('tooltip')
    expect(tooltip).toHaveTextContent(VAULT_TOKEN_LIST)
    for (const token of VAULT_TOKEN_LIST.split(', ')) {
      expect(tooltip).toHaveTextContent(token)
    }
    await user.unhover(trigger)

    // The long-form `i` help keeps its own trigger and accessible name.
    expect(screen.getByRole('button', { name: 'About Movie file name' })).toBeInTheDocument()
    expect(screen.getByLabelText('Movie file name')).toHaveValue(NAMING.movie_template)
  })
})
