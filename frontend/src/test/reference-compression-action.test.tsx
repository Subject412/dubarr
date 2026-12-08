import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type {
  VaultReferenceCompressPreviewResponse,
  VaultReferenceCompressRow,
} from '../lib/api'
import { SettingsPage } from '../pages/Settings'
import { jsonResponse, renderWithProviders } from '../test/helpers'

const candidate: VaultReferenceCompressRow = {
  track_id: 7,
  path: 'movies/Movie (2020)/Movie (2020).pl.mka',
  codec: 'pcm_s16le',
  bitrate_bps: 4233600,
  channel_count: 6,
  channel_change: '5.1 → stereo',
  duration_ms: 10000,
  size_bytes: 512_000,
  estimated_bytes: 120_000,
  saving_bytes: 392_000,
  saving_pct: 76.6,
  changed: true,
  skip: false,
  reason: '',
  message: '',
}

const skipped: VaultReferenceCompressRow = {
  track_id: 8,
  path: 'movies/Movie (2020)/Movie (2020).en.mka',
  codec: 'opus',
  bitrate_bps: 96000,
  channel_count: 2,
  channel_change: 'stereo (unchanged)',
  duration_ms: 600000,
  size_bytes: 7_100_000,
  estimated_bytes: 0,
  saving_bytes: 0,
  saving_pct: 0,
  changed: false,
  skip: true,
  reason: 'already_opus',
  message: 'already Opus; no encode is needed',
}

function preview(overrides: Partial<VaultReferenceCompressPreviewResponse> = {}) {
  return {
    rows: [candidate, skipped],
    candidates: 1,
    skipped: 1,
    plan_id: 'rc-abc',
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
    if (url.includes('/api/vault/references/compress/preview')) {
      return jsonResponse(previewBody ?? preview())
    }
    if (url.includes('/api/vault/references/compress/apply')) {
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

async function openCompression() {
  const user = userEvent.setup()
  renderWithProviders(<SettingsPage />, { route: '/settings' })
  expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()
  await user.click(await screen.findByRole('button', { name: 'Compress existing references' }))
  return user
}

describe('reference compression action (#327)', () => {
  it('opens the preview and shows numbers, the channel change and skip reasons', async () => {
    const fetchMock = mockApi()
    await openCompression()

    expect(
      await screen.findByRole('heading', { name: 'Compress existing references' }),
    ).toBeInTheDocument()
    const row = await screen.findByTestId('reference-compress-row-7')
    expect(row).toHaveTextContent('Will compress')
    expect(row).toHaveTextContent('5.1 → stereo')
    // Sub-MiB sizes are kilobytes, not 1024× kilobytes.
    expect(row).toHaveTextContent('· 500 KB')
    expect(row).toHaveTextContent('117 KB')
    expect(row).toHaveTextContent('saves 383 KB (76.6%)')
    expect(screen.getByTestId('reference-compress-row-8')).toHaveTextContent(
      'Already Opus; no encode is needed',
    )
    expect(fetchMock.mock.calls.some(([url]) => String(url).includes('/preview'))).toBe(true)
  })

  it('asks for confirmation before applying and reports the result', async () => {
    const calls: Array<{ url: string; init?: RequestInit }> = []
    mockApi({ onRequest: (url, init) => calls.push({ url, init }) })
    const user = await openCompression()

    const applyButton = await screen.findByRole('button', { name: 'Apply plan' })
    await waitFor(() => expect(applyButton).toBeEnabled())
    await user.click(applyButton)
    expect(
      await screen.findByRole('heading', { name: 'Compress 1 reference track to Opus 96 kbps?' }),
    ).toBeInTheDocument()
    expect(calls.some((call) => call.url.includes('/apply'))).toBe(false)

    await user.click(screen.getByRole('button', { name: 'Compress references' }))
    await waitFor(() => {
      expect(calls.some((call) => call.url.includes('/apply'))).toBe(true)
    })
    const applyCall = calls.find((call) => call.url.includes('/apply'))
    expect(applyCall?.init?.body).toContain('"confirm":true')
    expect(applyCall?.init?.body).toContain('"plan_hash":"sha256:plan"')
    expect(await screen.findByText(/Compressed 1 reference track to Opus 96 kbps/)).toBeInTheDocument()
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
    await openCompression()

    expect(await screen.findByText(/there is nothing to compress/i)).toBeInTheDocument()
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
    const user = await openCompression()

    const applyButton = await screen.findByRole('button', { name: 'Apply plan' })
    await waitFor(() => expect(applyButton).toBeEnabled())
    await user.click(applyButton)
    await user.click(await screen.findByRole('button', { name: 'Compress references' }))

    expect(await screen.findByText(/The vault changed since the preview/)).toBeInTheDocument()
    expect(
      await screen.findByText('Changed since the preview; left untouched'),
    ).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Apply plan' })).toBeDisabled()
  })

  it('invalidates the vault query after a successful apply', async () => {
    mockApi()
    const user = userEvent.setup()
    const { client } = renderWithProviders(<SettingsPage />, { route: '/settings' })
    client.setQueryData(['vault'], { items: [] })
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    await user.click(await screen.findByRole('button', { name: 'Compress existing references' }))
    const applyButton = await screen.findByRole('button', { name: 'Apply plan' })
    await waitFor(() => expect(applyButton).toBeEnabled())
    await user.click(applyButton)
    await user.click(await screen.findByRole('button', { name: 'Compress references' }))

    await waitFor(() => {
      expect(client.getQueryState(['vault'])?.isInvalidated).toBe(true)
    })
  })
})
