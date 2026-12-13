import { useRef, useState } from 'react'
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { MuxBenchDrawer } from '../components/MuxBenchDrawer'
import { SyncBench } from '../components/SyncBench'
import { donorTimeSec } from '../components/sync-bench-time'
import type { MuxQueueItem, PreviewManifest, SyncHint } from '../lib/api'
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
  target_path: '/media/Movies/Minions and Monsters (2026) [ArcA310].mkv',
  donor_filename: '',
  arr_instance_id: 0,
  arr_instance_name: '',
  root_folder: '',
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

/** One ranked scene list: the base manifest plus a second candidate window. */
const twoSceneManifest: PreviewManifest = {
  ...manifest,
  scenes: [
    { start_ms: 1_842_000, score: 12.5 },
    { start_ms: 3_000_000, score: 9.1 },
  ],
}

/** Scene 1: another window, same film, its own sample URLs (#253, P4). */
const sceneOneManifest: PreviewManifest = {
  ...twoSceneManifest,
  scene: 1,
  window_start_ms: 3_000_000,
  video: { url: '/api/sync/jobs/13/preview/1/video.mp4' },
  target_tracks: [
    {
      stream_index: 1,
      language: 'en',
      url: '/api/sync/jobs/13/preview/1/target-1.m4a',
      offset_ms: 0,
    },
  ],
  donor_tracks: [
    {
      track_id: 501,
      language: 'pl',
      url: '/api/sync/jobs/13/preview/1/donor-501.m4a',
      len_ms: 740_000,
    },
  ],
}

const localLock = {
  offset_ms: 1200,
  quality: 0.62,
  match_z: 12.3,
  precision_ms: 1,
  locked: true,
}

type BenchFetchOptions = {
  /** Hints the history read serves; given oldest first to prove the sort. */
  hints?: SyncHint[]
  /** The initial scene's manifest when it differs from the fixture. */
  primary?: PreviewManifest
  /** Per-scene manifests for a switch. */
  scenes?: Record<number, PreviewManifest>
  /** Scenes whose first read answers 202 generating (the bench must poll). */
  generatingOnce?: number[]
  /** Per-scene read override, e.g. a failed encode. */
  sceneAnswer?: (scene: number) => { status?: number; body: unknown } | null
  /** The scene POST answer; absent answers 202. */
  scenePost?: (body: { index: number }) => { status?: number; body: unknown }
}

/**
 * One fetch mock for the bench: the preview read (200 manifest, 202 generating,
 * 409 failed), the scene POST, the hint history and the hint write. `posts`
 * records the hint body verbatim so the playhead/shift payload is pinned;
 * `scenePosts` records the requested scene index.
 */
function benchFetch(mode: PreviewMode = 'ready', options: BenchFetchOptions = {}) {
  const posts: Array<{ url: string; body: unknown }> = []
  const scenePosts: Array<{ index: number }> = []
  const sceneReads: Record<number, number> = {}
  let previewReads = 0
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    if (url.includes('/api/sync/jobs/13/preview/scene') && isMethod(init, 'POST')) {
      const body = JSON.parse(String(init?.body)) as { index: number }
      scenePosts.push(body)
      const answer = options.scenePost?.(body)
      return jsonResponse(
        answer?.body ?? { state: 'generating', scene: body.index },
        answer?.status ?? 202,
      )
    }
    if (url.includes('/api/sync/jobs/13/preview') && isMethod(init, 'GET')) {
      previewReads += 1
      const scene = Number(
        new URL(url, 'http://localhost').searchParams.get('scene') ?? '0',
      )
      sceneReads[scene] = (sceneReads[scene] ?? 0) + 1
      if (mode === 'failed') return jsonResponse({ error: 'ffmpeg exploded' }, 409)
      if (mode === 'auth') return jsonResponse({ error: 'unauthorized' }, 401)
      if (mode === 'generating') return jsonResponse({ state: 'generating' }, 202)
      if (mode === 'generating-once' && scene === 0 && sceneReads[scene] === 1) {
        return jsonResponse({ state: 'generating' }, 202)
      }
      if (mode === 'error-once' && scene === 0 && sceneReads[scene] === 1) {
        return jsonResponse({ error: 'transient' }, 500)
      }
      const override = options.sceneAnswer?.(scene)
      if (override) return jsonResponse(override.body, override.status)
      if (scene > 0 && options.generatingOnce?.includes(scene) && sceneReads[scene] === 1) {
        return jsonResponse({ state: 'generating' }, 202)
      }
      const served = scene === 0 ? options.primary : options.scenes?.[scene]
      return jsonResponse(served ?? manifest)
    }
    if (url.endsWith('/api/sync/jobs/13/hints') && isMethod(init, 'GET')) {
      return jsonResponse({ items: options.hints ?? [] })
    }
    if (url.endsWith('/api/sync/jobs/13/hint') && isMethod(init, 'POST')) {
      const body = JSON.parse(String(init?.body)) as unknown
      posts.push({ url, body })
      return jsonResponse({ hint_id: 4, state: 'queued', local: localLock })
    }
    return jsonResponse({ error: 'not found' }, 404)
  })
  return {
    fetchMock,
    posts,
    previewReads: () => previewReads,
    scenePosts,
    sceneReads: (scene: number) => sceneReads[scene] ?? 0,
  }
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

  it('shows a static ms unit beside the donor shift input', async () => {
    const { fetchMock } = benchFetch()
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SyncBench job={job} />)

    const input = await screen.findByLabelText('Donor shift in milliseconds')
    expect(input).toHaveAttribute('step', '10')
    expect(input).toHaveValue(1200)

    const unit = screen.getByTestId('sync-bench-shift-unit')
    expect(unit).toHaveTextContent('ms')
    expect(unit).toHaveAttribute('aria-hidden', 'true')
    expect(input.nextElementSibling).toBe(unit)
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

  it('hides Try another scene when the manifest offers one window', async () => {
    const { fetchMock } = benchFetch()
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SyncBench job={job} />)

    await screen.findByTestId('sync-bench-video-13')
    expect(
      screen.queryByRole('button', { name: 'Try another scene' }),
    ).toBeNull()
  })
})

describe('sync bench polish (#253, P4)', () => {
  it('switches scenes after polling, keeping the shift and rewinding the clock', async () => {
    const user = userEvent.setup()
    const { fetchMock, scenePosts, sceneReads } = benchFetch('ready', {
      primary: twoSceneManifest,
      scenes: { 1: sceneOneManifest },
      generatingOnce: [1],
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SyncBench job={job} />)

    const video = (await screen.findByTestId(
      'sync-bench-video-13',
    )) as HTMLVideoElement
    fireEvent.loadedMetadata(video)
    video.currentTime = 42
    fireEvent.timeUpdate(video)
    expect(screen.getByTestId('sync-bench-film-time-13')).toHaveTextContent(
      '1884000 ms',
    )

    await user.click(screen.getByRole('button', { name: 'Donor shift +100 ms' }))
    expect(screen.getByTestId('sync-bench-shift-13')).toHaveTextContent('+1300 ms')

    await user.click(screen.getByRole('button', { name: 'Try another scene' }))

    await waitFor(() => expect(scenePosts).toEqual([{ index: 1 }]))
    // The second scene is 202 on its first read: the bench polls it.
    await waitFor(() =>
      expect(screen.getByTestId('sync-bench-film-time-13')).toHaveTextContent(
        '3000000 ms',
      ),
    )
    expect(sceneReads(1)).toBeGreaterThanOrEqual(2)
    expect(screen.getByTestId('sync-bench-shift-13')).toHaveTextContent('+1300 ms')
    expect(video.currentTime).toBeCloseTo(0, 6)
    expect(video.getAttribute('src')).toBe(sceneOneManifest.video.url)
  })

  it('keeps the current scene and shows the sentence when another scene fails', async () => {
    const user = userEvent.setup()
    const { fetchMock } = benchFetch('ready', {
      primary: twoSceneManifest,
      sceneAnswer: (scene) =>
        scene === 1
          ? { status: 409, body: { error: 'scene encode failed' } }
          : null,
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SyncBench job={job} />)

    const video = (await screen.findByTestId(
      'sync-bench-video-13',
    )) as HTMLVideoElement
    expect(video.getAttribute('src')).toBe(twoSceneManifest.video.url)

    await user.click(screen.getByRole('button', { name: 'Try another scene' }))

    expect(await screen.findByTestId('sync-bench-scene-error-13')).toHaveTextContent(
      'scene encode failed',
    )
    // The old sample stays playable and the control is available again.
    expect(video.getAttribute('src')).toBe(twoSceneManifest.video.url)
    expect(screen.getByTestId('sync-bench-film-time-13')).toHaveTextContent(
      '1842000 ms',
    )
    expect(
      await screen.findByRole('button', { name: 'Try another scene' }),
    ).toBeEnabled()
  })

  it('starts at the window start when cycling back to the opened scene', async () => {
    const user = userEvent.setup()
    const { fetchMock } = benchFetch('ready', {
      primary: twoSceneManifest,
      scenes: { 1: sceneOneManifest },
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(
      <SyncBench job={job} startAtFilmMs={manifest.window_start_ms + 30_000} />,
    )

    const video = (await screen.findByTestId(
      'sync-bench-video-13',
    )) as HTMLVideoElement
    fireEvent.loadedMetadata(video)
    // The anchor applies once, when the bench opens.
    expect(video.currentTime).toBeCloseTo(30, 6)

    await user.click(screen.getByRole('button', { name: 'Try another scene' }))
    await waitFor(() =>
      expect(screen.getByTestId('sync-bench-film-time-13')).toHaveTextContent(
        '3000000 ms',
      ),
    )
    fireEvent.loadedMetadata(video)
    expect(video.currentTime).toBeCloseTo(0, 6)

    // Cycling back to scene 0 is still a switch: no anchor may re-arm.
    await user.click(screen.getByRole('button', { name: 'Try another scene' }))
    await waitFor(() =>
      expect(screen.getByTestId('sync-bench-film-time-13')).toHaveTextContent(
        '1842000 ms',
      ),
    )
    fireEvent.loadedMetadata(video)
    expect(video.currentTime).toBeCloseTo(0, 6)
  })

  it('reports a scene request failure without starting a poll', async () => {
    const user = userEvent.setup()
    const { fetchMock, scenePosts, sceneReads } = benchFetch('ready', {
      primary: twoSceneManifest,
      scenePost: () => ({
        status: 409,
        body: { error: 'only a job in review has preview samples' },
      }),
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SyncBench job={job} />)

    const video = (await screen.findByTestId(
      'sync-bench-video-13',
    )) as HTMLVideoElement
    await user.click(screen.getByRole('button', { name: 'Try another scene' }))

    expect(await screen.findByTestId('sync-bench-scene-error-13')).toHaveTextContent(
      'only a job in review has preview samples',
    )
    expect(scenePosts).toEqual([{ index: 1 }])
    // The POST failed, so the bench never asks for the scene it could not queue.
    expect(sceneReads(1)).toBe(0)
    expect(video.getAttribute('src')).toBe(twoSceneManifest.video.url)
  })

  it('re-reads the current manifest when a candidate scene is missing', async () => {
    const user = userEvent.setup()
    const { fetchMock, sceneReads } = benchFetch('ready', {
      primary: twoSceneManifest,
      sceneAnswer: (scene) =>
        scene === 1
          ? { status: 404, body: { error: 'preview scene not found' } }
          : null,
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SyncBench job={job} />)

    const video = (await screen.findByTestId(
      'sync-bench-video-13',
    )) as HTMLVideoElement
    const initialReads = sceneReads(0)
    await user.click(screen.getByRole('button', { name: 'Try another scene' }))

    expect(await screen.findByTestId('sync-bench-scene-error-13')).toHaveTextContent(
      'preview scene not found',
    )
    // The stale index is not replayed: the current scene's manifest is re-read.
    await waitFor(() => expect(sceneReads(0)).toBeGreaterThan(initialReads))
    expect(video.getAttribute('src')).toBe(twoSceneManifest.video.url)
  })

  it('renders a legacy manifest with no scene list and hides the switch', async () => {
    const legacyManifest: PreviewManifest = {
      ...manifest,
      scenes: null as unknown as PreviewManifest['scenes'],
    }
    const { fetchMock } = benchFetch('ready', { primary: legacyManifest })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SyncBench job={job} />)

    expect(await screen.findByTestId('sync-bench-video-13')).toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: 'Try another scene' }),
    ).toBeNull()
  })

  it('marks only checkpoints inside the window, seeking and linking to the Studio', async () => {
    const user = userEvent.setup()
    const checkpointManifest: PreviewManifest = {
      ...manifest,
      checkpoints: [
        {
          position_pct: 5,
          film_time_ms: manifest.window_start_ms - 60_000,
          offset_ms: 900,
          quality: 0.4,
        },
        {
          position_pct: 50,
          film_time_ms: manifest.window_start_ms + 60_000,
          offset_ms: 1234,
          quality: 0.62,
        },
        {
          position_pct: 95,
          film_time_ms:
            manifest.window_start_ms + manifest.window_len_ms + 60_000,
          offset_ms: 1500,
          quality: 0.3,
        },
      ],
    }
    const { fetchMock } = benchFetch('ready', { primary: checkpointManifest })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SyncBench job={job} />)

    const video = (await screen.findByTestId(
      'sync-bench-video-13',
    )) as HTMLVideoElement
    fireEvent.loadedMetadata(video)

    // The two checkpoints outside the six-minute window have no marker.
    expect(screen.queryByTestId('sync-bench-marker-0')).toBeNull()
    expect(screen.queryByTestId('sync-bench-marker-2')).toBeNull()

    const marker = screen.getByTestId('sync-bench-marker-1')
    expect(marker).toHaveTextContent('+1234 ms')
    expect(marker).toHaveAttribute('title', expect.stringContaining('quality 0.62'))
    expect(screen.getByTestId('sync-bench-marker-link-1')).toHaveAttribute(
      'href',
      '/sync?job=13',
    )

    await user.click(marker)
    expect(video.currentTime).toBeCloseTo(60, 6)
    expect(screen.getByTestId('sync-bench-film-time-13')).toHaveTextContent(
      '1902000 ms',
    )
  })

  it('lists the hint history newest first as audit, never as a control', async () => {
    const hints: SyncHint[] = [
      {
        id: 1,
        film_time_ms: 1_850_000,
        donor_shift_ms: 1100,
        local_error: 'not enough donor audio before this point',
        created_at: '2026-12-06 09:00:00',
      },
      {
        id: 2,
        film_time_ms: 1_900_000,
        donor_shift_ms: 1250,
        local_offset_ms: 1234,
        local_match_z: 12.3,
        local_quality: 0.62,
        created_at: '2026-12-06 10:00:00',
      },
    ]
    const { fetchMock } = benchFetch('ready', { hints })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SyncBench job={job} />)

    const history = await screen.findByTestId('sync-bench-history-13')
    await waitFor(() =>
      expect(within(history).getAllByTestId(/^sync-bench-hint-/)).toHaveLength(2),
    )
    const items = within(history).getAllByTestId(/^sync-bench-hint-/)
    expect(items.map((item) => item.getAttribute('data-testid'))).toEqual([
      'sync-bench-hint-2',
      'sync-bench-hint-1',
    ])
    expect(items[0]).toHaveTextContent('film 1900000 ms')
    expect(items[0]).toHaveTextContent('shift +1250 ms')
    expect(items[0]).toHaveTextContent('local +1234 ms · q 0.62 · z 12.3')
    expect(items[0]).toHaveTextContent('2026-12-06 10:00:00')
    expect(items[1]).toHaveTextContent(
      'local error: not enough donor audio before this point',
    )
    expect(within(history).queryByRole('spinbutton')).toBeNull()
  })

  it('says when no hints have been submitted for the job yet', async () => {
    const { fetchMock } = benchFetch()
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SyncBench job={job} />)

    expect(await screen.findByTestId('sync-bench-history-empty-13')).toHaveTextContent(
      'No hints submitted',
    )
  })
})

/**
 * The drawer host in isolation (#344): P6 and U7 both mount the bench through
 * it, so the hosting rules — title, p-0 body, a backdrop that does not close,
 * Escape that does, and focus returned to the supplied target — are pinned here.
 */
describe('MuxBenchDrawer host', () => {
  function Harness({ onClose, onDismiss }: { onClose: () => void; onDismiss: () => void }) {
    const [open, setOpen] = useState(true)
    const returnRef = useRef<HTMLButtonElement>(null)
    return (
      <div>
        <button ref={returnRef}>queue region</button>
        <button onClick={() => setOpen(true)}>open bench</button>
        <MuxBenchDrawer
          item={job}
          open={open}
          onClose={() => {
            setOpen(false)
            onClose()
          }}
          onDismiss={onDismiss}
          dismissing={false}
          returnFocusRef={returnRef}
          onFeedback={vi.fn()}
          onPreviewUnavailable={vi.fn()}
          onPreviewRecovered={vi.fn()}
        />
      </div>
    )
  }

  it('titles the drawer for the job, keeps the body edge-to-edge, and closes on Escape only', async () => {
    const user = userEvent.setup()
    const { fetchMock } = benchFetch('ready')
    vi.stubGlobal('fetch', fetchMock)
    const onClose = vi.fn()
    renderWithProviders(<Harness onClose={onClose} onDismiss={vi.fn()} />)

    const drawer = await screen.findByRole('dialog')
    expect(
      within(drawer).getByText('Minions and Monsters (2026) · job #13'),
    ).toBeInTheDocument()
    expect(await within(drawer).findByTestId('sync-bench-video-13')).toBeInTheDocument()
    // The runner passes p-0 and owns its own padded wrapper.
    expect(screen.getByTestId('drawer-body')).toHaveClass('p-0')

    // A stray backdrop click must not close a bench.
    await user.click(screen.getByTestId('drawer-backdrop'))
    expect(onClose).not.toHaveBeenCalled()

    await user.keyboard('{Escape}')
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1))
    await waitFor(() => expect(screen.getByRole('button', { name: 'queue region' })).toHaveFocus())
  })

  it('keeps the numeric fallback inside the drawer behind the disclosure', async () => {
    const user = userEvent.setup()
    const { fetchMock } = benchFetch('ready')
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<Harness onClose={vi.fn()} onDismiss={vi.fn()} />)

    const drawer = await screen.findByRole('dialog')
    expect(await within(drawer).findByTestId('sync-bench-13')).toBeInTheDocument()
    expect(within(drawer).queryByLabelText('Donor shift (ms) for job 13')).toBeNull()
    await user.click(within(drawer).getByRole('button', { name: 'Use a number instead' }))
    expect(within(drawer).getByLabelText('Donor shift (ms) for job 13')).toHaveValue(1200)
    expect(
      within(drawer).getByRole('button', { name: 'Submit hint at engine anchor' }),
    ).toBeInTheDocument()
  })
})
