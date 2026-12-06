import { useEffect, useRef, useState } from 'react'
import { Link } from 'react-router-dom'
import type {
  HintLocal,
  MuxQueueItem,
  PreviewDonorTrack,
  PreviewManifest,
  PreviewTargetTrack,
} from '../lib/api'
import { usePreview, useSubmitHint } from '../lib/hooks'
import { donorTimeSec } from './sync-bench-time'
import { Alert, Button, Spinner } from './ui'

/** Distance beyond which an audio track is re-seeked rather than rate-nudged. */
const driftSeekSec = 0.04
/** The playbackRate band the bench may use to converge without an audible pitch shift. */
const minRate = 0.98
const maxRate = 1.02

const targetKey = (track: PreviewTargetTrack) => `target:${track.stream_index}`
const donorKey = (track: PreviewDonorTrack) => `donor:${track.track_id}`

/** A donor's own sample extent, or the manifest's requested extent when unknown. */
function donorSampleLenMs(manifest: PreviewManifest, key: string): number {
  const trackID = Number(key.slice('donor:'.length))
  const track = manifest.donor_tracks.find((entry) => entry.track_id === trackID)
  if (track?.len_ms && track.len_ms > 0) return track.len_ms
  return manifest.donor_len_ms
}

/** The audio read head for one track at a master-video position. */
function audioTimeSec(
  key: string,
  videoTimeSec: number,
  manifest: PreviewManifest,
  shiftMs: number,
): number {
  if (!key.startsWith('donor:')) return videoTimeSec
  return donorTimeSec(
    videoTimeSec,
    manifest.donor_lead_ms,
    shiftMs,
    donorSampleLenMs(manifest, key),
  ).timeSec
}

/** Set a media element's read head; one place documents the seek. */
function seekElement(element: HTMLMediaElement, sec: number) {
  element.currentTime = sec
}

/** Set a media element's rate; the drift loop and the stop paths also write it. */
function setPlaybackRate(element: HTMLMediaElement, rate: number) {
  element.playbackRate = rate
}

function signedMs(value: number): string {
  const rounded = Math.round(value)
  return `${rounded < 0 ? '−' : '+'}${Math.abs(rounded)} ms`
}

function trackLabel(language: string, index: number): string {
  return language.trim() || `Track ${index}`
}

/**
 * One review row's player: the video is the master clock and every target and
 * donor track is a separate audio element. The shift is prefilled from the
 * engine's guess and moves the whole donor set; submitting sends the playhead
 * film time and the shift, never a published offset.
 *
 * It is keyed by the job and its hint round so a returned job mounts afresh:
 * the new engine guess replaces the old shift instead of being silently mixed
 * with a stale one.
 */
function BenchPlayer({
  job,
  manifest,
  startAtFilmMs,
  onRetry,
  onFeedback,
  onPreviewUnavailable,
}: {
  job: MuxQueueItem
  manifest: PreviewManifest
  /** Open the master clock here once the video's metadata is ready. */
  startAtFilmMs?: number
  /** Re-reads the manifest; the bench also reloads its media elements. */
  onRetry: () => void
  /** Hands the submit answer to the page, which owns the one feedback line. */
  onFeedback?: (feedback: { local?: HintLocal; error?: string }) => void
  /** Told when the sample itself cannot be played, so the page can restore the form. */
  onPreviewUnavailable?: (message: string) => void
}) {
  const submitHint = useSubmitHint()
  const videoRef = useRef<HTMLVideoElement | null>(null)
  const audioRefs = useRef(new Map<string, HTMLAudioElement>())
  const [videoReady, setVideoReady] = useState(false)
  const [playing, setPlaying] = useState(false)
  const [playheadSec, setPlayheadSec] = useState(0)
  const [shiftMs, setShiftMs] = useState(() => Math.round(job.calculated_offset_ms))
  const [enabled, setEnabled] = useState<Record<string, boolean>>({})
  const [muted, setMuted] = useState<ReadonlySet<string>>(() => new Set())
  const [solo, setSolo] = useState<string | null>(null)
  const [mediaError, setMediaError] = useState<string | null>(null)
  const [playbackError, setPlaybackError] = useState<string | null>(null)

  const defaultKey = manifest.target_tracks[0]
    ? targetKey(manifest.target_tracks[0])
    : ''
  const enabledFor = (key: string) => enabled[key] ?? key === defaultKey
  // One solo across the whole set: a soloed track overrides its checkbox, is
  // the only track played, and mutes every other track, target or donor.
  const audibleFor = (key: string) =>
    solo !== null ? solo === key && !muted.has(key) : enabledFor(key) && !muted.has(key)
  // The play set is not the audible set: mute must not stop a track's clock.
  const shouldPlay = (key: string) => (solo !== null ? solo === key : enabledFor(key))

  // Re-seek the donor read heads whenever the shift changes, paused or playing.
  useEffect(() => {
    const video = videoRef.current
    if (!video) return
    for (const [key, audio] of audioRefs.current) {
      audio.currentTime = audioTimeSec(key, video.currentTime, manifest, shiftMs)
    }
  }, [manifest, shiftMs])

  // The drift loop keeps every playing track within 40 ms of the master clock.
  // A bigger error is a seek; a smaller one is a rate nudge inside a band that
  // cannot be heard as a pitch change. Rates return to 1 on pause.
  useEffect(() => {
    if (!playing) return
    let frame = 0
    const tick = () => {
      const video = videoRef.current
      if (video) {
        for (const [key, audio] of audioRefs.current) {
          if (!(solo !== null ? solo === key : (enabled[key] ?? key === defaultKey))) {
            audio.playbackRate = 1
            continue
          }
          const target = audioTimeSec(key, video.currentTime, manifest, shiftMs)
          const difference = target - audio.currentTime
          if (Math.abs(difference) > driftSeekSec) {
            audio.currentTime = target
          } else {
            audio.playbackRate = Math.min(
              maxRate,
              Math.max(minRate, 1 + difference * 2),
            )
          }
        }
      }
      frame = requestAnimationFrame(tick)
    }
    frame = requestAnimationFrame(tick)
    return () => cancelAnimationFrame(frame)
  }, [playing, manifest, shiftMs, enabled, defaultKey, solo])

  // Never leave a sample playing after the bench is collapsed or the row moves.
  useEffect(() => {
    const video = videoRef.current
    const audios = audioRefs.current
    return () => {
      video?.pause()
      for (const audio of audios.values()) audio.pause()
    }
  }, [])

  const windowLenSec = manifest.window_len_ms / 1000
  // A row's anchor checkpoint opens the bench at that film time, clamped into
  // this six-minute sample. No anchor (0) leaves the playhead at the window start.
  const startAtSec =
    startAtFilmMs != null && startAtFilmMs > 0
      ? Math.min(
          Math.max((startAtFilmMs - manifest.window_start_ms) / 1000, 0),
          windowLenSec,
        )
      : null

  const seekTo = (sec: number) => {
    const next = Math.min(Math.max(sec, 0), windowLenSec)
    const video = videoRef.current
    if (video) seekElement(video, next)
    for (const [key, audio] of audioRefs.current) {
      seekElement(audio, audioTimeSec(key, next, manifest, shiftMs))
    }
    setPlayheadSec(next)
  }

  const stopAudios = () => {
    for (const audio of audioRefs.current.values()) {
      audio.pause()
      audio.playbackRate = 1
    }
  }

  const noteMediaError = (message: string) => {
    videoRef.current?.pause()
    stopAudios()
    setPlaying(false)
    setMediaError(message)
    onPreviewUnavailable?.(message)
  }

  const handleMediaError = () => {
    noteMediaError(
      'The preview sample could not be played. Retry, or set the offset by hand.',
    )
  }

  const retrySample = () => {
    setMediaError(null)
    setPlaybackError(null)
    setVideoReady(false)
    videoRef.current?.load()
    for (const audio of audioRefs.current.values()) audio.load()
    onRetry()
  }

  const play = () => {
    const video = videoRef.current
    if (!video || mediaError) return
    setPlaybackError(null)
    void video.play().catch(() => {
      setPlaying(false)
      stopAudios()
      setPlaybackError('Playback could not start. Press Play again.')
    })
    for (const [key, audio] of audioRefs.current) {
      if (!shouldPlay(key)) {
        audio.pause()
        continue
      }
      seekElement(audio, audioTimeSec(key, video.currentTime, manifest, shiftMs))
      void audio.play()
    }
  }

  const pause = () => {
    videoRef.current?.pause()
    stopAudios()
    setPlaying(false)
  }

  const toggleEnabled = (key: string) => {
    const next = !enabledFor(key)
    setEnabled((current) => ({ ...current, [key]: next }))
    const audio = audioRefs.current.get(key)
    if (!audio) return
    const video = videoRef.current
    // The next value decides the play set, not the stale render's `enabled`:
    // enabling a donor while playing must start it, disabling must stop it
    // before the drift loop can seek it back in.
    const playNow = solo !== null ? solo === key : next
    if (!playNow) {
      audio.pause()
      setPlaybackRate(audio, 1)
      return
    }
    if (playing && video) {
      seekElement(audio, audioTimeSec(key, video.currentTime, manifest, shiftMs))
      void audio.play()
    }
  }

  const toggleMute = (key: string) => {
    setMuted((current) => {
      const next = new Set(current)
      if (next.has(key)) next.delete(key)
      else next.add(key)
      return next
    })
  }

  const toggleSolo = (key: string) => {
    const nextSolo = solo === key ? null : key
    setSolo(nextSolo)
    const video = videoRef.current
    for (const [audioKey, audio] of audioRefs.current) {
      const playNow = nextSolo !== null ? audioKey === nextSolo : enabledFor(audioKey)
      if (!playNow) {
        audio.pause()
        setPlaybackRate(audio, 1)
        continue
      }
      if (!video) continue
      seekElement(audio, audioTimeSec(audioKey, video.currentTime, manifest, shiftMs))
      if (playing) void audio.play()
    }
  }

  const submit = () => {
    const video = videoRef.current
    if (!video) return
    submitHint.mutate(
      {
        jobId: job.id,
        filmTimeMs: Math.round(manifest.window_start_ms + video.currentTime * 1000),
        donorShiftMs: shiftMs,
      },
      {
        onSuccess: (data) => onFeedback?.({ local: data.local }),
        onError: (error) => onFeedback?.({ error: error.message }),
      },
    )
  }

  const filmTimeMs = Math.round(manifest.window_start_ms + playheadSec * 1000)

  return (
    <>
      <div className="flex flex-wrap items-center gap-2">
        <Button
          size="sm"
          variant="secondary"
          disabled={!videoReady}
          onClick={playing ? pause : play}
        >
          {playing ? 'Pause' : 'Play'}
        </Button>
        <input
          type="range"
          aria-label="Preview position"
          min={0}
          max={windowLenSec}
          step={0.1}
          value={Math.min(playheadSec, windowLenSec)}
          onChange={(event) => seekTo(Number(event.target.value))}
          className="min-w-40 flex-1 accent-amber-400"
        />
        <span
          data-testid={`sync-bench-film-time-${job.id}`}
          className="font-mono text-[11px] text-zinc-400"
        >
          Film time {filmTimeMs} ms
        </span>
      </div>

      <video
        ref={videoRef}
        data-testid={`sync-bench-video-${job.id}`}
        src={manifest.video.url}
        muted
        playsInline
        onLoadedMetadata={() => {
          setVideoReady(true)
          if (startAtSec != null) seekTo(startAtSec)
        }}
        onTimeUpdate={(event) => setPlayheadSec(event.currentTarget.currentTime)}
        onPlay={() => setPlaying(true)}
        onPause={() => setPlaying(false)}
        onEnded={() => {
          setPlaying(false)
          stopAudios()
        }}
        onError={handleMediaError}
        className="aspect-video w-full rounded-md bg-black"
      />

      {mediaError && (
        <Alert tone="warning">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span data-testid={`sync-bench-media-error-${job.id}`}>{mediaError}</span>
            <Button size="sm" variant="secondary" onClick={retrySample}>
              Retry preview
            </Button>
          </div>
        </Alert>
      )}
      {playbackError && (
        <p
          data-testid={`sync-bench-playback-error-${job.id}`}
          className="text-[11px] text-red-300"
        >
          {playbackError}
        </p>
      )}

      <div className="flex flex-wrap items-center gap-2">
        <span className="text-[11px] text-zinc-400">Donor shift</span>
        <Button
          size="sm"
          variant="secondary"
          aria-label="Donor shift −100 ms"
          onClick={() => setShiftMs((current) => current - 100)}
        >
          −100 ms
        </Button>
        <Button
          size="sm"
          variant="secondary"
          aria-label="Donor shift −10 ms"
          onClick={() => setShiftMs((current) => current - 10)}
        >
          −10 ms
        </Button>
        <input
          type="number"
          step={10}
          aria-label="Donor shift in milliseconds"
          value={shiftMs}
          onChange={(event) => {
            const next = Math.round(Number(event.target.value))
            if (Number.isFinite(next)) setShiftMs(next)
          }}
          className="w-24 rounded-md border border-ink-700 bg-ink-950/70 px-2 py-1 font-mono text-sm text-zinc-100 focus:border-accent-500 focus:outline-none"
        />
        <Button
          size="sm"
          variant="secondary"
          aria-label="Donor shift +10 ms"
          onClick={() => setShiftMs((current) => current + 10)}
        >
          +10 ms
        </Button>
        <Button
          size="sm"
          variant="secondary"
          aria-label="Donor shift +100 ms"
          onClick={() => setShiftMs((current) => current + 100)}
        >
          +100 ms
        </Button>
        <span
          data-testid={`sync-bench-shift-${job.id}`}
          className="font-mono text-[11px] text-zinc-300"
        >
          {signedMs(shiftMs)}
        </span>
      </div>

      <div className="space-y-2">
        <div>
          <p className="text-[11px] font-medium text-zinc-400">
            Target tracks (fixed at 0 ms)
          </p>
          <ul className="mt-1 space-y-1">
            {manifest.target_tracks.map((track) => {
              const key = targetKey(track)
              return (
                <li
                  key={key}
                  className="flex flex-wrap items-center gap-2 text-[11px] text-zinc-300"
                >
                  <input
                    type="checkbox"
                    aria-label={`Enable target ${track.stream_index}`}
                    checked={enabledFor(key)}
                    onChange={() => toggleEnabled(key)}
                  />
                  <span>{trackLabel(track.language, track.stream_index)}</span>
                  <span className="font-mono text-zinc-500">0 ms</span>
                  <Button
                    size="sm"
                    variant="ghost"
                    aria-label={`Mute target ${track.stream_index}`}
                    onClick={() => toggleMute(key)}
                  >
                    {muted.has(key) ? 'Unmute' : 'Mute'}
                  </Button>
                  <Button
                    size="sm"
                    variant="ghost"
                    aria-label={`Solo target ${track.stream_index}`}
                    className={solo === key ? 'text-accent-400' : undefined}
                    onClick={() => toggleSolo(key)}
                  >
                    {solo === key ? 'Unsolo' : 'Solo'}
                  </Button>
                  <audio
                    ref={(element) => {
                      if (element) audioRefs.current.set(key, element)
                      else audioRefs.current.delete(key)
                    }}
                    data-testid={`sync-bench-target-${track.stream_index}`}
                    src={track.url}
                    muted={!audibleFor(key)}
                    onError={handleMediaError}
                    preload="auto"
                  />
                </li>
              )
            })}
          </ul>
        </div>

        <div>
          <p className="text-[11px] font-medium text-zinc-400">Donor tracks</p>
          <ul className="mt-1 space-y-1">
            {manifest.donor_tracks.map((track) => {
              const key = donorKey(track)
              const mapped = donorTimeSec(
                playheadSec,
                manifest.donor_lead_ms,
                shiftMs,
                donorSampleLenMs(manifest, key),
              )
              return (
                <li
                  key={key}
                  className="flex flex-wrap items-center gap-2 text-[11px] text-zinc-300"
                >
                  <input
                    type="checkbox"
                    aria-label={`Enable donor ${track.track_id}`}
                    checked={enabledFor(key)}
                    onChange={() => toggleEnabled(key)}
                  />
                  <span>{trackLabel(track.language, track.track_id)}</span>
                  <span className="font-mono text-zinc-500">
                    {mapped.timeSec.toFixed(3)} s
                  </span>
                  {mapped.clamped && (
                    <span className="text-amber-300">
                      No donor audio at this point
                    </span>
                  )}
                  <Button
                    size="sm"
                    variant="ghost"
                    aria-label={`Mute donor ${track.track_id}`}
                    onClick={() => toggleMute(key)}
                  >
                    {muted.has(key) ? 'Unmute' : 'Mute'}
                  </Button>
                  <Button
                    size="sm"
                    variant="ghost"
                    aria-label={`Solo donor ${track.track_id}`}
                    className={solo === key ? 'text-accent-400' : undefined}
                    onClick={() => toggleSolo(key)}
                  >
                    {solo === key ? 'Unsolo' : 'Solo'}
                  </Button>
                  <audio
                    ref={(element) => {
                      if (element) audioRefs.current.set(key, element)
                      else audioRefs.current.delete(key)
                    }}
                    data-testid={`sync-bench-donor-${track.track_id}`}
                    src={track.url}
                    muted={!audibleFor(key)}
                    onError={handleMediaError}
                    preload="auto"
                  />
                </li>
              )
            })}
          </ul>
        </div>
      </div>

      <div className="flex flex-wrap items-center gap-2">
        <Button
          size="sm"
          disabled={!videoReady || submitHint.isPending || mediaError !== null}
          onClick={submit}
        >
          {submitHint.isPending ? 'Submitting…' : 'Submit hint at playhead'}
        </Button>
        <span className="text-[11px] text-zinc-500">
          Film {filmTimeMs} ms · shift {signedMs(shiftMs)}
        </span>
      </div>
    </>
  )
}

/**
 * The sync bench (#253, ADR-0030): it fetches the review row's disposable
 * sample and hands a ready manifest to the player. A generating cache shows a
 * spinner and polls; a failure shows the server's sentence and leaves the P1
 * numeric form as the fallback. Nothing autoplays.
 *
 * `onPreviewUnavailable` lets the page reopen the numeric form when the media
 * itself cannot be played. Submit feedback stays the P1 page path: the bench
 * hands its answer to `onFeedback` and does not own a second copy of it.
 */
export function SyncBench({
  job,
  startAtFilmMs,
  onFeedback,
  onPreviewUnavailable,
  onPreviewRecovered,
}: {
  job: MuxQueueItem
  /** The row's anchor checkpoint, opened once the video metadata is ready. */
  startAtFilmMs?: number
  /** The one submit feedback path; the page keeps it after the row unmounts. */
  onFeedback?: (feedback: { local?: HintLocal; error?: string }) => void
  onPreviewUnavailable?: (message: string) => void
  /** Told when a manifest lands, so a stale page notice can be cleared. */
  onPreviewRecovered?: () => void
}) {
  const preview = usePreview(job.id, 0, true)
  const manifest = preview.data?.state === 'ready' ? preview.data.manifest : null
  const retryPreview = () => {
    void preview.refetch()
  }

  // A fetch error or a failed generation is the same dead end: the row must
  // reopen the numeric form. The callbacks live in a ref so the effect does not
  // re-fire just because the parent passed a fresh inline function.
  const previewProblem =
    preview.error != null
      ? `Could not load the bench preview: ${preview.error.message}`
      : preview.data?.state === 'failed'
        ? `Could not prepare the bench preview: ${preview.data.error}`
        : null
  const callbacks = useRef({ onPreviewUnavailable, onPreviewRecovered })
  useEffect(() => {
    callbacks.current = { onPreviewUnavailable, onPreviewRecovered }
  })
  useEffect(() => {
    if (previewProblem) callbacks.current.onPreviewUnavailable?.(previewProblem)
  }, [previewProblem])
  const manifestReady = manifest !== null
  useEffect(() => {
    // dataUpdatedAt also changes on a successful Retry that returns the same
    // manifest, which is how a media-error notice is cleared.
    if (manifestReady) callbacks.current.onPreviewRecovered?.()
  }, [manifestReady, preview.dataUpdatedAt])

  return (
    <section
      data-testid={`sync-bench-${job.id}`}
      className="mt-2 space-y-3 rounded-lg border border-amber-500/20 bg-amber-500/5 p-3"
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="text-[11px] font-medium text-amber-200">Bench</span>
        <Link to="/sync" className="text-[11px] text-accent-400 hover:underline">
          Open in Sync Studio
        </Link>
      </div>

      {preview.isLoading && <Spinner label="Loading bench preview" />}
      {preview.error && (
        <Alert tone="warning">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span data-testid={`sync-bench-load-error-${job.id}`}>
              Could not load the bench preview: {preview.error.message}
            </span>
            <Button size="sm" variant="secondary" onClick={retryPreview}>
              Retry preview
            </Button>
          </div>
        </Alert>
      )}
      {preview.data?.state === 'generating' && (
        <div data-testid={`sync-bench-preparing-${job.id}`}>
          <Spinner label="Preparing sample…" />
        </div>
      )}
      {preview.data?.state === 'failed' && (
        <Alert tone="warning">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span data-testid={`sync-bench-failed-${job.id}`}>
              Could not prepare the bench preview: {preview.data.error}
            </span>
            <Button size="sm" variant="secondary" onClick={retryPreview}>
              Retry preview
            </Button>
          </div>
        </Alert>
      )}

      {manifest && (
        <BenchPlayer
          key={`${job.id}:${job.hint_count}:${Math.round(job.calculated_offset_ms)}`}
          job={job}
          manifest={manifest}
          startAtFilmMs={startAtFilmMs}
          onRetry={retryPreview}
          onFeedback={onFeedback}
          onPreviewUnavailable={onPreviewUnavailable}
        />
      )}
    </section>
  )
}
