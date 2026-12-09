import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useReducer,
  useRef,
  type ReactNode,
} from 'react'
import { ApiError, api, type WatchFileTrack } from '../lib/api'
import { Button } from './ui'

/**
 * The donor track preview (#467). One provider owns the one `<audio>` and the
 * one session a page may play, so "one at a time" is structural rather than a
 * convention between rows. Opening a track is a GET descriptor and then the
 * GET stream the descriptor names; nothing here writes the row or the donor.
 */

type PreviewPhase = 'loading' | 'playing' | 'paused' | 'ended' | 'error'

type PreviewSession = {
  /** Increments on every open; a stale descriptor may not touch a newer one. */
  token: number
  phase: PreviewPhase
  queueId: number
  streamIndex: number
  /** The window the descriptor named, and its clamped length. */
  fromMs: number
  excerptMs: number
  /** 0 when the container reports no duration: the shifts are then disabled. */
  trackMs: number
  /** Elapsed inside the excerpt, never the film. */
  positionMs: number
  error?: string
}

type PreviewAction =
  | { type: 'OPEN'; token: number; queueId: number; streamIndex: number; fromMs: number }
  | {
      type: 'READY'
      token: number
      fromMs: number
      excerptMs: number
      trackMs: number
    }
  | { type: 'PLAY' }
  | { type: 'PAUSE' }
  | { type: 'TIME'; positionMs: number }
  | { type: 'ENDED' }
  | { type: 'FAILED'; token: number; error: string }
  | { type: 'MEDIA_ERROR'; token: number; message: string }
  | { type: 'STOP' }

const playbackFailed = 'Playback could not start; press play again.'
const mediaFailed = 'The preview could not be played. Press play to retry.'

function previewReducer(
  state: PreviewSession | null,
  action: PreviewAction,
): PreviewSession | null {
  switch (action.type) {
    case 'OPEN':
      return {
        token: action.token,
        phase: 'loading',
        queueId: action.queueId,
        streamIndex: action.streamIndex,
        fromMs: action.fromMs,
        excerptMs: 0,
        trackMs: 0,
        positionMs: 0,
      }
    case 'READY':
      if (!state || state.token !== action.token) return state
      // A descriptor arrival is a fresh start for this session: any sentence an
      // earlier `src` painted is stale, and the phase is "waiting for playing"
      // again rather than whatever the previous stream left behind.
      return {
        ...state,
        phase: 'loading',
        fromMs: action.fromMs,
        excerptMs: action.excerptMs,
        trackMs: action.trackMs,
        positionMs: 0,
        error: undefined,
      }
    case 'PLAY':
      // A media error is terminal until the operator retries.
      if (!state || state.phase === 'error') return state
      return { ...state, phase: 'playing' }
    case 'PAUSE':
      if (!state || state.phase !== 'playing') return state
      return { ...state, phase: 'paused' }
    case 'TIME':
      if (!state) return state
      return {
        ...state,
        positionMs: Math.max(
          0,
          Math.min(action.positionMs, state.excerptMs || action.positionMs),
        ),
      }
    case 'ENDED':
      if (!state) return state
      return { ...state, phase: 'ended', positionMs: state.excerptMs }
    case 'FAILED':
      if (!state || state.token !== action.token) return state
      return { ...state, phase: 'error', error: action.error }
    case 'MEDIA_ERROR':
      // The element's error event carries no session of its own: only the open
      // that attached the failing `src` may paint this session.
      if (!state || state.token !== action.token) return state
      return { ...state, phase: 'error', error: action.message }
    case 'STOP':
      return null
  }
}

type DonorPreviewContextValue = {
  session: PreviewSession | null
  open: (queueId: number, streamIndex: number, fromMs?: number) => void
  toggle: (queueId: number, streamIndex: number) => void
  pause: () => void
  /** Stops the session; with a token, only if that token still owns it. */
  stop: (token?: number) => void
  shift: (deltaMs: number) => void
  seek: (ms: number) => void
}

const DonorPreviewContext = createContext<DonorPreviewContextValue | null>(null)

// oxlint-disable-next-line react/only-export-components -- the provider and its hook share one file by design
export function useDonorPreview(): DonorPreviewContextValue {
  const value = useContext(DonorPreviewContext)
  if (!value) throw new Error('useDonorPreview must be used inside DonorPreviewProvider')
  return value
}

export function DonorPreviewProvider({ children }: { children: ReactNode }) {
  const [session, dispatch] = useReducer(previewReducer, null)
  const audioRef = useRef<HTMLAudioElement | null>(null)
  const tokenRef = useRef(0)
  // The open whose stream the element currently holds. A media event belongs to
  // that open, not to whichever session happens to be open when it fires.
  const mediaTokenRef = useRef(0)
  const requestRef = useRef<AbortController | null>(null)

  // The media element's own events are the only source of playback truth; the
  // reducer ignores a `pause` that is not a pause from `playing`.
  useEffect(() => {
    const audio = audioRef.current
    if (!audio) return
    const onPlaying = () => dispatch({ type: 'PLAY' })
    const onPause = () => dispatch({ type: 'PAUSE' })
    const onEnded = () => dispatch({ type: 'ENDED' })
    const onTime = () => dispatch({ type: 'TIME', positionMs: audio.currentTime * 1000 })
    const onError = () => {
      // Removing `src` on stop makes the browser fire an error; it is not a
      // real failure and must not repaint a session that no longer exists.
      if (!audio.getAttribute('src')) return
      // A `src` left over from the previous open is not this session's failure.
      const token = mediaTokenRef.current
      if (token !== tokenRef.current) return
      audio.pause()
      mediaTokenRef.current = 0
      dispatch({ type: 'MEDIA_ERROR', token, message: mediaFailed })
    }
    audio.addEventListener('playing', onPlaying)
    audio.addEventListener('pause', onPause)
    audio.addEventListener('ended', onEnded)
    audio.addEventListener('timeupdate', onTime)
    audio.addEventListener('error', onError)
    return () => {
      audio.removeEventListener('playing', onPlaying)
      audio.removeEventListener('pause', onPause)
      audio.removeEventListener('ended', onEnded)
      audio.removeEventListener('timeupdate', onTime)
      audio.removeEventListener('error', onError)
    }
  }, [])

  // A route change disposes the whole provider. Without this the descriptor and
  // stream GETs outlive the page, so the server keeps ffmpeg and the row's one
  // slot busy for an excerpt nobody can hear.
  useEffect(() => {
    const audio = audioRef.current
    return () => {
      requestRef.current?.abort()
      requestRef.current = null
      tokenRef.current += 1
      mediaTokenRef.current = 0
      if (audio) {
        audio.pause()
        audio.removeAttribute('src')
        audio.load()
      }
    }
  }, [])

  const open = useCallback((queueId: number, streamIndex: number, fromMs = 0) => {
    const token = tokenRef.current + 1
    tokenRef.current = token
    requestRef.current?.abort()
    const controller = new AbortController()
    requestRef.current = controller
    audioRef.current?.pause()
    dispatch({ type: 'OPEN', token, queueId, streamIndex, fromMs })

    api
      .donorTrackPreview(queueId, streamIndex, fromMs, undefined, controller.signal)
      .then((preview) => {
        if (token !== tokenRef.current) return
        const audio = audioRef.current
        if (!audio) return
        // The element now belongs to this open; an error it raises from here on
        // is this session's own.
        mediaTokenRef.current = token
        audio.src = preview.url
        audio.currentTime = 0
        dispatch({
          type: 'READY',
          token,
          fromMs: preview.from_ms,
          excerptMs: preview.excerpt_ms,
          trackMs: preview.track_ms,
        })
        void audio.play().catch(() => {
          if (token !== tokenRef.current) return
          dispatch({ type: 'FAILED', token, error: playbackFailed })
        })
      })
      .catch((error: unknown) => {
        // An abort is our own replacement, not a sentence for the operator.
        if (token !== tokenRef.current || controller.signal.aborted) return
        // The refused window's predecessor must not keep playing under an error
        // banner: the operator asked for a different excerpt.
        const audio = audioRef.current
        if (audio) {
          audio.pause()
          audio.removeAttribute('src')
          audio.load()
        }
        mediaTokenRef.current = 0
        dispatch({
          type: 'FAILED',
          token,
          error: error instanceof ApiError ? error.message : 'The preview could not be loaded.',
        })
      })
  }, [])

  const pause = useCallback(() => {
    audioRef.current?.pause()
  }, [])

  const stop = useCallback((token?: number) => {
    if (token !== undefined && token !== tokenRef.current) return
    tokenRef.current += 1
    requestRef.current?.abort()
    requestRef.current = null
    dispatch({ type: 'STOP' })
    mediaTokenRef.current = 0
    const audio = audioRef.current
    if (audio) {
      audio.pause()
      audio.removeAttribute('src')
      audio.load()
    }
  }, [])

  const toggle = useCallback(
    (queueId: number, streamIndex: number) => {
      const audio = audioRef.current
      if (!audio) return
      if (
        !session ||
        session.queueId !== queueId ||
        session.streamIndex !== streamIndex ||
        session.phase === 'error'
      ) {
        open(queueId, streamIndex, 0)
        return
      }
      if (session.phase === 'playing') {
        audio.pause()
        return
      }
      if (session.phase === 'loading') return
      if (session.phase === 'ended') audio.currentTime = 0
      void audio.play().catch(() => {
        dispatch({ type: 'FAILED', token: session.token, error: playbackFailed })
      })
    },
    [session, open],
  )

  const shift = useCallback(
    (deltaMs: number) => {
      // A loading window's controls stay enabled (a real `disabled` hands focus
      // to <body> in Chromium and WebKit), so the refusal lives here instead.
      if (!session || session.phase === 'loading' || session.trackMs <= 0) return
      // Keep whole windows: the last one ends at the track's end.
      const lastFrom = Math.max(0, session.trackMs - session.excerptMs)
      const next = Math.min(Math.max(session.fromMs + deltaMs, 0), lastFrom)
      if (next === session.fromMs) return
      open(session.queueId, session.streamIndex, next)
    },
    [session, open],
  )

  const seek = useCallback(
    (ms: number) => {
      // Same reason as `shift`: the scrub control keeps focus while it waits.
      if (!session || session.phase === 'loading') return
      const audio = audioRef.current
      if (!audio) return
      const clamped = Math.min(Math.max(ms, 0), session.excerptMs)
      if (audio.seekable && audio.seekable.length > 0) {
        audio.currentTime = clamped / 1000
        return
      }
      // A live WebM may not be seekable yet: ask for a new excerpt that starts
      // where the operator dropped the head instead of pretending to scrub.
      // Whole windows only, clamped to the track's end like a shift; a drop that
      // lands on the window already loaded has nothing to ask for.
      const lastFrom = session.trackMs > 0 ? Math.max(0, session.trackMs - session.excerptMs) : 0
      const next = Math.min(Math.max(session.fromMs + clamped, 0), lastFrom)
      if (next === session.fromMs) return
      open(session.queueId, session.streamIndex, next)
    },
    [session, open],
  )

  const value = useMemo(
    () => ({ session, open, toggle, pause, stop, shift, seek }),
    [session, open, toggle, pause, stop, shift, seek],
  )

  return (
    <DonorPreviewContext.Provider value={value}>
      {children}
      <audio ref={audioRef} preload="none" data-testid="donor-preview-audio" hidden />
    </DonorPreviewContext.Provider>
  )
}

/** Seconds within the excerpt as m:ss; the film clock never appears here. */
function formatClock(ms: number): string {
  const total = Math.max(0, Math.floor(ms / 1000))
  return `${Math.floor(total / 60)}:${String(total % 60).padStart(2, '0')}`
}

function trackName(track: WatchFileTrack): string {
  return track.language || 'untagged'
}

/** One play/pause control per audio track; it never wraps the language picker. */
export function TrackPreviewControl({
  queueId,
  track,
}: {
  queueId: number
  track: WatchFileTrack
}) {
  const { session, toggle } = useDonorPreview()
  const active =
    session !== null &&
    session.queueId === queueId &&
    session.streamIndex === track.stream_index
  const playing = active && session.phase === 'playing'
  return (
    <Button
      variant="secondary"
      size="sm"
      data-testid={`track-preview-${track.stream_index}`}
      aria-label={`${playing ? 'Pause' : 'Play'} preview of track ${track.stream_index} (${trackName(track)})`}
      onClick={() => toggle(queueId, track.stream_index)}
    >
      {playing ? 'Pause' : 'Play'}
    </Button>
  )
}

/**
 * The spanned player row under the active track. It unmounts with the detail
 * panel or the row, and its cleanup stops the session only when its own token
 * still owns it — a newer track's session is never killed by an old row.
 */
export function TrackPreviewPlayer({
  queueId,
  track,
  columns,
}: {
  queueId: number
  track: WatchFileTrack
  columns: number
}) {
  const { session, stop, shift, seek, open } = useDonorPreview()
  const token = session?.token
  useEffect(() => {
    return () => {
      if (token !== undefined) stop(token)
    }
  }, [stop, token])

  if (
    !session ||
    session.queueId !== queueId ||
    session.streamIndex !== track.stream_index
  ) {
    return null
  }

  const index = track.stream_index
  const label = trackName(track)
  const groupLabel = `Preview of track ${index} (${label})`
  const loading = session.phase === 'loading'
  const statusText =
    session.phase === 'loading'
      ? 'Loading preview…'
      : session.phase === 'error'
        ? ''
        : 'Preview ready.'
  const lastFrom = session.trackMs > 0 ? Math.max(0, session.trackMs - session.excerptMs) : 0
  // Busy and out-of-window are exposed with `aria-disabled`, never `disabled`:
  // these are the controls the operator activates, and disabling a focused one
  // moves focus to <body> in Chromium and WebKit. The handlers refuse instead.
  const backwardBlocked = loading || session.trackMs <= 0 || session.fromMs <= 0
  const forwardBlocked = loading || session.trackMs <= 0 || session.fromMs >= lastFrom

  return (
    <tr data-testid={`donor-preview-player-${index}`}>
      <td colSpan={columns} className="py-2">
        <div role="group" aria-label={groupLabel} className="flex flex-col gap-2">
          <p
            role="status"
            aria-live="polite"
            aria-atomic="true"
            data-testid={`donor-preview-status-${index}`}
            className={statusText ? 'text-xs text-zinc-400' : 'sr-only'}
          >
            {statusText}
          </p>
          {session.phase === 'error' && (
            <div
              role="alert"
              data-testid={`donor-preview-error-${index}`}
              className="flex flex-wrap items-center gap-2 text-xs text-red-400"
            >
              <span>{session.error}</span>
              <Button
                variant="secondary"
                size="sm"
                onClick={() => open(session.queueId, session.streamIndex, session.fromMs)}
              >
                Retry
              </Button>
            </div>
          )}
          {session.phase !== 'error' && (
            <div className="flex flex-wrap items-center gap-3">
              <input
                type="range"
                min={0}
                max={Math.max(session.excerptMs, 1)}
                step={250}
                value={Math.min(session.positionMs, session.excerptMs)}
                aria-disabled={loading || undefined}
                onChange={(event) => seek(Number(event.currentTarget.value))}
                aria-label={`Seek within preview of track ${index} (${label})`}
                aria-valuetext={`${formatClock(session.positionMs)} of ${formatClock(session.excerptMs)}`}
                className="h-1 w-40 accent-accent-500 aria-disabled:cursor-not-allowed aria-disabled:opacity-60"
              />
              <span
                data-testid={`donor-preview-clock-${index}`}
                className="font-mono text-xs text-zinc-300"
              >
                {formatClock(session.positionMs)} / {formatClock(session.excerptMs)}
              </span>
              {session.fromMs > 0 && (
                <span
                  data-testid={`donor-preview-from-${index}`}
                  className="text-[11px] text-zinc-500"
                >
                  from {formatClock(session.fromMs)}
                </span>
              )}
              <Button
                variant="secondary"
                size="sm"
                aria-label="Back 30 seconds"
                aria-disabled={backwardBlocked || undefined}
                onClick={() => shift(-30_000)}
              >
                −30 s
              </Button>
              <Button
                variant="secondary"
                size="sm"
                aria-label="Forward 30 seconds"
                aria-disabled={forwardBlocked || undefined}
                onClick={() => shift(30_000)}
              >
                +30 s
              </Button>
            </div>
          )}
        </div>
      </td>
    </tr>
  )
}
