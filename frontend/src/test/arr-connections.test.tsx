import { act, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useEffect } from 'react'
import { Route, Routes, useNavigate } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import {
  arrConnectionBaseline,
  arrConnectionDiff,
} from '../lib/arr-connections'
import { arrDiagnosticsLine, validateArrBaseUrl } from '../lib/arr-connections'
import { ApiError } from '../lib/api'
import { settingsSectionId } from '../lib/settings-sections'
import { SettingsPage } from '../pages/Settings'
import { SetupPage } from '../pages/Setup'
import {
  isMethod,
  jsonResponse,
  libraryRoot,
  libraryRootsResponse,
  renderWithProviders,
} from '../test/helpers'

type ArrInstance = {
  kind: 'radarr' | 'sonarr'
  base_url: string
  enabled: boolean
  api_key: string
}

const LS = window.localStorage

function settingsPayload() {
  return {
    settings: {
      'arr.radarr.options': { poll_interval_sec: 300, hide_unmonitored_movies: true },
      'arr.sonarr.options': { poll_interval_sec: 300, hide_unmonitored_episodes: true },
    },
  }
}

/** Fetch mock for the four arr connection endpoints; `state` is mutated so a
 * save/delete/refetch round trip behaves like the real API. */
function mockArrFetch({
  instances = [] as ArrInstance[],
  listStatus = 200,
  saveStatus = 200,
  testStatus = 200,
  listError = 'arr settings are not configured',
  testBody,
  failTestFor,
  testGate,
  roots = libraryRootsResponse({ radarr: {}, sonarr: {} }),
}: {
  instances?: ArrInstance[]
  listStatus?: number
  saveStatus?: number
  testStatus?: number
  listError?: string
  testBody?: unknown
  /** Fail only this product's test; the other card still tests clean. */
  failTestFor?: ArrInstance['kind']
  /** Held open so a test can observe the wizard while a save is in flight. */
  testGate?: Promise<void>
  roots?: ReturnType<typeof libraryRootsResponse>
} = {}) {
  const state = {
    instances: [...instances],
    authenticated: false,
    roots: roots,
  }
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    const method = (init?.method ?? 'GET').toUpperCase()

    if (url.endsWith('/api/auth/status')) {
      return jsonResponse({
        initialized: state.authenticated,
        authenticated: state.authenticated,
        keyring_available: true,
      })
    }
    if (url.endsWith('/api/auth/setup') && method === 'POST') {
      state.authenticated = true
      return jsonResponse({ id: 1, username: 'admin', is_admin: true }, 201)
    }
    if (url.endsWith('/api/auth/login') && method === 'POST') {
      return jsonResponse({ id: 1, username: 'admin', is_admin: true })
    }

    if (url.endsWith('/api/settings/arr') && method === 'GET') {
      if (listStatus !== 200) return jsonResponse({ error: listError }, listStatus)
      return jsonResponse({ instances: state.instances })
    }
    const save = /\/api\/settings\/arr\/(radarr|sonarr)$/.exec(url)
    if (save && method === 'PUT') {
      const body = JSON.parse(String(init?.body)) as {
        base_url: string
        api_key?: string
        enabled?: boolean
      }
      if (saveStatus !== 200) return jsonResponse({ error: 'arr settings are not configured' }, saveStatus)
      const kind = save[1] as ArrInstance['kind']
      const existing = state.instances.find((candidate) => candidate.kind === kind)
      const next: ArrInstance = {
        kind,
        base_url: body.base_url,
        enabled: body.enabled ?? existing?.enabled ?? true,
        api_key: existing?.api_key ?? '********wxyz',
      }
      state.instances = existing
        ? state.instances.map((candidate) => (candidate.kind === kind ? next : candidate))
        : [...state.instances, next]
      return jsonResponse(next)
    }
    const remove = /\/api\/settings\/arr\/(radarr|sonarr)$/.exec(url)
    if (remove && method === 'DELETE') {
      state.instances = state.instances.filter((candidate) => candidate.kind !== remove[1])
      return new Response(null, { status: 204 })
    }
    const test = /\/api\/settings\/arr\/(radarr|sonarr)\/test$/.exec(url)
    if (test && method === 'POST') {
      if (testGate) await testGate
      const kind = test[1] as ArrInstance['kind']
      const fails = failTestFor === undefined ? testStatus !== 200 : failTestFor === kind
      if (fails) {
        return jsonResponse(testBody ?? { error: 'arr settings are not configured' }, testStatus)
      }
      return jsonResponse({ ok: true, kind })
    }
    if (url.endsWith('/api/library/roots') && method === 'GET') {
      return jsonResponse(state.roots)
    }
    if (url === '/api/settings' && method === 'GET') return jsonResponse(settingsPayload())
    if (url === '/api/settings' && method === 'PUT') return jsonResponse(settingsPayload())
    return jsonResponse({ error: `unexpected ${method} ${url}` }, 404)
  })
  vi.stubGlobal('fetch', fetchMock)
  return fetchMock
}

async function radarrCard() {
  return within(await screen.findByRole('group', { name: 'Radarr connection' }))
}

async function sonarrCard() {
  return within(await screen.findByRole('group', { name: 'Sonarr connection' }))
}

function sectionCard(key: 'arr.radarr' | 'arr.sonarr'): HTMLElement {
  const element = document.getElementById(settingsSectionId(key))
  expect(element).not.toBeNull()
  return element as HTMLElement
}

function putsTo(fetchMock: ReturnType<typeof vi.fn>, path: string) {
  return fetchMock.mock.calls.filter(
    ([input, init]) => String(input) === path && isMethod(init, 'PUT'),
  )
}

function postsTo(fetchMock: ReturnType<typeof vi.fn>, path: string) {
  return fetchMock.mock.calls.filter(
    ([input, init]) => String(input) === path && isMethod(init, 'POST'),
  )
}

describe('arr connection base URL validation', () => {
  it('accepts an IP literal with an explicit scheme', () => {
    expect(validateArrBaseUrl('http://192.168.1.10:7878')).toEqual({ ok: true })
    expect(validateArrBaseUrl('https://10.0.0.5')).toEqual({ ok: true })
  })

  it('accepts a DNS hostname with an explicit scheme', () => {
    expect(validateArrBaseUrl('http://radarr.local:7878')).toEqual({ ok: true })
    expect(validateArrBaseUrl('https://radarr.example.com/radarr')).toEqual({ ok: true })
  })

  it('rejects a bare host:port without a scheme instead of auto-prefixing it', () => {
    const result = validateArrBaseUrl('radarr.local:7878')
    expect(result.ok).toBe(false)
    if (!result.ok) expect(result.error).toMatch(/http:\/\/ or https:\/\//)
    expect(validateArrBaseUrl('192.168.1.10:7878').ok).toBe(false)
  })

  it('rejects an unsupported scheme and an empty host', () => {
    expect(validateArrBaseUrl('ftp://radarr.local').ok).toBe(false)
    expect(validateArrBaseUrl('http://').ok).toBe(false)
    expect(validateArrBaseUrl('   ').ok).toBe(false)
  })
})

describe('arr diagnostics line', () => {
  function diagnostics(payload: Record<string, unknown>) {
    return new ApiError(502, 'connection test failed', undefined, payload)
  }

  it('brackets an IPv6 host so the port stays unambiguous', () => {
    expect(
      arrDiagnosticsLine(diagnostics({ class: 'network', host: '::1', port: '7878' })),
    ).toBe('unreachable · [::1]:7878')
  })

  it('keeps a plain hostname and an empty target unchanged', () => {
    expect(
      arrDiagnosticsLine(diagnostics({ class: 'timeout', host: 'radarr', port: '7878' })),
    ).toBe('timed out · radarr:7878')
    expect(arrDiagnosticsLine(diagnostics({ class: 'auth', status_code: 401 }))).toBe(
      'authentication (HTTP 401)',
    )
  })
})

describe('arr connection change report', () => {
  const saved: ArrInstance = {
    kind: 'radarr',
    base_url: 'http://radarr.local:7878',
    enabled: true,
    api_key: '********abcd',
  }

  function rows(baseline: ArrInstance | undefined, draft: {
    base_url: string
    enabled: boolean
    api_key: string
  }) {
    return arrConnectionDiff(arrConnectionBaseline(baseline), draft)
  }

  it('reports no row for a blank key field, so a save keeps the stored key', () => {
    expect(
      rows(saved, { base_url: 'http://radarr.local:7878', enabled: true, api_key: '' }),
    ).toEqual([])
    // A whitespace-only field is blank too.
    expect(
      rows(saved, { base_url: 'http://radarr.local:7878', enabled: true, api_key: '   ' }),
    ).toEqual([])
  })

  it('reports a typed key as set-state only, never as the typed value', () => {
    const changes = rows(saved, {
      base_url: 'http://radarr.local:7878',
      enabled: true,
      api_key: 'secret-draft-key',
    })
    expect(changes).toEqual([
      { path: 'api_key', kind: 'changed', before: true, after: true, secret: true },
    ])
    expect(JSON.stringify(changes)).not.toContain('secret-draft-key')
  })

  it('reports a first key as not set → set', () => {
    expect(
      rows(undefined, {
        base_url: 'http://radarr.local:7878',
        enabled: true,
        api_key: 'secret-draft-key',
      }),
    ).toEqual([
      { path: 'base_url', kind: 'added', before: undefined, after: 'http://radarr.local:7878' },
      { path: 'api_key', kind: 'added', before: undefined, after: true, secret: true },
    ])
  })

  it('compares trimmed base URLs and the enabled toggle', () => {
    expect(
      rows(saved, { base_url: ' http://radarr.local:7878 ', enabled: false, api_key: '' }),
    ).toEqual([{ path: 'enabled', kind: 'changed', before: true, after: false }])
    expect(
      rows(saved, { base_url: 'http://new.local:7878', enabled: true, api_key: '' }),
    ).toEqual([
      {
        path: 'base_url',
        kind: 'changed',
        before: 'http://radarr.local:7878',
        after: 'http://new.local:7878',
      },
    ])
  })
})

describe('first-run wizard arr step (optional)', () => {
  /** Admin → storage → languages → step 3, leaving both arr cards untouched. */
  async function reachArrStep() {
    const user = userEvent.setup()
    await user.type(screen.getByLabelText('Username'), 'admin')
    await user.type(screen.getByLabelText('Password'), 'longenough')
    await user.type(screen.getByLabelText('Confirm password'), 'longenough')
    await user.click(screen.getByRole('button', { name: /create administrator/i }))
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    await user.type(screen.getByLabelText('Watch folder'), '/watch')
    await user.type(screen.getByLabelText('Audio Vault'), '/vault')
    await user.click(screen.getByRole('button', { name: /save & continue/i }))
    expect(await screen.findByRole('heading', { name: 'Languages & tags' })).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: /save & continue/i }))
    expect(await screen.findByRole('heading', { name: 'Radarr & Sonarr' })).toBeInTheDocument()
    return user
  }

  it('offers a skippable arr connection step after languages', async () => {
    const user = userEvent.setup()
    mockArrFetch()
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

    await user.click(screen.getByRole('button', { name: /save & continue/i }))
    expect(await screen.findByRole('heading', { name: 'Radarr & Sonarr' })).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: 'Skip for now' }))
    // Security is no longer a wizard step: the *arr step is the last form and
    // Finish follows it directly.
    expect(await screen.findByRole('heading', { name: 'Ready to go' })).toBeInTheDocument()
  })

  it('leaves the step with an empty Continue without writing', async () => {
    const fetchMock = mockArrFetch()
    renderWithProviders(<SetupPage />, { route: '/setup' })
    const user = await reachArrStep()
    // Storage and Languages already wrote through the generic envelope; the
    // arr step must not add another one.
    const settingsPuts = putsTo(fetchMock, '/api/settings').length

    await user.click(screen.getByRole('button', { name: 'Continue' }))

    expect(await screen.findByRole('heading', { name: 'Ready to go' })).toBeInTheDocument()
    expect(putsTo(fetchMock, '/api/settings/arr/radarr')).toHaveLength(0)
    expect(putsTo(fetchMock, '/api/settings/arr/sonarr')).toHaveLength(0)
    expect(postsTo(fetchMock, '/api/settings/arr/radarr/test')).toHaveLength(0)
    expect(postsTo(fetchMock, '/api/settings/arr/sonarr/test')).toHaveLength(0)
    expect(putsTo(fetchMock, '/api/settings')).toHaveLength(settingsPuts)
  })

  it('saves and tests a typed connection before advancing', async () => {
    const fetchMock = mockArrFetch()
    renderWithProviders(<SetupPage />, { route: '/setup' })
    const user = await reachArrStep()

    const radarr = await radarrCard()
    await user.type(radarr.getByLabelText('Base URL'), 'http://192.168.1.10:7878')
    await user.type(radarr.getByLabelText('API Key'), 'abcd1234-secret')
    await user.click(screen.getByRole('button', { name: 'Continue' }))

    expect(await screen.findByRole('heading', { name: 'Ready to go' })).toBeInTheDocument()
    expect(postsTo(fetchMock, '/api/settings/arr/radarr/test')).toHaveLength(1)
    const puts = putsTo(fetchMock, '/api/settings/arr/radarr')
    expect(puts).toHaveLength(1)
    expect(JSON.parse(String(puts[0][1]?.body))).toEqual({
      base_url: 'http://192.168.1.10:7878',
      api_key: 'abcd1234-secret',
      enabled: true,
    })
    const calls = fetchMock.mock.calls
    const testIndex = calls.findIndex(
      ([input, init]) =>
        String(input) === '/api/settings/arr/radarr/test' && isMethod(init, 'POST'),
    )
    const saveIndex = calls.findIndex(
      ([input, init]) => String(input) === '/api/settings/arr/radarr' && isMethod(init, 'PUT'),
    )
    expect(testIndex).toBeGreaterThanOrEqual(0)
    expect(saveIndex).toBeGreaterThan(testIndex)
    // The untouched Sonarr card is not submitted.
    expect(postsTo(fetchMock, '/api/settings/arr/sonarr/test')).toHaveLength(0)
    expect(putsTo(fetchMock, '/api/settings/arr/sonarr')).toHaveLength(0)
  })

  it('blocks on a failing typed connection with the field named', async () => {
    const fetchMock = mockArrFetch({
      testStatus: 502,
      testBody: {
        error: 'authentication failed: the API key was rejected',
        class: 'auth',
        status_code: 401,
        host: 'radarr.local',
        port: '7878',
      },
    })
    renderWithProviders(<SetupPage />, { route: '/setup' })
    const user = await reachArrStep()

    const radarr = await radarrCard()
    await user.type(radarr.getByLabelText('Base URL'), 'http://radarr.local:7878')
    await user.type(radarr.getByLabelText('API Key'), 'abcd1234-secret')
    await user.click(screen.getByRole('button', { name: 'Continue' }))

    expect(await radarr.findByRole('alert')).toHaveTextContent(
      'authentication failed: the API key was rejected',
    )
    // The wizard stays on the offending card's step and never writes.
    expect(screen.getByRole('heading', { name: 'Radarr & Sonarr' })).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'Ready to go' })).toBeNull()
    expect(putsTo(fetchMock, '/api/settings/arr/radarr')).toHaveLength(0)
  })

  it('keeps an earlier save when a later connection fails', async () => {
    const fetchMock = mockArrFetch({
      testStatus: 502,
      failTestFor: 'sonarr',
      testBody: {
        error: 'timed out reaching sonarr',
        class: 'timeout',
        host: 'sonarr.local',
        port: '8989',
      },
    })
    renderWithProviders(<SetupPage />, { route: '/setup' })
    const user = await reachArrStep()

    const radarr = await radarrCard()
    await user.type(radarr.getByLabelText('Base URL'), 'http://radarr.local:7878')
    await user.type(radarr.getByLabelText('API Key'), 'abcd1234-secret')
    const sonarr = await sonarrCard()
    await user.type(sonarr.getByLabelText('Base URL'), 'http://sonarr.local:8989')
    await user.type(sonarr.getByLabelText('API Key'), 'efgh5678-secret')

    await user.click(screen.getByRole('button', { name: 'Continue' }))

    expect(await sonarr.findByRole('alert')).toHaveTextContent('timed out reaching sonarr')
    // The later failure stops Continue: the step stays put.
    expect(screen.getByRole('heading', { name: 'Radarr & Sonarr' })).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'Ready to go' })).toBeNull()
    // The earlier card's save already landed, and it is not rolled back.
    const radarrSaves = putsTo(fetchMock, '/api/settings/arr/radarr')
    expect(radarrSaves).toHaveLength(1)
    expect(JSON.parse(String(radarrSaves[0][1]?.body))).toEqual({
      base_url: 'http://radarr.local:7878',
      api_key: 'abcd1234-secret',
      enabled: true,
    })
    // The failing card is never written, and nothing is retried after it.
    expect(putsTo(fetchMock, '/api/settings/arr/sonarr')).toHaveLength(0)
    const calls = fetchMock.mock.calls
    const sonarrTestIndex = calls.findIndex(
      ([input, init]) =>
        String(input) === '/api/settings/arr/sonarr/test' && isMethod(init, 'POST'),
    )
    expect(sonarrTestIndex).toBeGreaterThanOrEqual(0)
    const retried = calls
      .slice(sonarrTestIndex + 1)
      .filter(([, init]) => isMethod(init, 'POST') || isMethod(init, 'PUT'))
    expect(retried).toHaveLength(0)

    // A second Continue after the failure retries only what is still dirty.
    // Radarr's draft was saved, so its diff is clean and it must not be PUT
    // again; Sonarr is still failing, so its test runs once more and stops.
    // Wait for the save's refetch to hand Radarr its stored connection back.
    // Belt-and-braces: the card already rebaselines from the PUT response, so
    // its diff is clean either way; this only keeps the no-second-PUT
    // assertion below clear of response timing.
    await radarr.findByText('enabled')
    const sonarrTestsBefore = postsTo(fetchMock, '/api/settings/arr/sonarr/test').length
    await user.click(screen.getByRole('button', { name: 'Continue' }))
    await waitFor(() =>
      expect(postsTo(fetchMock, '/api/settings/arr/sonarr/test')).toHaveLength(
        sonarrTestsBefore + 1,
      ),
    )
    expect(await sonarr.findByRole('alert')).toHaveTextContent('timed out reaching sonarr')
    expect(screen.getByRole('heading', { name: 'Radarr & Sonarr' })).toBeInTheDocument()
    expect(putsTo(fetchMock, '/api/settings/arr/radarr')).toHaveLength(1)
    expect(putsTo(fetchMock, '/api/settings/arr/sonarr')).toHaveLength(0)
  })

  it('keeps the wizard on its step when a save is in flight', async () => {
    let releaseTest: () => void = () => {}
    const testGate = new Promise<void>((resolve) => {
      releaseTest = resolve
    })
    const fetchMock = mockArrFetch({ testGate })
    renderWithProviders(<SetupPage />, { route: '/setup' })
    const user = await reachArrStep()

    const radarr = await radarrCard()
    await user.type(radarr.getByLabelText('Base URL'), 'http://radarr.local:7878')
    await user.type(radarr.getByLabelText('API Key'), 'abcd1234-secret')

    await user.click(screen.getByRole('button', { name: 'Continue' }))
    // Continue reports that it is working and both step transitions are closed
    // while the save is in flight. (The leave-later exit is covered by its own
    // tests below.)
    expect(await screen.findByRole('button', { name: 'Saving…' })).toBeDisabled()
    const back = screen.getByRole('button', { name: 'Back' })
    const skip = screen.getByRole('button', { name: 'Skip for now' })
    expect(back).toBeDisabled()
    expect(skip).toBeDisabled()

    // Press Back anyway: the wizard stays where the operator is.
    await user.click(back)
    expect(screen.getByRole('heading', { name: 'Radarr & Sonarr' })).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'Languages & tags' })).toBeNull()

    await act(async () => releaseTest())

    // The save resolves while the wizard is still mounted, so it advances to
    // the next step.
    expect(await screen.findByRole('heading', { name: 'Ready to go' })).toBeInTheDocument()
    expect(putsTo(fetchMock, '/api/settings/arr/radarr')).toHaveLength(1)
  })

  it('leaves from Set up later while a save is in flight', async () => {
    let releaseTest: () => void = () => {}
    const testGate = new Promise<void>((resolve) => {
      releaseTest = resolve
    })
    const fetchMock = mockArrFetch({ testGate })
    // A real route table, so the leave actually unmounts the wizard, as it does
    // in the app; a bare SetupPage would stay mounted and could still react to
    // the save resolving late.
    renderWithProviders(
      <Routes>
        <Route path="/setup" element={<SetupPage />} />
        <Route path="/library" element={<p>Library placeholder</p>} />
      </Routes>,
      { route: '/setup' },
    )
    const user = await reachArrStep()

    const radarr = await radarrCard()
    await user.type(radarr.getByLabelText('Base URL'), 'http://radarr.local:7878')
    await user.type(radarr.getByLabelText('API Key'), 'abcd1234-secret')

    await user.click(screen.getByRole('button', { name: 'Continue' }))
    expect(await screen.findByRole('button', { name: 'Saving…' })).toBeDisabled()
    // Step navigation must not race the save, so Back and Skip for now stay
    // closed. 'Set up later' stops the loop before the next product and never
    // touches the step, so it remains the operator's way off step 3 while the
    // save is gated; a save already in flight may still land.
    expect(screen.getByRole('button', { name: 'Back' })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Skip for now' })).toBeDisabled()
    const leaveLater = screen.getByRole('button', { name: 'Set up later' })
    expect(leaveLater).toBeEnabled()

    await user.click(leaveLater)
    // The wizard is gone at once, before the save resolves.
    expect(await screen.findByText('Library placeholder')).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'Radarr & Sonarr' })).toBeNull()

    await act(async () => releaseTest())

    // The late resolution must not bring the wizard back on a later step:
    // leaving unmounted the panel and the page, so there is no step to move.
    expect(screen.getByText('Library placeholder')).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'Ready to go' })).toBeNull()
    await waitFor(() =>
      expect(putsTo(fetchMock, '/api/settings/arr/radarr')).toHaveLength(1),
    )
  })

  it('saves no further product after Set up later leaves mid-save', async () => {
    let releaseTest: () => void = () => {}
    const testGate = new Promise<void>((resolve) => {
      releaseTest = resolve
    })
    const fetchMock = mockArrFetch({ testGate })
    renderWithProviders(
      <Routes>
        <Route path="/setup" element={<SetupPage />} />
        <Route path="/library" element={<p>Library placeholder</p>} />
      </Routes>,
      { route: '/setup' },
    )
    const user = await reachArrStep()

    const radarr = await radarrCard()
    await user.type(radarr.getByLabelText('Base URL'), 'http://radarr.local:7878')
    await user.type(radarr.getByLabelText('API Key'), 'abcd1234-secret')
    const sonarr = await sonarrCard()
    await user.type(sonarr.getByLabelText('Base URL'), 'http://sonarr.local:8989')
    await user.type(sonarr.getByLabelText('API Key'), 'efgh5678-secret')

    await user.click(screen.getByRole('button', { name: 'Continue' }))
    // Radarr's test is gated, so Continue has not reached the Sonarr card yet.
    expect(await screen.findByRole('button', { name: 'Saving…' })).toBeDisabled()
    expect(postsTo(fetchMock, '/api/settings/arr/sonarr/test')).toHaveLength(0)

    await user.click(screen.getByRole('button', { name: 'Set up later' }))
    expect(await screen.findByText('Library placeholder')).toBeInTheDocument()

    await act(async () => releaseTest())
    // The Radarr save already in flight may land, but the loop must stop
    // between products: Sonarr is never tested and never PUT.
    await waitFor(() =>
      expect(putsTo(fetchMock, '/api/settings/arr/radarr')).toHaveLength(1),
    )
    expect(postsTo(fetchMock, '/api/settings/arr/sonarr/test')).toHaveLength(0)
    expect(putsTo(fetchMock, '/api/settings/arr/sonarr')).toHaveLength(0)
  })

  it('saves no further product when router navigation unmounts the panel mid-save', async () => {
    let releaseTest: () => void = () => {}
    const testGate = new Promise<void>((resolve) => {
      releaseTest = resolve
    })
    const fetchMock = mockArrFetch({ testGate })
    // No footer button is pressed here: the route changes as it would from a
    // deep link, so the panel's own unmount cleanup is the only thing that can
    // stop the loop. That is what keeps this test distinct from 'Set up later'.
    const leaveRoute = { current: () => {} }
    function RouteLeaver() {
      const navigate = useNavigate()
      useEffect(() => {
        leaveRoute.current = () => navigate('/library', { replace: true })
      }, [navigate])
      return null
    }
    renderWithProviders(
      <>
        <RouteLeaver />
        <Routes>
          <Route path="/setup" element={<SetupPage />} />
          <Route path="/library" element={<p>Library placeholder</p>} />
        </Routes>
      </>,
      { route: '/setup' },
    )
    const user = await reachArrStep()

    const radarr = await radarrCard()
    await user.type(radarr.getByLabelText('Base URL'), 'http://radarr.local:7878')
    await user.type(radarr.getByLabelText('API Key'), 'abcd1234-secret')
    const sonarr = await sonarrCard()
    await user.type(sonarr.getByLabelText('Base URL'), 'http://sonarr.local:8989')
    await user.type(sonarr.getByLabelText('API Key'), 'efgh5678-secret')

    await user.click(screen.getByRole('button', { name: 'Continue' }))
    // Radarr's test is gated, so Continue has not reached the Sonarr card yet.
    expect(await screen.findByRole('button', { name: 'Saving…' })).toBeDisabled()
    expect(postsTo(fetchMock, '/api/settings/arr/sonarr/test')).toHaveLength(0)

    await act(async () => leaveRoute.current())
    expect(await screen.findByText('Library placeholder')).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'Radarr & Sonarr' })).toBeNull()

    await act(async () => releaseTest())
    // The gated Radarr save lands, but the unmounted panel must not test or PUT
    // Sonarr: its liveness flag was cleared by the unmount cleanup.
    await waitFor(() =>
      expect(putsTo(fetchMock, '/api/settings/arr/radarr')).toHaveLength(1),
    )
    expect(postsTo(fetchMock, '/api/settings/arr/sonarr/test')).toHaveLength(0)
    expect(putsTo(fetchMock, '/api/settings/arr/sonarr')).toHaveLength(0)
  })

  it('blocks a URL without a key before testing or saving', async () => {
    const fetchMock = mockArrFetch()
    renderWithProviders(<SetupPage />, { route: '/setup' })
    const user = await reachArrStep()

    const radarr = await radarrCard()
    await user.type(radarr.getByLabelText('Base URL'), 'http://192.168.1.10:7878')
    await user.click(screen.getByRole('button', { name: 'Continue' }))

    expect(
      await radarr.findByText('API key is required when adding a connection.'),
    ).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Radarr & Sonarr' })).toBeInTheDocument()
    expect(postsTo(fetchMock, '/api/settings/arr/radarr/test')).toHaveLength(0)
    expect(putsTo(fetchMock, '/api/settings/arr/radarr')).toHaveLength(0)
  })

  it('leaves with a typed draft on Skip for now and saves nothing', async () => {
    const fetchMock = mockArrFetch()
    renderWithProviders(<SetupPage />, { route: '/setup' })
    const user = await reachArrStep()

    const radarr = await radarrCard()
    await user.type(radarr.getByLabelText('Base URL'), 'http://192.168.1.10:7878')
    await user.type(radarr.getByLabelText('API Key'), 'abcd1234-secret')
    await user.click(screen.getByRole('button', { name: 'Skip for now' }))

    expect(await screen.findByRole('heading', { name: 'Ready to go' })).toBeInTheDocument()
    expect(postsTo(fetchMock, '/api/settings/arr/radarr/test')).toHaveLength(0)
    expect(putsTo(fetchMock, '/api/settings/arr/radarr')).toHaveLength(0)
    expect(putsTo(fetchMock, '/api/settings/arr/sonarr')).toHaveLength(0)
  })

  it('keeps the step copy optional and names both exits', async () => {
    mockArrFetch()
    renderWithProviders(<SetupPage />, { route: '/setup' })
    await reachArrStep()

    const copy = screen.getByText(/optional/i)
    expect(copy).toHaveTextContent(/Continue saves/i)
    expect(copy).toHaveTextContent(/Skip for now/i)
  })

  it('keeps both cards editable with their own Test and Save', async () => {
    mockArrFetch({
      instances: [
        {
          kind: 'radarr',
          base_url: 'http://192.168.1.5:7878',
          enabled: true,
          api_key: '********abcd',
        },
      ],
    })
    renderWithProviders(<SetupPage />, { route: '/setup' })
    await reachArrStep()

    const radarr = await radarrCard()
    expect(radarr.getByLabelText('API Key')).toHaveAttribute('type', 'password')
    expect(radarr.getByRole('button', { name: 'Test' })).toBeInTheDocument()
    expect(radarr.getByRole('button', { name: 'Save' })).toBeInTheDocument()
    expect(await radarr.findByText('••••abcd')).toBeInTheDocument()

    const sonarr = await sonarrCard()
    expect(sonarr.getByRole('button', { name: 'Test' })).toBeInTheDocument()
    expect(sonarr.getByRole('button', { name: 'Save' })).toBeInTheDocument()
  })

  it('closes both cards’ Save buttons while the wizard save is running', async () => {
    let releaseTest: () => void = () => {}
    const testGate = new Promise<void>((resolve) => {
      releaseTest = resolve
    })
    mockArrFetch({ testGate })
    renderWithProviders(<SetupPage />, { route: '/setup' })
    const user = await reachArrStep()

    const radarr = await radarrCard()
    const sonarr = await sonarrCard()
    await user.type(radarr.getByLabelText('Base URL'), 'http://radarr.local:7878')
    await user.type(radarr.getByLabelText('API Key'), 'abcd1234-secret')
    // Held before Continue, because the Radarr card relabels its own Save while
    // the aggregate save runs.
    const radarrSave = radarr.getByRole('button', { name: 'Save' })
    const sonarrSave = sonarr.getByRole('button', { name: 'Save' })

    await user.click(screen.getByRole('button', { name: 'Continue' }))
    expect(await screen.findByRole('button', { name: 'Saving…' })).toBeDisabled()
    // The untouched Sonarr card cannot start a second write either.
    expect(radarrSave).toBeDisabled()
    expect(sonarrSave).toBeDisabled()

    await act(async () => releaseTest())
    expect(await screen.findByRole('heading', { name: 'Ready to go' })).toBeInTheDocument()
  })

  it('saves an enabled-only edit on a stored connection', async () => {
    const fetchMock = mockArrFetch({
      instances: [
        {
          kind: 'radarr',
          base_url: 'http://192.168.1.5:7878',
          enabled: true,
          api_key: '********abcd',
        },
      ],
    })
    renderWithProviders(<SetupPage />, { route: '/setup' })
    const user = await reachArrStep()

    const radarr = await radarrCard()
    await waitFor(() =>
      expect(radarr.getByLabelText('Base URL')).toHaveValue('http://192.168.1.5:7878'),
    )
    await user.click(radarr.getByRole('switch', { name: 'Enabled' }))
    await user.click(screen.getByRole('button', { name: 'Continue' }))

    expect(await screen.findByRole('heading', { name: 'Ready to go' })).toBeInTheDocument()
    const puts = putsTo(fetchMock, '/api/settings/arr/radarr')
    expect(puts).toHaveLength(1)
    // The stored key is reused, so there is nothing to ping and no key to send.
    expect(postsTo(fetchMock, '/api/settings/arr/radarr/test')).toHaveLength(0)
    expect(JSON.parse(String(puts[0][1]?.body))).toEqual({
      base_url: 'http://192.168.1.5:7878',
      enabled: false,
    })
    expect(putsTo(fetchMock, '/api/settings/arr/sonarr')).toHaveLength(0)
  })

  it('skips an enabled-only flip on an unconfigured card', async () => {
    const fetchMock = mockArrFetch()
    renderWithProviders(<SetupPage />, { route: '/setup' })
    const user = await reachArrStep()

    const radarr = await radarrCard()
    await user.click(radarr.getByRole('switch', { name: 'Enabled' }))
    await user.click(screen.getByRole('button', { name: 'Continue' }))

    expect(await screen.findByRole('heading', { name: 'Ready to go' })).toBeInTheDocument()
    expect(putsTo(fetchMock, '/api/settings/arr/radarr')).toHaveLength(0)
    expect(putsTo(fetchMock, '/api/settings/arr/sonarr')).toHaveLength(0)
    expect(postsTo(fetchMock, '/api/settings/arr/radarr/test')).toHaveLength(0)
    expect(postsTo(fetchMock, '/api/settings/arr/sonarr/test')).toHaveLength(0)
    // There is no connection to validate, so the flip must not surface a
    // blank-URL error that blocks the wizard.
    expect(screen.queryByText(/Base URL must start with/)).toBeNull()
  })
})

describe('Radarr / Sonarr connections settings section', () => {
  it('renders the masked key suffix from GET and never the plaintext key', async () => {
    mockArrFetch({
      instances: [
        {
          kind: 'radarr',
          base_url: 'http://192.168.1.5:7878',
          enabled: true,
          api_key: '********abcd',
        },
      ],
    })
    renderWithProviders(<SettingsPage />, { route: '/settings' })

    expect(await screen.findByRole('heading', { name: 'Radarr', level: 2 })).toBeInTheDocument()
    expect(await screen.findByText('••••abcd')).toBeInTheDocument()

    const card = await radarrCard()
    expect(card.getByLabelText('Base URL')).toHaveValue('http://192.168.1.5:7878')
    expect(card.getByLabelText('API Key')).toHaveValue('')
    expect(card.getByLabelText('API Key')).toHaveAttribute('type', 'password')
    expect(card.getByLabelText('API Key')).toHaveAttribute('autocomplete', 'off')
    expect(document.body.innerHTML).not.toContain('abcd1234-secret')
    expect(LS.length).toBe(0)
  })

  it('renders each product options form inside its own card', async () => {
    mockArrFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByRole('heading', { name: 'Sonarr', level: 2 })).toBeInTheDocument()

    const radarr = within(sectionCard('arr.radarr'))
    expect(radarr.getByLabelText('Poll interval (s)')).toHaveValue(300)
    expect(radarr.getByRole('switch', { name: 'Hide unmonitored movies' })).toHaveAttribute(
      'aria-checked',
      'true',
    )
    // The other product's toggle cannot be written under this card.
    expect(radarr.queryByRole('switch', { name: 'Hide unmonitored episodes' })).toBeNull()

    const sonarr = within(sectionCard('arr.sonarr'))
    expect(sonarr.getByLabelText('Poll interval (s)')).toHaveValue(300)
    expect(sonarr.getByRole('switch', { name: 'Hide unmonitored episodes' })).toHaveAttribute(
      'aria-checked',
      'true',
    )
    expect(sonarr.queryByRole('switch', { name: 'Hide unmonitored movies' })).toBeNull()

    // Each card names the options block, above the options save (#359).
    for (const card of [radarr, sonarr]) {
      const heading = card.getByRole('heading', { name: 'Polling & visibility', level: 4 })
      const save = card.getByRole('button', { name: 'Save options' })
      expect(
        heading.compareDocumentPosition(save) & Node.DOCUMENT_POSITION_FOLLOWING,
      ).toBeTruthy()
    }
  })

  it('keeps the options key out of the connection save', async () => {
    const user = userEvent.setup()
    const fetchMock = mockArrFetch({
      instances: [
        {
          kind: 'radarr',
          base_url: 'http://192.168.1.5:7878',
          enabled: true,
          api_key: '********abcd',
        },
      ],
    })
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByText('••••abcd')).toBeInTheDocument()

    const card = await radarrCard()
    await user.click(card.getByRole('button', { name: 'Save' }))

    await waitFor(() => expect(putsTo(fetchMock, '/api/settings/arr/radarr')).toHaveLength(1))
    const body = JSON.parse(String(putsTo(fetchMock, '/api/settings/arr/radarr')[0][1]?.body))
    expect(body).toEqual({ base_url: 'http://192.168.1.5:7878', enabled: true })
    expect(body).not.toHaveProperty('arr.radarr.options')
    // The options live in the generic envelope, a different save.
    expect(putsTo(fetchMock, '/api/settings')).toHaveLength(0)
  })

  it('saves a rotated key only through PUT /api/settings/arr/{kind} and clears the field', async () => {
    const user = userEvent.setup()
    const fetchMock = mockArrFetch({
      instances: [
        {
          kind: 'radarr',
          base_url: 'http://192.168.1.5:7878',
          enabled: true,
          api_key: '********abcd',
        },
      ],
    })
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByText('••••abcd')).toBeInTheDocument()

    const card = await radarrCard()
    await user.type(card.getByLabelText('API Key'), 'abcd1234-secret')
    await user.click(card.getByRole('button', { name: 'Save' }))

    await waitFor(() => expect(putsTo(fetchMock, '/api/settings/arr/radarr')).toHaveLength(1))
    const body = JSON.parse(String(putsTo(fetchMock, '/api/settings/arr/radarr')[0][1]?.body))
    expect(body).toEqual({
      base_url: 'http://192.168.1.5:7878',
      api_key: 'abcd1234-secret',
      enabled: true,
    })

    // The generic settings endpoint must never see the key.
    expect(putsTo(fetchMock, '/api/settings')).toHaveLength(0)

    await waitFor(() => expect(card.getByLabelText('API Key')).toHaveValue(''))
    expect(document.body.innerHTML).not.toContain('abcd1234-secret')
    expect(screen.queryByDisplayValue('abcd1234-secret')).toBeNull()
    expect(LS.length).toBe(0)
    expect(await screen.findByText(/Saved Radarr connection/)).toBeInTheDocument()
  })

  it('omits api_key from the payload when the field is left blank', async () => {
    const user = userEvent.setup()
    const fetchMock = mockArrFetch({
      instances: [
        {
          kind: 'radarr',
          base_url: 'http://192.168.1.5:7878',
          enabled: true,
          api_key: '********abcd',
        },
      ],
    })
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByText('••••abcd')).toBeInTheDocument()

    const card = await radarrCard()
    await user.click(card.getByRole('button', { name: 'Save' }))

    await waitFor(() => expect(putsTo(fetchMock, '/api/settings/arr/radarr')).toHaveLength(1))
    const body = JSON.parse(String(putsTo(fetchMock, '/api/settings/arr/radarr')[0][1]?.body)) as {
      api_key?: string
    }
    expect(body.api_key).toBeUndefined()
  })

  it('omits a whitespace-only api_key from the test payload', async () => {
    const user = userEvent.setup()
    const fetchMock = mockArrFetch({
      instances: [
        {
          kind: 'radarr',
          base_url: 'http://192.168.1.5:7878',
          enabled: true,
          api_key: '********abcd',
        },
      ],
    })
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByText('••••abcd')).toBeInTheDocument()

    const card = await radarrCard()
    await user.type(card.getByLabelText('API Key'), '   ')
    await user.click(card.getByRole('button', { name: 'Test' }))

    await waitFor(() => expect(postsTo(fetchMock, '/api/settings/arr/radarr/test')).toHaveLength(1))
    const body = JSON.parse(
      String(postsTo(fetchMock, '/api/settings/arr/radarr/test')[0][1]?.body),
    )
    // Whitespace is not a key: omitting the field makes the server use the
    // stored secret instead of pinging with an empty header.
    expect(body).toEqual({ base_url: 'http://192.168.1.5:7878' })
  })

  it('tests the entered draft values without saving them', async () => {
    const user = userEvent.setup()
    const fetchMock = mockArrFetch({
      instances: [
        {
          kind: 'radarr',
          base_url: 'http://192.168.1.5:7878',
          enabled: true,
          api_key: '********abcd',
        },
      ],
    })
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByText('••••abcd')).toBeInTheDocument()

    const card = await radarrCard()
    const baseUrl = card.getByLabelText('Base URL')
    await waitFor(() => expect(baseUrl).toHaveValue('http://192.168.1.5:7878'))
    await user.clear(baseUrl)
    await user.type(baseUrl, 'http://192.168.1.99:7878')
    await user.type(card.getByLabelText('API Key'), 'draft-key-1234')
    await user.click(card.getByRole('button', { name: 'Test' }))

    await waitFor(() => expect(postsTo(fetchMock, '/api/settings/arr/radarr/test')).toHaveLength(1))
    const body = JSON.parse(
      String(postsTo(fetchMock, '/api/settings/arr/radarr/test')[0][1]?.body),
    )
    // The draft, not the saved config, is what gets pinged.
    expect(body).toEqual({ base_url: 'http://192.168.1.99:7878', api_key: 'draft-key-1234' })
    // Testing is not saving.
    expect(putsTo(fetchMock, '/api/settings/arr/radarr')).toHaveLength(0)
    expect(putsTo(fetchMock, '/api/settings')).toHaveLength(0)
    expect(await screen.findByText('Radarr accepted the entered connection.')).toBeInTheDocument()
  })

  it('omits api_key from the test payload when the key field is blank', async () => {
    const user = userEvent.setup()
    const fetchMock = mockArrFetch({
      instances: [
        {
          kind: 'radarr',
          base_url: 'http://192.168.1.5:7878',
          enabled: true,
          api_key: '********abcd',
        },
      ],
    })
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByText('••••abcd')).toBeInTheDocument()

    const card = await radarrCard()
    await waitFor(() => expect(card.getByLabelText('Base URL')).toHaveValue('http://192.168.1.5:7878'))
    await user.click(card.getByRole('button', { name: 'Test' }))

    await waitFor(() => expect(postsTo(fetchMock, '/api/settings/arr/radarr/test')).toHaveLength(1))
    const body = JSON.parse(
      String(postsTo(fetchMock, '/api/settings/arr/radarr/test')[0][1]?.body),
    ) as { base_url?: string; api_key?: string }
    // A blank field means "use the stored key", so the field is left out.
    expect(body.api_key).toBeUndefined()
    expect(body.base_url).toBe('http://192.168.1.5:7878')
  })

  it('labels the test button with its draft scope', async () => {
    mockArrFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })

    const card = await radarrCard()
    expect(card.getByRole('button', { name: 'Test' })).toBeInTheDocument()
    expect(
      card.getByText('Testing checks the values above without saving; Save tests first, then stores.'),
    ).toBeInTheDocument()
  })

  it('suggests a kind-appropriate base URL on each card', async () => {
    mockArrFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })

    const radarr = await radarrCard()
    expect(radarr.getByLabelText('Base URL')).toHaveAttribute(
      'placeholder',
      'http://radarr.local:7878',
    )
    expect(radarr.getByText(/e\.g\. http:\/\/192\.168\.1\.10:7878\./)).toBeInTheDocument()

    const sonarr = await sonarrCard()
    expect(sonarr.getByLabelText('Base URL')).toHaveAttribute(
      'placeholder',
      'http://sonarr.local:8989',
    )
    expect(sonarr.getByText(/e\.g\. http:\/\/192\.168\.1\.10:8989\./)).toBeInTheDocument()
  })

  it('does not PUT when the save-time draft test fails', async () => {
    const user = userEvent.setup()
    const fetchMock = mockArrFetch({
      instances: [
        {
          kind: 'radarr',
          base_url: 'http://192.168.1.5:7878',
          enabled: true,
          api_key: '********abcd',
        },
      ],
      testStatus: 502,
    })
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByText('••••abcd')).toBeInTheDocument()

    const card = await radarrCard()
    const baseUrl = card.getByLabelText('Base URL')
    await waitFor(() => expect(baseUrl).toHaveValue('http://192.168.1.5:7878'))
    await user.clear(baseUrl)
    await user.type(baseUrl, 'http://192.168.1.99:7878')
    await user.click(card.getByRole('button', { name: 'Save' }))

    await waitFor(() =>
      expect(postsTo(fetchMock, '/api/settings/arr/radarr/test')).toHaveLength(1),
    )
    expect(await card.findByRole('alert')).toHaveTextContent('arr settings are not configured')
    // A failed ping is never followed by a write.
    expect(putsTo(fetchMock, '/api/settings/arr/radarr')).toHaveLength(0)
    expect(card.getByRole('button', { name: 'Save' })).toBeEnabled()
  })

  it('saves an unchanged base URL with a blank key without running a test', async () => {
    const user = userEvent.setup()
    const fetchMock = mockArrFetch({
      instances: [
        {
          kind: 'radarr',
          base_url: 'http://192.168.1.5:7878',
          enabled: true,
          api_key: '********abcd',
        },
      ],
    })
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByText('••••abcd')).toBeInTheDocument()

    const card = await radarrCard()
    await waitFor(() =>
      expect(card.getByLabelText('Base URL')).toHaveValue('http://192.168.1.5:7878'),
    )
    await user.click(card.getByRole('switch', { name: 'Enabled' }))
    await user.click(card.getByRole('button', { name: 'Save' }))

    await waitFor(() => expect(putsTo(fetchMock, '/api/settings/arr/radarr')).toHaveLength(1))
    // The stored key is reused server-side, so there is nothing to ping.
    expect(postsTo(fetchMock, '/api/settings/arr/radarr/test')).toHaveLength(0)
    const body = JSON.parse(String(putsTo(fetchMock, '/api/settings/arr/radarr')[0][1]?.body)) as {
      enabled: boolean
      api_key?: string
    }
    expect(body.enabled).toBe(false)
    expect(body.api_key).toBeUndefined()
  })

  it('refuses a blank base URL without testing or saving', async () => {
    const user = userEvent.setup()
    const fetchMock = mockArrFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })

    const card = await radarrCard()
    await user.click(card.getByRole('button', { name: 'Save' }))

    // The blank URL is refused by validation before the save path is reached,
    // so there is nothing to ping and nothing to persist.
    expect(
      await card.findByText(/Base URL must start with http:\/\/ or https:\/\//),
    ).toBeInTheDocument()
    expect(postsTo(fetchMock, '/api/settings/arr/radarr/test')).toHaveLength(0)
    expect(putsTo(fetchMock, '/api/settings/arr/radarr')).toHaveLength(0)
  })

  it('tests the draft before rotating a key on an unchanged base URL', async () => {
    const user = userEvent.setup()
    const fetchMock = mockArrFetch({
      instances: [
        {
          kind: 'radarr',
          base_url: 'http://192.168.1.5:7878',
          enabled: true,
          api_key: '********abcd',
        },
      ],
    })
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByText('••••abcd')).toBeInTheDocument()

    const card = await radarrCard()
    await waitFor(() =>
      expect(card.getByLabelText('Base URL')).toHaveValue('http://192.168.1.5:7878'),
    )
    await user.type(card.getByLabelText('API Key'), 'rotated-key-5678')
    await user.click(card.getByRole('button', { name: 'Save' }))

    await waitFor(() => expect(putsTo(fetchMock, '/api/settings/arr/radarr')).toHaveLength(1))
    // A key in the field means a real change, so it is pinged before the write.
    expect(postsTo(fetchMock, '/api/settings/arr/radarr/test')).toHaveLength(1)
    const calls = fetchMock.mock.calls
    const testIndex = calls.findIndex(
      ([input, init]) =>
        String(input) === '/api/settings/arr/radarr/test' && isMethod(init, 'POST'),
    )
    const saveIndex = calls.findIndex(
      ([input, init]) => String(input) === '/api/settings/arr/radarr' && isMethod(init, 'PUT'),
    )
    expect(testIndex).toBeGreaterThanOrEqual(0)
    expect(saveIndex).toBeGreaterThan(testIndex)
    const putBody = JSON.parse(String(putsTo(fetchMock, '/api/settings/arr/radarr')[0][1]?.body))
    expect(putBody.api_key).toBe('rotated-key-5678')
  })

  it('tests the draft before persisting it on a successful save', async () => {
    const user = userEvent.setup()
    const fetchMock = mockArrFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })

    const card = await radarrCard()
    await user.type(await card.findByLabelText('Base URL'), 'http://192.168.1.10:7878')
    await user.type(card.getByLabelText('API Key'), 'abcd1234-secret')
    await user.click(card.getByRole('button', { name: 'Save' }))

    await waitFor(() => expect(putsTo(fetchMock, '/api/settings/arr/radarr')).toHaveLength(1))
    const calls = fetchMock.mock.calls
    const testIndex = calls.findIndex(
      ([input, init]) =>
        String(input) === '/api/settings/arr/radarr/test' && isMethod(init, 'POST'),
    )
    const saveIndex = calls.findIndex(
      ([input, init]) => String(input) === '/api/settings/arr/radarr' && isMethod(init, 'PUT'),
    )
    expect(testIndex).toBeGreaterThanOrEqual(0)
    expect(saveIndex).toBeGreaterThan(testIndex)
    expect(await screen.findByText(/Saved Radarr connection/)).toBeInTheDocument()
  })

  it('names the product in the test success message', async () => {
    const user = userEvent.setup()
    mockArrFetch({
      instances: [
        {
          kind: 'sonarr',
          base_url: 'http://192.168.1.6:8989',
          enabled: true,
          api_key: '********wxyz',
        },
      ],
    })
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByText('••••wxyz')).toBeInTheDocument()

    const card = await sonarrCard()
    await waitFor(() => expect(card.getByLabelText('Base URL')).toHaveValue('http://192.168.1.6:8989'))
    await user.click(card.getByRole('button', { name: 'Test' }))

    expect(await screen.findByText('Sonarr accepted the entered connection.')).toBeInTheDocument()
  })

  it('maps a failing draft test to the arr error message', async () => {
    const user = userEvent.setup()
    mockArrFetch({
      instances: [
        {
          kind: 'radarr',
          base_url: 'http://192.168.1.5:7878',
          enabled: true,
          api_key: '********abcd',
        },
      ],
      testStatus: 502,
    })
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByText('••••abcd')).toBeInTheDocument()

    const card = await radarrCard()
    await waitFor(() => expect(card.getByLabelText('Base URL')).toHaveValue('http://192.168.1.5:7878'))
    await user.click(card.getByRole('button', { name: 'Test' }))

    expect(await card.findByRole('alert')).toBeInTheDocument()
    expect(screen.queryByText(/accepted the entered connection/)).toBeNull()
  })

  it('shows a redacted diagnostics line for a rejected key', async () => {
    const user = userEvent.setup()
    mockArrFetch({
      instances: [
        {
          kind: 'radarr',
          base_url: 'http://radarr.local:7878',
          enabled: true,
          api_key: '********abcd',
        },
      ],
      testStatus: 502,
      testBody: {
        error: 'authentication failed: the API key was rejected',
        class: 'auth',
        status_code: 401,
        host: 'radarr.local',
        port: '7878',
      },
    })
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByText('••••abcd')).toBeInTheDocument()

    const card = await radarrCard()
    await waitFor(() => expect(card.getByLabelText('Base URL')).toHaveValue('http://radarr.local:7878'))
    await user.click(card.getByRole('button', { name: 'Test' }))

    // Both lines: the unchanged operator message and the compact class/host line.
    expect(
      await card.findByText('authentication (HTTP 401) · radarr.local:7878'),
    ).toBeInTheDocument()
    const alert = await card.findByRole('alert')
    expect(alert).toHaveTextContent('authentication failed: the API key was rejected')
    expect(alert).not.toHaveTextContent('********abcd')
  })

  it('keeps the 503 mapping and renders no diagnostics line', async () => {
    const user = userEvent.setup()
    mockArrFetch({
      instances: [
        {
          kind: 'radarr',
          base_url: 'http://radarr.local:7878',
          enabled: true,
          api_key: '********abcd',
        },
      ],
      testStatus: 503,
      testBody: { error: 'arr settings are not configured' },
    })
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByText('••••abcd')).toBeInTheDocument()

    const card = await radarrCard()
    await waitFor(() => expect(card.getByLabelText('Base URL')).toHaveValue('http://radarr.local:7878'))
    await user.click(card.getByRole('button', { name: 'Test' }))

    const alert = await card.findByRole('alert')
    expect(alert).toHaveTextContent(/^Secrets are not initialised$/)
    expect(alert.querySelector('span')).toBeNull()
  })

  it('removes an existing connection through DELETE and hides the Remove button', async () => {
    const user = userEvent.setup()
    const fetchMock = mockArrFetch({
      instances: [
        {
          kind: 'radarr',
          base_url: 'http://192.168.1.5:7878',
          enabled: true,
          api_key: '********abcd',
        },
      ],
    })
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByText('••••abcd')).toBeInTheDocument()

    const card = await radarrCard()
    await user.click(card.getByRole('button', { name: 'Remove connection' }))

    await waitFor(() => {
      const call = fetchMock.mock.calls.find(
        ([input, init]) =>
          String(input) === '/api/settings/arr/radarr' && isMethod(init, 'DELETE'),
      )
      expect(call).toBeDefined()
    })
    await waitFor(() =>
      expect(screen.queryByRole('button', { name: 'Remove connection' })).toBeNull(),
    )
    expect(await screen.findByText(/Removed Radarr connection/)).toBeInTheDocument()
  })

  it('maps a 503 from the arr endpoints to "Secrets are not initialised"', async () => {
    mockArrFetch({ listStatus: 503 })
    renderWithProviders(<SettingsPage />, { route: '/settings' })

    expect((await screen.findAllByText('Secrets are not initialised')).length).toBeGreaterThan(0)
  })

  it('maps a 503 on save to "Secrets are not initialised"', async () => {
    const user = userEvent.setup()
    mockArrFetch({
      instances: [
        {
          kind: 'radarr',
          base_url: 'http://192.168.1.5:7878',
          enabled: true,
          api_key: '********abcd',
        },
      ],
      saveStatus: 503,
    })
    renderWithProviders(<SettingsPage />, { route: '/settings' })
    expect(await screen.findByText('••••abcd')).toBeInTheDocument()

    const card = await radarrCard()
    await user.click(card.getByRole('button', { name: 'Save' }))

    expect(await screen.findByText('Secrets are not initialised')).toBeInTheDocument()
  })

  it('rejects a bare host:port inline and sends no request', async () => {
    const user = userEvent.setup()
    const fetchMock = mockArrFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })

    const card = await radarrCard()
    const baseUrl = await card.findByLabelText('Base URL')
    await user.type(baseUrl, 'radarr.local:7878')
    await user.type(card.getByLabelText('API Key'), 'abcd1234-secret')
    await user.click(card.getByRole('button', { name: 'Save' }))

    expect(await card.findByText(/Base URL must start with http:\/\/ or https:\/\//)).toBeInTheDocument()
    expect(putsTo(fetchMock, '/api/settings/arr/radarr')).toHaveLength(0)
  })

  it('accepts an IP-literal base URL and saves it', async () => {
    const user = userEvent.setup()
    const fetchMock = mockArrFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })

    const card = await radarrCard()
    await user.type(await card.findByLabelText('Base URL'), 'http://192.168.1.10:7878')
    await user.type(card.getByLabelText('API Key'), 'abcd1234-secret')
    await user.click(card.getByRole('button', { name: 'Save' }))

    await waitFor(() => expect(putsTo(fetchMock, '/api/settings/arr/radarr')).toHaveLength(1))
    const body = JSON.parse(String(putsTo(fetchMock, '/api/settings/arr/radarr')[0][1]?.body))
    expect(body.base_url).toBe('http://192.168.1.10:7878')
  })

  it('accepts a DNS hostname base URL and saves it', async () => {
    const user = userEvent.setup()
    const fetchMock = mockArrFetch()
    renderWithProviders(<SettingsPage />, { route: '/settings' })

    const card = await radarrCard()
    await user.type(await card.findByLabelText('Base URL'), 'https://radarr.example.com')
    await user.type(card.getByLabelText('API Key'), 'abcd1234-secret')
    await user.click(card.getByRole('button', { name: 'Save' }))

    await waitFor(() => expect(putsTo(fetchMock, '/api/settings/arr/radarr')).toHaveLength(1))
    const body = JSON.parse(String(putsTo(fetchMock, '/api/settings/arr/radarr')[0][1]?.body))
    expect(body.base_url).toBe('https://radarr.example.com')
  })
})

describe('detected root folders on each settings section (#194)', () => {
  const bothConfigured: ArrInstance[] = [
    {
      kind: 'radarr',
      base_url: 'http://192.168.1.5:7878',
      enabled: true,
      api_key: '********abcd',
    },
    {
      kind: 'sonarr',
      base_url: 'http://192.168.1.6:8989',
      enabled: true,
      api_key: '********efgh',
    },
  ]

  function rootsGets(fetchMock: ReturnType<typeof vi.fn>) {
    return fetchMock.mock.calls.filter(
      ([input, init]) =>
        String(input).endsWith('/api/library/roots') && !isMethod(init, 'PUT'),
    )
  }

  it('shows each kind its own root folders with free space and titles', async () => {
    const roots = libraryRootsResponse({
      radarr: {
        roots: [
          libraryRoot({ path: '/media/movies', free_space: 1_099_511_627_776, titles: 12 }),
        ],
      },
      sonarr: {
        roots: [libraryRoot({ path: '/media/tv', free_space: 2_199_023_255_552, titles: 3 })],
      },
    })
    mockArrFetch({ instances: bothConfigured, roots })
    renderWithProviders(<SettingsPage />, { route: '/settings' })

    const radarr = within(
      await screen.findByRole('region', { name: 'Radarr detected roots' }),
    )
    expect(await radarr.findByText('/media/movies')).toBeInTheDocument()
    expect(radarr.getByText(/12 titles/)).toBeInTheDocument()
    expect(radarr.getByText('1.0 TiB')).toBeInTheDocument()
    expect(radarr.queryByText('/media/tv')).toBeNull()

    const sonarr = within(screen.getByRole('region', { name: 'Sonarr detected roots' }))
    expect(sonarr.getByText('/media/tv')).toBeInTheDocument()
    expect(sonarr.getByText(/3 titles/)).toBeInTheDocument()
    expect(sonarr.getByText('2.0 TiB')).toBeInTheDocument()
    expect(sonarr.queryByText('/media/movies')).toBeNull()
  })

  it('heads each card’s roots list with path, free space and titles (#361)', async () => {
    mockArrFetch({ instances: bothConfigured })
    renderWithProviders(<SettingsPage />, { route: '/settings' })

    const radarr = within(
      await screen.findByRole('region', { name: 'Radarr detected roots' }),
    )
    expect(await radarr.findByText('/media/movies')).toBeInTheDocument()
    // One header row, once per card, over the served roots.
    expect(radarr.getByText('Path')).toBeInTheDocument()
    expect(radarr.getByText('Free Space')).toBeInTheDocument()
    expect(radarr.getByText('Titles')).toBeInTheDocument()
    // The fixture's free_space: 0 is "unknown"; the header carries the meaning.
    expect(radarr.getByText('unknown')).toBeInTheDocument()
    expect(radarr.getByText('1 title')).toBeInTheDocument()
    expect(radarr.queryByText(/free/)).toBeNull()

    const sonarr = within(screen.getByRole('region', { name: 'Sonarr detected roots' }))
    expect(await sonarr.findByText('/media/tv')).toBeInTheDocument()
    expect(sonarr.getByText('Path')).toBeInTheDocument()
    expect(sonarr.getByText('Free Space')).toBeInTheDocument()
    expect(sonarr.getByText('Titles')).toBeInTheDocument()
    expect(sonarr.getByText('unknown')).toBeInTheDocument()
    expect(sonarr.getByText('1 title')).toBeInTheDocument()
    expect(sonarr.queryByText(/free/)).toBeNull()
  })

  it('renders a reported free space as a bare figure under its header (#361)', async () => {
    mockArrFetch({
      instances: bothConfigured,
      roots: libraryRootsResponse({
        radarr: {
          roots: [
            libraryRoot({
              path: '/media/movies',
              free_space: 233_806_757_888,
              titles: 2,
            }),
          ],
        },
      }),
    })
    renderWithProviders(<SettingsPage />, { route: '/settings' })

    const radarr = within(
      await screen.findByRole('region', { name: 'Radarr detected roots' }),
    )
    expect(await radarr.findByText('217.7 GiB')).toBeInTheDocument() // 217.7495 GiB → toFixed(1)
    expect(radarr.getByText('2 titles')).toBeInTheDocument()
    expect(radarr.queryByText(/free/)).toBeNull()
  })

  it('keeps a missing mount flagged and still saves the connection', async () => {
    const user = userEvent.setup()
    const fetchMock = mockArrFetch({
      instances: bothConfigured,
      roots: libraryRootsResponse({
        radarr: { roots: [libraryRoot({ path: '/media/movies', visible: false })] },
      }),
    })
    renderWithProviders(<SettingsPage />, { route: '/settings' })

    expect(
      await screen.findByText('Not visible to Dubarr — mount this path in the Dubarr container'),
    ).toBeInTheDocument()

    expect(await screen.findByText('••••abcd')).toBeInTheDocument()
    const card = await radarrCard()
    await user.click(card.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(putsTo(fetchMock, '/api/settings/arr/radarr')).toHaveLength(1))
    // The warning is a mount fact, not a reason to refuse the write.
    expect(await screen.findByText('Saved Radarr connection.')).toBeInTheDocument()
  })

  it('refetches the roots after a successful save', async () => {
    const user = userEvent.setup()
    const fetchMock = mockArrFetch({ instances: bothConfigured })
    renderWithProviders(<SettingsPage />, { route: '/settings' })

    expect(await screen.findByText('••••abcd')).toBeInTheDocument()
    const card = await radarrCard()
    expect(await screen.findByText('/media/movies')).toBeInTheDocument()
    await waitFor(() => expect(rootsGets(fetchMock).length).toBeGreaterThan(0))
    const before = rootsGets(fetchMock).length

    await user.click(card.getByRole('switch', { name: 'Enabled' }))
    await user.click(card.getByRole('button', { name: 'Save' }))

    await waitFor(() => expect(putsTo(fetchMock, '/api/settings/arr/radarr')).toHaveLength(1))
    await waitFor(() => expect(rootsGets(fetchMock).length).toBeGreaterThan(before))
  })

  it('explains an unconfigured arr and an arr with no root folders', async () => {
    mockArrFetch({
      instances: [bothConfigured[0]],
      roots: libraryRootsResponse({ radarr: { roots: [] } }),
    })
    renderWithProviders(<SettingsPage />, { route: '/settings' })

    const radarr = within(
      await screen.findByRole('region', { name: 'Radarr detected roots' }),
    )
    expect(await radarr.findByText(/Radarr reports no root folders/)).toBeInTheDocument()
    // No roots means no header row to head (#361).
    expect(radarr.queryByText('Path')).toBeNull()
    expect(radarr.queryByText('Free Space')).toBeNull()

    const sonarr = within(screen.getByRole('region', { name: 'Sonarr detected roots' }))
    expect(
      await sonarr.findByText(/No Sonarr connection is saved yet/),
    ).toBeInTheDocument()
    expect(sonarr.queryByText('Path')).toBeNull()
  })

  it('keeps the recorded roots when the arr is unreachable', async () => {
    mockArrFetch({
      instances: [bothConfigured[0]],
      roots: libraryRootsResponse({
        radarr: {
          reachable: false,
          error: 'authentication failed',
          roots: [libraryRoot({ path: '/media/movies', stale: true })],
        },
      }),
    })
    renderWithProviders(<SettingsPage />, { route: '/settings' })

    const radarr = within(
      await screen.findByRole('region', { name: 'Radarr detected roots' }),
    )
    expect(await radarr.findByText(/Could not reach Radarr: authentication failed/)).toBeInTheDocument()
    expect(radarr.getByText('/media/movies')).toBeInTheDocument()
    expect(radarr.getByText(/Not reported by the arr since the last sync/)).toBeInTheDocument()
  })
})
