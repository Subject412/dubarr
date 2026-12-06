import { fireEvent, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { SyncBench } from '../components/SyncBench'
import { donorTimeSec } from '../components/sync-bench-time'
import type { MuxQueueItem, PreviewManifest } from '../lib/api'
import { isMethod, jsonResponse, renderWithProviders } from '../test/helpers'

const manifest: PreviewManifest = {
  schema_version: 1,
  job_id: 13,
  scene: 0,
  window_start_ms: 1_842_000,
  window_len_ms: 360_000,
  film_duration_ms: 5_400_000,
  scenes: [{ start_ms: 1_842_000, score: 12.5 }],
  video: { url: '/api/sync/jobs/13/preview/0/video.mp4' },
  target_tracks: [
    {
      stream_index: 1,
      language: 'en',
      url: '/api/sync/jobs/13/preview/0/target-1.m4a',
      offset_ms: 0,
    },
    {
      stream_index: 2,
      language: 'pl',
      url: '/api/sync/jobs/13/preview/0/target-2.m4a',
      offset_ms: 0,
    },
  ],
  donor_tracks: [
    {
      track_id: 501,
      language: 'pl',
      url: '/api/sync/jobs/13/preview/0/donor-501.m4a',
      len_ms: 740_000,
    },
    {
      track_id: 502,
      language: 'pl',
      url: '/api/sync/jobs/13/preview/0/donor-502.m4a',
      len_ms: 740_000,
    },
  ],
  donor_lead_ms: 190_000,
  donor_len_ms: 740_000,
  engine_offset_ms: 1200,
  checkpoints: [],
}

const job: MuxQueueItem = {
  id: 13,
  state: 'needs_review',
  media_title: 'Minions and Monsters',
  media_year: 2026,
  media_type: 'movie',
  target_filename: 'Minions and Monsters (2026) [ArcA310].mkv',
  language: 'pl',
  language_name: 'Polish',
  calculated_offset_ms: 1200,
  verdict: 'unreliable',
  precision_ms: 10,
  state_reason: 'The engine is not confident. Align the donor by ear.',
  can_start: false,
  can_dismiss: false,
  can_hint: true,
  can_cancel: true,
  anchor_film_time_ms: 1_842_000,
  hint_count: 0,
  preview_state: 'ready',
  requested: false,
}

type PreviewMode =
  | 'ready'
  | 'failed'
  | 'generating'
  | 'generating-once'
  | 'error-once'
  | 'auth'

const localLock = {
  offset_ms: 1200,
  quality: 0.62,
  match_z: 12.3,
  precision_ms: 1,
  locked: true,
}

/**
 * One fetch mock for the bench: the preview read (200 manifest, 202 generating,
 * 409 failed) and the hint write. `posts` records the hint body verbatim so the
 * playhead/shift payload is pinned.
 */
function benchFetch(mode: PreviewMode = 'ready') {
  const posts: Array<{ url: string; body: unknown }> = []
  let previewReads = 0
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    if (url.includes('/api/sync/jobs/13/preview')) {
      previewReads += 1
      if (mode === 'failed') return jsonResponse({ error: 'ffmpeg exploded' }, 409)
      if (mode === 'auth') return jsonResponse({ error: 'unauthorized' }, 401)
      if (mode === 'generating') return jsonResponse({ state: 'generating' }, 202)
      if (mode === 'generating-once' && previewReads === 1) {
        return jsonResponse({ state: 'generating' }, 202)
      }
      if (mode === 'error-once' && previewReads === 1) {
        return jsonResponse({ error: 'transient' }, 500)
      }
      return jsonResponse(manifest)
    }
    if (url.endsWith('/api/sync/jobs/13/hint') && isMethod(init, 'POST')) {
      const body = JSON.parse(String(init?.body)) as unknown
      posts.push({ url, body })
      return jsonResponse({ hint_id: 4, state: 'queued', local: localLock })
    }
    return jsonResponse({ error: 'not found' }, 404)
  })
  return { fetchMock, posts, previewReads: () => previewReads }
}

describe('donor time', () => {
  it('maps the master clock through the donor lead and the shift', () => {
    expect(donorTimeSec(10, 190_000, 1_200, 740_000)).toEqual({
      timeSec: 198.8,
      clamped: false,
    })
  })

  it('clamps to the sample and reports that it did', () => {
    expect(donorTimeSec(0, 190_000, 200_000, 740_000)).toEqual({
      timeSec: 0,
      clamped: true,
    })
    expect(donorTimeSec(350, 190_000, -500_000, 740_000)).toEqual({
      timeSec: 740,
      clamped: true,
    })
  })
})

describe('sync bench', () => {
  it('renders one video and one audio per manifest track, with the default mix', async () => {
    const { fetchMock } = benchFetch()
    vi.stubGlobal('fetch', fetchMock)
    const { container } = renderWithProviders(<SyncBench job={job} />)

    await screen.findByTestId('sync-bench-video-13')
    const bench = screen.getByTestId('sync-bench-13')
    expect(bench.querySelectorAll('video')).toHaveLength(1)
    expect(bench.querySelectorAll('audio')).toHaveLength(4)

    const video = screen.getByTestId('sync-bench-video-13') as HTMLVideoElement
    expect(video.getAttribute('src')).toBe(manifest.video.url)
    expect(video.muted).toBe(true)

    expect((screen.getByTestId('sync-bench-target-1') as HTMLAudioElement).muted).toBe(
      false,
    )
    expect((screen.getByTestId('sync-bench-target-2') as HTMLAudioElement).muted).toBe(
      true,
    )
    expect((screen.getByTestId('sync-bench-donor-501') as HTMLAudioElement).muted).toBe(
      true,
    )
    expect(screen.getByLabelText('Enable target 1')).toBeChecked()
    expect(screen.getByLabelText('Enable donor 501')).not.toBeChecked()
    expect(screen.getByTestId('sync-bench-shift-13')).toHaveTextContent('+1200 ms')
    expect(screen.getByTestId('sync-bench-film-time-13')).toHaveTextContent(
      'Film time 1842000 ms',
    )
    expect(container.querySelectorAll('source')).toHaveLength(0)
  })

  it('re-seeks the donor set when the shift changes', async () => {
    const user = userEvent.setup()
    const { fetchMock } = benchFetch()
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SyncBench job={job} />)

    const video = (await screen.findByTestId(
      'sync-bench-video-13',
    )) as HTMLVideoElement
    const bench = screen.getByTestId('sync-bench-13')
    video.currentTime = 10
    const donor = screen.getByTestId('sync-bench-donor-501') as HTMLAudioElement

    await user.click(
      within(bench).getByRole('button', { name: 'Donor shift +100 ms' }),
    )

    expect(screen.getByTestId('sync-bench-shift-13')).toHaveTextContent('+1300 ms')
    expect(donor.currentTime).toBeCloseTo(198.7, 6)
  })

  it('enables a donor mid-play and maps it to the master clock', async () => {
    const user = userEvent.setup()
    const { fetchMock } = benchFetch()
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SyncBench job={job} />)

    const video = (await screen.findByTestId(
      'sync-bench-video-13',
    )) as HTMLVideoElement
    const donor = screen.getByTestId('sync-bench-donor-501') as HTMLAudioElement
    const play = vi.spyOn(donor, 'play')
    fireEvent.loadedMetadata(video)
    await user.click(screen.getByRole('button', { name: 'Play' }))
    fireEvent.play(video)
    video.currentTime = 10
    // The donor is outside the default mix, so it is not running yet.
    expect(donor.paused).toBe(true)

    await user.click(screen.getByLabelText('Enable donor 501'))

    // The next value, not the stale render's `enabled`, decides the play set.
    expect(play).toHaveBeenCalled()
    expect(donor.paused).toBe(false)
    expect(donor.currentTime).toBeCloseTo(198.8, 6)

    await user.click(screen.getByLabelText('Enable donor 501'))
    // Turning it off must stop it before the drift loop can seek it back in.
    expect(donor.paused).toBe(true)
    expect(donor.playbackRate).toBe(1)
  })

  it('submits the playhead film time and the shift through onFeedback', async () => {
    const user = userEvent.setup()
    const { fetchMock, posts } = benchFetch()
    vi.stubGlobal('fetch', fetchMock)
    const onFeedback = vi.fn()
    renderWithProviders(<SyncBench job={job} onFeedback={onFeedback} />)

    const video = (await screen.findByTestId(
      'sync-bench-video-13',
    )) as HTMLVideoElement
    video.currentTime = 12.5
    fireEvent.loadedMetadata(video)

    await user.click(screen.getByRole('button', { name: 'Submit hint at playhead' }))

    expect(posts).toHaveLength(1)
    expect(posts[0].body).toEqual({ film_time_ms: 1_854_500, donor_shift_ms: 1200 })
    // One feedback path: the bench hands the answer to the page, which owns the
    // line that survives the row's refetch. No local copy is rendered here.
    expect(onFeedback).toHaveBeenCalledWith({ local: localLock })
    expect(screen.queryByTestId('sync-bench-local-13')).toBeNull()
  })

  it.each([
    {
      label: 'inside the window',
      anchor: manifest.window_start_ms + 30_000,
      sec: 30,
      film: manifest.window_start_ms + 30_000,
    },
    {
      label: 'before the window',
      anchor: manifest.window_start_ms - 60_000,
      sec: 0,
      film: manifest.window_start_ms,
    },
    {
      label: 'after the window',
      anchor: manifest.window_start_ms + manifest.window_len_ms + 60_000,
      sec: manifest.window_len_ms / 1000,
      film: manifest.window_start_ms + manifest.window_len_ms,
    },
  ])('clamps the anchor $label into the sample', async ({ anchor, sec, film }) => {
    const { fetchMock } = benchFetch()
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SyncBench job={job} startAtFilmMs={anchor} />)

    const video = (await screen.findByTestId(
      'sync-bench-video-13',
    )) as HTMLVideoElement
    fireEvent.loadedMetadata(video)

    expect(video.currentTime).toBeCloseTo(sec, 6)
    expect(screen.getByTestId('sync-bench-film-time-13')).toHaveTextContent(
      `Film time ${film} ms`,
    )
  })

  it('solos one track, plays it, and pauses every other', async () => {
    const user = userEvent.setup()
    const { fetchMock } = benchFetch()
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SyncBench job={job} />)

    const video = (await screen.findByTestId(
      'sync-bench-video-13',
    )) as HTMLVideoElement
    const target1 = screen.getByTestId('sync-bench-target-1') as HTMLAudioElement
    const target2 = screen.getByTestId('sync-bench-target-2') as HTMLAudioElement
    const donor1 = screen.getByTestId('sync-bench-donor-501') as HTMLAudioElement
    const donor2 = screen.getByTestId('sync-bench-donor-502') as HTMLAudioElement

    fireEvent.loadedMetadata(video)
    await user.click(screen.getByRole('button', { name: 'Play' }))
    fireEvent.play(video)
    expect(target1.paused).toBe(false)

    await user.click(screen.getByRole('button', { name: 'Solo donor 501' }))
    // The soloed donor was outside the default mix; it must actually play.
    expect(donor1.paused).toBe(false)
    expect(donor2.paused).toBe(true)
    expect(target1.paused).toBe(true)
    expect(target2.paused).toBe(true)
    expect(donor1.muted).toBe(false)
    expect(donor2.muted).toBe(true)

    await user.click(screen.getByRole('button', { name: 'Solo donor 501' }))
    expect(donor1.paused).toBe(true)
    expect(target1.paused).toBe(false)
    expect(target1.muted).toBe(false)
  })

  it('reports a rejected play without pretending to be playing', async () => {
    const user = userEvent.setup()
    const { fetchMock } = benchFetch()
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SyncBench job={job} />)

    const video = (await screen.findByTestId(
      'sync-bench-video-13',
    )) as HTMLVideoElement
    fireEvent.loadedMetadata(video)
    vi.spyOn(video, 'play').mockRejectedValue(new Error('blocked'))

    await user.click(screen.getByRole('button', { name: 'Play' }))

    expect(await screen.findByTestId('sync-bench-playback-error-13')).toHaveTextContent(
      'Playback could not start',
    )
    expect(screen.getByRole('button', { name: 'Play' })).toBeInTheDocument()
    // The rejected video must not leave its audio elements running.
    expect((screen.getByTestId('sync-bench-target-1') as HTMLAudioElement).paused).toBe(
      true,
    )
  })

  it('stops the loop and the audio on ended', async () => {
    const user = userEvent.setup()
    const { fetchMock } = benchFetch()
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SyncBench job={job} />)

    const video = (await screen.findByTestId(
      'sync-bench-video-13',
    )) as HTMLVideoElement
    fireEvent.loadedMetadata(video)
    await user.click(screen.getByRole('button', { name: 'Play' }))
    fireEvent.play(video)
    expect(screen.getByRole('button', { name: 'Pause' })).toBeInTheDocument()

    fireEvent.ended(video)

    expect(screen.getByRole('button', { name: 'Play' })).toBeInTheDocument()
    expect((screen.getByTestId('sync-bench-target-1') as HTMLAudioElement).paused).toBe(
      true,
    )
  })

  it('surfaces an unplayable sample, blocks submit, and tells P3b', async () => {
    const { fetchMock } = benchFetch()
    vi.stubGlobal('fetch', fetchMock)
    const onUnavailable = vi.fn()
    renderWithProviders(
      <SyncBench job={job} onPreviewUnavailable={onUnavailable} />,
    )

    const video = (await screen.findByTestId(
      'sync-bench-video-13',
    )) as HTMLVideoElement
    fireEvent.loadedMetadata(video)
    fireEvent.error(screen.getByTestId('sync-bench-donor-501'))

    expect(await screen.findByTestId('sync-bench-media-error-13')).toHaveTextContent(
      'could not be played',
    )
    expect(onUnavailable).toHaveBeenCalledOnce()
    expect(screen.getByRole('button', { name: 'Submit hint at playhead' })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Retry preview' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Play' })).toBeInTheDocument()
  })

  it('polls while the preview is generating', async () => {
    const { fetchMock, previewReads } = benchFetch('generating-once')
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SyncBench job={job} />)

    expect(await screen.findByTestId('sync-bench-preparing-13')).toBeInTheDocument()
    expect(await screen.findByTestId('sync-bench-video-13')).toBeInTheDocument()
    expect(previewReads()).toBeGreaterThanOrEqual(2)
  })

  it('stops on an auth failure and names the fix', async () => {
    const { fetchMock, previewReads } = benchFetch('auth')
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SyncBench job={job} />)

    expect(await screen.findByTestId('sync-bench-failed-13')).toHaveTextContent(
      'sign in again',
    )
    // Terminal: a 401 must not turn into a 1/s poll behind the login bounce.
    expect(previewReads()).toBe(1)
  })

  it('keeps polling after a transient preview failure', async () => {
    const { fetchMock, previewReads } = benchFetch('error-once')
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SyncBench job={job} />)

    expect(await screen.findByTestId('sync-bench-video-13')).toBeInTheDocument()
    expect(previewReads()).toBeGreaterThanOrEqual(2)
  })

  it('shows the failed sentence and renders no player', async () => {
    const { fetchMock } = benchFetch('failed')
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SyncBench job={job} />)

    expect(await screen.findByTestId('sync-bench-failed-13')).toHaveTextContent(
      'ffmpeg exploded',
    )
    expect(screen.queryByTestId('sync-bench-video-13')).toBeNull()
  })
})
