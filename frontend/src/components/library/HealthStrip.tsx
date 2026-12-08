import { useCallback, useEffect, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { Button } from '../ui'
import {
  healthState,
  OUTSIDE_ROOTS_LABEL,
  relativeTime,
  type BadgeTone,
  type LibraryKind,
} from '../../lib/library'
import type { LibraryRoot } from '../../lib/api'
import type { LibraryRefresh } from './useLibraryRefresh'

/**
 * Hover affordance for a control the server has disabled mid-pass. A `title`
 * on a disabled button never fires a tooltip, so the wrapper carries it; the
 * wrapper exists only while a pass runs, and the button keeps its own
 * accessible name from its text.
 */
function SyncTooltip({ syncing, children }: { syncing: boolean; children: ReactNode }) {
  // Always mounted, so the button keeps its DOM node and keyboard focus when a
  // pass ends; only the tooltip text is conditional.
  return (
    <span className="inline-flex" title={syncing ? 'Sync in progress' : undefined}>
      {children}
    </span>
  )
}

const toneDot: Record<BadgeTone, string> = {
  neutral: 'bg-zinc-500',
  success: 'bg-emerald-400',
  warning: 'bg-amber-400',
  danger: 'bg-red-400',
  accent: 'bg-accent-400',
  violet: 'bg-violet-400',
}

/**
 * The page's one `Refresh now` control (#343), rendered in `PageHeader`'s
 * `primaryAction` slot. It reads the shared [LibraryRefresh] state, so the
 * pill's popover and this button can never disagree about a running pass.
 */
export function RefreshNow({ refresh }: { refresh: LibraryRefresh }) {
  const { pending, syncing, startRefresh } = refresh
  return (
    <SyncTooltip syncing={syncing}>
      <Button
        variant="secondary"
        size="sm"
        disabled={pending || syncing}
        onClick={() => void startRefresh()}
      >
        {pending ? 'Syncing...' : 'Refresh now'}
      </Button>
    </SyncTooltip>
  )
}

type Position = { top: number; left: number; width: number; maxHeight?: number }

const GAP = 6
const MARGIN = 8

function samePosition(current: Position | null, next: Position): boolean {
  return (
    current != null &&
    current.top === next.top &&
    current.left === next.left &&
    current.width === next.width &&
    current.maxHeight === next.maxHeight
  )
}

/**
 * Anchor the disclosure to the pill and keep it inside the viewport. The panel's
 * natural height (when mounted) decides whether it opens below or flips above;
 * either way the top edge is clamped and the height capped to the space it has.
 */
function measure(trigger: HTMLElement | null, panel: HTMLElement | null): Position | null {
  if (!trigger) return null
  const rect = trigger.getBoundingClientRect()
  const viewportWidth = window.innerWidth || 1024
  const viewportHeight = window.innerHeight || 768
  const width = Math.min(320, viewportWidth - MARGIN * 2)
  const left = Math.min(
    Math.max(rect.right - width, MARGIN),
    Math.max(MARGIN, viewportWidth - width - MARGIN),
  )
  // `scrollHeight` survives a max-height cap; 0 means "not measured yet".
  const height = panel?.scrollHeight ?? 0
  const below = viewportHeight - MARGIN - rect.bottom - GAP
  const above = rect.top - GAP - MARGIN
  const placeAbove = height > below && above > below
  const space = Math.max(placeAbove ? above : below, 0)
  const top = placeAbove
    ? Math.max(MARGIN, rect.top - GAP - height)
    : Math.min(rect.bottom + GAP, Math.max(MARGIN, viewportHeight - MARGIN - height))
  const next: Position = { top, left, width }
  if (height > space) next.maxHeight = space
  return next
}

/**
 * Compact sync health (#343): one header pill (`Radarr · Up to date · 4
 * minutes ago`) whose disclosure holds the facts the old six-line card
 * rendered. Nothing health-derived sits in flow above the table, so the list
 * starts at the same vertical position in every health state.
 *
 * This is a disclosure popover, not the P1 `Menu`: its body is read-only prose,
 * so it is a portalled `role="dialog"` with its own Escape/outside handling and
 * focus return to the pill. The health query and refresh state are owned by
 * [useLibraryRefresh], called once by the page and handed to both header
 * controls.
 */
export function HealthStrip({
  kind,
  roots,
  refresh,
}: {
  kind: LibraryKind
  /** The page's roots read; undefined means it is unavailable, not empty. */
  roots?: LibraryRoot[]
  refresh: LibraryRefresh
}) {
  const { health, note, syncing } = refresh
  const [open, setOpen] = useState(false)
  const [position, setPosition] = useState<Position | null>(null)
  const triggerRef = useRef<HTMLButtonElement>(null)
  const panelRef = useRef<HTMLDivElement>(null)
  const lastNote = useRef<string | null>(null)

  const product = kind === 'radarr' ? 'Radarr' : 'Sonarr'
  const instance = health.data?.instances.find((candidate) => candidate.kind === kind)

  const close = useCallback((returnFocus: boolean) => {
    setOpen(false)
    if (returnFocus) triggerRef.current?.focus()
  }, [])

  // A refusal note is the answer to the click that started the refresh: open
  // the popover so it is seen, without moving focus away from the button.
  useEffect(() => {
    if (note && note !== lastNote.current) {
      setPosition(measure(triggerRef.current, panelRef.current))
      setOpen(true)
    }
    lastNote.current = note
  }, [note])

  const remeasure = useCallback(() => {
    const next = measure(triggerRef.current, panelRef.current)
    if (!next) return
    setPosition((current) => (samePosition(current, next) ? current : next))
  }, [])

  // The pill lives in the page header, which scrolls with the document, and the
  // viewport can resize under the fixed panel: re-anchor while open. The first
  // pass also folds in the panel's real height (the toggle measured before it
  // existed). Cleaned up on close, so a closed disclosure owns no listeners.
  useEffect(() => {
    if (!open) return
    remeasure()
    window.addEventListener('scroll', remeasure, { capture: true, passive: true })
    window.addEventListener('resize', remeasure, { passive: true })
    return () => {
      window.removeEventListener('scroll', remeasure, { capture: true })
      window.removeEventListener('resize', remeasure)
    }
  }, [open, remeasure])

  useEffect(() => {
    if (!open) return
    function onPointerDown(event: PointerEvent) {
      const target = event.target as Node
      if (triggerRef.current?.contains(target) || panelRef.current?.contains(target)) return
      close(true)
    }
    function onKeyDown(event: KeyboardEvent) {
      if (event.key === 'Escape') {
        event.preventDefault()
        close(true)
      }
    }
    document.addEventListener('pointerdown', onPointerDown)
    document.addEventListener('keydown', onKeyDown)
    return () => {
      document.removeEventListener('pointerdown', onPointerDown)
      document.removeEventListener('keydown', onKeyDown)
    }
  }, [open, close])

  const toggle = () => {
    if (open) {
      close(true)
      return
    }
    setPosition(measure(triggerRef.current, panelRef.current))
    setOpen(true)
  }

  const checking = health.isLoading && !health.data
  const unavailable = !instance && !checking
  const state = instance ? healthState(instance, syncing) : null
  const dot = checking || unavailable ? 'bg-zinc-500' : toneDot[state!.tone]

  const parts = instance ? [product, state!.label] : [product, checking ? 'Checking…' : 'Status unavailable']
  if (instance?.last_attempt_at) parts.push(relativeTime(instance.last_attempt_at))
  const label = parts.join(' · ')

  const total = health.data ? (kind === 'radarr' ? health.data.cache_movies : health.data.cache_series) : 0
  const titles =
    kind === 'radarr'
      ? `${total} ${total === 1 ? 'movie' : 'movies'}`
      : `${total} series`
  const inProgress = syncing && !instance?.last_attempt_at

  return (
    <>
      <button
        ref={triggerRef}
        type="button"
        aria-haspopup="dialog"
        aria-expanded={open}
        onClick={toggle}
        className="inline-flex items-center gap-2 rounded-full border border-ink-700 bg-ink-900 px-3 py-1.5 text-xs text-zinc-300 transition-colors hover:bg-ink-800 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-400"
      >
        <span aria-hidden="true" className={`h-2 w-2 shrink-0 rounded-full ${dot}`} />
        <span>{label}</span>
        <span aria-hidden="true" className="text-zinc-500">
          {open ? '▴' : '▾'}
        </span>
      </button>

      {open &&
        position &&
        createPortal(
          <div
            ref={panelRef}
            role="dialog"
            aria-label={`${product} sync health`}
            style={{
              position: 'fixed',
              top: position.top,
              left: position.left,
              width: position.width,
              maxHeight: position.maxHeight,
            }}
            className="z-[55] overflow-y-auto rounded-xl border border-ink-700 bg-ink-800 p-3 text-xs shadow-2xl"
          >
            {health.error && (
              <p className="mb-2 text-red-300" title={health.error.message}>
                Could not read arr sync health: {health.error.message}
              </p>
            )}
            {unavailable && !health.error && (
              <p className="mb-2 text-zinc-400">No {product} sync has been recorded yet.</p>
            )}
            <dl className="space-y-1 text-zinc-500">
              <div className="flex items-center justify-between gap-2">
                <dt>Last attempt</dt>
                <dd
                  className="text-zinc-300"
                  title={
                    instance?.last_attempt_at ?? (syncing ? 'Sync in progress' : 'Never attempted')
                  }
                >
                  {instance == null
                    ? '—'
                    : inProgress
                      ? 'In progress'
                      : relativeTime(instance.last_attempt_at)}
                </dd>
              </div>
              <div className="flex items-center justify-between gap-2">
                <dt>Items seen</dt>
                <dd className="text-zinc-300">{instance?.items_seen ?? '—'}</dd>
              </div>
              <div className="flex items-center justify-between gap-2">
                {/* Titles, not cache rows: 486 films + ~12 400 episode rows
                    would read as 12 909 "titles cached". */}
                <dt>Titles</dt>
                <dd className="text-zinc-300">{health.data ? titles : '—'}</dd>
              </div>
            </dl>

            <div className="mt-2 border-t border-ink-700 pt-2">
              <p className="mb-1 text-[11px] uppercase tracking-wider text-zinc-500">Root folders</p>
              {roots == null ? (
                <p className="text-zinc-400">Root folder counts are unavailable.</p>
              ) : roots.length === 0 ? (
                <p className="text-zinc-400">No root folder is recorded.</p>
              ) : (
                <ul className="space-y-1">
                  {roots.map((root) => (
                    <li
                      key={root.path}
                      className="flex items-center justify-between gap-2"
                      title={root.path || OUTSIDE_ROOTS_LABEL}
                    >
                      <span className="min-w-0 truncate text-zinc-300">
                        {root.path || OUTSIDE_ROOTS_LABEL}
                      </span>
                      <span className="shrink-0 text-zinc-500">
                        {root.titles} {root.titles === 1 ? 'title' : 'titles'}
                      </span>
                    </li>
                  ))}
                </ul>
              )}
            </div>

            {instance?.last_ok === false && instance.last_error && (
              <p className="mt-2 border-t border-ink-700 pt-2 text-red-300" title={instance.last_error}>
                {instance.last_error}
              </p>
            )}

            {note && (
              <p role="status" className="mt-2 border-t border-ink-700 pt-2 text-amber-300">
                {note}
              </p>
            )}
          </div>,
          document.body,
        )}
    </>
  )
}
