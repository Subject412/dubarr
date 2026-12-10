import { act, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { Link, Route, Routes } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import { DEFAULT_SETTINGS } from '../lib/defaults'
import { settingsSectionId } from '../lib/settings-sections'
import { SETTINGS_HELP } from '../lib/settings-help'
import { TAG_FILTER_REGEX_EXAMPLE, tagListHint } from '../lib/tag-filter-hint'
import { SettingsPage } from '../pages/Settings'
import { SetupPage } from '../pages/Setup'
import {
  jsonResponse,
  isMethod,
  libraryRootsResponse,
  renderWithProviders,
  sectionSaveButton,
} from '../test/helpers'

// Capture the props Settings hands PageHeader: the deprecated `actions` alias and
// `primaryAction` render identically, so only the prop itself proves which is used.
const pageHeaderProps = vi.hoisted(() => ({ current: null as Record<string, unknown> | null }))

vi.mock('../components/ui', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../components/ui')>()
  return {
    ...actual,
    PageHeader: (props: Record<string, unknown>) => {
      pageHeaderProps.current = props
      return actual.PageHeader(props as Parameters<typeof actual.PageHeader>[0])
    },
  }
})

function mockFetch(): ReturnType<typeof vi.fn> {
  let authenticated = false
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    if (url.includes('/api/auth/status')) {
      return jsonResponse({ initialized: authenticated, authenticated, keyring_available: true })
    }
    if (url.includes('/api/auth/setup') && isMethod(init, 'POST')) {
      authenticated = true
      return jsonResponse({ id: 1, username: 'admin', is_admin: true }, 201)
    }
    if (url.includes('/api/auth/login') && isMethod(init, 'POST')) {
      return jsonResponse({ id: 1, username: 'admin', is_admin: true })
    }
    if (url.includes('/api/settings')) {
      return jsonResponse({ settings: {} })
    }
    return jsonResponse({ error: 'unexpected' }, 404)
  })
  vi.stubGlobal('fetch', fetchMock)
  return fetchMock
}

describe('first-run wizard admin step', () => {
  it('rejects a password shorter than 8 characters', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderWithProviders(<SetupPage />, { route: '/setup' })

    await user.type(screen.getByLabelText('Username'), 'admin')
    await user.type(screen.getByLabelText('Password'), 'short')
    await user.type(screen.getByLabelText('Confirm password'), 'short')
    await user.click(screen.getByRole('button', { name: /create administrator/i }))

    expect(await screen.findByText('Password must be at least 8 characters.')).toBeInTheDocument()
  })

  it('rejects mismatched confirmation', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderWithProviders(<SetupPage />, { route: '/setup' })

    await user.type(screen.getByLabelText('Username'), 'admin')
    await user.type(screen.getByLabelText('Password'), 'longenough')
    await user.type(screen.getByLabelText('Confirm password'), 'different')
    await user.click(screen.getByRole('button', { name: /create administrator/i }))

    expect(await screen.findByText('Passwords do not match.')).toBeInTheDocument()
  })

  it('creates the admin and advances to storage', async () => {
    const user = userEvent.setup()
    const fetchMock = mockFetch()
    renderWithProviders(<SetupPage />, { route: '/setup' })

    await user.type(screen.getByLabelText('Username'), 'admin')
    await user.type(screen.getByLabelText('Password'), 'longenough')
    await user.type(screen.getByLabelText('Confirm password'), 'longenough')
    await user.click(screen.getByRole('button', { name: /create administrator/i }))

    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    const setupCall = fetchMock.mock.calls.find(
      ([input]) => String(input).includes('/api/auth/setup'),
    )
    expect(setupCall).toBeDefined()
    expect(JSON.parse(String(setupCall?.[1]?.body))).toEqual({
      username: 'admin',
      password: 'longenough',
    })
  })
})

describe('settings section save', () => {
  it('PUTs the whole storage.paths section', async () => {
    const user = userEvent.setup()
    const settings = {
      'storage.paths': {
        watch_dir: '/watch',
        vault_dir: '/vault',
        work_dir: '/work',
      },
      'languages.policy': {
        donor_languages: ['pl', 'en'],
        target_languages: ['pl'],
        reference_languages: ['en'],
        original_language_from_arr: true,
      },
      'target.tag_filter': {
        required_filename_tags: ['[ArcA310]'],
        tag_match_mode: 'ANY',
        tag_case_sensitive: false,
        excluded_filename_tags: [],
        enforce_tag_filter: true,
      },
      'sync.defaults': {
        max_offset_sec: 180,
        checkpoint_positions_pct: [10],
        checkpoint_window_sec: 150,
        preview_positions_pct: [10],

      },
      'security.options': {
        allow_force_tag_override: false,
      },
      'mux.options': { output_mode: 'replace' },
      'watch.options': { scan_interval_sec: 10, stability_check_interval_sec: 4, process_mode: 'manual' },
      'arr.radarr.options': { poll_interval_sec: 300, hide_unmonitored_movies: true },
      'arr.sonarr.options': { poll_interval_sec: 300, hide_unmonitored_episodes: true },
    }

    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.includes('/api/settings') && isMethod(init, 'GET')) {
        return jsonResponse({ settings })
      }
      if (url.includes('/api/settings') && isMethod(init, 'PUT')) {
        return jsonResponse({ settings })
      }
      return jsonResponse({ error: 'unexpected' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)

    renderWithProviders(<SettingsPage />, { route: '/settings' })

    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    const watch = screen.getByLabelText('Watch folder')
    await user.clear(watch)
    await user.type(watch, '/new/watch')
    await user.click(screen.getByLabelText('Save Storage paths'))

    await waitFor(() => {
      const put = fetchMock.mock.calls.find(([, init]) => isMethod(init, 'PUT'))
      expect(put).toBeDefined()
    })

    const putCall = fetchMock.mock.calls.find(([, init]) => isMethod(init, 'PUT'))
    const body = JSON.parse(String(putCall?.[1]?.body)) as {
      settings: Record<string, { watch_dir: string; vault_dir: string; work_dir: string }>
    }
    expect(Object.keys(body.settings)).toEqual(['storage.paths'])
    expect(body.settings['storage.paths']).toEqual({
      watch_dir: '/new/watch',
      vault_dir: '/vault',
      work_dir: '/work',
      output_dir: '',
    })
    expect(await screen.findByText('saved')).toBeInTheDocument()
  })

  // 0.8 (#194): roots are read from the arr, not typed in. A legacy row is
  // ignored on read and must never be echoed back — the server's strict decode
  // rejects a PUT that carries it.
  it('drops a retired media_roots row instead of rendering or saving it', async () => {
    const user = userEvent.setup()
    const legacy = {
      'storage.paths': {
        watch_dir: '/watch',
        vault_dir: '/vault',
        work_dir: '/work',
        output_dir: '',
        media_roots: ['/media/movies'],
      },
    }
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.includes('/api/settings') && isMethod(init, 'PUT')) {
        return jsonResponse({ settings: legacy })
      }
      if (url.includes('/api/settings')) return jsonResponse({ settings: legacy })
      return jsonResponse({ error: 'unexpected' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    expect(screen.queryByText('Media roots')).toBeNull()
    expect(screen.queryByRole('button', { name: 'Add folder…' })).toBeNull()

    await user.click(sectionSaveButton('Storage paths'))
    await waitFor(() => {
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true)
    })
    const put = fetchMock.mock.calls.find(([, init]) => isMethod(init, 'PUT'))
    const body = JSON.parse(String(put?.[1]?.body)) as { settings: Record<string, unknown> }
    expect(body.settings['storage.paths']).toEqual({
      watch_dir: '/watch',
      vault_dir: '/vault',
      work_dir: '/work',
      output_dir: '',
    })
    expect(String(put?.[1]?.body)).not.toContain('media_roots')
  })
})

describe('arr product options (0.9)', () => {
  /** The two product options sections, merged with anything an override adds. */
  function mockSettings(overrides: Record<string, unknown> = {}) {
    let current: Record<string, unknown> = {
      'storage.paths': { watch_dir: '/watch', vault_dir: '/vault', work_dir: '/work' },
      'arr.radarr.options': { poll_interval_sec: 300, hide_unmonitored_movies: true },
      'arr.sonarr.options': { poll_interval_sec: 300, hide_unmonitored_episodes: true },
      ...overrides,
    }
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.includes('/api/settings/arr')) return jsonResponse({ instances: [] })
      if (url.includes('/api/library/roots')) return jsonResponse({})
      if (url.includes('/api/settings') && isMethod(init, 'PUT')) {
        const body = JSON.parse(String(init?.body)) as { settings: Record<string, unknown> }
        current = { ...current, ...body.settings }
        return jsonResponse({ settings: current })
      }
      if (url.includes('/api/settings')) return jsonResponse({ settings: current })
      return jsonResponse({ error: 'unexpected' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)
    return fetchMock
  }

  function card(key: 'arr.radarr' | 'arr.sonarr'): HTMLElement {
    const element = document.getElementById(settingsSectionId(key))
    expect(element).not.toBeNull()
    return element as HTMLElement
  }

  async function openSettings() {
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Radarr', level: 2 })).toBeInTheDocument()
  }

  it('saves Radarr options to its own section from its own Save', async () => {
    const user = userEvent.setup()
    const fetchMock = mockSettings()
    await openSettings()

    const radarr = card('arr.radarr')
    const interval = within(radarr).getByLabelText('Poll interval (s)')
    await user.clear(interval)
    await user.type(interval, '60')
    await user.click(within(radarr).getByRole('switch', { name: 'Hide unmonitored movies' }))
    await user.click(within(radarr).getByRole('button', { name: 'Save options' }))

    await waitFor(() =>
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true),
    )
    const put = fetchMock.mock.calls.find(
      ([input, init]) => String(input) === '/api/settings' && isMethod(init, 'PUT'),
    )
    expect(JSON.parse(String(put?.[1]?.body))).toEqual({
      settings: {
        'arr.radarr.options': { poll_interval_sec: 60, hide_unmonitored_movies: false },
      },
    })
    // The masked connection endpoint is a different write and is never touched.
    expect(
      fetchMock.mock.calls.some(
        ([input, init]) => String(input).endsWith('/api/settings/arr/radarr') && isMethod(init, 'PUT'),
      ),
    ).toBe(false)
  })

  it('saves Sonarr options to its own section from its own Save', async () => {
    const user = userEvent.setup()
    const fetchMock = mockSettings()
    await openSettings()

    const sonarr = card('arr.sonarr')
    const interval = within(sonarr).getByLabelText('Poll interval (s)')
    await user.clear(interval)
    await user.type(interval, '900')
    await user.click(within(sonarr).getByRole('switch', { name: 'Hide unmonitored episodes' }))
    await user.click(within(sonarr).getByRole('button', { name: 'Save options' }))

    await waitFor(() =>
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true),
    )
    const put = fetchMock.mock.calls.find(
      ([input, init]) => String(input) === '/api/settings' && isMethod(init, 'PUT'),
    )
    expect(JSON.parse(String(put?.[1]?.body))).toEqual({
      settings: {
        'arr.sonarr.options': { poll_interval_sec: 900, hide_unmonitored_episodes: false },
      },
    })
    expect(
      fetchMock.mock.calls.some(
        ([input, init]) => String(input).endsWith('/api/settings/arr/sonarr') && isMethod(init, 'PUT'),
      ),
    ).toBe(false)
  })

  it('shows a seeded interval and defaults a missing toggle to on', async () => {
    // The backend seeds a pre-0.9 row's interval into both product keys; a
    // served section may still omit the toggle, whose shipped default is on.
    mockSettings({ 'arr.radarr.options': { poll_interval_sec: 60 } })
    await openSettings()

    const radarr = card('arr.radarr')
    expect(await within(radarr).findByLabelText('Poll interval (s)')).toHaveValue(60)
    expect(
      within(radarr).getByRole('switch', { name: 'Hide unmonitored movies' }),
    ).toHaveAttribute('aria-checked', 'true')
  })
})

describe('watch restart notice', () => {
  const settings = {
    'storage.paths': { watch_dir: '/watch', vault_dir: '/vault', work_dir: '/work' },
    'watch.options': { scan_interval_sec: 10, stability_check_interval_sec: 4, process_mode: 'manual' },
    'target.tag_filter': {
      required_filename_tags: [],
      tag_match_mode: 'ANY',
      tag_case_sensitive: false,
      excluded_filename_tags: [],
      enforce_tag_filter: true,
    },
  }

  // The banner may only name the settings that are still read at startup.
  const RESTART_NOTICE =
    'Restart required to apply watch changes. The watch folder is read at startup; ' +
    'the scan interval, stability window and tag filter apply without a restart.'

  function mockSettings(): ReturnType<typeof vi.fn> {
    let current: Record<string, unknown> = settings
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.includes('/api/settings') && isMethod(init, 'GET')) {
        return jsonResponse({ settings: current })
      }
      if (url.includes('/api/settings') && isMethod(init, 'PUT')) {
        const body = JSON.parse(String(init?.body)) as { settings: Record<string, unknown> }
        current = { ...current, ...body.settings }
        return jsonResponse({ settings: current })
      }
      return jsonResponse({ error: 'unexpected' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)
    return fetchMock
  }

  it('does not ask for a restart when the scan interval changes', async () => {
    const user = userEvent.setup()
    mockSettings()
    renderWithProviders(<SettingsPage />, { route: '/settings' })

    expect(await screen.findByRole('heading', { name: 'Watch options' })).toBeInTheDocument()
    const interval = screen.getByLabelText('Scan interval (s)')
    await user.clear(interval)
    await user.type(interval, '30')
    await user.click(screen.getByLabelText('Save Watch options'))

    expect(await screen.findByText('saved')).toBeInTheDocument()
    expect(screen.queryByText(/Restart required/)).not.toBeInTheDocument()
  })

  it('does not ask for a restart when the tag filter changes', async () => {
    const user = userEvent.setup()
    mockSettings()
    renderWithProviders(<SettingsPage />, { route: '/settings' })

    expect(
      await screen.findByRole('heading', { name: 'Target selection' }),
    ).toBeInTheDocument()
    await user.click(screen.getByRole('switch', { name: 'Case sensitive' }))
    await user.click(screen.getByLabelText('Save Target selection'))

    expect(await screen.findByText('saved')).toBeInTheDocument()
    // The gate re-reads target.tag_filter on every classification, so an edit
    // applies to the next candidate without a restart.
    expect(screen.queryByText(/Restart required/)).not.toBeInTheDocument()
  })

  it('still asks for a restart for the boot-read watch folder and names only those settings', async () => {
    const user = userEvent.setup()
    mockSettings()
    renderWithProviders(<SettingsPage />, { route: '/settings' })

    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()
    const watch = screen.getByLabelText('Watch folder')
    await user.clear(watch)
    await user.type(watch, '/new/watch')
    await user.click(screen.getByLabelText('Save Storage paths'))

    expect(await screen.findByText(RESTART_NOTICE)).toBeInTheDocument()
  })
})

describe('languages policy (three groups, one card)', () => {
  // The three groups and the booleans. Donor and target already list `org`,
  // so only the reference editor offers the preset — which keeps the preset
  // buttons singular in the tests below.
  const storedPolicy = {
    donor_languages: ['pl', 'en', 'org'],
    target_languages: ['pl', 'org'],
    reference_languages: ['en'],
    original_language_from_arr: true,
    prefer_original_language: true,
  }

  function mockLanguagesFetch(
    policy: Record<string, unknown> = storedPolicy,
    onPut: () => Response = () => jsonResponse({ settings: {} }),
  ): ReturnType<typeof vi.fn> {
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.includes('/api/settings') && isMethod(init, 'PUT')) {
        return onPut()
      }
      if (url.includes('/api/settings')) {
        return jsonResponse({ settings: { 'languages.policy': policy } })
      }
      return jsonResponse({ error: 'unexpected' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)
    return fetchMock
  }

  function languageCard(): HTMLElement {
    const element = document.getElementById(settingsSectionId('languages.policy'))
    expect(element).not.toBeNull()
    return element as HTMLElement
  }

  /** One StringListEditor's own subtree, selected by its input label. */
  function editorFor(inputLabel: string): HTMLElement {
    const input = screen.getByLabelText(inputLabel)
    const root = input.closest('div.space-y-2')
    expect(root).not.toBeNull()
    return root as HTMLElement
  }

  function savedPolicy(fetchMock: ReturnType<typeof vi.fn>): Record<string, unknown> {
    const put = fetchMock.mock.calls.find(([, init]) => isMethod(init, 'PUT'))
    expect(put).toBeDefined()
    const body = JSON.parse(String(put?.[1]?.body)) as {
      settings: Record<string, Record<string, unknown>>
    }
    return body.settings['languages.policy']
  }

  it('renders Donor, Target and Reference languages in that order, and no retired group', async () => {
    mockLanguagesFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Languages policy' })).toBeInTheDocument()

    const card = languageCard()
    const donor = within(card).getByText('Donor languages')
    const target = within(card).getByText('Target languages')
    const reference = within(card).getByText('Reference languages')
    expect(donor.compareDocumentPosition(target) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    expect(
      target.compareDocumentPosition(reference) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy()

    // The editors follow the labels, so the order is not a heading alone.
    expect(within(card).getByLabelText('Add donor language')).toBeInTheDocument()
    expect(within(card).getByLabelText('Add target language')).toBeInTheDocument()
    expect(within(card).getByLabelText('Add reference language')).toBeInTheDocument()

    // Placeholders advertise the ISO 639-3 codes the vocabulary now suggests.
    expect(within(card).getByLabelText('Add donor language')).toHaveAttribute('placeholder', 'pol')
    expect(within(card).getByLabelText('Add target language')).toHaveAttribute('placeholder', 'pol')
    expect(within(card).getByLabelText('Add reference language')).toHaveAttribute(
      'placeholder',
      'eng',
    )

    // The retired labels are unreachable.
    expect(within(card).queryByText('Target import languages')).toBeNull()
    expect(within(card).queryByText('Extra reference languages')).toBeNull()
  })

  it('saves the complete new section and never posts the retired keys', async () => {
    const user = userEvent.setup()
    const fetchMock = mockLanguagesFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Languages policy' })).toBeInTheDocument()

    await user.click(sectionSaveButton('Languages policy'))
    await waitFor(() => {
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true)
    })

    const put = fetchMock.mock.calls.find(([, init]) => isMethod(init, 'PUT'))
    const body = JSON.parse(String(put?.[1]?.body)) as { settings: Record<string, unknown> }
    // One section, one card: the card cannot send a partial or a second key.
    expect(Object.keys(body.settings)).toEqual(['languages.policy'])
    expect(body.settings['languages.policy']).toEqual(storedPolicy)
    expect(savedPolicy(fetchMock)).not.toHaveProperty('target_import_languages')
    expect(savedPolicy(fetchMock)).not.toHaveProperty('extra_reference_languages')
  })

  it('shows a server 400 naming the offending language and claims no success', async () => {
    const user = userEvent.setup()
    const message =
      'settings: invalid value: languages.policy: reference language "de" is not in donor_languages; add "de" to Donor languages or remove it from Reference languages'
    const fetchMock = mockLanguagesFetch(storedPolicy, () => jsonResponse({ error: message }, 400))
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Languages policy' })).toBeInTheDocument()

    await user.type(screen.getByLabelText('Add reference language'), 'de{Enter}')
    await user.click(screen.getByLabelText('Save Languages policy'))

    // The message is the server's and names the value it refused, rendered on
    // the card itself.
    expect(
      await screen.findByText(/reference language "de" is not in donor_languages/),
    ).toBeInTheDocument()
    expect(within(languageCard()).getByRole('alert')).toHaveTextContent(
      'reference language "de" is not in donor_languages',
    )
    // A failed save never claims success.
    expect(screen.queryByText('saved')).toBeNull()
    expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true)
  })

  it('authors help for the three groups and drops the retired keys', async () => {
    mockLanguagesFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Languages policy' })).toBeInTheDocument()

    const help = SETTINGS_HELP['languages.policy']
    expect(help.donor_languages).toMatch(/may ever take from a donor/i)
    expect(help.target_languages).toMatch(/subset of Donor languages/i)
    expect(help.reference_languages).toMatch(/subset of Donor languages/i)
    expect(help.reference_languages).toMatch(/`all` expands/i)
    expect(help).not.toHaveProperty('target_import_languages')
    expect(help).not.toHaveProperty('extra_reference_languages')
    expect(help).not.toHaveProperty('export_mode')

    for (const label of ['Donor languages', 'Target languages', 'Reference languages']) {
      expect(screen.getByRole('button', { name: `About ${label}` })).toBeInTheDocument()
    }

    // The inert control and its tip are gone.
    expect(screen.queryByLabelText('Export mode')).toBeNull()
    expect(screen.queryByRole('button', { name: 'About Export mode' })).toBeNull()
  })

  it('adds org and all from friendly presets and saves the tokens', async () => {
    const user = userEvent.setup()
    const fetchMock = mockLanguagesFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Languages policy' })).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: 'org — original language from *arr' }))
    await user.click(screen.getByRole('button', { name: 'all — any shared language' }))
    await user.click(screen.getByLabelText('Save Languages policy'))

    await waitFor(() => {
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true)
    })
    expect(savedPolicy(fetchMock).reference_languages).toEqual(['en', 'org', 'all'])
  })

  it('renders the token itself and moves its explanation into a tooltip', async () => {
    const user = userEvent.setup()
    mockLanguagesFetch({ ...storedPolicy, reference_languages: ['org', 'all'] })
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Languages policy' })).toBeInTheDocument()

    // Scoped to the Reference editor: all three groups can show the shared
    // `org` chip, and only the reference group may carry `all`.
    const reference = editorFor('Add reference language')
    expect(within(reference).getByText('org')).toBeInTheDocument()
    expect(within(reference).getByText('all')).toBeInTheDocument()
    expect(within(reference).queryByText('org — original language from *arr')).toBeNull()

    const tip = within(reference).getByRole('button', { name: 'About org tokens' })
    await user.hover(tip)
    expect(await screen.findByRole('tooltip')).toHaveTextContent('original language from *arr')
    await user.keyboard('{Escape}')
    expect(screen.queryByRole('tooltip')).toBeNull()
    // The chip still removes the value.
    expect(within(reference).getByRole('button', { name: 'Remove org' })).toBeInTheDocument()
  })

  it('saves prefer_original_language=false when the toggle is switched off', async () => {
    const user = userEvent.setup()
    const fetchMock = mockLanguagesFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Languages policy' })).toBeInTheDocument()

    const toggle = screen.getByRole('switch', { name: 'Prefer original language as reference' })
    expect(toggle.getAttribute('aria-checked')).toBe('true')
    await user.click(toggle)
    await user.click(screen.getByLabelText('Save Languages policy'))

    await waitFor(() => {
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true)
    })
    expect(savedPolicy(fetchMock).prefer_original_language).toBe(false)
  })

  // U6: the arr original is always used, so the switch and its tip are gone
  // while the stored key remains in the payload for old clients.
  it('offers no original-language-from-*arr switch', async () => {
    mockLanguagesFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Languages policy' })).toBeInTheDocument()

    expect(screen.queryByRole('switch', { name: /original language from/i })).toBeNull()
    expect(screen.queryByLabelText(/about original language from/i)).toBeNull()
    // The neighbouring switch is still there, so absence is a removal, not a
    // card that failed to render.
    expect(
      screen.getByRole('switch', { name: 'Prefer original language as reference' }),
    ).toBeInTheDocument()
  })
})

describe('mux options (retired keep_bak switch)', () => {
  // The Mux card posts the whole `storage.paths` row beside `mux.options`, so
  // this fixture holds a real one: an omitted section would let a regression
  // that blanks a section the Mux card never rendered pass unnoticed.
  const STORED_PATHS = {
    watch_dir: '/watch',
    vault_dir: '/vault',
    work_dir: '/work',
    output_dir: '',
  }
  const STORED = {
    'storage.paths': STORED_PATHS,
    'mux.options': { output_mode: 'replace' as const },
  }

  function mockMuxFetch(): ReturnType<typeof vi.fn> {
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.includes('/api/settings') && isMethod(init, 'PUT')) {
        return jsonResponse({ settings: STORED })
      }
      if (url.includes('/api/settings')) {
        return jsonResponse({ settings: STORED })
      }
      return jsonResponse({ error: 'unexpected' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)
    return fetchMock
  }

  it('renders no backup switch and saves only the surviving mux fields', async () => {
    const user = userEvent.setup()
    const fetchMock = mockMuxFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Mux options' })).toBeInTheDocument()

    expect(screen.queryByRole('switch', { name: /keep \.bak/i })).toBeNull()
    expect(screen.queryByLabelText(/about keep \.bak/i)).toBeNull()
    expect(screen.queryByText(/\.bak/i)).toBeNull()

    await user.click(sectionSaveButton('Mux options'))
    await waitFor(() => {
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true)
    })

    const put = fetchMock.mock.calls.find(([, init]) => isMethod(init, 'PUT'))
    const body = JSON.parse(String(put?.[1]?.body)) as {
      settings: Record<string, unknown>
    }
    // The whole map is asserted: `mux.options` survives without `keep_bak` and
    // the storage row the card never rendered comes back untouched.
    expect(body.settings).toEqual({
      'mux.options': { output_mode: 'replace' },
      'storage.paths': STORED_PATHS,
    })
  })

  // U10: the Matroska track title is derived from the language, so the operator
  // has no field for it and none is posted back.
  it('is not an input and is not part of the saved payload', async () => {
    const user = userEvent.setup()
    const fetchMock = mockMuxFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Mux options' })).toBeInTheDocument()

    const card = document.getElementById(settingsSectionId('mux.options')) as HTMLElement | null
    expect(card).not.toBeNull()
    expect(within(card as HTMLElement).queryByLabelText(/track title/i)).toBeNull()
    expect(screen.queryByRole('button', { name: /about track title/i })).toBeNull()
    expect(within(card as HTMLElement).getByText(/named after its language/i)).toBeInTheDocument()

    await user.click(sectionSaveButton('Mux options'))
    await waitFor(() => {
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true)
    })
    const put = fetchMock.mock.calls.find(([, init]) => isMethod(init, 'PUT'))
    const body = JSON.parse(String(put?.[1]?.body)) as {
      settings: { 'mux.options': Record<string, unknown> }
    }
    expect(body.settings['mux.options']).not.toHaveProperty('track_title_in_mkv')
  })
})

describe('security options (vault_read_only and AV1 switches retired)', () => {
  function mockSecurityFetch(
    onPut: () => Response = () => jsonResponse({ settings: {} }),
  ): ReturnType<typeof vi.fn> {
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.includes('/api/settings') && isMethod(init, 'PUT')) {
        return onPut()
      }
      if (url.includes('/api/settings')) {
        return jsonResponse({
          settings: {
            'security.options': {
              allow_force_tag_override: false,
            },
          },
        })
      }
      return jsonResponse({ error: 'unexpected' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)
    return fetchMock
  }

  /** The Security card's own subtree, selected by its stable DOM id. */
  function securityCard(): HTMLElement {
    const element = document.getElementById(settingsSectionId('security.options'))
    expect(element).not.toBeNull()
    return element as HTMLElement
  }

  it('renders the force tag override control and no retired switch', async () => {
    mockSecurityFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Security options' })).toBeInTheDocument()

    expect(
      screen.getByText(/Safety switches for the tag override/),
    ).toBeInTheDocument()
    expect(screen.getByRole('switch', { name: 'Allow force tag override' })).toBeInTheDocument()
    expect(screen.queryByRole('switch', { name: 'Vault read-only' })).toBeNull()
    expect(screen.queryByText(/vault read-only/i)).toBeNull()
    expect(screen.queryByRole('switch', { name: /AV1/i })).toBeNull()
    expect(screen.queryByText(/AV1/i)).toBeNull()
  })

  it('round-trips the force tag override toggle through the settings payload', async () => {
    // #48 reads the same switch at approval time, so flipping it must reach the
    // server as the stored section, not just as local state.
    const user = userEvent.setup()
    const fetchMock = mockSecurityFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })

    const control = await screen.findByRole('switch', { name: 'Allow force tag override' })
    expect(control).toHaveAttribute('aria-checked', 'false')

    await user.click(control)
    expect(control).toHaveAttribute('aria-checked', 'true')

    await user.click(screen.getByLabelText('Save Security options'))
    await waitFor(() => {
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true)
    })

    const put = fetchMock.mock.calls.find(([, init]) => isMethod(init, 'PUT'))
    const body = JSON.parse(String(put?.[1]?.body)) as {
      settings: {
        'security.options': { allow_force_tag_override: boolean; trusted_proxies: string[] }
      }
    }
    expect(body.settings['security.options']).toEqual({
      allow_force_tag_override: true,
      trusted_proxies: [],
    })
    // The help text documents the new reach of the switch (#48) without turning
    // every approval into a force run.
    expect(SETTINGS_HELP['security.options'].allow_force_tag_override).toMatch(/one job|one approved job|single item/i)
  })

  it('TestSecurityOptionsRendersTrustedProxies', async () => {
    mockSecurityFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Security options' })).toBeInTheDocument()

    const card = securityCard()
    expect(within(card).getByText('Trusted proxies')).toBeInTheDocument()
    expect(within(card).getByLabelText('Add trusted proxy')).toHaveAttribute(
      'placeholder',
      '192.0.2.0/24 or 2001:db8::1',
    )
    expect(
      within(card).getByText('No trusted proxies — X-Forwarded-For is ignored.'),
    ).toBeInTheDocument()

    // The list follows the tag override switch, not the other way round.
    const toggle = within(card).getByRole('switch', { name: 'Allow force tag override' })
    const input = within(card).getByLabelText('Add trusted proxy')
    expect(toggle.compareDocumentPosition(input) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()

    // The help names the header and the empty-list behaviour.
    const help = SETTINGS_HELP['security.options'].trusted_proxies
    expect(help).toMatch(/X-Forwarded-For/)
    expect(help).toMatch(/empty list ignores/i)
    expect(
      within(card).getByRole('button', { name: 'About Trusted proxies' }),
    ).toBeInTheDocument()
  })

  it('TestSecurityOptionsSavesTrustedProxies', async () => {
    const user = userEvent.setup()
    const fetchMock = mockSecurityFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })

    const input = await screen.findByLabelText('Add trusted proxy')
    await user.type(input, '10.0.0.0/8{Enter}')
    await user.type(input, '2001:db8::/32{Enter}')

    await user.click(screen.getByLabelText('Save Security options'))
    await waitFor(() => {
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true)
    })

    const put = fetchMock.mock.calls.find(([, init]) => isMethod(init, 'PUT'))
    const body = JSON.parse(String(put?.[1]?.body)) as {
      settings: {
        'security.options': { allow_force_tag_override: boolean; trusted_proxies: string[] }
      }
    }
    // Both entries ride the section, and the untouched toggle keeps its value.
    expect(body.settings['security.options']).toEqual({
      allow_force_tag_override: false,
      trusted_proxies: ['10.0.0.0/8', '2001:db8::/32'],
    })
  })

  it('TestSecurityOptionsTrustedProxyServerError', async () => {
    const user = userEvent.setup()
    const message =
      'settings: invalid value: security.options: trusted_proxies: "10.0.0.0/33" is not an IP address or CIDR'
    const fetchMock = mockSecurityFetch(() => jsonResponse({ error: message }, 400))
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Security options' })).toBeInTheDocument()

    await user.type(screen.getByLabelText('Add trusted proxy'), '10.0.0.0/33{Enter}')
    await user.click(screen.getByLabelText('Save Security options'))

    // The server is the CIDR gate; its message names the field and the value
    // and renders on the card through the shared section error path.
    expect(await screen.findByText(/is not an IP address or CIDR/)).toBeInTheDocument()
    expect(within(securityCard()).getByRole('alert')).toHaveTextContent(
      'trusted_proxies: "10.0.0.0/33" is not an IP address or CIDR',
    )
    expect(screen.queryByText('saved')).toBeNull()
    expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true)
  })
})

describe('tag match mode (ADR-0005)', () => {
  const tagFilter = (mode: string) => ({
    required_filename_tags: ['[ArcA310]'],
    tag_match_mode: mode,
    tag_case_sensitive: false,
    excluded_filename_tags: [],
    enforce_tag_filter: true,
  })

  function mockSettingsFetch(mode: string): ReturnType<typeof vi.fn> {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.includes('/api/settings')) {
        return jsonResponse({ settings: { 'target.tag_filter': tagFilter(mode) } })
      }
      return jsonResponse({ error: 'unexpected' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)
    return fetchMock
  }

  function putTagFilter(fetchMock: ReturnType<typeof vi.fn>) {
    const put = fetchMock.mock.calls.find(([, init]) => isMethod(init, 'PUT'))
    expect(put).toBeDefined()
    const body = JSON.parse(String(put?.[1]?.body)) as {
      settings: { 'target.tag_filter': { tag_match_mode: string; required_filename_tags: string[] } }
    }
    return body.settings['target.tag_filter']
  }

  it('offers ANY, ALL and REGEX and saves REGEX in the PUT payload', async () => {
    const user = userEvent.setup()
    const fetchMock = mockSettingsFetch('ANY')
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Target selection' })).toBeInTheDocument()

    const select = screen.getByLabelText('Tag match mode') as HTMLSelectElement
    expect(Array.from(select.options).map((option) => option.value)).toEqual(['ANY', 'ALL', 'REGEX'])

    await user.selectOptions(select, 'REGEX')
    await user.click(screen.getByLabelText('Save Target selection'))
    await waitFor(() => {
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true)
    })
    expect(putTagFilter(fetchMock).tag_match_mode).toBe('REGEX')
  })

  it('renders a stored REGEX mode selected and round-trips it on save', async () => {
    const user = userEvent.setup()
    const fetchMock = mockSettingsFetch('REGEX')
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Target selection' })).toBeInTheDocument()

    const select = screen.getByLabelText('Tag match mode') as HTMLSelectElement
    expect(select).toHaveValue('REGEX')

    await user.click(sectionSaveButton('Target selection'))
    await waitFor(() => {
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true)
    })
    const saved = putTagFilter(fetchMock)
    expect(saved.tag_match_mode).toBe('REGEX')
    expect(saved.required_filename_tags).toEqual(['[ArcA310]'])
  })

  // U15: REGEX mode must show a pattern the gate's engine accepts, and say
  // which dialect it is — an operator who copies a shell glob or a PCRE
  // pattern otherwise gets a filter that compiles to nothing.
  it('TestRegexModeShowsARegexExample', async () => {
    const user = userEvent.setup()
    mockSettingsFetch('REGEX')
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(
      await screen.findByRole('heading', { name: 'Target selection' }),
    ).toBeInTheDocument()

    // The rendered placeholder is the shared example itself, not a copy of it.
    expect(screen.getByLabelText('Add required tag')).toHaveAttribute(
      'placeholder',
      TAG_FILTER_REGEX_EXAMPLE,
    )
    expect(TAG_FILTER_REGEX_EXAMPLE).not.toBe('[TAG]')
    // An escaped dot is what makes it a pattern rather than the old tag stub.
    expect(TAG_FILTER_REGEX_EXAMPLE).toContain('\\.')

    const note = tagListHint('REGEX').note
    expect(note).toMatch(/regular expression/i)
    expect(note).toMatch(/filename/i)
    expect(note).toMatch(/RE2/)
    expect(note).toMatch(/backreference/i)
    expect(note).toMatch(/lookaround/i)
    expect(screen.getByText(note)).toBeInTheDocument()

    // Switching back to ANY restores the literal-tag placeholder and drops the
    // regex explanation, so the two modes cannot be confused.
    await user.selectOptions(screen.getByLabelText('Tag match mode'), 'ANY')
    expect(screen.getByLabelText('Add required tag')).toHaveAttribute('placeholder', '[TAG]')
    expect(screen.queryByText(note)).toBeNull()
  })
})

describe('setup wizard tag filter step', () => {
  it('offers REGEX and saves it without coercing to ANY', async () => {
    const user = userEvent.setup()
    const fetchMock = mockFetch()
    renderWithProviders(<SetupPage />, { route: '/setup' })

    await user.type(screen.getByLabelText('Username'), 'admin')
    await user.type(screen.getByLabelText('Password'), 'longenough')
    await user.type(screen.getByLabelText('Confirm password'), 'longenough')
    await user.click(screen.getByRole('button', { name: /create administrator/i }))
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    await user.type(screen.getByLabelText('Watch folder'), '/watch')
    await user.type(screen.getByLabelText('Audio Vault'), '/vault')
    await user.click(screen.getByRole('button', { name: /save & continue/i }))
    expect(await screen.findByRole('heading', { name: 'Languages & tags' })).toBeInTheDocument()
    expect(screen.queryByText(/Tdarr/i)).not.toBeInTheDocument()
    expect(screen.getByLabelText('Add required tag')).toHaveAttribute('placeholder', '[TAG]')
    // The wizard keeps the filter to filename tags; the Settings card owns the source choice.
    expect(screen.queryByLabelText('Tag source')).toBeNull()
    expect(screen.queryByLabelText('Add required *arr tag')).toBeNull()
    expect(screen.queryByLabelText('Add excluded *arr tag')).toBeNull()

    const select = screen.getByLabelText('Tag match mode') as HTMLSelectElement
    expect(Array.from(select.options).map((option) => option.value)).toEqual(['ANY', 'ALL', 'REGEX'])

    await user.selectOptions(select, 'REGEX')
    await user.click(screen.getByRole('button', { name: /save & continue/i }))
    await waitFor(() => {
      const puts = fetchMock.mock.calls.filter(([, init]) => isMethod(init, 'PUT'))
      expect(puts.length).toBeGreaterThan(1)
      expect(String(puts[puts.length - 1]?.[1]?.body)).toContain('target.tag_filter')
    })
    const puts = fetchMock.mock.calls.filter(([, init]) => isMethod(init, 'PUT'))
    const put = puts[puts.length - 1]
    const body = JSON.parse(String(put?.[1]?.body)) as {
      settings: Record<string, { tag_match_mode?: string }>
    }
    expect(body.settings['target.tag_filter'].tag_match_mode).toBe('REGEX')
  })

  // U15: the wizard must teach the same pattern and the same dialect as the
  // Settings card — both read tagListHint, so the two pages cannot drift.
  it('TestWizardRegexModeShowsTheSameExample', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderWithProviders(<SetupPage />, { route: '/setup' })

    await user.type(screen.getByLabelText('Username'), 'admin')
    await user.type(screen.getByLabelText('Password'), 'longenough')
    await user.type(screen.getByLabelText('Confirm password'), 'longenough')
    await user.click(screen.getByRole('button', { name: /create administrator/i }))
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    await user.type(screen.getByLabelText('Watch folder'), '/watch')
    await user.type(screen.getByLabelText('Audio Vault'), '/vault')
    await user.click(screen.getByRole('button', { name: /save & continue/i }))
    expect(await screen.findByRole('heading', { name: 'Languages & tags' })).toBeInTheDocument()
    expect(screen.getByLabelText('Add required tag')).toHaveAttribute('placeholder', '[TAG]')

    await user.selectOptions(screen.getByLabelText('Tag match mode'), 'REGEX')
    expect(tagListHint('REGEX').placeholder).toBe(TAG_FILTER_REGEX_EXAMPLE)
    expect(screen.getByLabelText('Add required tag')).toHaveAttribute(
      'placeholder',
      TAG_FILTER_REGEX_EXAMPLE,
    )
    expect(screen.getByText(tagListHint('REGEX').note)).toBeInTheDocument()
  })
})

describe('mux output destination', () => {
  type OutputMode = 'replace' | 'separate'
  const OUTPUT_DIR = '/deliver'

  function muxSettings(outputMode: OutputMode) {
    return {
      'storage.paths': {
        watch_dir: '/watch',
        vault_dir: '/vault',
        work_dir: '/work',
        output_dir: OUTPUT_DIR,
      },
      'mux.options': {
        output_mode: outputMode,
      },
    }
  }

  /**
   * `current` is echoed back on PUT, the way the real endpoint applies the map
   * and replaces the whole envelope, so a save re-seeds every card.
   */
  function mockMuxFetch(outputMode: OutputMode = 'replace'): ReturnType<typeof vi.fn> {
    let current: Record<string, unknown> = muxSettings(outputMode)
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.includes('/api/settings') && isMethod(init, 'PUT')) {
        const body = JSON.parse(String(init?.body)) as { settings: Record<string, unknown> }
        current = { ...current, ...body.settings }
        return jsonResponse({ settings: current })
      }
      if (url.includes('/api/settings')) {
        return jsonResponse({ settings: current })
      }
      return jsonResponse({ error: 'unexpected' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)
    return fetchMock
  }

  function savedSections(fetchMock: ReturnType<typeof vi.fn>): Array<Record<string, unknown>> {
    const puts = fetchMock.mock.calls.filter(([, init]) => isMethod(init, 'PUT'))
    expect(puts.length).toBeGreaterThan(0)
    return puts.map(([, init]) => {
      const body = JSON.parse(String(init?.body)) as { settings: Record<string, unknown> }
      return body.settings
    })
  }

  function lastSections(fetchMock: ReturnType<typeof vi.fn>) {
    return savedSections(fetchMock).at(-1) as Record<string, Record<string, unknown>>
  }

  function putCount(fetchMock: ReturnType<typeof vi.fn>): number {
    return fetchMock.mock.calls.filter(([, init]) => isMethod(init, 'PUT')).length
  }

  function card(sectionKey: 'mux.options' | 'storage.paths'): HTMLElement {
    const element = document.getElementById(settingsSectionId(sectionKey))
    expect(element).not.toBeNull()
    return element as HTMLElement
  }

  it('offers both destination modes and saves separate', async () => {
    const user = userEvent.setup()
    const fetchMock = mockMuxFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })

    expect(await screen.findByRole('heading', { name: 'Mux options' })).toBeInTheDocument()
    const mode = screen.getByLabelText('Output mode') as HTMLSelectElement
    expect(Array.from(mode.options).map((option) => option.value)).toEqual(['replace', 'separate'])
    expect(mode.value).toBe('replace')

    await user.selectOptions(mode, 'separate')
    await user.click(screen.getByLabelText('Save Mux options'))

    await waitFor(() =>
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true),
    )
    expect(lastSections(fetchMock)['mux.options']).toMatchObject({
      output_mode: 'separate',
    })
  })

  it('leaves Storage paths and omits the folder from Mux options under replace', async () => {
    mockMuxFetch('replace')
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    // The control moved out of Storage paths ...
    expect(within(card('storage.paths')).queryByLabelText('Mux output folder')).toBeNull()
    // ... and a mode that does not write to it renders nothing at all: no
    // label, no input, no disabled placeholder and no help trigger.
    expect(within(card('mux.options')).queryByLabelText('Mux output folder')).toBeNull()
    expect(document.getElementById('path-mux-output-folder')).toBeNull()
    expect(screen.queryByRole('button', { name: 'About Mux output folder' })).toBeNull()
  })

  it('reveals the folder as soon as separate is picked, before any save', async () => {
    const user = userEvent.setup()
    const fetchMock = mockMuxFetch('replace')
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Mux options' })).toBeInTheDocument()

    await user.selectOptions(screen.getByLabelText('Output mode'), 'separate')
    // Visibility follows the card's draft, so the control appears with the
    // mode that uses it — no Save in between.
    expect(within(card('mux.options')).getByLabelText('Mux output folder')).toHaveValue(OUTPUT_DIR)
    expect(putCount(fetchMock)).toBe(0)
  })

  it('shows the folder beside Output mode with its stored value under separate', async () => {
    mockMuxFetch('separate')
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Mux options' })).toBeInTheDocument()

    const field = within(card('mux.options')).getByLabelText('Mux output folder')
    expect(field).toHaveValue(OUTPUT_DIR)
    expect(field).toBeEnabled()
    expect(within(card('storage.paths')).queryByLabelText('Mux output folder')).toBeNull()
  })

  it('saves storage.paths and mux.options together from the Mux card', async () => {
    const user = userEvent.setup()
    const fetchMock = mockMuxFetch('separate')
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Mux options' })).toBeInTheDocument()

    const field = within(card('mux.options')).getByLabelText('Mux output folder')
    await user.clear(field)
    await user.type(field, '/deliver/new')
    await user.click(screen.getByLabelText('Save Mux options'))

    await waitFor(() =>
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true),
    )
    // One request, one map: the folder and the mode that uses it cannot land
    // apart, and every unrelated storage path is carried unchanged.
    expect(putCount(fetchMock)).toBe(1)
    expect(lastSections(fetchMock)).toEqual({
      'storage.paths': {
        watch_dir: '/watch',
        vault_dir: '/vault',
        work_dir: '/work',
        output_dir: '/deliver/new',
      },
      'mux.options': { output_mode: 'separate' },
    })
  })

  it('hides the folder as soon as replace is picked and keeps the stored value', async () => {
    const user = userEvent.setup()
    const fetchMock = mockMuxFetch('separate')
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Mux options' })).toBeInTheDocument()

    expect(within(card('mux.options')).getByLabelText('Mux output folder')).toHaveValue(OUTPUT_DIR)

    await user.selectOptions(screen.getByLabelText('Output mode'), 'replace')
    // Visibility follows the draft, so picking replace hides the control
    // immediately — before anything is saved.
    expect(screen.queryByLabelText('Mux output folder')).toBeNull()
    await user.click(screen.getByLabelText('Save Mux options'))

    await waitFor(() =>
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true),
    )
    // Hidden, not cleared: the value still rides along in storage.paths.
    expect(lastSections(fetchMock)['storage.paths']).toMatchObject({
      output_dir: OUTPUT_DIR,
    })

    await user.selectOptions(screen.getByLabelText('Output mode'), 'separate')
    expect(screen.getByLabelText('Mux output folder')).toHaveValue(OUTPUT_DIR)
  })

  it('still saves the stored output_dir while the field is hidden', async () => {
    const user = userEvent.setup()
    const fetchMock = mockMuxFetch('replace')
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    expect(screen.queryByLabelText('Mux output folder')).toBeNull()
    await user.click(sectionSaveButton('Storage paths'))
    await waitFor(() =>
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true),
    )

    // The Storage card keeps the row whole; hiding the Mux control only drops
    // it from the DOM.
    expect(lastSections(fetchMock)['storage.paths']).toMatchObject({
      watch_dir: '/watch',
      vault_dir: '/vault',
      work_dir: '/work',
      output_dir: OUTPUT_DIR,
    })
  })

  it('keeps both edits when Save and leave saves Storage and Mux in sequence', async () => {
    const user = userEvent.setup()
    const fetchMock = mockMuxFetch('separate')
    renderWithProviders(
      <Routes>
        <Route
          path="/settings"
          element={
            <>
              <Link to="/library">Library</Link>
              <SettingsPage />
            </>
          }
        />
        <Route path="/library" element={<p>library page</p>} />
      </Routes>,
      { route: '/settings' },
    )
    expect(await screen.findByRole('heading', { name: 'Mux options' })).toBeInTheDocument()

    const watch = screen.getByLabelText('Watch folder')
    await user.clear(watch)
    await user.type(watch, '/draft/watch')

    const folder = within(card('mux.options')).getByLabelText('Mux output folder')
    await user.clear(folder)
    await user.type(folder, '/deliver/new')

    await user.click(screen.getByRole('link', { name: 'Library' }))
    await user.click(screen.getByRole('button', { name: 'Save and leave' }))

    expect(await screen.findByText('library page')).toBeInTheDocument()
    expect(putCount(fetchMock)).toBe(2)
    // The Mux save rebuilds storage.paths from the latest envelope, so the
    // watch folder saved a moment earlier is still there — and its own folder
    // is not reverted by the Storage save that ran before it.
    expect(lastSections(fetchMock)['storage.paths']).toMatchObject({
      watch_dir: '/draft/watch',
      vault_dir: '/vault',
      work_dir: '/work',
      output_dir: '/deliver/new',
    })
  })
})

describe('processing filter (issue #9)', () => {
  const storedFilter = {
    required_filename_tags: ['[TAG]'],
    tag_match_mode: 'ANY',
    tag_case_sensitive: false,
    excluded_filename_tags: [],
    enforce_tag_filter: true,
    source_mode: 'filename',
    required_arr_tags: [],
    excluded_arr_tags: [],
    root_folder_paths: [],
  }

  function mockFilterFetch(filter: Record<string, unknown> = storedFilter): ReturnType<typeof vi.fn> {
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.includes('/api/system/browse')) {
        return jsonResponse({ path: '/media/movies', parent: '/media', entries: [] })
      }
      if (url.includes('/api/settings') && isMethod(init, 'PUT')) {
        return jsonResponse({ settings: { 'target.tag_filter': filter } })
      }
      if (url.includes('/api/settings')) {
        return jsonResponse({ settings: { 'target.tag_filter': filter } })
      }
      return jsonResponse({ error: 'unexpected' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)
    return fetchMock
  }

  function filterCard(): HTMLElement {
    const element = document.getElementById(settingsSectionId('target.tag_filter'))
    expect(element).not.toBeNull()
    return element as HTMLElement
  }

  function savedFilter(fetchMock: ReturnType<typeof vi.fn>) {
    const put = fetchMock.mock.calls.find(([, init]) => isMethod(init, 'PUT'))
    expect(put).toBeDefined()
    const body = JSON.parse(String(put?.[1]?.body)) as {
      settings: { 'target.tag_filter': Record<string, unknown> }
    }
    return body.settings['target.tag_filter']
  }

  function savedFilters(fetchMock: ReturnType<typeof vi.fn>) {
    const bodies: Array<Record<string, unknown>> = []
    for (const call of fetchMock.mock.calls) {
      const init = call[1] as RequestInit | undefined
      if (!isMethod(init, 'PUT')) continue
      const body = JSON.parse(String(init?.body)) as {
        settings: { 'target.tag_filter': Record<string, unknown> }
      }
      bodies.push(body.settings['target.tag_filter'])
    }
    return bodies
  }

  function putCount(fetchMock: ReturnType<typeof vi.fn>): number {
    let puts = 0
    for (const call of fetchMock.mock.calls) {
      if (isMethod(call[1] as RequestInit | undefined, 'PUT')) puts += 1
    }
    return puts
  }

  /** Server that stores whatever a PUT sends, so a reload sees the saved filter. */
  function mockSavingFilterFetch(
    initial: Record<string, unknown> = storedFilter,
  ): ReturnType<typeof vi.fn> {
    let current = { ...initial }
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.includes('/api/settings') && isMethod(init, 'PUT')) {
        const body = JSON.parse(String(init?.body)) as {
          settings: { 'target.tag_filter': Record<string, unknown> }
        }
        current = { ...body.settings['target.tag_filter'] }
        return jsonResponse({ settings: { 'target.tag_filter': current } })
      }
      if (url.includes('/api/settings')) {
        return jsonResponse({ settings: { 'target.tag_filter': current } })
      }
      return jsonResponse({ error: 'unexpected' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)
    return fetchMock
  }

  it('defaults to the filename source with no arr criteria and no vendor copy', async () => {
    mockFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })

    expect(
      await screen.findByRole('heading', { name: 'Target selection' }),
    ).toBeInTheDocument()
    const card = filterCard()
    expect(
      within(card).getByText(
        'Which files the Processing Gate admits: tags in the Target filename, Radarr/Sonarr tags and root folders, or both. Tag criteria are always enforced when any are set. Donor ingestion is never gated.',
      ),
    ).toBeInTheDocument()
    expect(within(card).queryByText(/Tdarr/i)).toBeNull()
    expect(within(card).queryByText(/ArcA310/)).toBeNull()

    // The default source is filename, and only its criteria are on screen.
    const source = screen.getByLabelText('Tag source') as HTMLSelectElement
    expect(source).toHaveValue('filename')
    expect(source).toBeEnabled()
    expect(within(card).queryByLabelText('Add required *arr tag')).toBeNull()
    expect(within(card).queryByLabelText('Add excluded *arr tag')).toBeNull()
    expect(within(card).queryByRole('button', { name: 'Add folder…' })).toBeNull()
    expect(within(card).queryByText(/Radarr\/Sonarr root folders/i)).toBeNull()

    expect(screen.getByLabelText('Add required tag')).toHaveAttribute('placeholder', '[TAG]')

    expect(DEFAULT_SETTINGS['target.tag_filter']).toEqual({
      required_filename_tags: [],
      tag_match_mode: 'ANY',
      tag_case_sensitive: false,
      excluded_filename_tags: [],
      enforce_tag_filter: true,
      source_mode: 'filename',
      required_arr_tags: [],
      excluded_arr_tags: [],
      root_folder_paths: [],
    })
  })

  it('always enforces: the Enforce toggle is gone and the copy says so', async () => {
    mockFilterFetch({ ...storedFilter, source_mode: 'arr' })
    renderWithProviders(<SettingsPage />, { route: '/settings' })

    expect(
      await screen.findByRole('heading', { name: 'Target selection' }),
    ).toBeInTheDocument()
    const card = filterCard()
    // ADR-0012: enforcement is always on, so there is no switch to turn it off.
    expect(screen.queryByLabelText('Enforce tag filter')).toBeNull()
    expect(screen.queryByRole('switch', { name: /enforce/i })).toBeNull()
    expect(
      within(card).getByText(/Tag criteria are always enforced when any are set/i),
    ).toBeInTheDocument()
    expect(
      within(card).getByText(/has not matched to a Radarr\/Sonarr title are rejected/i),
    ).toBeInTheDocument()
    // Targets only: donor ingestion stays ungated.
    expect(within(card).getByText(/Donor ingestion is never gated/i)).toBeInTheDocument()
  })

  it('keeps a stored enforce_tag_filter=false in the payload and offers no Enforce control', async () => {
    const user = userEvent.setup()
    const stored = { ...storedFilter, enforce_tag_filter: false }
    const fetchMock = mockFilterFetch(stored)
    renderWithProviders(<SettingsPage />, { route: '/settings' })

    expect(
      await screen.findByRole('heading', { name: 'Target selection' }),
    ).toBeInTheDocument()
    expect(screen.queryByLabelText('Enforce tag filter')).toBeNull()
    expect(screen.queryByRole('switch', { name: /enforce/i })).toBeNull()

    await user.click(sectionSaveButton('Target selection'))
    await waitFor(() => {
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true)
    })
    // The gate ignores the flag on read; the payload preserves it so the stored
    // JSON shape does not drift (ADR-0012).
    expect(savedFilter(fetchMock).enforce_tag_filter).toBe(false)
  })

  it('TestTagSourceCanBeChosen: the select offers filename, arr and both and each choice is saved', async () => {
    const user = userEvent.setup()
    const fetchMock = mockSavingFilterFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(
      await screen.findByRole('heading', { name: 'Target selection' }),
    ).toBeInTheDocument()

    const card = filterCard()
    const source = within(card).getByLabelText('Tag source') as HTMLSelectElement
    expect(source).toBeEnabled()
    expect(Array.from(source.options).map((option) => option.value)).toEqual([
      'filename',
      'arr',
      'both',
    ])
    expect(Array.from(source.options).map((option) => option.textContent)).toEqual([
      'Filename tags',
      '*arr metadata',
      'Both',
    ])
    expect(source).toHaveValue('filename')
    // Filename mode shows only the filename criteria.
    expect(within(card).queryByLabelText('Add required *arr tag')).toBeNull()

    const save = sectionSaveButton('Target selection')
    for (const mode of ['arr', 'both', 'filename']) {
      // Let the previous save settle before touching the draft again.
      await waitFor(() => expect(save).toBeEnabled())
      await user.selectOptions(source, mode)
      await user.click(save)
      await waitFor(() => expect(savedFilters(fetchMock).at(-1)?.source_mode).toBe(mode))
      await waitFor(() => expect(screen.getByText('saved')).toBeInTheDocument())
    }
    // Each choice persists as chosen — the stored arrays are never rewritten.
    expect(savedFilters(fetchMock).map((saved) => saved.source_mode)).toEqual([
      'arr',
      'both',
      'filename',
    ])
  })

  it('TestArrCriteriaAreEditable: the three *arr lists save and survive a reload', async () => {
    const user = userEvent.setup()
    const fetchMock = mockSavingFilterFetch()
    const view = renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(
      await screen.findByRole('heading', { name: 'Target selection' }),
    ).toBeInTheDocument()

    await user.selectOptions(screen.getByLabelText('Tag source'), 'both')
    await user.type(screen.getByLabelText('Add required *arr tag'), 'Polish Dubbing{Enter}')
    await user.type(screen.getByLabelText('Add excluded *arr tag'), 'cam{Enter}')
    await user.type(screen.getByLabelText('Add root folder'), '/media/movies{Enter}')
    await user.click(screen.getByLabelText('Save Target selection'))
    await waitFor(() => expect(putCount(fetchMock)).toBe(1))

    expect(savedFilter(fetchMock)).toEqual({
      ...storedFilter,
      source_mode: 'both',
      required_arr_tags: ['Polish Dubbing'],
      excluded_arr_tags: ['cam'],
      root_folder_paths: ['/media/movies'],
    })

    // A reload fetches the saved filter back, so the entries are not a draft-only illusion.
    view.unmount()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(
      await screen.findByRole('heading', { name: 'Target selection' }),
    ).toBeInTheDocument()
    const card = filterCard()
    expect(within(card).getByLabelText('Tag source')).toHaveValue('both')
    expect(within(card).getByText('Polish Dubbing')).toBeInTheDocument()
    expect(within(card).getByText('cam')).toBeInTheDocument()
    expect(within(card).getByText('/media/movies')).toBeInTheDocument()
  })

  it('TestFilenameModeKeepsStoredArrCriteria: switching to filename saves the arr lists unchanged', async () => {
    const user = userEvent.setup()
    const stored = {
      ...storedFilter,
      source_mode: 'both',
      required_arr_tags: ['dub'],
      excluded_arr_tags: ['cam'],
      root_folder_paths: ['/media/movies'],
    }
    const fetchMock = mockSavingFilterFetch(stored)
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(
      await screen.findByRole('heading', { name: 'Target selection' }),
    ).toBeInTheDocument()

    const card = filterCard()
    const source = within(card).getByLabelText('Tag source') as HTMLSelectElement
    expect(source).toHaveValue('both')
    expect(within(card).getByLabelText('Add required *arr tag')).toBeInTheDocument()

    await user.selectOptions(source, 'filename')
    // Hidden, not cleared: the arr editors disappear but their values stay in the draft.
    expect(within(card).queryByLabelText('Add required *arr tag')).toBeNull()

    await user.click(screen.getByLabelText('Save Target selection'))
    await waitFor(() => expect(putCount(fetchMock)).toBe(1))
    expect(savedFilter(fetchMock)).toEqual({ ...stored, source_mode: 'filename' })
    await waitFor(() => expect(screen.getByText('saved')).toBeInTheDocument())

    // Switching back shows the same criteria instead of an emptied form.
    await user.selectOptions(source, 'both')
    expect(await within(card).findByText('dub')).toBeInTheDocument()
    expect(within(card).getByText('cam')).toBeInTheDocument()
    expect(within(card).getByText('/media/movies')).toBeInTheDocument()
  })

  it('TestEmptyArrCriteriaExplainsTheMatch: no criteria says what the source admits', async () => {
    mockSavingFilterFetch({ ...storedFilter, source_mode: 'arr' })
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(
      await screen.findByRole('heading', { name: 'Target selection' }),
    ).toBeInTheDocument()

    const card = filterCard()
    expect(within(card).getByLabelText('Tag source')).toHaveValue('arr')
    // D-TAGS: an empty list is a valid, explained state — not a blank box.
    const note = within(card).getByRole('note', { name: 'Empty *arr criteria' })
    expect(note).toHaveTextContent(/matches every title Dubarr has matched/i)
    expect(note).toHaveTextContent(/does not fill in default tags/i)
    expect(
      within(card).getByText(/has not matched to a Radarr\/Sonarr title are rejected/i),
    ).toBeInTheDocument()
    expect(within(card).getByLabelText('Add required *arr tag')).toHaveValue('')
    expect(within(card).getByLabelText('Add excluded *arr tag')).toHaveValue('')
    expect(within(card).getByLabelText('Add root folder')).toHaveValue('')
  })

  it('applies the match-mode control to the filename tags', async () => {
    const user = userEvent.setup()
    const fetchMock = mockFilterFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(
      await screen.findByRole('heading', { name: 'Target selection' }),
    ).toBeInTheDocument()

    await user.selectOptions(screen.getByLabelText('Tag match mode'), 'REGEX')
    await user.click(screen.getByLabelText('Save Target selection'))
    await waitFor(() => {
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true)
    })
    expect(savedFilter(fetchMock).tag_match_mode).toBe('REGEX')
  })
})

describe('audio transcode rules', () => {
  /** The language vocabulary the rule's combobox reads. */
  const AUDIO_LANGUAGES = {
    languages: [
      { code: 'en', iso3: 'eng', iso2b: 'eng', name: 'English' },
      { code: 'pl', iso3: 'pol', iso2b: 'pol', name: 'Polish' },
    ],
  }

  function mockAudioFetch(stored: Record<string, unknown> = {}): ReturnType<typeof vi.fn> {
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.includes('/api/languages')) {
        return jsonResponse(AUDIO_LANGUAGES)
      }
      if (url.includes('/api/settings') && isMethod(init, 'GET')) {
        return jsonResponse({ settings: stored })
      }
      if (url.includes('/api/settings') && isMethod(init, 'PUT')) {
        return jsonResponse({ settings: {} })
      }
      return jsonResponse({ error: 'unexpected' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)
    return fetchMock
  }

  function savedRules(fetchMock: ReturnType<typeof vi.fn>) {
    const put = fetchMock.mock.calls.find(([, init]) => isMethod(init, 'PUT'))
    expect(put).toBeDefined()
    const body = JSON.parse(String(put?.[1]?.body)) as {
      settings: { 'audio.options': { rules: unknown[] } }
    }
    return body.settings['audio.options'].rules
  }

  it('defaults to no rules and states that nothing is transcoded', async () => {
    mockAudioFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })

    expect(await screen.findByRole('heading', { name: 'Audio transcoding' })).toBeInTheDocument()
    expect(
      screen.getByText('No rules — audio is copied losslessly.'),
    ).toBeInTheDocument()
    expect(DEFAULT_SETTINGS['audio.options']).toEqual({ rules: [] })
  })

  it('adds an ordered Opus rule and saves the whole audio.options section', async () => {
    const user = userEvent.setup()
    const fetchMock = mockAudioFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Audio transcoding' })).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: 'Add rule' }))
    // A new rule starts disabled; the operator enables it after setting conditions.
    const ruleOne = screen.getByRole('switch', { name: 'Rule 1 enabled' })
    expect(ruleOne).toHaveAttribute('aria-checked', 'false')
    await user.click(ruleOne)
    await user.type(screen.getByLabelText('Add source codec'), 'pcm_s16le{Enter}')
    await user.type(screen.getByLabelText('Rule 1 bitrate (bps)'), '96000')
    await user.type(screen.getByLabelText('Rule 1 output channels'), '2')

    await user.click(screen.getByLabelText('Save Audio transcoding'))
    await waitFor(() => {
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true)
    })

    const rules = savedRules(fetchMock)
    expect(rules).toHaveLength(1)
    expect(rules[0]).toMatchObject({
      enabled: true,
      when: { source_codecs: ['pcm_s16le'] },
      then: { codec: 'opus', bitrate_bps: 96000, channels: 2 },
    })
  })

  it('creates a rule disabled with a catch-all warning and saves it disabled', async () => {
    const user = userEvent.setup()
    const fetchMock = mockAudioFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Audio transcoding' })).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: 'Add rule' }))

    const ruleOne = screen.getByRole('switch', { name: 'Rule 1 enabled' })
    expect(ruleOne).toHaveAttribute('aria-checked', 'false')
    expect(screen.getByTestId('rule-1-catch-all')).toHaveTextContent(
      'This rule has no conditions yet; once enabled it will match every track.',
    )

    await user.click(screen.getByLabelText('Save Audio transcoding'))
    await waitFor(() => {
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true)
    })

    expect(savedRules(fetchMock)[0]).toMatchObject({
      enabled: false,
      when: { source_codecs: [] },
    })
  })

  it('keeps the catch-all warning while enabled with no conditions and hides it once one is set', async () => {
    const user = userEvent.setup()
    mockAudioFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Audio transcoding' })).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: 'Add rule' }))
    await user.click(screen.getByRole('switch', { name: 'Rule 1 enabled' }))

    const warning = () => screen.getByTestId('rule-1-catch-all')
    expect(warning()).toHaveTextContent(
      'This rule has no conditions, so it matches every track and re-encodes all injected audio.',
    )

    await user.type(screen.getByLabelText('Add source codec'), 'pcm_s16le{Enter}')
    expect(screen.queryByTestId('rule-1-catch-all')).toBeNull()

    await user.click(screen.getByLabelText('Remove pcm_s16le'))
    expect(warning()).toHaveTextContent(
      'This rule has no conditions, so it matches every track and re-encodes all injected audio.',
    )
  })

  it('warns on a pre-existing enabled catch-all rule from the stored settings', async () => {
    mockAudioFetch({
      'audio.options': {
        rules: [{ enabled: true, when: {}, then: { codec: 'opus' } }],
      },
    })
    renderWithProviders(<SettingsPage />, { route: '/settings' })

    expect(await screen.findByTestId('rule-1-catch-all')).toHaveTextContent(
      'This rule has no conditions, so it matches every track and re-encodes all injected audio.',
    )
    expect(screen.getByRole('switch', { name: 'Rule 1 enabled' })).toHaveAttribute(
      'aria-checked',
      'true',
    )
  })

  it('strips incompatible action fields when the output codec changes', async () => {
    const user = userEvent.setup()
    const fetchMock = mockAudioFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Audio transcoding' })).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: 'Add rule' }))
    await user.type(screen.getByLabelText('Rule 1 bitrate (bps)'), '96000')
    await user.type(screen.getByLabelText('Rule 1 output channels'), '2')
    await user.selectOptions(screen.getByLabelText('Rule 1 output codec'), 'flac')
    await user.selectOptions(screen.getByLabelText('Rule 1 output codec'), 'keep')

    await user.click(screen.getByLabelText('Save Audio transcoding'))
    await waitFor(() => {
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true)
    })

    const rule = savedRules(fetchMock)[0] as {
      then: Record<string, unknown>
    }
    expect(rule.then.codec).toBe('keep')
    for (const field of ['bitrate_bps', 'channels', 'channel_layout', 'sample_rate']) {
      expect(Object.prototype.hasOwnProperty.call(rule.then, field)).toBe(false)
    }
  })

  it('offers only layouts the output codec can encode and prunes one it cannot', async () => {
    const user = userEvent.setup()
    const fetchMock = mockAudioFetch({
      'audio.options': {
        rules: [
          {
            enabled: true,
            when: { source_codecs: ['pcm_s16le'] },
            // Saved before libopus's layout set was validated.
            then: { codec: 'flac', channels: 4, channel_layout: '4.0' },
          },
        ],
      },
    })
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Audio transcoding' })).toBeInTheDocument()

    const options = (label: string) =>
      Array.from((screen.getByLabelText(label) as HTMLSelectElement).options, (option) => option.value)

    // 2.1 is offered for codecs that accept it (FLAC here); 4 channel audio is
    // named quad.
    expect(options('Rule 1 output layout')).toContain('2.1')
    expect(options('Rule 1 output layout')).toContain('quad')

    // Switching to Opus drops the 4.0/2.1 layouts it cannot encode, but keeps
    // the channel count the operator chose.
    await user.selectOptions(screen.getByLabelText('Rule 1 output codec'), 'opus')
    expect(options('Rule 1 output layout')).not.toContain('4.0')
    expect(options('Rule 1 output layout')).not.toContain('2.1')
    expect(options('Rule 1 output layout')).toContain('quad')

    await user.click(screen.getByLabelText('Save Audio transcoding'))
    await waitFor(() => {
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true)
    })

    const rule = savedRules(fetchMock)[0] as { then: Record<string, unknown> }
    expect(rule.then.codec).toBe('opus')
    expect(rule.then.channels).toBe(4)
    expect(Object.prototype.hasOwnProperty.call(rule.then, 'channel_layout')).toBe(false)
  })

  it('stores the picked vocabulary language as its ISO 639-1 code', async () => {
    const user = userEvent.setup()
    const fetchMock = mockAudioFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Audio transcoding' })).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: 'Add rule' }))
    await user.click(screen.getByLabelText('Rule 1 language code'))
    await user.click(await screen.findByRole('option', { name: 'Polish (pol)' }))

    expect(screen.getByLabelText('Rule 1 language code')).toHaveValue('Polish (pol)')
    await user.click(screen.getByLabelText('Save Audio transcoding'))
    await waitFor(() => {
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true)
    })

    const rules = savedRules(fetchMock)
    expect(rules[0]).toMatchObject({ when: { lang_iso2: 'pl' } })
  })

  it('clears the rule language to empty with Any language', async () => {
    const user = userEvent.setup()
    const fetchMock = mockAudioFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Audio transcoding' })).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: 'Add rule' }))
    const language = () => screen.getByLabelText('Rule 1 language code')
    await user.click(language())
    await user.click(await screen.findByRole('option', { name: 'Polish (pol)' }))
    await user.click(language())
    await user.click(await screen.findByRole('option', { name: 'Any language' }))

    expect(language()).toHaveValue('')
    await user.click(screen.getByLabelText('Save Audio transcoding'))
    await waitFor(() => {
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true)
    })

    const rule = savedRules(fetchMock)[0] as { when: Record<string, unknown> }
    expect(Object.prototype.hasOwnProperty.call(rule.when, 'lang_iso2')).toBe(false)
  })
})

describe('parallel checkpoints (U-DSP.8)', () => {
  const storedSync = {
    max_offset_sec: 180,
    checkpoint_positions_pct: [10, 25, 40, 55, 70, 85],
    checkpoint_window_sec: 150,
    preview_positions_pct: [10, 25, 50, 75, 90],

    parallel_checkpoints: 1,
    analysis_source: 'full',
    lowpass_filter: 'current',
  }

  function mockSyncFetch(): ReturnType<typeof vi.fn> {
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.includes('/api/settings') && isMethod(init, 'PUT')) {
        return jsonResponse({ settings: { 'sync.defaults': storedSync } })
      }
      if (url.includes('/api/settings')) {
        return jsonResponse({ settings: { 'sync.defaults': storedSync } })
      }
      return jsonResponse({ error: 'unexpected' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)
    return fetchMock
  }

  function syncCard(): HTMLElement {
    const element = document.getElementById(settingsSectionId('sync.defaults'))
    expect(element).not.toBeNull()
    return element as HTMLElement
  }

  function savedSync(fetchMock: ReturnType<typeof vi.fn>): Record<string, unknown> {
    const put = fetchMock.mock.calls.find(([, init]) => isMethod(init, 'PUT'))
    expect(put).toBeDefined()
    const body = JSON.parse(String(put?.[1]?.body)) as {
      settings: Record<string, Record<string, unknown>>
    }
    // Only the section that changed is sent; every other field goes back as it
    // arrived, so a save cannot rewrite the operator's other sync defaults.
    expect(Object.keys(body.settings)).toEqual(['sync.defaults'])
    return body.settings['sync.defaults']
  }

  it('renders the field beside the checkpoint window with its help text', async () => {
    mockSyncFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Sync defaults' })).toBeInTheDocument()

    const field = within(syncCard()).getByLabelText('Parallel checkpoints')
    expect(field).toHaveValue(1)
    expect(field).toHaveAttribute('min', '1')
    expect(field).toHaveAttribute('max', '8')

    const trigger = screen.getByRole('button', { name: 'About Parallel checkpoints' })
    const helpId = field.getAttribute('aria-describedby') ?? ''
    expect(helpId).not.toBe('')
    expect(trigger).toHaveAttribute('aria-describedby', helpId)
    act(() => trigger.focus())
    const tooltip = await screen.findByRole('tooltip')
    expect(tooltip).toHaveTextContent(SETTINGS_HELP['sync.defaults'].parallel_checkpoints)
    // The measured cost, not the earlier estimate that the plan corrected.
    expect(tooltip).toHaveTextContent(/about 400 MB per extra worker/i)
    expect(tooltip).toHaveTextContent(/4 GB container gets 4 workers/i)
    expect(tooltip.textContent).not.toMatch(/170 MB/)
  })

  it('saves 4 and leaves every other sync default untouched', async () => {
    const user = userEvent.setup()
    const fetchMock = mockSyncFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Sync defaults' })).toBeInTheDocument()

    const field = within(syncCard()).getByLabelText('Parallel checkpoints')
    await user.clear(field)
    await user.type(field, '4')
    await user.click(screen.getByLabelText('Save Sync defaults'))

    await waitFor(() =>
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true),
    )
    expect(savedSync(fetchMock)).toEqual({ ...storedSync, parallel_checkpoints: 4 })
  })

  it('refuses 0 and 9 with the validator message and keeps the last valid value', async () => {
    const user = userEvent.setup()
    const fetchMock = mockSyncFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Sync defaults' })).toBeInTheDocument()

    const field = within(syncCard()).getByLabelText('Parallel checkpoints')

    await user.clear(field)
    await user.type(field, '0')
    expect(await within(syncCard()).findByRole('alert')).toHaveTextContent(
      'parallel_checkpoints must be 1..8',
    )

    // The refused entry stays visible, but the section saves the last value the
    // engine can actually use.
    await user.click(sectionSaveButton('Sync defaults'))
    await waitFor(() =>
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true),
    )
    expect(savedSync(fetchMock).parallel_checkpoints).toBe(1)

    await user.clear(field)
    await user.type(field, '9')
    expect(within(syncCard()).getByRole('alert')).toHaveTextContent(
      'parallel_checkpoints must be 1..8',
    )
    expect(field).toHaveValue(9)
  })
})

// analysis_source (U-WIN.6). The backend serves a materialised value, but a
// section stored before the key existed (or an older server) must still render
// a *selected* option — a blank select is the finding-4 symptom — and an
// untouched save must send the mode it displays, not leave the key out.
describe('analysis source (U-WIN.6)', () => {
  const storedSync = {
    max_offset_sec: 180,
    checkpoint_positions_pct: [10, 25, 40, 55, 70, 85],
    checkpoint_window_sec: 150,
    preview_positions_pct: [10, 25, 50, 75, 90],

    parallel_checkpoints: 1,
    analysis_source: 'full',
    lowpass_filter: 'current',
  }

  /** The same section as stored before the key existed: no analysis_source. */
  const legacySync = {
    max_offset_sec: 180,
    checkpoint_positions_pct: [10, 25, 40, 55, 70, 85],
    checkpoint_window_sec: 150,
    preview_positions_pct: [10, 25, 50, 75, 90],

    parallel_checkpoints: 1,
  }

  function mockSyncFetch(
    section: Record<string, unknown>,
  ): ReturnType<typeof vi.fn> {
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.includes('/api/settings') && isMethod(init, 'PUT')) {
        return jsonResponse({ settings: { 'sync.defaults': section } })
      }
      if (url.includes('/api/settings')) {
        return jsonResponse({ settings: { 'sync.defaults': section } })
      }
      return jsonResponse({ error: 'unexpected' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)
    return fetchMock
  }

  function syncCard(): HTMLElement {
    const element = document.getElementById(settingsSectionId('sync.defaults'))
    expect(element).not.toBeNull()
    return element as HTMLElement
  }

  function analysisSelect(): HTMLSelectElement {
    return within(syncCard()).getByLabelText('Analysis source') as HTMLSelectElement
  }

  function savedSync(fetchMock: ReturnType<typeof vi.fn>): Record<string, unknown> {
    const put = fetchMock.mock.calls.find(([, init]) => isMethod(init, 'PUT'))
    expect(put).toBeDefined()
    const body = JSON.parse(String(put?.[1]?.body)) as {
      settings: Record<string, Record<string, unknown>>
    }
    expect(Object.keys(body.settings)).toEqual(['sync.defaults'])
    return body.settings['sync.defaults']
  }

  it('renders Windows and Full with the stored mode selected and its help text', async () => {
    mockSyncFetch(storedSync)
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Sync defaults' })).toBeInTheDocument()

    const field = analysisSelect()
    expect(field).toHaveValue('full')
    expect(Array.from(field.options).map((option) => option.value)).toEqual(['windows', 'full'])

    const trigger = screen.getByRole('button', { name: 'About Analysis source' })
    const helpId = field.getAttribute('aria-describedby') ?? ''
    expect(helpId).not.toBe('')
    expect(trigger).toHaveAttribute('aria-describedby', helpId)
    act(() => trigger.focus())
    const tooltip = await screen.findByRole('tooltip')
    expect(tooltip).toHaveTextContent(SETTINGS_HELP['sync.defaults'].analysis_source)
    expect(tooltip).toHaveTextContent(/several times faster/i)
    expect(tooltip).toHaveTextContent(/never falls back/i)
  })

  it('saves full plus 4 parallel workers and leaves every other field untouched', async () => {
    const user = userEvent.setup()
    const fetchMock = mockSyncFetch({ ...storedSync, analysis_source: 'windows' })
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Sync defaults' })).toBeInTheDocument()

    expect(analysisSelect()).toHaveValue('windows')
    await user.selectOptions(analysisSelect(), 'full')

    const workers = within(syncCard()).getByLabelText('Parallel checkpoints')
    await user.clear(workers)
    await user.type(workers, '4')
    await user.click(screen.getByLabelText('Save Sync defaults'))

    await waitFor(() =>
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true),
    )
    expect(savedSync(fetchMock)).toEqual({ ...storedSync, parallel_checkpoints: 4 })
  })

  it('renders the default for a section without the key and saves it untouched', async () => {
    const user = userEvent.setup()
    const fetchMock = mockSyncFetch(legacySync)
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Sync defaults' })).toBeInTheDocument()

    // Never a blank control: the compiled default is what the operator sees.
    const field = analysisSelect()
    expect(field).toHaveValue('windows')
    expect(field.value).not.toBe('')

    // An untouched save PATCHes the mode it displays, so the section is
    // complete from then on instead of relying on the read-time default.
    await user.click(sectionSaveButton('Sync defaults'))
    await waitFor(() =>
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true),
    )
    expect(savedSync(fetchMock)).toEqual({ ...legacySync, analysis_source: 'windows' })
  })
})

// lowpass_filter (#255) has no control and no help entry: the section is only
// read and round-tripped. The SPA default mirrors syncband.Default, and the key
// sits in DEFAULT_SETTINGS so a save of a served non-default name cannot drop
// it. The exact-section tests above pin that the field survives a save.
describe('lowpass filter default (#255)', () => {
  it('ships the current band', () => {
    expect(DEFAULT_SETTINGS['sync.defaults'].lowpass_filter).toBe('current')
  })

  it('round-trips a non-default band through an untouched save', async () => {
    const user = userEvent.setup()
    const served = {
      max_offset_sec: 180,
      checkpoint_positions_pct: [10, 25, 40, 55, 70, 85],
      checkpoint_window_sec: 150,
      preview_positions_pct: [10, 25, 50, 75, 90],

      parallel_checkpoints: 1,
      analysis_source: 'windows',
      lowpass_filter: 'bandreject_speech',
    }
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.includes('/api/settings') && isMethod(init, 'PUT')) {
        return jsonResponse({ settings: { 'sync.defaults': served } })
      }
      if (url.includes('/api/settings')) {
        return jsonResponse({ settings: { 'sync.defaults': served } })
      }
      return jsonResponse({ error: 'unexpected' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Sync defaults' })).toBeInTheDocument()

    await user.click(sectionSaveButton('Sync defaults'))
    await waitFor(() =>
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true),
    )
    const put = fetchMock.mock.calls.find(([, init]) => isMethod(init, 'PUT'))
    const body = JSON.parse(String(put?.[1]?.body)) as {
      settings: Record<string, Record<string, unknown>>
    }
    expect(body.settings['sync.defaults'].lowpass_filter).toBe('bandreject_speech')
  })
})

describe('watch options defaults', () => {
  it('shows the 60 s scan interval before the section has ever been saved', async () => {
    mockFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })

    expect(await screen.findByRole('heading', { name: 'Watch options' })).toBeInTheDocument()
    expect(screen.getByLabelText('Scan interval (s)')).toHaveValue(60)
  })
})

// Settings offered presets and help. Both pages now read one shared help table
// and one shared preset list, so the wizard explains the accepted forms too.
describe('setup wizard language help', () => {
  const VIRGIN = { initialized: false, authenticated: false, keyring_available: true }
  const CLAIMED = { initialized: true, authenticated: true, keyring_available: true }

  /** The `settings` object of a PUT /api/settings body, or {} when unparseable. */
  function putSettingsBody(init?: RequestInit): Record<string, unknown> {
    if (typeof init?.body !== 'string') return {}
    try {
      const parsed = JSON.parse(init.body) as { settings?: Record<string, unknown> }
      return parsed.settings ?? {}
    } catch {
      return {}
    }
  }

  // The wizard PUTs /api/settings twice before the language fields exist:
  // once for storage paths, once for the language policy. The save hook is
  // therefore only consulted for the language payload — answering 400 to the
  // storage save would stall the wizard on step 1 and never reach the fields
  // under test.
  function mockWizardFetch(
    onSave: (settings: Record<string, unknown>) => Response = () => jsonResponse({ settings: {} }),
    stored: Record<string, unknown> = {},
  ): ReturnType<typeof vi.fn> {
    let statusCalls = 0
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.includes('/api/auth/setup') && isMethod(init, 'POST')) {
        return jsonResponse({ id: 1, username: 'admin', is_admin: true }, 201)
      }
      if (url.includes('/api/auth/status')) {
        statusCalls += 1
        return jsonResponse(statusCalls === 1 ? VIRGIN : CLAIMED)
      }
      if (url.includes('/api/auth/login') && isMethod(init, 'POST')) {
        return jsonResponse({ id: 1, username: 'admin', is_admin: true })
      }
      if (url.includes('/api/settings') && isMethod(init, 'PUT')) {
        const settings = putSettingsBody(init)
        // Only the language-policy payload is under test; every other wizard
        // save (storage paths) succeeds so the wizard can advance.
        if (!('languages.policy' in settings)) return jsonResponse({ settings })
        return onSave(settings)
      }
      if (url.includes('/api/settings')) return jsonResponse({ settings: stored })
      return jsonResponse({ error: `unexpected ${url}` }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)
    return fetchMock
  }

  /** One StringListEditor's own subtree, selected by its input label. */
  function editorFor(inputLabel: string): HTMLElement {
    const input = screen.getByLabelText(inputLabel)
    const root = input.closest('div.space-y-2')
    expect(root).not.toBeNull()
    return root as HTMLElement
  }

  async function reachLanguagesStep() {
    const user = userEvent.setup()
    await user.type(screen.getByLabelText('Username'), 'admin')
    await user.type(screen.getByLabelText('Password'), 'longenough')
    await user.type(screen.getByLabelText('Confirm password'), 'longenough')
    await user.click(screen.getByRole('button', { name: /create administrator/i }))
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()
    await user.type(screen.getByLabelText('Watch folder'), '/media/watch')
    await user.type(screen.getByLabelText('Audio Vault'), '/media/vault')
    await user.click(screen.getByRole('button', { name: /save & continue/i }))
    expect(await screen.findByRole('heading', { name: 'Languages & tags' })).toBeInTheDocument()
    return user
  }

  it('hides the org preset once the default reference policy contains it', async () => {
    mockWizardFetch()
    renderWithProviders(<SetupPage />, { route: '/setup' })
    const user = await reachLanguagesStep()

    // Placeholders advertise the ISO 639-3 codes the vocabulary suggests.
    expect(screen.getByLabelText('Add donor language')).toHaveAttribute('placeholder', 'pol')
    expect(screen.getByLabelText('Add target language')).toHaveAttribute('placeholder', 'pol')
    expect(screen.getByLabelText('Add reference language')).toHaveAttribute('placeholder', 'eng')

    // The shipped default already lists org in all three groups, so offering it
    // as a chip would be dead weight; the other token stays one click away.
    const reference = editorFor('Add reference language')
    expect(
      within(reference).queryByRole('button', { name: 'org — original language from *arr' }),
    ).not.toBeInTheDocument()
    expect(within(reference).getByRole('button', { name: 'Remove org' })).toBeInTheDocument()
    expect(
      within(reference).getByRole('button', { name: 'all — any shared language' }),
    ).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: 'About Target languages' }))
    expect(await screen.findByRole('tooltip')).toHaveTextContent(
      SETTINGS_HELP['languages.policy'].target_languages,
    )
    await user.keyboard('{Escape}')
    expect(screen.queryByRole('tooltip')).toBeNull()

    await user.click(screen.getByRole('button', { name: 'About Reference languages' }))
    expect(await screen.findByRole('tooltip')).toHaveTextContent(
      SETTINGS_HELP['languages.policy'].reference_languages,
    )
  })

  it('adds org from the preset when the stored policy does not contain it', async () => {
    mockWizardFetch(undefined, {
      'languages.policy': {
        donor_languages: ['pl', 'en', 'org'],
        target_languages: ['pl', 'org'],
        reference_languages: ['en'],
        original_language_from_arr: true,
        prefer_original_language: true,
      },
    })
    renderWithProviders(<SetupPage />, { route: '/setup' })
    const user = await reachLanguagesStep()

    const reference = editorFor('Add reference language')
    await user.click(
      within(reference).getByRole('button', { name: 'org — original language from *arr' }),
    )
    expect(within(reference).getByRole('button', { name: 'Remove org' })).toBeInTheDocument()
    expect(
      within(reference).queryByRole('button', { name: 'org — original language from *arr' }),
    ).not.toBeInTheDocument()
  })

  it('writes the complete new section and never the retired keys', async () => {
    const fetchMock = mockWizardFetch()
    renderWithProviders(<SetupPage />, { route: '/setup' })
    const user = await reachLanguagesStep()

    await user.click(screen.getByRole('button', { name: /save & continue/i }))
    await waitFor(() => {
      expect(
        fetchMock.mock.calls.some(
          ([, init]) => isMethod(init, 'PUT') && String(init?.body).includes('languages.policy'),
        ),
      ).toBe(true)
    })

    const put = fetchMock.mock.calls.find(
      ([, init]) => isMethod(init, 'PUT') && String(init?.body).includes('languages.policy'),
    )
    const policy = putSettingsBody(put?.[1])['languages.policy'] as Record<string, unknown>
    // The wizard saves the whole section: three groups and the booleans.
    expect(policy).toEqual({
      donor_languages: ['pl', 'en', 'org'],
      target_languages: ['pl', 'org'],
      reference_languages: ['en', 'org'],
      original_language_from_arr: true,
      prefer_original_language: true,
    })
    expect(policy).not.toHaveProperty('target_import_languages')
    expect(policy).not.toHaveProperty('extra_reference_languages')
  })

  it('requires at least one donor language before saving the step', async () => {
    const fetchMock = mockWizardFetch()
    renderWithProviders(<SetupPage />, { route: '/setup' })
    const user = await reachLanguagesStep()

    const donor = editorFor('Add donor language')
    // Target and reference may be empty; donor may not.
    for (const code of ['pl', 'en', 'org']) {
      await user.click(within(donor).getByRole('button', { name: `Remove ${code}` }))
    }
    await user.click(screen.getByRole('button', { name: /save & continue/i }))

    expect(await screen.findByText('Add at least one donor language.')).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Languages & tags' })).toBeInTheDocument()
    expect(
      fetchMock.mock.calls.some(
        ([, init]) => isMethod(init, 'PUT') && String(init?.body).includes('languages.policy'),
      ),
    ).toBe(false)
  })

  it('reviews the three groups on the Finish step', async () => {
    mockWizardFetch()
    renderWithProviders(<SetupPage />, { route: '/setup' })
    const user = await reachLanguagesStep()

    await user.click(screen.getByRole('button', { name: /save & continue/i }))
    expect(await screen.findByRole('heading', { name: 'Radarr & Sonarr' })).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Skip for now' }))
    expect(await screen.findByRole('heading', { name: 'Ready to go' })).toBeInTheDocument()

    for (const label of ['Donor languages', 'Target languages', 'Reference languages']) {
      expect(screen.getByText(label)).toBeInTheDocument()
    }
    expect(screen.getByText('pl, en, org')).toBeInTheDocument()
    expect(screen.getByText('pl, org')).toBeInTheDocument()
    expect(screen.getByText('en, org')).toBeInTheDocument()
  })

  it('shows the server error naming the rejected language next to the fields', async () => {
    // The store's rejection NAMES the offending value, so the copy cannot be
    // faked client-side; the 400 applies to the language save only.
    const rejected: Record<string, unknown>[] = []
    mockWizardFetch((settings) => {
      rejected.push(settings)
      return jsonResponse(
        {
          error:
            'settings: invalid value: languages.policy: language "zzz" is not recognised: use a code (pl, pol) or a language name (Polish)',
        },
        400,
      )
    })
    renderWithProviders(<SetupPage />, { route: '/setup' })
    const user = await reachLanguagesStep()

    await user.type(screen.getByLabelText('Add reference language'), 'zzz{Enter}')
    await user.click(screen.getByRole('button', { name: /save & continue/i }))

    // The message is the server's, not a client-side guess: it names the value.
    expect(await screen.findByText(/language "zzz" is not recognised/)).toBeInTheDocument()
    // And the rejection hit the language payload, never the storage-step save.
    expect(rejected.length).toBeGreaterThan(0)
    for (const payload of rejected) expect(payload).toHaveProperty('languages.policy')
  })
})

describe('languages policy defaults', () => {
  it("mirrors the backend's three groups", () => {
    // settings.DefaultLanguagesPolicy(): donor pl,en,org; target pl,org;
    // reference en,org; the booleans unchanged.
    expect(DEFAULT_SETTINGS['languages.policy']).toEqual({
      donor_languages: ['pl', 'en', 'org'],
      target_languages: ['pl', 'org'],
      reference_languages: ['en', 'org'],
      original_language_from_arr: true,
      prefer_original_language: true,
    })
  })
})

describe('Settings frame (#337)', () => {
  it('keeps Export JSON as the header primary action, beside the title', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input)
        if (url.includes('/api/settings/arr')) return jsonResponse({ instances: [] })
        if (url.includes('/api/library/roots')) return jsonResponse({})
        if (url.includes('/api/settings')) return jsonResponse({ settings: {} })
        return jsonResponse({ error: 'unexpected' }, 404)
      }),
    )
    renderWithProviders(<SettingsPage />, { route: '/settings' })

    const heading = await screen.findByRole('heading', { name: 'Settings', level: 1 })
    const exportButton = screen.getByRole('button', { name: 'Export JSON' })
    expect(screen.getAllByRole('button', { name: 'Export JSON' })).toHaveLength(1)

    // Export is handed to the new slot, not the deprecated `actions` alias.
    expect(pageHeaderProps.current?.primaryAction).toBeTruthy()
    expect(pageHeaderProps.current?.actions).toBeUndefined()

    // First child is the title/description cluster; Export belongs to the
    // right-hand cluster that PageHeader renders for primaryAction.
    const header = heading.parentElement?.parentElement?.parentElement as HTMLElement
    const titleCluster = header.children[0]
    const actionCluster = header.children[1]
    expect(titleCluster).toBe(heading.parentElement?.parentElement)
    expect(actionCluster).toBe(exportButton.parentElement)
    expect(titleCluster).not.toContainElement(exportButton)
  })
})

// #352/#355: a helper sits beside the control it explains, and the three
// list-specific empty sentences belong to their own editor — never a popover
// the operator has to discover, and never a shared "No entries yet." that
// says nothing about what an empty list means.
describe('inline settings helpers (#352, #355)', () => {
  const helperSettings = {
    'storage.paths': {
      watch_dir: '/watch',
      vault_dir: '/vault',
      work_dir: '/work',
      output_dir: '/deliver',
    },
    'mux.options': { output_mode: 'separate' },
    'vault.options': { compress_references: false },
    'target.tag_filter': {
      required_filename_tags: [],
      tag_match_mode: 'ANY',
      tag_case_sensitive: false,
      excluded_filename_tags: [],
      enforce_tag_filter: true,
      source_mode: 'arr',
      required_arr_tags: [],
      excluded_arr_tags: [],
      root_folder_paths: [],
    },
  }

  function mockHelperFetch(): ReturnType<typeof vi.fn> {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      if (String(input).includes('/api/settings')) {
        return jsonResponse({ settings: helperSettings })
      }
      return jsonResponse({ error: 'unexpected' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)
    return fetchMock
  }

  /** One StringListEditor's own subtree, selected by its input label. */
  function editorFor(inputLabel: string): HTMLElement {
    const root = screen.getByLabelText(inputLabel).closest('div.space-y-2')
    expect(root).not.toBeNull()
    return root as HTMLElement
  }

  it('shows the field helpers without opening a popover', async () => {
    mockHelperFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })

    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()
    expect(
      screen.getByText(
        'Incoming donor media — picked up once its size is stable across two checks.',
      ),
    ).toBeInTheDocument()
    expect(
      screen.getByText(
        'Write-once archive of extracted tracks, kept outside your video library.',
      ),
    ).toBeInTheDocument()
    expect(
      screen.getByText(
        'Opus at import only; dub tracks and existing vault files are unchanged.',
      ),
    ).toBeInTheDocument()
    expect(
      screen.getByText(
        'Replace overwrites the target in place; separate writes to the mux output folder.',
      ),
    ).toBeInTheDocument()
    expect(
      screen.getByText(
        'Where <name>.dubarr.mkv is written in separate mode; the target is left untouched.',
      ),
    ).toBeInTheDocument()
  })

  it('keeps the root-folder allowlist hint and the picker note as two lines', async () => {
    mockHelperFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Target selection' })).toBeInTheDocument()

    const hint = screen.getByText('Allowlist of *arr root folders — empty means any folder.')
    const note = screen.getByText(
      'Type the paths here — the local path picker browses this machine, not the *arr host.',
    )
    expect(hint).not.toBe(note)
    expect(hint.tagName).toBe('P')
    expect(note.tagName).toBe('P')
  })

  it('gives each *arr list its own empty sentence and leaves the filename list generic', async () => {
    mockHelperFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Target selection' })).toBeInTheDocument()

    const required = editorFor('Add required *arr tag')
    expect(
      within(required).getByText('No required *arr tags — any matched *arr title passes.'),
    ).toBeInTheDocument()
    // Each sentence is local to its own editor, never copied across the card.
    expect(
      within(required).queryByText('No excluded *arr tags — no *arr title is rejected by this list.'),
    ).toBeNull()

    const excluded = editorFor('Add excluded *arr tag')
    expect(
      within(excluded).getByText('No excluded *arr tags — no *arr title is rejected by this list.'),
    ).toBeInTheDocument()
    expect(
      within(excluded).getByText('Must not contain — any listed tag rejects the title.'),
    ).toBeInTheDocument()

    const excludedFilename = editorFor('Add excluded tag')
    expect(
      within(excludedFilename).getByText(
        'No excluded filename tags — nothing is rejected by this list.',
      ),
    ).toBeInTheDocument()

    const requiredFilename = editorFor('Add required tag')
    expect(within(requiredFilename).getByText('No entries yet.')).toBeInTheDocument()
    expect(within(requiredFilename).queryByText(/No required \*arr tags/)).toBeNull()
  })

  it('keeps the long-form InfoTips for the fields with an inline helper', async () => {
    const user = userEvent.setup()
    mockHelperFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: 'About Watch folder' }))
    expect(await screen.findByRole('tooltip')).toHaveTextContent(
      SETTINGS_HELP['storage.paths'].watch_dir,
    )
    await user.keyboard('{Escape}')

    await user.click(screen.getByRole('button', { name: 'About Excluded *arr tags' }))
    expect(await screen.findByRole('tooltip')).toHaveTextContent(
      SETTINGS_HELP['target.tag_filter'].excluded_arr_tags,
    )
  })

  it('opens the browser from a field under the shared File Browser title', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    const field = screen.getByLabelText('Watch folder').closest('div') as HTMLElement
    await user.click(within(field).getByRole('button', { name: 'Open file browser' }))

    const dialog = await screen.findByRole('dialog')
    // One stable title, while the accessible name still names the field.
    expect(within(dialog).getByRole('heading', { name: 'File Browser' })).toBeInTheDocument()
    expect(dialog).toHaveAccessibleName('Select Watch folder')
  })

  it('moves the piecewise explanation into the toggle description', async () => {
    mockHelperFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    const piecewise = screen.getByTestId('strategy-piecewise')
    const toggle = within(piecewise).getByRole('switch', {
      name: 'Handle films with a cut or an inserted scene',
    })
    const block = toggle.parentElement as HTMLElement
    expect(
      within(block).getByText(/Off, one offset is applied to the whole track/),
    ).toBeInTheDocument()
    // One line, not a paragraph beside the switch.
    expect(within(piecewise).getAllByText(/stops lining up and shifts each part/)).toHaveLength(1)
  })
})

describe('save control vocabulary (#353)', () => {
  it('reads No Changes when clean and Save when dirty, both clickable', async () => {
    const user = userEvent.setup()
    const fetchMock = mockFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    const save = screen.getByRole('button', { name: 'No Changes — Storage paths' })
    expect(save).toHaveTextContent('No Changes')
    expect(save).toBeEnabled()

    await user.type(screen.getByLabelText('Watch folder'), '/new')
    expect(save).toHaveTextContent('Save')
    expect(save).toHaveAccessibleName('Save Storage paths')
    expect(save).toBeEnabled()

    await user.click(save)
    await waitFor(() => expect(save).toHaveTextContent('No Changes'))
    await waitFor(() => expect(save).toHaveAccessibleName('No Changes — Storage paths'))
    expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true)
  })

  it('names the clean state after its visible text (#459)', async () => {
    mockFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    const save = screen.getByRole('button', { name: 'No Changes — Storage paths' })
    expect(save.getAttribute('aria-label')).toContain('No Changes')
    expect(save).toHaveAccessibleName('No Changes — Storage paths')
    expect(save).toHaveTextContent('No Changes')
    expect(save).toBeEnabled()
  })
})

describe('units beside numeric inputs (#354)', () => {
  const stored = {
    'sync.defaults': {
      max_offset_sec: 180,
      checkpoint_positions_pct: [10, 25, 40, 55, 70, 85],
      checkpoint_window_sec: 150,
      preview_positions_pct: [10, 25, 50, 75, 90],

      parallel_checkpoints: 2,
      analysis_source: 'windows',
      lowpass_filter: 'current',
    },
    'watch.options': {
      scan_interval_sec: 60,
      stability_check_interval_sec: 6,
      process_mode: 'manual',
    },
  }

  function mockUnitsFetch(): ReturnType<typeof vi.fn> {
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.includes('/api/settings') && isMethod(init, 'PUT')) {
        return jsonResponse({ settings: stored })
      }
      if (url.includes('/api/settings')) {
        return jsonResponse({ settings: stored })
      }
      return jsonResponse({ error: 'unexpected' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)
    return fetchMock
  }

  function card(section: Parameters<typeof settingsSectionId>[0]): HTMLElement {
    const element = document.getElementById(settingsSectionId(section))
    expect(element).not.toBeNull()
    return element as HTMLElement
  }

  /** The flex row that holds the control and its trailing unit. */
  function unitOf(field: HTMLElement): string | null {
    return field.parentElement?.parentElement?.lastElementChild?.textContent ?? null
  }

  it('puts the unit after the spinner and keeps it in the accessible name', async () => {
    mockUnitsFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Sync defaults' })).toBeInTheDocument()

    const sync = card('sync.defaults')
    const maxOffset = within(sync).getByLabelText('Max offset (s)')
    expect(maxOffset).toHaveAttribute('min', '1')
    expect(maxOffset).toHaveAttribute('max', '3600')
    expect(unitOf(maxOffset)).toBe('s')
    // The visible label is shortened; only the accessible name carries the unit.
    expect(screen.getByText('Max offset', { selector: 'label' })).toBeInTheDocument()
    expect(within(sync).getByText('1–3600 s.')).toBeInTheDocument()

    const window = within(sync).getByLabelText('Checkpoint window (s)')
    expect(window).toHaveAttribute('min', '1')
    expect(window).toHaveAttribute('max', '600')
    expect(unitOf(window)).toBe('s')

    // Workers are a count, not seconds: no unit, and the hint states the bounds.
    const workers = within(sync).getByLabelText('Parallel checkpoints')
    expect(workers).toHaveAttribute('min', '1')
    expect(workers).toHaveAttribute('max', '8')
    // No trailing sibling row: the input still sits straight in the Field body.
    expect(workers.parentElement?.className).toContain('space-y-1.5')
    expect(within(sync).getByText('1–8 workers.')).toBeInTheDocument()

    const watch = card('watch.options')
    const scan = within(watch).getByLabelText('Scan interval (s)')
    expect(scan).toHaveAttribute('min', '1')
    expect(scan).toHaveAttribute('max', '3600')
    expect(unitOf(scan)).toBe('s')
    expect(within(watch).getByText('1–3600 s.')).toBeInTheDocument()

    const stability = within(watch).getByLabelText('Stability check interval (s)')
    expect(stability).toHaveAttribute('min', '4')
    expect(stability).not.toHaveAttribute('max')
    expect(unitOf(stability)).toBe('s')
    expect(within(watch).getByText('Minimum 4 seconds.')).toBeInTheDocument()

    // No visible label in either card repeats its unit (the arr Poll interval
    // is out of scope for #354 and keeps its parenthesised label).
    for (const label of Array.from(document.querySelectorAll('label'))) {
      if (label.textContent === 'Poll interval (s)') continue
      expect(label.textContent).not.toMatch(/\(s\)/)
    }
  })

  it('refuses 4000 in Max offset with its own message and keeps the last valid value', async () => {
    const user = userEvent.setup()
    const fetchMock = mockUnitsFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Sync defaults' })).toBeInTheDocument()

    const sync = card('sync.defaults')
    const maxOffset = within(sync).getByLabelText('Max offset (s)')
    expect(maxOffset).toHaveAttribute('min', '1')
    expect(within(sync).getByText('1–3600 s.')).toBeInTheDocument()
    await user.clear(maxOffset)
    await user.type(maxOffset, '4000')

    expect(await within(sync).findByRole('alert')).toHaveTextContent(
      'Max offset must be between 1 and 3600 seconds.',
    )
    // The refused entry stays visible; the draft keeps the last value it accepted.
    expect(maxOffset).toHaveValue(4000)
    await user.click(sectionSaveButton('Sync defaults'))
    await waitFor(() =>
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true),
    )
    const put = fetchMock.mock.calls.find(([, init]) => isMethod(init, 'PUT'))
    const body = JSON.parse(String(put?.[1]?.body)) as {
      settings: Record<string, Record<string, unknown>>
    }
    expect(body.settings['sync.defaults'].max_offset_sec).toBe(400)
  })

  it('refuses 0 in Max offset, which is no longer a bound', async () => {
    const user = userEvent.setup()
    const fetchMock = mockUnitsFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Sync defaults' })).toBeInTheDocument()

    const sync = card('sync.defaults')
    const maxOffset = within(sync).getByLabelText('Max offset (s)')
    await user.clear(maxOffset)
    await user.type(maxOffset, '0')

    expect(await within(sync).findByRole('alert')).toHaveTextContent(
      'Max offset must be between 1 and 3600 seconds.',
    )
    // The typed value stays visible; the draft keeps the last valid one.
    expect(maxOffset).toHaveValue(0)

    // A save must not carry the refused 0: the draft still holds what the
    // appliance stores, exactly as the 4000 case above pins.
    await user.click(sectionSaveButton('Sync defaults'))
    await waitFor(() =>
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true),
    )
    const put = fetchMock.mock.calls.find(([, init]) => isMethod(init, 'PUT'))
    const body = JSON.parse(String(put?.[1]?.body)) as {
      settings: Record<string, Record<string, unknown>>
    }
    expect(body.settings['sync.defaults'].max_offset_sec).toBe(180)
  })
})

// #492: every numeric Settings control goes through the shared NumberField, so
// a cleared box must not survive into a save as a blank the appliance does not
// hold (or a silent 0). Blur restores the last committed value, and Save sends
// what the field now displays. The table names each control so a regression in
// one card cannot hide behind the others.
describe('a cleared numeric field restores the committed value (#492)', () => {
  const stored = {
    'sync.defaults': {
      max_offset_sec: 180,
      checkpoint_positions_pct: [10, 25, 40, 55, 70, 85],
      checkpoint_window_sec: 150,
      preview_positions_pct: [10, 25, 50, 75, 90],
      parallel_checkpoints: 2,
      analysis_source: 'windows',
      lowpass_filter: 'current',
    },
    'watch.options': {
      scan_interval_sec: 60,
      stability_check_interval_sec: 6,
      process_mode: 'manual',
    },
    'arr.radarr.options': { poll_interval_sec: 60, hide_unmonitored_movies: true },
    'arr.sonarr.options': { poll_interval_sec: 300, hide_unmonitored_episodes: true },
  }

  function mockNumericFetch(): ReturnType<typeof vi.fn> {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.includes('/api/settings/arr')) return jsonResponse({ instances: [] })
      if (url.includes('/api/library/roots')) return jsonResponse(libraryRootsResponse())
      if (url.includes('/api/settings')) return jsonResponse({ settings: stored })
      return jsonResponse({ error: 'unexpected' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)
    return fetchMock
  }

  const cases = [
    {
      control: 'Max offset',
      message: 'Max offset is required',
      label: 'Max offset (s)',
      cardKey: 'sync.defaults',
      save: 'Sync defaults',
      section: 'sync.defaults',
      field: 'max_offset_sec',
      committed: 180,
    },
    {
      control: 'Checkpoint window',
      message: 'Checkpoint window is required',
      label: 'Checkpoint window (s)',
      cardKey: 'sync.defaults',
      save: 'Sync defaults',
      section: 'sync.defaults',
      field: 'checkpoint_window_sec',
      committed: 150,
    },
    {
      control: 'Parallel checkpoints',
      message: 'Parallel checkpoints is required',
      label: 'Parallel checkpoints',
      cardKey: 'sync.defaults',
      save: 'Sync defaults',
      section: 'sync.defaults',
      field: 'parallel_checkpoints',
      committed: 2,
    },
    {
      control: 'Scan interval',
      message: 'Scan interval is required',
      label: 'Scan interval (s)',
      cardKey: 'watch.options',
      save: 'Watch options',
      section: 'watch.options',
      field: 'scan_interval_sec',
      committed: 60,
    },
    {
      control: 'Stability check interval',
      message: 'Stability check interval is required',
      label: 'Stability check interval (s)',
      cardKey: 'watch.options',
      save: 'Watch options',
      section: 'watch.options',
      field: 'stability_check_interval_sec',
      committed: 6,
    },
    {
      control: 'Radarr Poll interval',
      message: 'Poll interval (s) is required',
      label: 'Poll interval (s)',
      cardKey: 'arr.radarr',
      save: null,
      section: 'arr.radarr.options',
      field: 'poll_interval_sec',
      committed: 60,
    },
    {
      control: 'Sonarr Poll interval',
      message: 'Poll interval (s) is required',
      label: 'Poll interval (s)',
      cardKey: 'arr.sonarr',
      save: null,
      section: 'arr.sonarr.options',
      field: 'poll_interval_sec',
      committed: 300,
    },
  ] as const

  it.each(cases)(
    'keeps $control committed when the box is cleared and blurred',
    async ({ label, message, cardKey, save, section, field, committed }) => {
      const user = userEvent.setup()
      const fetchMock = mockNumericFetch()
      renderWithProviders(<SettingsPage />, { route: '/settings' })
      expect(await screen.findByRole('heading', { name: 'Sync defaults' })).toBeInTheDocument()

      const scope = document.getElementById(settingsSectionId(cardKey))
      expect(scope).not.toBeNull()
      const cardElement = scope as HTMLElement

      const input = within(cardElement).getByLabelText(label)
      expect(input).toHaveValue(committed)

      // Clearing must say so, not silently look acceptable.
      await user.clear(input)
      expect(input).toHaveValue(null)
      expect(within(cardElement).getByText(message)).toBeInTheDocument()

      // Blur restores the value the appliance holds; the error goes with it.
      await user.tab()
      expect(input).toHaveValue(committed)
      expect(within(cardElement).queryByText(message)).toBeNull()

      // Save sends the re-rendered value, never a blank and never 0.
      const saveButton = save
        ? sectionSaveButton(save, cardElement)
        : within(cardElement).getByRole('button', { name: 'Save options' })
      await user.click(saveButton)
      await waitFor(() =>
        expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true),
      )
      const put = fetchMock.mock.calls.find(([, init]) => isMethod(init, 'PUT'))
      const body = JSON.parse(String(put?.[1]?.body)) as {
        settings: Record<string, Record<string, unknown>>
      }
      expect(body.settings[section][field]).toBe(committed)
      expect(body.settings[section][field]).not.toBe(0)
      expect(input).toHaveValue(committed)
    },
  )
})
