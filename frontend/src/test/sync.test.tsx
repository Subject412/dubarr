import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useLocation } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import type { SyncJob, SyncReport } from '../lib/api'
import { SyncPage } from '../pages/Sync'
import { isMethod, jsonResponse, renderWithProviders } from '../test/helpers'

/** The Studio's list read, with or without `?active=1&limit=5`. */
function isJobListRequest(url: string): boolean {
  return url.split('?')[0].endsWith('/api/sync/jobs')
}

/** Open the inspector's Advanced disclosure; its body mounts on demand. */
async function openAdvanced() {
  const user = userEvent.setup()
  await user.click(await screen.findByTestId('sync-advanced-toggle'))
}

function makeReport(overrides: Partial<SyncReport> = {}): SyncReport {
  return {
    verdict: 'ok',
    offsets_ms: [120, 118, 121],
    qualities: [0.92, 0.88, 0.9],
    max_drift_ms: 3,
    classification: 'stable',
    checkpoints: [
      { position_pct: 10, slice_start_sec: 60, slice_len_sec: 3, offset_ms: 120, correlation_quality: 0.92 },
      { position_pct: 30, slice_start_sec: 180, slice_len_sec: 3, offset_ms: 118, correlation_quality: 0.88 },
      { position_pct: 50, slice_start_sec: 300, slice_len_sec: 3, offset_ms: 121, correlation_quality: 0.9 },
      { position_pct: 70, slice_start_sec: 420, slice_len_sec: 3, offset_ms: 119, correlation_quality: 0.86 },
      { position_pct: 90, slice_start_sec: 540, slice_len_sec: 3, offset_ms: 120, correlation_quality: 0.91 },
    ],
    sync_method: 'correlation',
    ...overrides,
  }
}

function makeJob(overrides: Partial<SyncJob> = {}): SyncJob {
  return {
    id: 1,
    status: 'done',
    vault_track_id: 11,
    target_library_cache_id: 7,
    target_video_path: '/media/Shrek (2001) [Remux].mkv',
    target_lang_iso2: 'pl',
    target_language_name: 'Polish',
    media_title: 'Shrek',
    media_year: 2001,
    media_type: 'movie',
    calculated_offset_ms: 120,
    report: makeReport(),
    created_at: '2026-11-22T10:00:00Z',
    ...overrides,
  }
}

function stubJob(job: SyncJob) {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (isJobListRequest(url)) return jsonResponse({ items: [job] })
      if (url.endsWith(`/api/sync/jobs/${job.id}`)) return jsonResponse(job)
      return jsonResponse({ error: 'unexpected' }, 404)
    }),
  )
}

const vaultItems = [
  {
    id: 11,
    title: 'Shrek',
    year: 2001,
    media_type: 'movie',
    season_number: null,
    episode_number: null,
    filename: 'Shrek.2001.PL.DUB.mka',
    file_size: 1024,
    sha256: 'a'.repeat(64),
    language: 'pl',
    variant: 'standard',
    codec: 'aac',
    channels: 'stereo',
    channel_count: 2,
    source_release_name: 'Shrek.2001.PL.DUB',
    created_at: '2026-11-22T09:00:00Z',
  },
]

const libraryItems = [
  { id: 7, title: 'Shrek', year: 2001, media_type: 'movie', original_language_iso2: 'en' },
  { id: 8, title: 'Shrek 2', year: 2004, media_type: 'movie', original_language_iso2: 'en' },
]

describe('sync studio', () => {
  it('lists active jobs newest first with state and verdict', async () => {
    const older = makeJob({
      id: 1,
      status: 'held',
      report: undefined,
      held_reason: 'waiting_for_tags',
      created_at: '2026-11-22T08:00:00Z',
    })
    const newer = makeJob({
      id: 2,
      status: 'queued',
      report: undefined,
      created_at: '2026-11-22T11:00:00Z',
    })
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input)
        if (isJobListRequest(url)) return jsonResponse({ items: [newer, older], total: 2 })
        if (url.endsWith('/api/sync/jobs/2')) return jsonResponse(newer)
        return jsonResponse({ error: 'unexpected' }, 404)
      }),
    )
    renderWithProviders(<SyncPage />, { route: '/sync' })

    const list = await screen.findByTestId('sync-job-list')
    const rows = within(list).getAllByTestId(/^sync-job-row-/)
    expect(rows.map((row) => row.getAttribute('data-testid'))).toEqual([
      'sync-job-row-2',
      'sync-job-row-1',
    ])
    expect(within(rows[0]).getByText('queued')).toBeInTheDocument()
    expect(within(rows[1]).getByText('waiting')).toBeInTheDocument()
    // The row names the media, not a release path.
    expect(within(rows[0]).getByText('Shrek (2001)')).toBeInTheDocument()
    expect(within(rows[0]).queryByText(/\/media\//)).toBeNull()
  })

  it('shows the unreliable verdict variant in the list and detail', async () => {
    const job = makeJob({
      id: 3,
      report: makeReport({ verdict: 'unreliable', classification: 'unreliable', max_drift_ms: 400 }),
    })
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input)
        if (isJobListRequest(url)) return jsonResponse({ items: [job] })
        if (url.endsWith('/api/sync/jobs/3')) return jsonResponse(job)
        return jsonResponse({ error: 'unexpected' }, 404)
      }),
    )
    renderWithProviders(<SyncPage />, { route: '/sync' })

    const row = await screen.findByTestId('sync-job-row-3')
    expect(within(row).getByText('unreliable')).toBeInTheDocument()
    const detail = await screen.findByTestId('verdict-badge')
    expect(within(detail).getByText('unreliable')).toBeInTheDocument()
    await openAdvanced()
    expect(screen.getByText('classification: unreliable')).toBeInTheDocument()
    expect(screen.getByText('400 ms')).toBeInTheDocument()
  })

  it('posts the selected vault track and library target when executing', async () => {
    const user = userEvent.setup()
    const created = makeJob({ id: 9, status: 'queued', report: undefined })
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.endsWith('/api/vault')) return jsonResponse({ items: vaultItems })
      if (url.includes('/api/imports/search-library')) return jsonResponse({ items: libraryItems })
      if (isJobListRequest(url) && isMethod(init, 'POST')) {
        return jsonResponse(created, 201)
      }
      if (isJobListRequest(url)) return jsonResponse({ items: [] })
      if (url.endsWith('/api/sync/jobs/9')) return jsonResponse(created)
      return jsonResponse({ error: 'unexpected' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await screen.findByText(/Vault is empty|#11/)
    await user.selectOptions(screen.getByLabelText('Vault track'), '11')
    await user.type(screen.getByLabelText('Library target search'), 'Shrek')
    await user.click(await screen.findByTestId('library-result-7'))

    const execute = screen.getByTestId('sync-execute')
    expect(execute).toBeEnabled()
    await user.click(execute)

    await waitFor(() => {
      const post = fetchMock.mock.calls.find(
        ([input, init]) => isJobListRequest(String(input)) && isMethod(init, 'POST'),
      )
      expect(post).toBeTruthy()
      expect(JSON.parse(String(post?.[1]?.body))).toEqual({
        vault_track_id: 11,
        target_library_cache_id: 7,
        // #340: a Studio create starts its own analysis; the job parks after it.
        start: true,
      })
    })
  })

  // #520: a reference track is shown so the role is discoverable, but it is
  // never a mux source: the option is disabled and a stale selection cannot
  // submit.
  it('marks a reference vault track as not selectable and never submits it', async () => {
    const user = userEvent.setup()
    const archival = { ...vaultItems[0], track_role: 'archival' as const }
    const reference = {
      ...vaultItems[0],
      id: 12,
      title: 'Shrek reference',
      track_role: 'reference' as const,
    }
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.endsWith('/api/vault')) return jsonResponse({ items: [archival, reference] })
      if (url.includes('/api/imports/search-library')) return jsonResponse({ items: libraryItems })
      if (isJobListRequest(url) && isMethod(init, 'POST')) {
        return jsonResponse(makeJob({ id: 9, status: 'queued', report: undefined }), 201)
      }
      if (isJobListRequest(url)) return jsonResponse({ items: [] })
      return jsonResponse({ error: 'unexpected' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    const select = await screen.findByLabelText('Vault track')
    const referenceOption = await within(select).findByRole('option', {
      name: /#12 .*reference only — not a mux source/,
    })
    expect(referenceOption).toBeDisabled()
    expect(within(select).getByRole('option', { name: /#11/ })).toBeEnabled()

    // An archival track stays executable end to end.
    await user.selectOptions(select, '11')
    await user.type(screen.getByLabelText('Library target search'), 'Shrek')
    await user.click(await screen.findByTestId('library-result-7'))
    expect(screen.getByTestId('sync-execute')).toBeEnabled()

    // A stale reference selection (a disabled option cannot be picked by hand,
    // but a state can go stale) keeps Execute disabled and submits nothing.
    fireEvent.change(select, { target: { value: '12' } })
    const execute = screen.getByTestId('sync-execute')
    expect(execute).toBeDisabled()
    await user.click(execute)
    expect(
      fetchMock.mock.calls.some(
        ([input, init]) => isJobListRequest(String(input)) && isMethod(init, 'POST'),
      ),
    ).toBe(false)
  })

  // #498: a vault track and a library target from different titles must not
  // pair. The client check is an affordance; the server refusal is the boundary.
  it('disables Execute and explains a different-title target', async () => {
    const user = userEvent.setup()
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input)
        if (url.endsWith('/api/vault')) return jsonResponse({ items: vaultItems })
        if (url.includes('/api/imports/search-library')) {
          return jsonResponse({ items: libraryItems })
        }
        if (isJobListRequest(url)) return jsonResponse({ items: [] })
        return jsonResponse({ error: 'unexpected' }, 404)
      }),
    )
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await screen.findByText(/#11/)
    await user.selectOptions(screen.getByLabelText('Vault track'), '11')
    await user.type(screen.getByLabelText('Library target search'), 'Shrek')
    await user.click(await screen.findByTestId('library-result-8'))

    expect(screen.getByTestId('sync-execute')).toBeDisabled()
    expect(
      screen.getByText(
        'This library target is a different title; choose a target for Shrek (2001).',
      ),
    ).toBeInTheDocument()
  })

  it('enables Execute for the matching title/year', async () => {
    const user = userEvent.setup()
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input)
        if (url.endsWith('/api/vault')) return jsonResponse({ items: vaultItems })
        if (url.includes('/api/imports/search-library')) {
          return jsonResponse({ items: libraryItems })
        }
        if (isJobListRequest(url)) return jsonResponse({ items: [] })
        return jsonResponse({ error: 'unexpected' }, 404)
      }),
    )
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await screen.findByText(/#11/)
    await user.selectOptions(screen.getByLabelText('Vault track'), '11')
    await user.type(screen.getByLabelText('Library target search'), 'Shrek')
    await user.click(await screen.findByTestId('library-result-7'))

    expect(screen.getByTestId('sync-execute')).toBeEnabled()
    expect(screen.queryByText(/different title/)).not.toBeInTheDocument()
  })

  // #304: a special is reachable from the sync target picker too, under the
  // same default-off Include specials rule as the donor identify search.
  it('reaches a Season-00 target only when include specials is ticked', async () => {
    const user = userEvent.setup()
    const s01e01 = {
      id: 41,
      title: 'Kraina Lodu',
      year: 2013,
      media_type: 'episode',
      season_number: 1,
      episode_number: 1,
      original_language_iso2: 'en',
    }
    const s01e02 = { ...s01e01, id: 42, episode_number: 2 }
    const s00e07 = { ...s01e01, id: 43, season_number: 0, episode_number: 7 }
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.endsWith('/api/vault')) return jsonResponse({ items: vaultItems })
      if (url.includes('/api/imports/search-library')) {
        const includeSpecials =
          new URL(url, 'http://localhost').searchParams.get('include_specials') === '1'
        return jsonResponse({ items: includeSpecials ? [s01e01, s01e02, s00e07] : [] })
      }
      if (isJobListRequest(url)) return jsonResponse({ items: [] })
      return jsonResponse({ error: 'unexpected' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await screen.findByText(/Vault is empty|#11/)
    await user.selectOptions(screen.getByLabelText('Vault track'), '11')
    const toggle = screen.getByTestId('include-specials')
    expect(toggle).not.toBeChecked()
    expect(toggle).toHaveAttribute('aria-label', 'Include specials')

    await user.type(screen.getByLabelText('Library target search'), 'Kraina Lodu S00E07')
    expect(await screen.findByText('No library matches.')).toBeInTheDocument()
    const first = fetchMock.mock.calls.find(([input]) =>
      String(input).includes('/api/imports/search-library'),
    )
    expect(
      new URL(String(first?.[0]), 'http://localhost').searchParams.has('include_specials'),
    ).toBe(false)
    expect(screen.queryByTestId('library-result-43')).not.toBeInTheDocument()

    await user.click(toggle)
    await waitFor(() => {
      const requests = fetchMock.mock.calls.filter(([input]) =>
        String(input).includes('/api/imports/search-library'),
      )
      const last = requests[requests.length - 1]
      expect(
        new URL(String(last?.[0]), 'http://localhost').searchParams.get('include_specials'),
      ).toBe('1')
    })
    const normal = await screen.findByTestId('library-result-41')
    const special = screen.getByTestId('library-result-43')
    expect(normal.compareDocumentPosition(special) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  })

  it('polls a running job until it settles on done', async () => {
    const running = makeJob({ id: 5, status: 'running', report: undefined, calculated_offset_ms: 0 })
    const done = makeJob({ id: 5, status: 'done' })
    let detailCalls = 0
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input)
        if (isJobListRequest(url)) return jsonResponse({ items: [running] })
        if (url.endsWith('/api/sync/jobs/5')) {
          detailCalls += 1
          return jsonResponse(detailCalls === 1 ? running : done)
        }
        return jsonResponse({ error: 'unexpected' }, 404)
      }),
    )
    renderWithProviders(<SyncPage />, { route: '/sync' })

    const status = await screen.findByTestId('sync-status')
    expect(within(status).getByText('running')).toBeInTheDocument()

    await waitFor(() => expect(within(status).getByText('done')).toBeInTheDocument(), {
      timeout: 5_000,
    })
    expect(detailCalls).toBeGreaterThan(1)
    expect(await screen.findByTestId('verdict-badge')).toBeInTheDocument()
  }, 10_000)

  it('renders an SVG dot and quality bar for every checkpoint', async () => {
    const job = makeJob({ id: 6 })
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input)
        if (isJobListRequest(url)) return jsonResponse({ items: [job] })
        if (url.endsWith('/api/sync/jobs/6')) return jsonResponse(job)
        return jsonResponse({ error: 'unexpected' }, 404)
      }),
    )
    renderWithProviders(<SyncPage />, { route: '/sync' })

    expect(await screen.findByTestId('checkpoint-chart')).toBeInTheDocument()
    expect(screen.getAllByTestId(/^checkpoint-dot-/)).toHaveLength(5)
    expect(screen.getAllByTestId(/^checkpoint-quality-/)).toHaveLength(5)
    await openAdvanced()
    expect(screen.getAllByTestId(/^checkpoint-row-/)).toHaveLength(5)
  })

  it('re-runs a failed job with its original ids', async () => {
    const user = userEvent.setup()
    const failed = makeJob({ id: 4, status: 'failed', report: undefined, error_message: 'no anchor' })
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.endsWith('/api/sync/jobs/4')) return jsonResponse(failed)
      if (isJobListRequest(url) && isMethod(init, 'POST')) {
        return jsonResponse(makeJob({ id: 8, status: 'queued', report: undefined }), 201)
      }
      if (isJobListRequest(url)) return jsonResponse({ items: [failed] })
      if (url.endsWith('/api/sync/jobs/8')) {
        return jsonResponse(makeJob({ id: 8, status: 'queued', report: undefined }))
      }
      return jsonResponse({ error: 'unexpected' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await user.click(await screen.findByRole('button', { name: 'Re-run' }))
    await waitFor(() => {
      const post = fetchMock.mock.calls.find(
        ([input, init]) => isJobListRequest(String(input)) && isMethod(init, 'POST'),
      )
      expect(JSON.parse(String(post?.[1]?.body))).toEqual({
        vault_track_id: 11,
        target_library_cache_id: 7,
        // #340: a Studio create starts its own analysis; the job parks after it.
        start: true,
      })
    })
  })

  it('shows the published output path when mux wrote to a separate destination', async () => {
    const outputPath = '/output/Shrek (2001) [Remux] [PL].mkv'
    const job = makeJob({ id: 12, output_path: outputPath })
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input)
        if (isJobListRequest(url)) return jsonResponse({ items: [job] })
        if (url.endsWith('/api/sync/jobs/12')) return jsonResponse(job)
        return jsonResponse({ error: 'unexpected' }, 404)
      }),
    )
    renderWithProviders(<SyncPage />, { route: '/sync' })

    const row = await screen.findByTestId('sync-job-row-12')
    // The path is one disclosure away: a closed row cannot leak a release path.
    expect(within(row).queryByText(/\/output\//)).toBeNull()
    expect(within(row).queryByTestId('sync-job-output-12')).toBeNull()
    const user = userEvent.setup()
    await user.click(within(row).getByTestId('sync-job-paths-12-toggle'))
    const rowOutput = within(row).getByTestId('sync-job-output-12')
    expect(rowOutput).toHaveTextContent(outputPath)

    await openAdvanced()
    const detailOutput = await screen.findByTestId('sync-detail-output')
    expect(detailOutput).toHaveTextContent(outputPath)
    expect(screen.getByTestId('sync-detail-target')).toHaveTextContent(
      '/media/Shrek (2001) [Remux].mkv',
    )
  })

  it('falls back to the target path when no output path was published', async () => {
    const job = makeJob({ id: 13 })
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input)
        if (isJobListRequest(url)) return jsonResponse({ items: [job] })
        if (url.endsWith('/api/sync/jobs/13')) return jsonResponse(job)
        return jsonResponse({ error: 'unexpected' }, 404)
      }),
    )
    renderWithProviders(<SyncPage />, { route: '/sync' })

    const row = await screen.findByTestId('sync-job-row-13')
    expect(within(row).queryByText('/media/Shrek (2001) [Remux].mkv')).toBeNull()
    const user = userEvent.setup()
    await user.click(within(row).getByTestId('sync-job-paths-13-toggle'))
    expect(within(row).getByText('/media/Shrek (2001) [Remux].mkv')).toBeInTheDocument()
    expect(within(row).queryByTestId('sync-job-output-13')).toBeNull()

    await openAdvanced()
    const detailTarget = await screen.findByTestId('sync-detail-target')
    expect(detailTarget).toHaveTextContent('/media/Shrek (2001) [Remux].mkv')
    expect(screen.queryByTestId('sync-detail-output')).toBeNull()
  })

  it('shows the analysis mode and why it fell back', async () => {
    const job = makeJob({
      id: 14,
      analysis_source: 'full',
      analysis_fallback: '2-suspect-windows',
    })
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input)
        if (isJobListRequest(url)) return jsonResponse({ items: [job] })
        if (url.endsWith('/api/sync/jobs/14')) return jsonResponse(job)
        return jsonResponse({ error: 'unexpected' }, 404)
      }),
    )
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await openAdvanced()
    const analysis = await screen.findByTestId('sync-detail-analysis')
    expect(analysis).toHaveTextContent('full (fallback: 2-suspect-windows)')
  })

  it('shows an unknown analysis mode as a dash rather than claiming full', async () => {
    // Jobs analysed before windowing existed have no recorded mode. Rendering
    // "full" for them would be a claim the database never made.
    const job = makeJob({ id: 15 })
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input)
        if (isJobListRequest(url)) return jsonResponse({ items: [job] })
        if (url.endsWith('/api/sync/jobs/15')) return jsonResponse(job)
        return jsonResponse({ error: 'unexpected' }, 404)
      }),
    )
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await openAdvanced()
    const analysis = await screen.findByTestId('sync-detail-analysis')
    expect(analysis).toHaveTextContent('—')
    expect(analysis).not.toHaveTextContent('full')
  })

  it('renders the match z column and the precision badge for a 0.5.0 report', async () => {
    const job = makeJob({
      id: 16,
      report: makeReport({
        match_z: [27.5, 24.2, 0, 18.4, 26.1],
        precision_ms: 0.125,
        thresholds: {
          stable_spread_ms: 40,
          low_quality: 0.1,
          match_z_maybe: 5,
          match_z_good: 10,
        },
        checkpoints: [
          { position_pct: 10, slice_start_sec: 60, slice_len_sec: 3, offset_ms: 120, correlation_quality: 0.92, offset_sub_ms: 120.06, match_z: 27.5, precision_ms: 0.125 },
          { position_pct: 30, slice_start_sec: 180, slice_len_sec: 3, offset_ms: 118, correlation_quality: 0.88, offset_sub_ms: 118.02, match_z: 24.2, precision_ms: 0.125 },
          { position_pct: 50, slice_start_sec: 300, slice_len_sec: 3, offset_ms: 121, correlation_quality: 0.9, offset_sub_ms: 121, match_z: 0, precision_ms: 0.125 },
          { position_pct: 70, slice_start_sec: 420, slice_len_sec: 3, offset_ms: 119, correlation_quality: 0.86, offset_sub_ms: 119.04, match_z: 18.4, precision_ms: 0.125 },
          { position_pct: 90, slice_start_sec: 540, slice_len_sec: 3, offset_ms: 120, correlation_quality: 0.91, offset_sub_ms: 120.01, match_z: 26.1, precision_ms: 0.125 },
        ],
      }),
    })
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input)
        if (isJobListRequest(url)) return jsonResponse({ items: [job] })
        if (url.endsWith('/api/sync/jobs/16')) return jsonResponse(job)
        return jsonResponse({ error: 'unexpected' }, 404)
      }),
    )
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await openAdvanced()
    const rows = await screen.findAllByTestId(/^checkpoint-row-/)
    expect(rows).toHaveLength(5)
    expect(within(rows[0].closest('table') as HTMLTableElement).getByText('Match z')).toBeInTheDocument()
    expect(within(rows[0]).getByText('27.5')).toBeInTheDocument()
    expect(within(rows[1]).getByText('24.2')).toBeInTheDocument()
    // match_z = 0 is the documented "not recorded" sentinel, not a score.
    expect(within(rows[2]).getByText('—')).toBeInTheDocument()
    expect(within(rows[4]).getByText('26.1')).toBeInTheDocument()

    const precision = await screen.findByTestId('sync-precision')
    expect(precision).toHaveTextContent('±0.125 ms')

    const dot = screen.getByTestId('checkpoint-dot-0')
    expect(dot.querySelector('title')).toHaveTextContent('z 27.5')
  })

  it('states a hop-quantised offset as hop-quantised instead of sample-accurate', async () => {
    // MFCC answers on a 10 ms hop and reports that as its precision. The badge
    // must name the grid and the matcher — ±10 ms · MFCC — so the number is
    // never read as the waveform matcher's 0.125 ms sample (D3).
    const job = makeJob({
      id: 18,
      report: makeReport({
        precision_ms: 10,
        checkpoints: [
          { position_pct: 10, slice_start_sec: 60, slice_len_sec: 190, offset_ms: 250, correlation_quality: 0.8, technique: 'mfcc', precision_ms: 10 },
          { position_pct: 50, slice_start_sec: 300, slice_len_sec: 190, offset_ms: 250, correlation_quality: 0.75, technique: 'mfcc', precision_ms: 10 },
          { position_pct: 90, slice_start_sec: 540, slice_len_sec: 190, offset_ms: 260, correlation_quality: 0.7, technique: 'mfcc', precision_ms: 10 },
        ],
      }),
    })
    stubJob(job)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    const precision = await screen.findByTestId('sync-precision')
    expect(precision).toHaveTextContent('±10 ms · MFCC')
    expect(precision).not.toHaveTextContent('±0.125 ms')
  })

  it('names MFCC when only one checkpoint of a mixed report sits on the hop', async () => {
    // precision_ms is the coarsest answer in the report, so one MFCC row makes
    // the whole report hop-quantised; naming the matcher is what keeps the
    // waveform rows' sample precision from being claimed for all of them.
    const job = makeJob({
      id: 19,
      report: makeReport({
        precision_ms: 10,
        checkpoints: [
          { position_pct: 10, slice_start_sec: 60, slice_len_sec: 190, offset_ms: 120, correlation_quality: 0.92, technique: 'waveform', precision_ms: 0.125 },
          { position_pct: 50, slice_start_sec: 300, slice_len_sec: 190, offset_ms: 250, correlation_quality: 0.4, technique: 'mfcc', precision_ms: 10 },
        ],
      }),
    })
    stubJob(job)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    const precision = await screen.findByTestId('sync-precision')
    expect(precision).toHaveTextContent('±10 ms · MFCC')
  })

  it('keeps the plain sample-precision badge for a waveform report', async () => {
    const job = makeJob({
      id: 20,
      report: makeReport({
        precision_ms: 0.125,
        checkpoints: [
          { position_pct: 10, slice_start_sec: 60, slice_len_sec: 3, offset_ms: 120, correlation_quality: 0.92, technique: 'waveform', precision_ms: 0.125 },
          { position_pct: 50, slice_start_sec: 300, slice_len_sec: 3, offset_ms: 121, correlation_quality: 0.9, technique: 'waveform', precision_ms: 0.125 },
        ],
      }),
    })
    stubJob(job)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    const precision = await screen.findByTestId('sync-precision')
    // Exactly today's badge: no method suffix and no hop claim.
    expect(precision.textContent).toBe('±0.125 ms')
  })

  it('renders a 0.4.0 report without match z or precision', async () => {
    // Exactly what a job stored before 0.5.0 returns: no match_z array, no
    // precision_ms, and checkpoints without the new keys. The table must still
    // render, with a dash instead of a fabricated score.
    const legacy: SyncReport = {
      verdict: 'ok',
      offsets_ms: [120, 118, 121],
      qualities: [0.92, 0.88, 0.9],
      max_drift_ms: 3,
      classification: 'stable',
      checkpoints: [
        { position_pct: 10, slice_start_sec: 60, slice_len_sec: 3, offset_ms: 120, correlation_quality: 0.92 },
        { position_pct: 50, slice_start_sec: 300, slice_len_sec: 3, offset_ms: 121, correlation_quality: 0.9 },
        { position_pct: 90, slice_start_sec: 540, slice_len_sec: 3, offset_ms: 120, correlation_quality: 0.91 },
      ],
      sync_method: 'correlation',
    }
    const job = makeJob({ id: 17, report: legacy })
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input)
        if (isJobListRequest(url)) return jsonResponse({ items: [job] })
        if (url.endsWith('/api/sync/jobs/17')) return jsonResponse(job)
        return jsonResponse({ error: 'unexpected' }, 404)
      }),
    )
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await openAdvanced()
    const rows = await screen.findAllByTestId(/^checkpoint-row-/)
    expect(rows).toHaveLength(3)
    expect(within(rows[0].closest('table') as HTMLTableElement).getByText('Match z')).toBeInTheDocument()
    for (const row of rows) expect(within(row).getByText('—')).toBeInTheDocument()
    expect(screen.queryByTestId('sync-precision')).toBeNull()
    expect(screen.queryByText(/^±/)).toBeNull()

    const dot = screen.getByTestId('checkpoint-dot-0')
    expect(dot.querySelector('title')).not.toHaveTextContent('z ')
  })

  it('renders the trend block with the slope, R² and the applied tempo', async () => {
    const job = makeJob({
      id: 21,
      calculated_offset_ms: -355,
      report: makeReport({
        verdict: 'drifting',
        classification: 'drifting',
        fit: {
          shape: 'drift',
          slope_ms_per_sec: 42.7,
          intercept_ms: -340,
          residual_rms_ms: 3.2,
          max_residual_ms: 7.9,
          r2: 0.999,
          points: 6,
          tempo_factor: 0.95904,
          tempo_applied: true,
        },
        application: { mode: 're-encoded', note: 're-encoded (tempo 0.95904)' },
      }),
    })
    stubJob(job)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    const trend = await screen.findByTestId('sync-trend')
    expect(within(trend).getByText('Trend')).toBeInTheDocument()
    expect(within(screen.getByTestId('sync-trend-shape')).getByText('drift')).toBeInTheDocument()
    expect(screen.getByTestId('sync-trend-slope')).toHaveTextContent('+42.7 ms/s')
    expect(screen.getByTestId('sync-trend-r2')).toHaveTextContent('0.999')
    expect(screen.getByTestId('sync-trend-tempo')).toHaveTextContent('tempo 0.9590 · applied')
    // The applied offset is the scaled residual: the intercept divided by the
    // tempo factor, because the encode already stretched the timeline.
    expect(screen.getByText('applied offset: -355 ms')).toBeInTheDocument()

    const application = await screen.findByTestId('sync-application')
    expect(application).toHaveTextContent('re-encoded (tempo 0.95904)')
  })

  it('renders an em-dash trend block for a report stored without a fit', async () => {
    // A 0.4.0 row was never fitted: `fit` is absent, not zeroed. The block must
    // say so with a dash instead of inventing a slope.
    const job = makeJob({ id: 22 })
    stubJob(job)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    const trend = await screen.findByTestId('sync-trend')
    expect(trend).toHaveTextContent('—')
    expect(screen.queryByTestId('sync-trend-slope')).toBeNull()
    expect(screen.queryByTestId('sync-trend-shape')).toBeNull()
    expect(screen.getByTestId('verdict-badge')).toBeInTheDocument()
    expect(screen.getByTestId('checkpoint-chart')).toBeInTheDocument()
    expect(screen.queryByTestId('fit-line')).toBeNull()
  })

  it('shows the boundary when the shape is a cut', async () => {
    const job = makeJob({
      id: 23,
      report: makeReport({
        verdict: 'drifting',
        classification: 'drifting',
        fit: {
          shape: 'cut',
          slope_ms_per_sec: 1.4,
          intercept_ms: 120,
          r2: 0.51,
          points: 6,
          cut_at_sec: 1800,
          cut_uncertainty_sec: 2.5,
        },
      }),
    })
    stubJob(job)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    expect(within(await screen.findByTestId('sync-trend-shape')).getByText('cut')).toBeInTheDocument()
    expect(screen.getByTestId('sync-trend-cut')).toHaveTextContent('cut at 1800.0 s ± 2.5 s')
    // A cut is not a drift: no tempo was computed, so the row says nothing.
    expect(screen.getByTestId('sync-trend-tempo')).toHaveTextContent('—')
    expect(screen.queryByTestId('sync-job-application-23')).toBeNull()
  })

  it('draws the fitted line through the checkpoint dots when the report carries a fit', async () => {
    const offsets = [1230, 1290, 1380, 1520, 1640]
    const job = makeJob({
      id: 24,
      report: makeReport({
        verdict: 'drifting',
        classification: 'drifting',
        offsets_ms: offsets,
        max_drift_ms: 410,
        checkpoints: [60, 180, 300, 420, 540].map((sliceStart, index) => ({
          position_pct: 10 + index * 20,
          slice_start_sec: sliceStart,
          slice_len_sec: 3,
          offset_ms: offsets[index],
          correlation_quality: 0.9,
        })),
        fit: {
          shape: 'drift',
          slope_ms_per_sec: 0.9,
          intercept_ms: 1180,
          r2: 0.995,
          points: 5,
          tempo_factor: 1.0009,
          tempo_applied: false,
        },
      }),
    })
    stubJob(job)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    const line = await screen.findByTestId('fit-line')
    const points = (line.getAttribute('points') ?? '').trim().split(/\s+/)
    expect(points).toHaveLength(5)

    // Same x as its dot; y from the reported line, on the chart's own scale.
    const plotHeight = 220 - 18 - 56
    const maxOffset = 1640
    const expectedY = (sliceStart: number) =>
      18 + plotHeight / 2 - ((1180 + 0.9 * sliceStart) / maxOffset) * (plotHeight / 2)
    const dot = screen.getByTestId('checkpoint-dot-0')
    const [x0, y0] = points[0].split(',').map(Number)
    expect(x0).toBeCloseTo(Number(dot.getAttribute('cx')), 5)
    expect(y0).toBeCloseTo(expectedY(60), 5)
    expect(Number(points[4].split(',')[1])).toBeCloseTo(expectedY(540), 5)

    // Dots keep their own geometry (positions and offsets untouched).
    expect(Number(dot.getAttribute('cy'))).toBeCloseTo(
      18 + plotHeight / 2 - (1230 / maxOffset) * (plotHeight / 2),
      5,
    )
    expect(dot.getAttribute('data-offset-ms')).toBe('1230')
  })

  it('omits the fitted line when the fit is insufficient', async () => {
    const job = makeJob({
      id: 25,
      report: makeReport({
        verdict: 'unreliable',
        classification: 'unreliable',
        fit: {
          shape: 'insufficient',
          slope_ms_per_sec: 0.2,
          intercept_ms: 120,
          r2: 0.4,
          points: 2,
        },
      }),
    })
    stubJob(job)
    const { container } = renderWithProviders(<SyncPage />, { route: '/sync' })

    const trend = await screen.findByTestId('sync-trend')
    expect(within(within(trend).getByTestId('sync-trend-shape')).getByText('insufficient')).toBeInTheDocument()
    expect(within(container).queryByTestId('fit-line')).toBeNull()
    expect(within(container).getAllByTestId(/^checkpoint-dot-/)).toHaveLength(5)
  })

  it('hides the precision badge for the zero sentinel while keeping match z', async () => {
    // A stored 0 means "not recorded", so it must not render as ±0 ms.
    const job = makeJob({
      id: 26,
      report: makeReport({
        precision_ms: 0,
        match_z: [27.5, 24.2, 0, 18.4, 26.1],
        checkpoints: [27.5, 24.2, 0, 18.4, 26.1].map((z, index) => ({
          position_pct: 10 + index * 20,
          slice_start_sec: 60 + index * 120,
          slice_len_sec: 3,
          offset_ms: 120,
          correlation_quality: 0.9,
          match_z: z,
          precision_ms: 0,
        })),
      }),
    })
    stubJob(job)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await openAdvanced()
    const rows = await screen.findAllByTestId(/^checkpoint-row-/)
    expect(within(rows[0]).getByText('27.5')).toBeInTheDocument()
    expect(within(rows[1]).getByText('24.2')).toBeInTheDocument()
    expect(within(rows[2]).getByText('—')).toBeInTheDocument()
    expect(screen.queryByTestId('sync-precision')).toBeNull()
    expect(screen.queryByText(/^±/)).toBeNull()
  })

  it('shows which method answered each checkpoint', async () => {
    const job = makeJob({
      id: 31,
      report: makeReport({
        checkpoints: [
          { position_pct: 10, slice_start_sec: 60, slice_len_sec: 3, offset_ms: 120, correlation_quality: 0.92, technique: 'waveform' },
          { position_pct: 50, slice_start_sec: 300, slice_len_sec: 3, offset_ms: 121, correlation_quality: 0.8, technique: 'mfcc' },
          // A checkpoint whose stored answer names no method: a dash, not a guess.
          { position_pct: 90, slice_start_sec: 540, slice_len_sec: 3, offset_ms: 120, correlation_quality: 0.9 },
        ],
      }),
    })
    stubJob(job)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await openAdvanced()
    const rows = await screen.findAllByTestId(/^checkpoint-row-/)
    expect(within(rows[0].closest('table') as HTMLTableElement).getByText('Method')).toBeInTheDocument()
    expect(screen.getByTestId('checkpoint-method-0')).toHaveTextContent('Waveform')
    expect(screen.getByTestId('checkpoint-method-1')).toHaveTextContent('MFCC')
    expect(screen.getByTestId('checkpoint-method-2')).toHaveTextContent('—')
    // One method per checkpoint is not worth a disclosure.
    expect(screen.queryByTestId('checkpoint-attempts-toggle-0')).toBeNull()
  })

  it('expands a checkpoint to show both attempts and why the second method ran', async () => {
    const user = userEvent.setup()
    const job = makeJob({
      id: 32,
      report: makeReport({
        strategy: {
          preset: 'maximum_accuracy',
          techniques: [
            { id: 'waveform', enabled: true, when: 'always', min_confidence: 0.1, min_match_z: 5 },
            { id: 'mfcc', enabled: true, when: 'below_confidence', min_confidence: 0.15, min_match_z: 8 },
          ],
        },
        checkpoints: [
          {
            position_pct: 10,
            slice_start_sec: 60,
            slice_len_sec: 3,
            offset_ms: 120,
            correlation_quality: 0.8,
            technique: 'mfcc',
            attempts: [
              { technique: 'waveform', offset_ms: 118, quality: 0.05, match_z: 4.2, precision_ms: 0.125, accepted: false },
              { technique: 'mfcc', offset_ms: 120, quality: 0.8, match_z: 12, precision_ms: 10, accepted: true },
            ],
          },
        ],
      }),
    })
    stubJob(job)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await openAdvanced()
    const row = await screen.findByTestId('checkpoint-row-0')
    expect(within(row).getByTestId('checkpoint-method-0')).toHaveTextContent('MFCC')
    // Collapsed until asked: the row stays one line on the happy path.
    expect(screen.queryByTestId('checkpoint-attempts-0')).toBeNull()

    await user.click(screen.getByTestId('checkpoint-attempts-toggle-0'))

    const disclosure = await screen.findByTestId('checkpoint-attempts-0')
    const attempts = within(disclosure).getAllByTestId(/^checkpoint-attempt-0-/)
    expect(attempts).toHaveLength(2)
    expect(attempts[0]).toHaveTextContent('Waveform')
    expect(attempts[0]).toHaveTextContent('confidence 0.05')
    expect(attempts[0]).toHaveTextContent('rejected')
    expect(attempts[0]).toHaveTextContent('below the confidence gate (0.10)')
    expect(attempts[0]).toHaveTextContent('peak under the z gate (5.0σ)')
    expect(attempts[1]).toHaveTextContent('MFCC')
    expect(attempts[1]).toHaveTextContent('accepted')
  })

  it('labels the shipped strategy as Balanced and lists its steps in order', async () => {
    const job = makeJob({
      id: 33,
      report: makeReport({
        strategy: {
          preset: 'balanced',
          techniques: [
            { id: 'waveform', enabled: true, when: 'always', min_confidence: 0.1, min_match_z: 5 },
          ],
        },
      }),
    })
    stubJob(job)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await openAdvanced()
    const summary = await screen.findByTestId('sync-strategy-summary')
    expect(summary).toHaveTextContent('Balanced')
    expect(summary).toHaveTextContent('Waveform always')
    // Nothing to note on the shipped strategy.
    expect(screen.queryByTestId('sync-strategy-notes')).toBeNull()
  })

  it('labels an edited strategy as Custom', async () => {
    const job = makeJob({
      id: 34,
      report: makeReport({
        strategy: {
          preset: 'custom',
          techniques: [
            { id: 'waveform', enabled: true, when: 'always', min_confidence: 0.1, min_match_z: 5 },
            { id: 'mfcc', enabled: true, when: 'below_confidence', min_confidence: 0.15, min_match_z: 8 },
          ],
        },
      }),
    })
    stubJob(job)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await openAdvanced()
    const summary = await screen.findByTestId('sync-strategy-summary')
    const text = summary.textContent ?? ''
    expect(summary).toHaveTextContent('Custom')
    expect(summary).toHaveTextContent('when the previous step was unsure')
    expect(text.indexOf('Waveform')).toBeLessThan(text.indexOf('MFCC'))
  })

  it('renders the report notes inline', async () => {
    const job = makeJob({
      id: 35,
      report: makeReport({
        strategy: {
          preset: 'maximum_accuracy',
          techniques: [
            { id: 'waveform', enabled: true, when: 'always', min_confidence: 0.1, min_match_z: 5 },
            { id: 'mfcc', enabled: true, when: 'below_confidence', min_confidence: 0.15, min_match_z: 8 },
          ],
        },
        notes: ['mfcc is configured but this build has no engine for it'],
      }),
    })
    stubJob(job)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await openAdvanced()
    const notes = await screen.findByTestId('sync-strategy-notes')
    expect(notes).toHaveTextContent('mfcc is configured but this build has no engine for it')
    expect(within(notes).getAllByRole('listitem')).toHaveLength(1)
  })

  it('renders a 0.4.0 report without a method column or a strategy summary', async () => {
    // A stored 0.4.0 report has no strategy, no notes and no attempts, so the
    // table keeps its five columns and nothing new appears above it.
    const legacy: SyncReport = {
      verdict: 'ok',
      offsets_ms: [120, 118, 121],
      qualities: [0.92, 0.88, 0.9],
      max_drift_ms: 3,
      classification: 'stable',
      checkpoints: [
        { position_pct: 10, slice_start_sec: 60, slice_len_sec: 3, offset_ms: 120, correlation_quality: 0.92 },
        { position_pct: 50, slice_start_sec: 300, slice_len_sec: 3, offset_ms: 121, correlation_quality: 0.9 },
        { position_pct: 90, slice_start_sec: 540, slice_len_sec: 3, offset_ms: 120, correlation_quality: 0.91 },
      ],
      sync_method: 'correlation',
    }
    const job = makeJob({ id: 36, report: legacy })
    stubJob(job)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await openAdvanced()
    const rows = await screen.findAllByTestId(/^checkpoint-row-/)
    expect(rows).toHaveLength(3)
    const table = rows[0].closest('table') as HTMLTableElement
    expect(within(table).queryByText('Method')).toBeNull()
    expect(table.querySelectorAll('thead th')).toHaveLength(5)
    expect(screen.queryByTestId(/^checkpoint-method-/)).toBeNull()
    expect(screen.queryByTestId(/^checkpoint-attempt/)).toBeNull()
    expect(screen.queryByTestId('sync-strategy-summary')).toBeNull()
    expect(screen.queryByTestId('sync-strategy-notes')).toBeNull()
    expect(within(table).getByText('Match z')).toBeInTheDocument()
    expect(screen.getByTestId('sync-trend')).toBeInTheDocument()
    expect(screen.getByTestId('checkpoint-chart')).toBeInTheDocument()
    // Nothing of #84 existed when this row was written: no segmentation block,
    // no review sentence, and therefore no markers on the chart.
    expect(screen.queryByTestId('sync-piecewise')).toBeNull()
    expect(screen.queryByTestId('sync-review-reason')).toBeNull()
    expect(screen.queryByTestId(/^boundary-marker-/)).toBeNull()
  })

  it('describes the Studio as the manual experiment surface and points at both queues', async () => {
    // #200: the Studio is for experiments; the queues carry day-to-day work.
    stubJobList([makeJob({ id: 37, status: 'done' })])
    renderWithProviders(<SyncPage />, { route: '/sync' })

    const copy = await screen.findByText(/manual experiment surface/i)
    expect(copy).toHaveTextContent('Donor Queue')
    expect(copy).toHaveTextContent('Mux Queue')
    // #337: the header link moved into the `…` menu, so the copy names the
    // queue and the menu is the one place that opens it.
    expect(screen.queryByRole('link', { name: /Mux Queue/ })).toBeNull()
    expect(screen.getByRole('button', { name: 'More actions' })).toBeInTheDocument()
  })

  it('shows an automatic ready_for_review job as Ready to mux, never as running', async () => {
    // #200: the job waits in the Mux Queue, so the Studio may not dress it up
    // as work in flight; the badge says what it is ready for.
    const job = makeJob({ id: 38, status: 'ready_for_review', report: undefined, origin_queue_id: 9 })
    stubJobList([job])
    renderWithProviders(<SyncPage />, { route: '/sync' })

    const row = await screen.findByTestId('sync-job-row-38')
    expect(within(row).getByText('Ready to mux')).toBeInTheDocument()
    expect(within(row).queryByText('running')).toBeNull()
    expect(await screen.findByTestId('sync-status')).toHaveTextContent('Ready to mux')
    expect(screen.queryByRole('link', { name: /Mux Queue/ })).toBeNull()
  })

  it('shows a manual ready job as Ready to publish', async () => {
    // #341: a Studio job is never muxed by the worker, so a ready row does not
    // point at the Mux Queue — it waits for the operator's Publish.
    const job = makeJob({ id: 43, status: 'ready_for_review', report: undefined })
    stubJobList([job])
    renderWithProviders(<SyncPage />, { route: '/sync' })

    const row = await screen.findByTestId('sync-job-row-43')
    expect(within(row).getByText('Ready to publish')).toBeInTheDocument()
    expect(within(row).queryByText('Ready to mux')).toBeNull()
    expect(await screen.findByTestId('sync-status')).toHaveTextContent('Ready to publish')
  })

  it('publishes a manual ready job only after the target stem is typed', async () => {
    const user = userEvent.setup()
    const target = '/media/Movies/Shrek (2001).mkv'
    const ready = makeJob({
      id: 50,
      status: 'ready_for_review',
      report: undefined,
      target_video_path: target,
    })
    const recorded = { ...ready, publish_requested_at: '2026-12-08T09:00:00Z' }
    const completed = makeJob({
      id: 50,
      status: 'done',
      target_video_path: target,
      output_path: target,
    })
    let posted = false
    let detailReads = 0
    const posts: string[] = []
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.endsWith('/api/sync/jobs/50/publish') && isMethod(init, 'POST')) {
        posts.push(url)
        posted = true
        return jsonResponse({ id: 50, publish_requested: true }, 202)
      }
      if (url.endsWith('/api/sync/jobs/50')) {
        if (!posted) return jsonResponse(ready)
        detailReads += 1
        // The marker is durable: reads after the 202 still park the job, and
        // the poll carries it until the worker claims and finishes the mux.
        return jsonResponse(detailReads <= 2 ? recorded : completed)
      }
      if (isJobListRequest(url)) {
        return jsonResponse({ items: [posted ? completed : ready], total: 1 })
      }
      return jsonResponse({ error: 'unexpected' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    const status = await screen.findByTestId('sync-status')
    expect(within(status).getByText('Ready to publish')).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: 'Publish' }))
    const dialog = await screen.findByRole('dialog')
    // The dialog names the exact file it rewrites and the track it writes.
    expect(within(dialog).getByText(target)).toBeInTheDocument()
    expect(within(dialog).getByText('Polish · vault track #11')).toBeInTheDocument()

    const stemField = within(dialog).getByLabelText(/without its extension/i)
    const confirm = within(dialog).getByRole('button', { name: 'Publish' })
    expect(confirm).toBeDisabled()

    // A near miss is not a confirmation: the wrong stem keeps the button off.
    await user.type(stemField, 'Shrek (200')
    expect(confirm).toBeDisabled()

    await user.clear(stemField)
    await user.type(stemField, 'Shrek (2001)')
    expect(confirm).toBeEnabled()

    // Enter never confirms, even with the gate satisfied (P1's contract).
    confirm.focus()
    await user.keyboard('{Enter}')
    expect(posts).toEqual([])

    await user.click(confirm)
    await waitFor(() => expect(posts).toHaveLength(1))
    // The request is the durable marker, so the row says it is publishing
    // before the worker's claim; nothing claims a mux already happened.
    expect(await screen.findByText('Publishing…')).toBeInTheDocument()

    await waitFor(() => expect(within(status).getByText('done')).toBeInTheDocument(), {
      timeout: 5_000,
    })
    // History keeps the manual row's output path; the detail names it too.
    await openAdvanced()
    expect(await screen.findByTestId('sync-detail-output')).toHaveTextContent(target)
  }, 10_000)

  it('cancels the publish dialog on Escape and leaves the job ready', async () => {
    const user = userEvent.setup()
    const ready = makeJob({ id: 51, status: 'ready_for_review', report: undefined })
    const posts: string[] = []
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.endsWith('/api/sync/jobs/51/publish') && isMethod(init, 'POST')) {
        posts.push(url)
        return jsonResponse({ id: 51, publish_requested: true }, 202)
      }
      if (url.endsWith('/api/sync/jobs/51')) return jsonResponse(ready)
      if (isJobListRequest(url)) return jsonResponse({ items: [ready], total: 1 })
      return jsonResponse({ error: 'unexpected' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await user.click(await screen.findByRole('button', { name: 'Publish' }))
    await screen.findByRole('dialog')
    await user.keyboard('{Escape}')

    expect(screen.queryByRole('dialog')).toBeNull()
    // No request means the target file was never touched.
    expect(posts).toEqual([])
    expect(await screen.findByTestId('sync-status')).toHaveTextContent('Ready to publish')
    expect(screen.getByRole('button', { name: 'Publish' })).toBeEnabled()
  })

  it('shows a refused publish error and re-offers Publish on the ready job', async () => {
    const user = userEvent.setup()
    const ready = makeJob({
      id: 52,
      status: 'ready_for_review',
      report: undefined,
      target_video_path: '/media/Movies/Shrek (2001).mkv',
    })
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.endsWith('/api/sync/jobs/52/publish') && isMethod(init, 'POST')) {
        return jsonResponse({ error: 'only a manual ready job can be published' }, 409)
      }
      if (url.endsWith('/api/sync/jobs/52')) return jsonResponse(ready)
      if (isJobListRequest(url)) return jsonResponse({ items: [ready], total: 1 })
      return jsonResponse({ error: 'unexpected' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await user.click(await screen.findByRole('button', { name: 'Publish' }))
    const dialog = await screen.findByRole('dialog')
    await user.type(within(dialog).getByLabelText(/without its extension/i), 'Shrek (2001)')
    await user.click(within(dialog).getByRole('button', { name: 'Publish' }))

    const error = await screen.findByTestId('sync-publish-error')
    expect(error).toHaveTextContent('only a manual ready job can be published')
    // The job did not move: the operator can try again after fixing the cause.
    expect(await screen.findByTestId('sync-status')).toHaveTextContent('Ready to publish')
    expect(screen.getByRole('button', { name: 'Publish' })).toBeEnabled()
  })

  it('hides a recorded publish failure while the publish is in flight', async () => {
    // A retry after an aborted publish carries both markers: the last error
    // and the new request. The request wins, because the failure line would
    // claim the retry already failed while the worker is still muxing it.
    const retrying = makeJob({
      id: 56,
      status: 'ready_for_review',
      report: undefined,
      error_message: 'mkvmerge: the target is locked by another process',
      publish_requested_at: '2026-12-08T09:00:00Z',
    })
    stubJobList([retrying])
    renderWithProviders(<SyncPage />, { route: '/sync' })

    expect(await screen.findByText('Publishing…')).toBeInTheDocument()
    expect(screen.queryByTestId('sync-publish-failure')).toBeNull()
    expect(screen.queryByText(/Publish failed/)).toBeNull()
    // In flight means no second request: the action slot is the badge, not a
    // Publish button the operator could press again.
    expect(screen.queryByRole('button', { name: 'Publish' })).toBeNull()
  })

  it('shows why a worker-side publish failed and keeps Publish enabled', async () => {
    // AbortPublish returns a failed publish to `ready_for_review` with the
    // error recorded, so the retry is offered and the reason stays visible.
    const ready = makeJob({
      id: 55,
      status: 'ready_for_review',
      report: undefined,
      error_message: 'mkvmerge: the target is locked by another process',
    })
    stubJobList([ready])
    renderWithProviders(<SyncPage />, { route: '/sync' })

    const failure = await screen.findByTestId('sync-publish-failure')
    expect(failure).toHaveTextContent('Publish failed')
    expect(failure).toHaveTextContent('mkvmerge: the target is locked by another process')
    // The analyse-phase alert would claim the wrong thing about a ready job.
    expect(screen.queryByText(/Sync failed/)).toBeNull()
    expect(await screen.findByTestId('sync-status')).toHaveTextContent('Ready to publish')
    expect(screen.getByRole('button', { name: 'Publish' })).toBeEnabled()
  })

  it('explains why Publish is unavailable outside a manual ready job', async () => {
    const review = makeJob({ id: 53, status: 'needs_review', report: undefined })
    stubJobList([review])
    const { unmount } = renderWithProviders(<SyncPage />, { route: '/sync' })

    expect(await screen.findByTestId('sync-publish-unavailable')).toHaveTextContent(
      'open the bench',
    )
    expect(screen.queryByRole('button', { name: 'Publish' })).toBeNull()
    unmount()

    const done = makeJob({ id: 54, status: 'done' })
    stubJobList([done])
    renderWithProviders(<SyncPage />, { route: '/sync' })

    expect(await screen.findByTestId('sync-publish-unavailable')).toHaveTextContent('History')
    expect(screen.queryByRole('button', { name: 'Publish' })).toBeNull()
    expect(await screen.findByTestId('sync-detail-history')).toHaveAttribute(
      'href',
      '/history?source=manual',
    )
  })

  it('shows a needs_review job as Needs a hand, never as failed', async () => {
    // #253: the job did not fail; the engine wants the operator's ear in the
    // Mux Queue, so the Studio names the review pause.
    const job = makeJob({ id: 40, status: 'needs_review', report: undefined })
    stubJobList([job])
    renderWithProviders(<SyncPage />, { route: '/sync' })

    const row = await screen.findByTestId('sync-job-row-40')
    expect(within(row).getByText('Needs a hand')).toBeInTheDocument()
    expect(within(row).queryByText('failed')).toBeNull()
    expect(await screen.findByTestId('sync-status')).toHaveTextContent('Needs a hand')
  })

  it('opens the job named by ?job in the existing list and detail', async () => {
    // #253 P4: a bench marker deep-links to /sync?job=<id>; the Studio selects
    // that job in the list it already has rather than adding a second view.
    const newest = makeJob({ id: 41, status: 'done' })
    const linked = makeJob({ id: 42, status: 'needs_review', report: undefined })
    stubJobList([newest, linked])
    renderWithProviders(<SyncPage />, { route: '/sync?job=42' })

    const row = await screen.findByTestId('sync-job-row-42')
    expect(row).toHaveAttribute('aria-current', 'true')
    expect(screen.getByTestId('sync-job-row-41')).not.toHaveAttribute('aria-current')
    expect(await screen.findByTestId('sync-status')).toHaveTextContent('Needs a hand')
  })

  it('keeps the checkpoint chart, the report and both actions on the Studio', async () => {
    // The copy change removes nothing: a failed job still offers Re-run, the
    // report still draws its chart and checkpoints, and Execute stays.
    const failed = makeJob({ id: 39, status: 'failed', error_message: 'no anchor' })
    stubJobList([failed])
    renderWithProviders(<SyncPage />, { route: '/sync' })

    expect(await screen.findByTestId('sync-execute')).toBeInTheDocument()
    expect(await screen.findByRole('button', { name: 'Re-run' })).toBeInTheDocument()
    expect(screen.getByTestId('checkpoint-chart')).toBeInTheDocument()
    expect(screen.getByTestId('verdict-badge')).toBeInTheDocument()
    await openAdvanced()
    expect(screen.getAllByTestId(/^checkpoint-row-/)).toHaveLength(5)
  })
})

describe('Sync Studio frame (#337)', () => {
  it('shows the active count, Refresh as the primary action and Open Mux Queue in the menu', async () => {
    const user = userEvent.setup()
    stubJobList([makeJob({ id: 60 })])
    renderWithProviders(<SyncPage />, { route: '/sync' })

    const heading = await screen.findByRole('heading', { name: 'Sync Studio' })
    const status = await screen.findByText('1 active')
    expect(status).toHaveAttribute('data-tone', 'accent')
    // The count belongs to the title cluster, not the right-hand actions.
    expect(heading.parentElement).toContainElement(status)

    const refresh = screen.getByRole('button', { name: 'Refresh' })
    expect(screen.getAllByRole('button', { name: 'Refresh' })).toHaveLength(1)
    expect(refresh.parentElement).not.toContainElement(status)

    // The queue is reachable only through the `…` menu: one item, no link.
    expect(screen.queryByRole('link', { name: /Mux Queue/ })).toBeNull()
    await user.click(screen.getByRole('button', { name: 'More actions' }))
    const menu = await screen.findByRole('menu', { name: 'More actions' })
    const items = within(menu).getAllByRole('menuitem')
    expect(items).toHaveLength(1)
    expect(items[0]).toHaveTextContent('Open Mux Queue')
    expect(within(menu).queryByRole('menuitem', { name: 'Refresh' })).toBeNull()
  })

  it('renders a neutral job count when there are no jobs', async () => {
    stubJobList([])
    renderWithProviders(<SyncPage />, { route: '/sync' })

    expect(await screen.findByText('0 active')).toHaveAttribute('data-tone', 'neutral')
  })

  it('never claims an active count without a list, and keeps the read error in view', async () => {
    const user = userEvent.setup()
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => jsonResponse({ error: 'the database is busy' }, 500)),
    )
    renderWithProviders(<SyncPage />, { route: '/sync' })

    // No list, no number: "0 active" before a read would be a claim.
    await screen.findByText(/Could not load sync jobs: the database is busy/)
    expect(screen.queryByText(/^\d+ active$/)).toBeNull()
    // The alert belongs to the page, so Settings shows it as well.
    await user.click(screen.getByRole('tab', { name: 'Settings' }))
    expect(screen.getByText('Session settings')).toBeInTheDocument()
    expect(screen.getByText(/Could not load sync jobs/)).toBeInTheDocument()
  })

  it('navigates to the Mux Queue from the one menu item', async () => {
    const user = userEvent.setup()
    stubJobList([makeJob({ id: 61 })])
    function Probe() {
      const location = useLocation()
      return (
        <>
          <SyncPage />
          <span data-testid="location">{location.pathname}</span>
        </>
      )
    }
    renderWithProviders(<Probe />, { route: '/sync' })

    await screen.findByTestId('sync-job-row-61')
    await user.click(screen.getByRole('button', { name: 'More actions' }))
    await user.click(await screen.findByRole('menuitem', { name: 'Open Mux Queue' }))
    expect(screen.getByTestId('location')).toHaveTextContent('/mux')
  })
})

describe('slim Studio (#339)', () => {
  it('badges the true active count and lists five rows with a remainder', async () => {
    const jobs = Array.from({ length: 5 }, (_, index) =>
      makeJob({ id: 100 + index, status: 'queued', report: undefined }),
    )
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input)
        if (isJobListRequest(url)) return jsonResponse({ items: jobs, total: 8 })
        const detail = jobs.find((job) => url.endsWith(`/api/sync/jobs/${job.id}`))
        if (detail) return jsonResponse(detail)
        return jsonResponse({ error: 'unexpected' }, 404)
      }),
    )
    renderWithProviders(<SyncPage />, { route: '/sync' })

    expect(await screen.findByText('8 active')).toBeInTheDocument()
    const list = await screen.findByTestId('sync-job-list')
    expect(within(list).getAllByTestId(/^sync-job-row-/)).toHaveLength(5)
    const more = await screen.findByTestId('sync-more-active')
    expect(more).toHaveTextContent('3 more active')
    expect(within(more).getByRole('link', { name: 'History' })).toHaveAttribute(
      'href',
      '/history?source=manual',
    )
  })

  it('links the remainder to the unfiltered mux tab when an automatic job is listed', async () => {
    const jobs = Array.from({ length: 5 }, (_, index) =>
      makeJob({ id: 120 + index, status: 'queued', report: undefined, origin_queue_id: 9 }),
    )
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input)
        if (isJobListRequest(url)) return jsonResponse({ items: jobs, total: 8 })
        const detail = jobs.find((job) => url.endsWith(`/api/sync/jobs/${job.id}`))
        if (detail) return jsonResponse(detail)
        return jsonResponse({ error: 'unexpected' }, 404)
      }),
    )
    renderWithProviders(<SyncPage />, { route: '/sync' })

    // The manual source filter would hide the automatic job (#339).
    const more = await screen.findByTestId('sync-more-active')
    expect(within(more).getByRole('link', { name: 'History' })).toHaveAttribute(
      'href',
      '/history?tab=muxes',
    )
  })

  it('reads compact by default and reveals the report behind Advanced', async () => {
    const user = userEvent.setup()
    stubJob(makeJob({ id: 110 }))
    renderWithProviders(<SyncPage />, { route: '/sync' })

    // The headline is there without opening anything…
    expect(await screen.findByTestId('verdict-badge')).toBeInTheDocument()
    expect(screen.getByTestId('checkpoint-chart')).toBeInTheDocument()
    // …while the report's own record is not mounted yet.
    expect(screen.queryByTestId(/^checkpoint-row-/)).toBeNull()
    expect(screen.queryByText('classification: stable')).toBeNull()

    await user.click(screen.getByTestId('sync-advanced-toggle'))
    expect(await screen.findByText('classification: stable')).toBeInTheDocument()
    expect(screen.getAllByTestId(/^checkpoint-row-/)).toHaveLength(5)

    await user.click(screen.getByTestId('sync-advanced-toggle'))
    await waitFor(() => expect(screen.queryByTestId(/^checkpoint-row-/)).toBeNull())
  })

  it('starts a queued Studio job in Manual mode without the Mux Queue', async () => {
    const user = userEvent.setup()
    const queued = makeJob({ id: 111, status: 'queued', report: undefined })
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.endsWith('/api/sync/jobs/111/mux') && isMethod(init, 'POST')) {
        return jsonResponse({ id: 111, requested: true })
      }
      if (url.endsWith('/api/sync/jobs/111')) return jsonResponse(queued)
      if (isJobListRequest(url)) return jsonResponse({ items: [queued], total: 1 })
      return jsonResponse({ error: 'unexpected' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    const row = await screen.findByTestId('sync-job-row-111')
    await user.click(within(row).getByRole('button', { name: 'Start' }))

    await waitFor(() => {
      const post = fetchMock.mock.calls.find(
        ([input, init]) =>
          String(input).endsWith('/api/sync/jobs/111/mux') && isMethod(init, 'POST'),
      )
      expect(post).toBeTruthy()
    })
    // The click is remembered until the server's `requested` flag arrives.
    expect(await within(row).findByText('Requested')).toBeInTheDocument()
    // Nothing about a queued start goes through the queue's `/mux` from elsewhere.
    expect(fetchMock.mock.calls.some(([url]) => String(url).includes('/api/sync/queue'))).toBe(
      false,
    )
  })

  it('opens the bench in P4’s drawer from a needs_review row', async () => {
    const user = userEvent.setup()
    const job = makeJob({ id: 40, status: 'needs_review', report: undefined })
    const queueItem = {
      id: 40,
      state: 'needs_review',
      media_title: 'Shrek',
      media_year: 2001,
      media_type: 'movie',
      target_filename: 'Shrek (2001).mkv',
      target_path: '/media/Shrek (2001).mkv',
      language: 'pl',
      language_name: 'Polish',
      calculated_offset_ms: 120,
      verdict: 'unreliable',
      precision_ms: 0.125,
      state_reason: 'the engine is not confident',
      can_start: false,
      can_dismiss: false,
      can_hint: true,
      can_cancel: true,
      anchor_film_time_ms: 900000,
      hint_count: 0,
      requested: false,
    }
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input)
        if (url.endsWith('/api/sync/queue')) return jsonResponse({ items: [queueItem] })
        if (url.includes('/api/sync/jobs/40/preview')) {
          return jsonResponse({ state: 'generating' }, 202)
        }
        if (url.endsWith('/api/sync/jobs/40/hints')) return jsonResponse({ items: [] })
        if (url.endsWith('/api/sync/jobs/40')) return jsonResponse(job)
        if (isJobListRequest(url)) return jsonResponse({ items: [job], total: 1 })
        return jsonResponse({ error: 'unexpected' }, 404)
      }),
    )
    renderWithProviders(<SyncPage />, { route: '/sync' })

    const row = await screen.findByTestId('sync-job-row-40')
    await user.click(within(row).getByRole('button', { name: 'Open bench' }))

    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText('Shrek (2001) · job #40')).toBeInTheDocument()
    expect(await within(dialog).findByTestId('sync-bench-40')).toBeInTheDocument()
  })

  it('surfaces a failed bench read and retries it when the row is pressed again', async () => {
    const user = userEvent.setup()
    const job = makeJob({ id: 46, status: 'needs_review', report: undefined })
    const queueItem = {
      id: 46,
      state: 'needs_review',
      media_title: 'Shrek',
      media_year: 2001,
      media_type: 'movie',
      target_filename: 'Shrek (2001).mkv',
      target_path: '/media/Shrek (2001).mkv',
      language: 'pl',
      language_name: 'Polish',
      calculated_offset_ms: 120,
      verdict: 'unreliable',
      precision_ms: 0.125,
      state_reason: 'the engine is not confident',
      can_start: false,
      can_dismiss: false,
      can_hint: true,
      can_cancel: true,
      anchor_film_time_ms: 900000,
      hint_count: 0,
      requested: false,
    }
    let queueReads = 0
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input)
        if (url.endsWith('/api/sync/queue')) {
          queueReads += 1
          if (queueReads === 1) return jsonResponse({ error: 'queue unavailable' }, 500)
          return jsonResponse({ items: [queueItem] })
        }
        if (url.endsWith('/api/sync/jobs/46/preview')) {
          return jsonResponse({ state: 'generating' }, 202)
        }
        if (url.endsWith('/api/sync/jobs/46/hints')) return jsonResponse({ items: [] })
        if (url.endsWith('/api/sync/jobs/46')) return jsonResponse(job)
        if (isJobListRequest(url)) return jsonResponse({ items: [job], total: 1 })
        return jsonResponse({ error: 'unexpected' }, 404)
      }),
    )
    renderWithProviders(<SyncPage />, { route: '/sync' })

    const row = await screen.findByTestId('sync-job-row-46')
    await user.click(within(row).getByRole('button', { name: 'Open bench' }))
    // The failure is not silent: it names the read, not just the drawer.
    expect(await screen.findByTestId('sync-bench-error')).toHaveTextContent('queue unavailable')
    expect(screen.queryByRole('dialog')).toBeNull()

    // The same row's bench press is the retry, not another inert click.
    await user.click(within(row).getByRole('button', { name: 'Open bench' }))
    const dialog = await screen.findByRole('dialog')
    expect(await within(dialog).findByTestId('sync-bench-46')).toBeInTheDocument()
  })

  it('links an automatic-origin job to the mux tab, not the manual filter', async () => {
    const finished = makeJob({ id: 45, status: 'done', origin_queue_id: 12 })
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input)
        if (url.endsWith('/api/sync/jobs/45')) return jsonResponse(finished)
        if (isJobListRequest(url)) return jsonResponse({ items: [], total: 0 })
        return jsonResponse({ error: 'unexpected' }, 404)
      }),
    )
    renderWithProviders(<SyncPage />, { route: '/sync?job=45' })

    // A queue-origin job is automatic: `?source=manual` would hide it.
    expect(await screen.findByTestId('sync-detail-history')).toHaveAttribute(
      'href',
      '/history?tab=muxes',
    )
  })

  it('opens a finished job from ?job= and links it to History', async () => {
    const finished = makeJob({ id: 42, status: 'done' })
    const active = makeJob({ id: 43, status: 'held', report: undefined, held_reason: 'missing_target' })
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input)
        if (url.endsWith('/api/sync/jobs/42')) return jsonResponse(finished)
        if (isJobListRequest(url)) return jsonResponse({ items: [active], total: 1 })
        return jsonResponse({ error: 'unexpected' }, 404)
      }),
    )
    renderWithProviders(<SyncPage />, { route: '/sync?job=42' })

    expect(await screen.findByTestId('sync-status')).toHaveTextContent('done')
    const history = await screen.findByTestId('sync-detail-history')
    expect(history).toHaveAttribute('href', '/history?source=manual')
    // The finished job is not in the active list; it is only the detail.
    expect(screen.queryByTestId('sync-job-row-42')).toBeNull()
  })
})

/** The two runs of the film a re-cut dub needs (`analyze.Segment`). */
const PIECEWISE_SEGMENTS = [
  { start_sec: 0, end_sec: 1800, offset_ms: 0, confidence: 0.91, points: 40 },
  { start_sec: 1800, end_sec: 3600, offset_ms: 2500, confidence: 0.88, points: 41 },
]

/** Where the two runs meet (`analyze.Boundary`), with its own uncertainty. */
const PIECEWISE_BOUNDARIES = [{ at_sec: 1800, uncertainty_sec: 22.5, step_ms: 2500 }]

/**
 * A dense plan's checkpoints: `position_pct` is the slice centre as a percent
 * of the film, so a 3600 s film reports 5% -> centre 180 s. The chart recovers
 * the duration from exactly this relation, which is why the fixture is exact.
 */
function denseCheckpoints(secondHalfOffsetMs = 2500) {
  return Array.from({ length: 10 }, (_, index) => {
    const pct = 5 + index * 10
    const centre = (pct / 100) * 3600
    return {
      position_pct: pct,
      slice_start_sec: centre - 30,
      slice_len_sec: 60,
      offset_ms: index < 5 ? 0 : secondHalfOffsetMs,
      correlation_quality: 0.9,
    }
  })
}

describe('piecewise report (#84)', () => {
  it('renders the segment table, the joins and the chart markers for a cut', async () => {
    const job = makeJob({
      id: 40,
      // The audio is already aligned, so the mux offset is 0 — the documented
      // signature of a piecewise job, with the note saying what happened.
      calculated_offset_ms: 0,
      report: makeReport({
        verdict: 'ok',
        classification: 'piecewise',
        offsets_ms: PIECEWISE_SEGMENTS.map((segment) => segment.offset_ms),
        qualities: PIECEWISE_SEGMENTS.map((segment) => segment.confidence),
        max_drift_ms: 12,
        checkpoints: denseCheckpoints(),
        piecewise: {
          segments: PIECEWISE_SEGMENTS,
          boundaries: PIECEWISE_BOUNDARIES,
          dominant_offset_ms: 0,
          step_sec: 45,
        },
        application: {
          mode: 'piecewise',
          note: 're-encoded (piecewise, 2 segments)',
          segment_count: 2,
          segments: PIECEWISE_SEGMENTS,
        },
      }),
    })
    stubJob(job)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await openAdvanced()
    const section = await screen.findByTestId('sync-piecewise')
    expect(within(section).getByText('Start')).toBeInTheDocument()
    expect(within(section).getByText('End')).toBeInTheDocument()
    expect(within(section).getByText('Offset')).toBeInTheDocument()
    expect(within(section).getByText('Confidence')).toBeInTheDocument()
    expect(within(section).getByText('Points')).toBeInTheDocument()
    expect(screen.getByTestId('piecewise-count')).toHaveTextContent('2 segments')

    const rows = within(section).getAllByTestId(/^piecewise-row-/)
    expect(rows).toHaveLength(2)
    expect(within(rows[0]).getByText('0.0 s')).toBeInTheDocument()
    expect(within(rows[0]).getByText('1800.0 s')).toBeInTheDocument()
    expect(within(rows[0]).getByText('0 ms')).toBeInTheDocument()
    expect(within(rows[0]).getByText('0.91')).toBeInTheDocument()
    expect(within(rows[0]).getByText('40')).toBeInTheDocument()
    expect(within(rows[1]).getByText('2500 ms')).toBeInTheDocument()
    expect(within(rows[1]).getByText('41')).toBeInTheDocument()

    const joins = screen.getByTestId('sync-piecewise-boundaries')
    const join = within(joins).getByTestId('piecewise-boundary-0')
    expect(join).toHaveTextContent('1800.0 s ± 22.5 s')
    expect(join).toHaveTextContent('+2500 ms')

    // The job line says what was done to the dub copy, in the inspector.
    const application = await screen.findByTestId('sync-application')
    expect(application).toHaveTextContent('re-encoded (piecewise, 2 segments)')

    // One dashed marker at the accepted join: 1800 s of a 3600 s film is 50%,
    // which is the chart's own x scale (LEFT 56 + half of the 564 plot width).
    const markers = await screen.findAllByTestId(/^boundary-marker-/)
    expect(markers).toHaveLength(1)
    expect(markers[0]).toHaveAttribute('data-at-sec', '1800')
    expect(Number(markers[0].getAttribute('x1'))).toBeCloseTo(56 + 564 / 2, 5)
    expect(Number(markers[0].getAttribute('x2'))).toBeCloseTo(56 + 564 / 2, 5)
    expect(markers[0].getAttribute('stroke-dasharray')).not.toBeNull()
    // No review badge: the plan was accepted.
    expect(screen.queryByTestId('sync-review-reason')).toBeNull()
  })

  it('shows the review reason and no segment table when the plan was rejected', async () => {
    // Two segments and a boundary are present, so only the rejection can be
    // what withholds the table: the worker applied the dominant offset instead.
    const job = makeJob({
      id: 41,
      report: makeReport({
        verdict: 'drifting',
        classification: 'drifting',
        max_drift_ms: 2500,
        checkpoints: denseCheckpoints(),
        piecewise: {
          segments: PIECEWISE_SEGMENTS,
          boundaries: PIECEWISE_BOUNDARIES,
          dominant_offset_ms: 0,
          step_sec: 45,
          rejected_reason: 'boundary at 1800.0 s is not confident enough',
        },
        review_reason:
          'cut not confident — applied the dominant offset (boundary at 1800.0 s is not confident enough)',
      }),
    })
    stubJob(job)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    const review = await screen.findByTestId('sync-review-reason')
    expect(review).toHaveTextContent(/cut not confident/)
    expect(review).toHaveTextContent(/dominant offset/)

    expect(screen.queryByTestId('sync-piecewise')).toBeNull()
    expect(screen.queryByTestId('piecewise-count')).toBeNull()
    expect(screen.queryByTestId(/^piecewise-row-/)).toBeNull()
    expect(screen.queryByTestId('sync-piecewise-boundaries')).toBeNull()
    // A rejected plan's boundaries are not evidence: no marker is drawn.
    expect(screen.queryByTestId(/^boundary-marker-/)).toBeNull()
  })

  it('renders a segment table for a clean one-offset plan only when there is a cut', async () => {
    // Accepted with a single segment is the ordinary constant-offset job: the
    // dense plan ran and found nothing to re-cut, so there is nothing to list.
    const job = makeJob({
      id: 42,
      report: makeReport({
        piecewise: {
          segments: [{ start_sec: 0, end_sec: 3600, offset_ms: 120, confidence: 0.9, points: 80 }],
          boundaries: [],
          dominant_offset_ms: 120,
          step_sec: 45,
        },
      }),
    })
    stubJob(job)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    expect(await screen.findByTestId('verdict-badge')).toBeInTheDocument()
    expect(screen.queryByTestId('sync-piecewise')).toBeNull()
    expect(screen.queryByTestId(/^boundary-marker-/)).toBeNull()
  })

  it('shows an accepted plan as analysis-only when the worker recorded no render', async () => {
    // An accepted two-segment plan is not proof of a cut: the worker renders it
    // only when the verdict is muxable (`piecewiseRender`), so a job the gate
    // refused carries the segments and no application block at all. The table is
    // still worth showing — it is what the analysis found — but nothing may
    // claim a render that never ran.
    const job = makeJob({
      id: 43,
      status: 'failed',
      error_message: 'syncworker: sync report is not muxable: verdict "unreliable" (matches too weak)',
      report: makeReport({
        verdict: 'unreliable',
        classification: 'unreliable',
        max_drift_ms: 2500,
        checkpoints: denseCheckpoints(),
        piecewise: {
          segments: PIECEWISE_SEGMENTS,
          boundaries: PIECEWISE_BOUNDARIES,
          dominant_offset_ms: 0,
          step_sec: 45,
        },
        review_reason: 'cut not confident — applied the dominant offset',
      }),
    })
    stubJob(job)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await openAdvanced()
    const section = await screen.findByTestId('sync-piecewise')
    const rows = within(section).getAllByTestId(/^piecewise-row-/)
    expect(rows).toHaveLength(2)
    expect(rows[1]).toHaveTextContent('2500 ms')

    const analysisOnly = within(section).getByTestId('piecewise-analysis-only')
    expect(analysisOnly).toHaveTextContent('2 segments')
    expect(analysisOnly).toHaveTextContent('cut not confident — applied the dominant offset')

    // No render was recorded, so neither the copy nor the chart may say one was.
    expect(screen.queryByTestId('piecewise-count')).toBeNull()
    expect(screen.queryByText(/rejoined in one pass/)).toBeNull()
    expect(screen.queryByTestId('sync-piecewise-boundaries')).toBeNull()
    expect(screen.queryByTestId(/^boundary-marker-/)).toBeNull()
  })

  it('treats an out_of_range verdict with an accepted plan as analysis-only', async () => {
    // `out_of_range` is refused before any transcode, exactly like `unreliable`:
    // the plan is accepted and multi-segment, yet the dub copy was never cut.
    const job = makeJob({
      id: 44,
      status: 'failed',
      error_message:
        'syncworker: sync report is not muxable: verdict "out_of_range" (max drift 2500 ms)',
      report: makeReport({
        verdict: 'out_of_range',
        classification: 'out_of_range',
        max_drift_ms: 2500,
        checkpoints: denseCheckpoints(),
        piecewise: {
          segments: PIECEWISE_SEGMENTS,
          boundaries: PIECEWISE_BOUNDARIES,
          dominant_offset_ms: 0,
          step_sec: 45,
        },
        review_reason: 'cut not confident — applied the dominant offset',
      }),
    })
    stubJob(job)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    expect(await screen.findByTestId('verdict-badge')).toHaveTextContent('out of range')

    await openAdvanced()
    const section = await screen.findByTestId('sync-piecewise')
    expect(within(section).getAllByTestId(/^piecewise-row-/)).toHaveLength(2)
    expect(within(section).getByTestId('piecewise-analysis-only')).toHaveTextContent(
      'not rendered piecewise',
    )
    expect(screen.queryByTestId('piecewise-count')).toBeNull()
    expect(screen.queryByText(/rejoined in one pass/)).toBeNull()
    expect(screen.queryByTestId('sync-piecewise-boundaries')).toBeNull()
    expect(screen.queryByTestId(/^boundary-marker-/)).toBeNull()
  })

  it('keeps the rejoin copy and the join marker when the worker recorded the render', async () => {
    // The gate is the server's own record, not the plan: with
    // `application.mode === 'piecewise'` the worker did cut and rejoin the copy,
    // so the sentence and the marker are exactly what happened.
    const job = makeJob({
      id: 45,
      calculated_offset_ms: 0,
      report: makeReport({
        verdict: 'ok',
        classification: 'piecewise',
        checkpoints: denseCheckpoints(),
        piecewise: {
          segments: PIECEWISE_SEGMENTS,
          boundaries: PIECEWISE_BOUNDARIES,
          dominant_offset_ms: 0,
          step_sec: 45,
        },
        application: {
          mode: 'piecewise',
          note: 're-encoded (piecewise, 2 segments)',
          segment_count: 2,
          segments: PIECEWISE_SEGMENTS,
        },
      }),
    })
    stubJob(job)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await openAdvanced()
    expect(await screen.findByTestId('piecewise-count')).toHaveTextContent(
      'The dub was cut into 2 segments and rejoined in one pass',
    )
    expect(screen.queryByTestId('piecewise-analysis-only')).toBeNull()
    expect(screen.getByTestId('sync-piecewise-boundaries')).toBeInTheDocument()
    expect(await screen.findAllByTestId(/^boundary-marker-/)).toHaveLength(1)
  })

  it('says how much of the film the dub leaves silent (#129)', async () => {
    // A 20-minute dub under a 22-minute film is a real finding, not a clean
    // success: the render padded the tail, and the report says by how much.
    const job = makeJob({
      id: 46,
      calculated_offset_ms: 0,
      report: makeReport({
        verdict: 'ok',
        classification: 'piecewise',
        checkpoints: denseCheckpoints(),
        piecewise: {
          segments: PIECEWISE_SEGMENTS,
          boundaries: PIECEWISE_BOUNDARIES,
          dominant_offset_ms: 0,
          step_sec: 45,
        },
        application: {
          mode: 'piecewise',
          note: 're-encoded (piecewise, 2 segments)',
          segment_count: 2,
          segments: PIECEWISE_SEGMENTS,
          tail_silence_ms: 12000,
        },
      }),
    })
    stubJob(job)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await openAdvanced()
    const tail = await screen.findByTestId('piecewise-tail-silence')
    expect(tail).toHaveTextContent(
      'The dub ends 12 s before the film, so the last 12 s of the film has no dub audio.',
    )
    // The sentence follows the count, which still describes the render.
    const count = screen.getByTestId('piecewise-count')
    expect(count.compareDocumentPosition(tail) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  })

  it('names a fractional tail to one decimal (#129)', async () => {
    // 12500 ms is not a whole number of seconds, so the sentence says 12.5
    // rather than rounding to a figure the operator cannot reconcile.
    const job = makeJob({
      id: 49,
      calculated_offset_ms: 0,
      report: makeReport({
        verdict: 'ok',
        classification: 'piecewise',
        checkpoints: denseCheckpoints(),
        piecewise: {
          segments: PIECEWISE_SEGMENTS,
          boundaries: PIECEWISE_BOUNDARIES,
          dominant_offset_ms: 0,
          step_sec: 45,
        },
        application: {
          mode: 'piecewise',
          note: 're-encoded (piecewise, 2 segments)',
          segment_count: 2,
          segments: PIECEWISE_SEGMENTS,
          tail_silence_ms: 12500,
        },
      }),
    })
    stubJob(job)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await openAdvanced()
    expect(await screen.findByTestId('piecewise-tail-silence')).toHaveTextContent(
      'The dub ends 12.5 s before the film, so the last 12.5 s of the film has no dub audio.',
    )
  })

  it('says nothing about a tail under a second (#129)', async () => {
    // 500 ms is padding noise, not a finding: the worker would not record it,
    // and a report that carried it anyway must not turn it into a sentence.
    const job = makeJob({
      id: 47,
      calculated_offset_ms: 0,
      report: makeReport({
        verdict: 'ok',
        classification: 'piecewise',
        checkpoints: denseCheckpoints(),
        piecewise: {
          segments: PIECEWISE_SEGMENTS,
          boundaries: PIECEWISE_BOUNDARIES,
          dominant_offset_ms: 0,
          step_sec: 45,
        },
        application: {
          mode: 'piecewise',
          note: 're-encoded (piecewise, 2 segments)',
          segment_count: 2,
          segments: PIECEWISE_SEGMENTS,
          tail_silence_ms: 500,
        },
      }),
    })
    stubJob(job)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await openAdvanced()
    expect(await screen.findByTestId('piecewise-count')).toBeInTheDocument()
    expect(screen.queryByTestId('piecewise-tail-silence')).toBeNull()
  })

  it('says nothing about a tail when the worker recorded no application (#129)', async () => {
    // No application block means no render was recorded, so there is no tail
    // to claim — the same gate that withholds the rejoin sentence.
    const job = makeJob({
      id: 48,
      report: makeReport({
        verdict: 'ok',
        classification: 'piecewise',
        checkpoints: denseCheckpoints(),
        piecewise: {
          segments: PIECEWISE_SEGMENTS,
          boundaries: PIECEWISE_BOUNDARIES,
          dominant_offset_ms: 0,
          step_sec: 45,
        },
      }),
    })
    stubJob(job)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await openAdvanced()
    expect(await screen.findByTestId('piecewise-analysis-only')).toBeInTheDocument()
    expect(screen.queryByTestId('piecewise-tail-silence')).toBeNull()
  })
})

/** A held job (#48): approved, waiting for its target, no report yet. */
function heldJob(overrides: Partial<SyncJob> = {}): SyncJob {
  // The report is cleared: a waiting job has not been analysed, and the detail
  // must not imply the worker is mid-flight.
  return makeJob({
    id: 50,
    status: 'held',
    report: undefined,
    calculated_offset_ms: 0,
    held_reason: 'waiting_for_tags',
    force_ignore_tag_filter: false,
    origin_queue_id: 7,
    ...overrides,
  })
}

/**
 * Serves the active list and any detail for a job this stub knows. The list
 * branch answers the active read (`?active=1&limit=5`); there is no status
 * filter read any more, the page has no Held tab.
 */
function stubJobList(jobs: SyncJob[]) {
  const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
    const url = String(input)
    const detail = jobs.find((job) => url.endsWith(`/api/sync/jobs/${job.id}`))
    if (detail) return jsonResponse(detail)
    if (isJobListRequest(url)) return jsonResponse({ items: jobs, total: jobs.length })
    return jsonResponse({ error: 'unexpected' }, 404)
  })
  vi.stubGlobal('fetch', fetchMock)
  return fetchMock
}

describe('held jobs (#48)', () => {
  it('reads as waiting with its reason, never as failed or ready', async () => {
    stubJobList([heldJob()])
    renderWithProviders(<SyncPage />, { route: '/sync' })

    const row = await screen.findByTestId('sync-job-row-50')
    expect(within(row).getByText('waiting')).toBeInTheDocument()
    expect(within(row).queryByText('failed')).toBeNull()
    expect(within(row).queryByText('done')).toBeNull()
    expect(within(row).queryByText('ready')).toBeNull()
    expect(within(row).getByTestId('sync-job-held-50')).toHaveTextContent(
      /once the target carries the required filename tags/,
    )

    // The detail repeats the hold instead of claiming an analysis is running.
    const detail = await screen.findByTestId('sync-detail-held')
    expect(detail).toHaveTextContent(/waiting for tags/i)
    expect(screen.getByTestId('sync-status')).toHaveTextContent('waiting')
    expect(screen.queryByText(/Waiting for the analysis worker/)).toBeNull()
  })

  it('names a missing target as what the job waits for', async () => {
    stubJobList([heldJob({ id: 51, held_reason: 'missing_target' })])
    renderWithProviders(<SyncPage />, { route: '/sync' })

    const row = await screen.findByTestId('sync-job-row-51')
    const reason = within(row).getByTestId('sync-job-held-51')
    expect(reason).toHaveTextContent(/target file/i)
    expect(reason).not.toHaveTextContent(/tags/i)
  })

  it('states a cancel with no recorded reason without claiming when it happened', async () => {
    const job = makeJob({ id: 52, status: 'cancelled', report: undefined })
    stubJobList([job])
    renderWithProviders(<SyncPage />, { route: '/sync' })

    const row = await screen.findByTestId('sync-job-row-52')
    const copy = within(row).getByTestId('sync-job-cancelled-52')
    expect(copy).toHaveTextContent(/^Cancelled\.$/)
    expect(copy).not.toHaveTextContent(/before the job started/i)
  })

  it('keeps a waiting job in the active list and offers no Held tab', async () => {
    const fetchMock = stubJobList([heldJob({ id: 61 })])
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await screen.findByTestId('sync-job-row-61')
    // The filter tabs are gone: a held job is active, with its reason inline.
    expect(screen.queryByRole('tab', { name: /waiting|held/i })).toBeNull()
    expect(screen.getByRole('tab', { name: 'Jobs' })).toBeInTheDocument()
    expect(fetchMock.mock.calls.some(([url]) => String(url).includes('active=1'))).toBe(true)
    expect(fetchMock.mock.calls.some(([url]) => String(url).includes('status=held'))).toBe(false)
  })

  it('marks a job that skipped the tag gate as forced', async () => {
    const forced = makeJob({
      id: 70,
      status: 'queued',
      report: undefined,
      force_ignore_tag_filter: true,
      origin_queue_id: 9,
    })
    stubJobList([forced])
    renderWithProviders(<SyncPage />, { route: '/sync' })

    const row = await screen.findByTestId('sync-job-row-70')
    expect(within(row).getByTestId('sync-job-forced-70')).toHaveTextContent(
      'started without waiting',
    )
    expect(within(row).queryByTestId('sync-job-held-70')).toBeNull()
  })
})

describe('unknown job status', () => {
  it('shows a prototype-key status as itself instead of a broken badge', async () => {
    // `status in statusView` is true for Object.prototype keys; only an own
    // property means the map actually knows the status.
    const job = makeJob({
      id: 80,
      status: 'toString' as SyncJob['status'],
      report: undefined,
    })
    stubJobList([job])
    renderWithProviders(<SyncPage />, { route: '/sync' })

    const row = await screen.findByTestId('sync-job-row-80')
    expect(within(row).getByText('toString')).toBeInTheDocument()
    expect(within(row).queryByText('Ready to mux')).toBeNull()
  })
})

describe('trimmed dub past the film (#240)', () => {
  it('reports how much of the dub was trimmed past the film (#240)', async () => {
    // A constant-offset job whose donor ran 62.5 s past the film: the worker
    // measured the cut and recorded it, so the report states the finding.
    const job = makeJob({
      id: 90,
      report: makeReport({
        application: {
          mode: 'copy',
          note: 'copied untouched, trimmed 62.500 s past the film',
          trimmed_ms: 62500,
        },
      }),
    })
    stubJob(job)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    const trimmed = await screen.findByTestId('sync-trimmed')
    expect(trimmed).toHaveTextContent('trimmed 62.5 s past the film')
  })

  it('says nothing about trimming when the dub fitted', async () => {
    // Nothing was cut, so the report carries no field at all: a fitting dub
    // keeps exactly the badge row it had before #240.
    const job = makeJob({
      id: 91,
      report: makeReport({
        application: { mode: 'copy', note: 'copied untouched' },
      }),
    })
    stubJob(job)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    expect(await screen.findByTestId('verdict-badge')).toBeInTheDocument()
    expect(screen.queryByTestId('sync-trimmed')).toBeNull()
    expect(screen.queryByText(/trimmed/)).toBeNull()
  })
})

describe('dub shortfall (#536)', () => {
  it('says the dub ends before the film while the verdict stays ok', async () => {
    // A constant-offset publish of a short dub: the job is `ok` and the file
    // published, so the warning must sit beside that success, not replace it.
    const job = makeJob({
      id: 92,
      report: makeReport({
        application: { mode: 'copy', note: 'copied untouched', dub_shortfall_ms: 241000 },
      }),
    })
    stubJob(job)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    const shortfall = await screen.findByTestId('sync-dub-shortfall')
    expect(shortfall).toHaveTextContent('The dub ends 4:01 before the film')
    expect(screen.getByTestId('verdict-badge')).toHaveTextContent('ok')
    expect(screen.getByTestId('sync-job-shortfall-92')).toHaveTextContent(
      'The dub ends 4:01 before the film',
    )
  })

  it('says nothing when the dub covers the film', async () => {
    const job = makeJob({
      id: 93,
      report: makeReport({
        application: { mode: 'copy', note: 'copied untouched' },
      }),
    })
    stubJob(job)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    expect(await screen.findByTestId('verdict-badge')).toBeInTheDocument()
    expect(screen.queryByTestId('sync-dub-shortfall')).toBeNull()
    expect(screen.queryByTestId('sync-job-shortfall-93')).toBeNull()
    expect(screen.queryByText(/The dub ends/)).toBeNull()
  })

  it('treats a zero field as covering the film, like an absent one', async () => {
    // The wire contract omits a zero, but a served literal 0 must not read as
    // "ends 0:01 before the film": only a positive value is a finding.
    const job = makeJob({
      id: 94,
      report: makeReport({
        application: { mode: 'copy', note: 'copied untouched', dub_shortfall_ms: 0 },
      }),
    })
    stubJob(job)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    expect(await screen.findByTestId('verdict-badge')).toBeInTheDocument()
    expect(screen.queryByTestId('sync-dub-shortfall')).toBeNull()
    expect(screen.queryByTestId('sync-job-shortfall-94')).toBeNull()
    expect(screen.queryByText(/The dub ends/)).toBeNull()
  })
})

describe('Studio session overrides (#340)', () => {
  const savedSyncSettings = {
    settings: {
      'sync.strategy': {
        preset: 'maximum_accuracy',
        techniques: [
          {
            id: 'waveform',
            enabled: true,
            when: 'always',
            min_confidence: 0.1,
            min_match_z: 5,
            z_gate: true,
          },
          {
            id: 'mfcc',
            enabled: true,
            when: 'below_confidence',
            min_confidence: 0.15,
            min_match_z: 0,
            z_gate: false,
          },
        ],
        piecewise: {
          enabled: true,
          step_sec: 45,
          window_sec: 60,
          split_penalty_ms: 250,
          min_segment_sec: 120,
          max_segments: 12,
        },
      },
      'sync.defaults': {
        max_offset_sec: 180,
        checkpoint_positions_pct: [10, 25, 40, 55, 70, 85],
        checkpoint_window_sec: 150,
        preview_positions_pct: [10, 25, 50, 75, 90],

        parallel_checkpoints: 2,
        analysis_source: 'windows',
        lowpass_filter: 'current',
      },
      'mux.options': { output_mode: 'replace', process_mode: 'manual' },
      'audio.options': { rules: [] },
      'target.tag_filter': {
        required_filename_tags: ['PL'],
        tag_match_mode: 'ANY',
        tag_case_sensitive: false,
        excluded_filename_tags: [],
        enforce_tag_filter: true,
        source_mode: 'filename',
        required_arr_tags: [],
        excluded_arr_tags: [],
        root_folder_paths: [],
      },
    },
  }

  type StubOptions = {
    settings?: unknown
    created?: SyncJob
    createResponse?: Response
  }

  /** The Studio with saved settings, a mutable POST, and no queue reads. */
  function stubOverrides(options: StubOptions = {}) {
    const created = options.created ?? makeJob({ id: 9, status: 'queued', report: undefined })
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.endsWith('/api/vault')) return jsonResponse({ items: vaultItems })
      if (url.includes('/api/imports/search-library')) return jsonResponse({ items: libraryItems })
      if (url.includes('/api/settings') && isMethod(init, 'GET')) {
        return jsonResponse(options.settings ?? savedSyncSettings)
      }
      if (isJobListRequest(url) && isMethod(init, 'POST')) {
        return options.createResponse ?? jsonResponse(created, 201)
      }
      if (isJobListRequest(url)) return jsonResponse({ items: [] })
      if (url.endsWith(`/api/sync/jobs/${created.id}`)) return jsonResponse(created)
      return jsonResponse({ error: 'unexpected' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)
    return fetchMock
  }

  function postedBody(fetchMock: ReturnType<typeof stubOverrides>) {
    const post = fetchMock.mock.calls.find(
      ([input, init]) => isJobListRequest(String(input)) && isMethod(init, 'POST'),
    )
    expect(post).toBeTruthy()
    return JSON.parse(String(post?.[1]?.body)) as Record<string, unknown>
  }

  it('shows the automatic values with no chip until something is edited', async () => {
    const user = userEvent.setup()
    stubOverrides()
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await user.click(screen.getByRole('tab', { name: 'Settings' }))

    expect(await screen.findByTestId('sync-effective-preset')).toHaveTextContent(
      'Maximum accuracy',
    )
    expect(screen.getByTestId('sync-effective-checkpoints')).toHaveTextContent(
      '10, 25, 40, 55, 70, 85 %',
    )
    const techniques = screen.getByTestId('sync-effective-techniques')
    expect(techniques).toHaveTextContent('Waveform')
    expect(techniques).toHaveTextContent('MFCC')
    expect(screen.getByTestId('sync-analysis-source')).toHaveValue('windows')
    expect(screen.queryByTestId('sync-diff-strategy')).toBeNull()
    expect(screen.queryByTestId('sync-diff-piecewise')).toBeNull()
    expect(screen.queryByTestId('sync-diff-positions')).toBeNull()
    expect(screen.queryByTestId('sync-diff-analysis_source')).toBeNull()
    expect(screen.getByTestId('sync-reset-all')).toBeDisabled()
  })

  it('renders the tag gate as enforced and never reads the retired toggle (#504)', async () => {
    const user = userEvent.setup()
    stubOverrides({
      settings: {
        settings: {
          ...savedSyncSettings.settings,
          'target.tag_filter': {
            ...savedSyncSettings.settings['target.tag_filter'],
            enforce_tag_filter: false,
          },
        },
      },
    })
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await user.click(screen.getByRole('tab', { name: 'Settings' }))

    const readout = await screen.findByTestId('sync-session-readonly')
    expect(readout).toHaveTextContent('Tag gate: enforced')
    expect(readout).not.toHaveTextContent('not enforced')
  })

  it('chips an edited preset, resets one field, and resets all', async () => {
    const user = userEvent.setup()
    stubOverrides()
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await user.click(screen.getByRole('tab', { name: 'Settings' }))
    await screen.findByTestId('sync-effective-preset')

    await user.click(screen.getByTestId('sync-preset-fast'))
    expect(screen.getByTestId('sync-effective-preset')).toHaveTextContent('Fast')
    // Fast changes the list, disables segmentation and moves the checkpoints.
    expect(screen.getByTestId('sync-diff-strategy')).toHaveTextContent('differs from automatic')
    expect(screen.getByTestId('sync-diff-piecewise')).toBeInTheDocument()
    expect(screen.getByTestId('sync-diff-positions')).toHaveTextContent('differs from automatic')
    expect(screen.getByTestId('sync-effective-checkpoints')).toHaveTextContent('15, 50, 85 %')

    // Reset the list only: the piecewise and positions edits survive.
    await user.click(screen.getByRole('button', { name: 'Reset strategy' }))
    expect(screen.queryByTestId('sync-diff-strategy')).toBeNull()
    expect(screen.getByTestId('sync-diff-piecewise')).toBeInTheDocument()
    expect(screen.getByTestId('sync-diff-positions')).toBeInTheDocument()

    await user.click(screen.getByTestId('sync-reset-all'))
    expect(screen.queryByTestId('sync-diff-piecewise')).toBeNull()
    expect(screen.queryByTestId('sync-diff-positions')).toBeNull()
    expect(screen.getByTestId('sync-effective-checkpoints')).toHaveTextContent(
      '10, 25, 40, 55, 70, 85 %',
    )
    expect(screen.getByTestId('sync-reset-all')).toBeDisabled()
  })

  it('sends start:true with the effective override, then keeps the draft without a PUT', async () => {
    const user = userEvent.setup()
    const fetchMock = stubOverrides()
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await user.click(screen.getByRole('tab', { name: 'Settings' }))
    await screen.findByTestId('sync-effective-preset')
    await user.click(screen.getByTestId('sync-preset-fast'))
    await user.selectOptions(screen.getByTestId('sync-analysis-source'), 'full')

    await user.click(screen.getByRole('tab', { name: 'Jobs' }))
    await user.selectOptions(screen.getByLabelText('Vault track'), '11')
    await user.type(screen.getByLabelText('Library target search'), 'Shrek')
    await user.click(await screen.findByTestId('library-result-7'))
    await user.click(screen.getByTestId('sync-execute'))

    await waitFor(() => expect(postedBody(fetchMock)).toBeTruthy())
    const body = postedBody(fetchMock)
    expect(body.start).toBe(true)
    expect(body.vault_track_id).toBe(11)
    expect(body.target_library_cache_id).toBe(7)
    const override = body.config_override as Record<string, Record<string, unknown>>
    expect(override['sync.strategy'].preset).toBe('fast')
    expect(override['sync.strategy'].techniques).toHaveLength(1)
    expect((override['sync.strategy'].piecewise as { enabled: boolean }).enabled).toBe(false)
    expect(override['sync.defaults'].checkpoint_positions_pct).toEqual([15, 50, 85])
    expect(override['sync.defaults'].analysis_source).toBe('full')

    // No settings write ever happens; the created job does not mutate the cache.
    expect(
      fetchMock.mock.calls.some(([, init]) => isMethod(init as RequestInit, 'PUT')),
    ).toBe(false)
    await user.click(screen.getByRole('tab', { name: 'Settings' }))
    expect(screen.getByTestId('sync-diff-strategy')).toBeInTheDocument()
  })

  it('names the preset the job runs when piecewise returns to the automatic section', async () => {
    const user = userEvent.setup()
    const fetchMock = stubOverrides()
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await user.click(screen.getByRole('tab', { name: 'Settings' }))
    await screen.findByTestId('sync-effective-preset')
    const toggle = screen.getByTestId('sync-piecewise-toggle')
    expect(toggle).toBeChecked()

    // Off and back on: the section is the automatic one again, whatever the
    // stored label says.
    await user.click(toggle)
    expect(screen.getByTestId('sync-effective-preset')).toHaveTextContent('Custom')
    await user.click(toggle)
    expect(screen.getByTestId('sync-effective-preset')).toHaveTextContent('Maximum accuracy')
    expect(screen.getByTestId('sync-preset-maximum_accuracy')).toHaveAttribute(
      'aria-pressed',
      'true',
    )
    expect(screen.queryByTestId('sync-diff-piecewise')).toBeNull()
    expect(screen.getByTestId('sync-reset-all')).toBeDisabled()

    // Reset piecewise is the same move, not only the toggle.
    await user.click(toggle)
    await user.click(screen.getByRole('button', { name: 'Reset piecewise' }))
    expect(screen.getByTestId('sync-effective-preset')).toHaveTextContent('Maximum accuracy')
    expect(screen.queryByTestId('sync-diff-piecewise')).toBeNull()
    expect(screen.getByTestId('sync-reset-all')).toBeDisabled()

    // Nothing differs, so Execute sends no strategy override at all.
    await user.click(screen.getByRole('tab', { name: 'Jobs' }))
    await user.selectOptions(screen.getByLabelText('Vault track'), '11')
    await user.type(screen.getByLabelText('Library target search'), 'Shrek')
    await user.click(await screen.findByTestId('library-result-7'))
    await user.click(screen.getByTestId('sync-execute'))

    await waitFor(() => expect(postedBody(fetchMock)).toBeTruthy())
    expect(postedBody(fetchMock)).toEqual({
      vault_track_id: 11,
      target_library_cache_id: 7,
      start: true,
    })
  })

  it('has no override in the create body when nothing was edited', async () => {
    const user = userEvent.setup()
    const fetchMock = stubOverrides()
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await screen.findByText(/Vault is empty|#11/)
    await user.selectOptions(screen.getByLabelText('Vault track'), '11')
    await user.type(screen.getByLabelText('Library target search'), 'Shrek')
    await user.click(await screen.findByTestId('library-result-7'))
    await user.click(screen.getByTestId('sync-execute'))

    await waitFor(() => expect(postedBody(fetchMock)).toBeTruthy())
    expect(postedBody(fetchMock)).toEqual({
      vault_track_id: 11,
      target_library_cache_id: 7,
      start: true,
    })
  })

  it('names the refused field when the API rejects an override', async () => {
    const user = userEvent.setup()
    stubOverrides({
      createResponse: jsonResponse(
        { error: 'config_override: "sync.defaults": analysis_source is not valid' },
        400,
      ),
    })
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await screen.findByText(/Vault is empty|#11/)
    await user.selectOptions(screen.getByLabelText('Vault track'), '11')
    await user.type(screen.getByLabelText('Library target search'), 'Shrek')
    await user.click(await screen.findByTestId('library-result-7'))
    await user.click(screen.getByTestId('sync-execute'))

    expect(
      await screen.findByText(/Could not create the job: config_override: "sync.defaults"/),
    ).toBeInTheDocument()
    // Nothing was selected: the job the server refused is not a job.
    expect(screen.queryByTestId('sync-status')).toBeNull()
  })

  it('renders the stored override fields and values in Advanced', async () => {
    const job = makeJob({
      id: 95,
      config_override: {
        sections: {
          'sync.defaults': {
            ...savedSyncSettings.settings['sync.defaults'],
            checkpoint_positions_pct: [15, 50, 85],
            analysis_source: 'full',
          },
        },
        fields: ['sync.defaults.analysis_source', 'sync.defaults.checkpoint_positions_pct'],
      },
    })
    stubJob(job)
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await openAdvanced()
    expect(await screen.findByTestId('sync-override')).toBeInTheDocument()
    expect(
      screen.getByTestId('sync-override-field-sync.defaults.analysis_source'),
    ).toHaveTextContent('Analysis source Full')
    expect(
      screen.getByTestId('sync-override-field-sync.defaults.checkpoint_positions_pct'),
    ).toHaveTextContent('Checkpoint positions 3 positions')
    expect(screen.queryByTestId('sync-override-none')).toBeNull()
  })

  it('says a job ran with the automatic configuration when it stored no override', async () => {
    stubJob(makeJob({ id: 96 }))
    renderWithProviders(<SyncPage />, { route: '/sync' })

    await openAdvanced()
    expect(await screen.findByTestId('sync-override-none')).toHaveTextContent(
      'Ran with the automatic configuration.',
    )
  })
})
