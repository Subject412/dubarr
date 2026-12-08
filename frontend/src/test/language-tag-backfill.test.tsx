import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type {
  VaultLanguageTagPreviewResponse,
  VaultLanguageTagRow,
} from '../lib/api'
import { SettingsPage } from '../pages/Settings'
import { jsonResponse, renderWithProviders } from '../test/helpers'

const candidate: VaultLanguageTagRow = {
  track_id: 7,
  path: 'movies/Movie (2020)/Movie (2020).pl.mka',
  language: 'pl',
  language_iso3: '',
  current_language: 'und',
  current_title: '',
  desired_language: 'pol',
  desired_title: 'Polish',
  wrap: false,
  changed: true,
  skip: false,
  reason: '',
}

const skipped: VaultLanguageTagRow = {
  track_id: 8,
  path: 'movies/Movie (2020)/Movie (2020).en.mka',
  language: 'en',
  language_iso3: 'eng',
  current_language: 'eng',
  current_title: 'English',
  desired_language: 'eng',
  desired_title: 'English',
  wrap: false,
  changed: false,
  skip: true,
  reason: 'already_tagged',
}

function preview(overrides: Partial<VaultLanguageTagPreviewResponse> = {}) {
  return {
    rows: [candidate, skipped],
    candidates: 1,
    skipped: 1,
    plan_id: 'lt-abc',
    plan_hash: 'sha256:plan',
    expires_at: '2026-12-08T12:00:00Z',
    ...overrides,
  }
}

type Mock = {
  preview?: unknown
  apply?: unknown
  onRequest?: (url: string, init: RequestInit | undefined) => void
}

function mockApi({ preview: previewBody, apply, onRequest }: Mock = {}) {
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    onRequest?.(url, init)
    if (url.includes('/api/vault/language-tags/preview')) {
      return jsonResponse(previewBody ?? preview())
    }
    if (url.includes('/api/vault/language-tags/apply')) {
      return jsonResponse(apply ?? { changed: [candidate], failed: [], skipped: [skipped] })
    }
    if (url.includes('/api/settings')) {
      return jsonResponse({ settings: { 'vault.options': { compress_references: false } } })
    }
    return jsonResponse({ error: 'unexpected' }, 404)
  })
  vi.stubGlobal('fetch', fetchMock)
  return fetchMock
}

async function openBackfill() {
  const user = userEvent.setup()
  renderWithProviders(<SettingsPage />, { route: '/settings' })
  expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()
  await user.click(await screen.findByRole('button', { name: 'Write language tags' }))
  return user
}

describe('language-tag backfill (#324)', () => {
  it('opens the preview and shows every row with its skip reason', async () => {
    const fetchMock = mockApi()
    await openBackfill()

    expect(await screen.findByRole('heading', { name: 'Write language tags' })).toBeInTheDocument()
    expect(await screen.findByTestId('language-tag-row-7')).toHaveTextContent('pol')
    expect(screen.getByTestId('language-tag-row-7')).toHaveTextContent('Will write')
    expect(screen.getByTestId('language-tag-row-8')).toHaveTextContent(
      'Already carries this language and title',
    )
    expect(fetchMock.mock.calls.some(([url]) => String(url).includes('/preview'))).toBe(true)
  })

  it('asks for confirmation before applying and reports the result', async () => {
    const calls: Array<{ url: string; init?: RequestInit }> = []
    mockApi({ onRequest: (url, init) => calls.push({ url, init }) })
    const user = await openBackfill()

    const applyButton = await screen.findByRole('button', { name: 'Apply plan' })
    await waitFor(() => expect(applyButton).toBeEnabled())
    await user.click(applyButton)
    expect(
      await screen.findByRole('heading', { name: 'Write language tags to 1 file?' }),
    ).toBeInTheDocument()
    expect(calls.some((call) => call.url.includes('/apply'))).toBe(false)

    await user.click(screen.getByRole('button', { name: 'Write tags' }))
    await waitFor(() => {
      expect(calls.some((call) => call.url.includes('/apply'))).toBe(true)
    })
    const applyCall = calls.find((call) => call.url.includes('/apply'))
    expect(applyCall?.init?.body).toContain('"confirm":true')
    expect(applyCall?.init?.body).toContain('"plan_hash":"sha256:plan"')
    expect(await screen.findByText(/Wrote the language tag into 1 file/)).toBeInTheDocument()
  })

  it('disables Apply when the preview has no candidates and no plan', async () => {
    mockApi({
      preview: preview({
        rows: [skipped],
        candidates: 0,
        skipped: 1,
        plan_id: undefined,
        plan_hash: undefined,
      }),
    })
    await openBackfill()

    expect(await screen.findByText(/nothing to write/i)).toBeInTheDocument()
    expect(await screen.findByRole('button', { name: 'Apply plan' })).toBeDisabled()
  })

  it('surfaces rows the server refused as changed since the preview', async () => {
    mockApi({
      apply: {
        changed: [],
        failed: [],
        skipped: [{ ...candidate, changed: false, skip: true, reason: 'plan_changed' }],
      },
    })
    const user = await openBackfill()

    const applyButton = await screen.findByRole('button', { name: 'Apply plan' })
    await waitFor(() => expect(applyButton).toBeEnabled())
    await user.click(applyButton)
    await user.click(await screen.findByRole('button', { name: 'Write tags' }))

    expect(await screen.findByText(/The vault changed since the preview/)).toBeInTheDocument()
    expect(await screen.findByText('Changed since the preview; left untouched')).toBeInTheDocument()
    // A spent plan cannot be confirmed a second time.
    expect(screen.getByRole('button', { name: 'Apply plan' })).toBeDisabled()
  })

  it('invalidates the vault query after a successful apply', async () => {
    mockApi()
    const user = userEvent.setup()
    const { client } = renderWithProviders(<SettingsPage />, { route: '/settings' })
    client.setQueryData(['vault'], { items: [] })
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    await user.click(await screen.findByRole('button', { name: 'Write language tags' }))
    const applyButton = await screen.findByRole('button', { name: 'Apply plan' })
    await waitFor(() => expect(applyButton).toBeEnabled())
    await user.click(applyButton)
    await user.click(await screen.findByRole('button', { name: 'Write tags' }))

    await waitFor(() => {
      expect(client.getQueryState(['vault'])?.isInvalidated).toBe(true)
    })
  })
})
