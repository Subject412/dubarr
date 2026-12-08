import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import type { SettingsChangeGroup } from '../lib/settings-diff'
import { useFocusTrap } from './useFocusTrap'
import { Alert, Button } from './ui'

type Pending = { kind: 'link' | 'history'; to: string }

type UnsavedChangesGuardProps = {
  dirty: boolean
  /** Every changed field grouped by card, snapshotted when the dialog opens. */
  getChanges: () => SettingsChangeGroup[]
  /** Saves every dirty form in registry order; rejects naming the failed card. */
  saveAll: (onSaving: (sectionTitle: string) => void) => Promise<void>
}

/**
 * Asked before the Settings page is left with unsaved edits. Mounted by the
 * page itself, so its document listeners are gone the moment the page unmounts
 * and no other route is affected.
 *
 * In-app links are blocked in the capture phase, before React's root listener
 * reads them, so the route never changes and the page (and its drafts) stays
 * mounted. Browser back/forward is undone by restoring the URL and re-asserting
 * the current location on the router, because `BrowserRouter` has already read
 * the popstate destination by the time this listener runs.
 */
export function UnsavedChangesGuard({
  dirty,
  getChanges,
  saveAll,
}: UnsavedChangesGuardProps) {
  const location = useLocation()
  const navigate = useNavigate()
  const [pending, setPending] = useState<Pending | null>(null)
  // The destination is read when the dialog resolves, not when it opened: a
  // Back pressed while Save and leave is in flight takes over.
  const pendingRef = useRef<Pending | null>(null)

  const hereRef = useRef('')
  const pathRef = useRef('')

  // The refs are written after commit, never during render. Both listeners run
  // later still (a click or a popstate after the layout effect), so they always
  // read the committed location.
  useLayoutEffect(() => {
    hereRef.current = location.pathname + location.search + location.hash
    pathRef.current = location.pathname
  }, [location])

  // One effect per concern. Each is registered only while dirty, so a clean
  // page has no listeners at all.
  useEffect(() => {
    if (!dirty) return

    const onClick = (event: MouseEvent) => {
      if (event.defaultPrevented) return
      if (event.button !== 0) return
      if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
      if (!(event.target instanceof Element)) return
      const anchor = event.target.closest('a[href]')
      if (!(anchor instanceof HTMLAnchorElement)) return
      // A download keeps the draft in this tab; so does a new tab.
      if (anchor.hasAttribute('download')) return
      const target = anchor.getAttribute('target')
      if (target !== null && target !== '_self') return
      if ((anchor.getAttribute('rel') ?? '').split(/\s+/).includes('external')) return
      let url: URL
      try {
        url = new URL(anchor.href, window.location.href)
      } catch {
        return
      }
      if (url.origin !== window.location.origin) return
      // Category links and same-page hashes never leave the page.
      if (url.pathname === pathRef.current) return

      event.preventDefault()
      event.stopPropagation()
      const next: Pending = { kind: 'link', to: url.pathname + url.search + url.hash }
      pendingRef.current = next
      setPending(next)
    }

    const onPopState = () => {
      const dest = window.location.pathname + window.location.search + window.location.hash
      // Only a different pathname leaves the page: a section (`?section=…`) or
      // hash move never remounts it, so neither may prompt.
      if (window.location.pathname === pathRef.current) return
      // The router subscribed to popstate before this listener and has already
      // queued the destination, so restoring the URL alone is not enough: both
      // the URL and the router must be put back, or the page unmounts and the
      // drafts die. Always undo — with the dialog already up the second Back
      // must not commit either.
      window.history.pushState(window.history.state, '', hereRef.current)
      navigate(hereRef.current, { replace: true })
      // A Back is the newer intent even when a link click opened the dialog, so
      // it replaces the link's destination instead of being swallowed by it.
      const current = pendingRef.current
      const next: Pending =
        current?.kind === 'history' && current.to === dest
          ? current
          : { kind: 'history', to: dest }
      pendingRef.current = next
      setPending(next)
    }

    document.addEventListener('click', onClick, true)
    window.addEventListener('popstate', onPopState)
    return () => {
      document.removeEventListener('click', onClick, true)
      window.removeEventListener('popstate', onPopState)
    }
  }, [dirty, navigate])

  useEffect(() => {
    if (!dirty) return
    const onBeforeUnload = (event: BeforeUnloadEvent) => {
      event.preventDefault()
      event.returnValue = ''
    }
    window.addEventListener('beforeunload', onBeforeUnload)
    return () => window.removeEventListener('beforeunload', onBeforeUnload)
  }, [dirty])

  const stay = () => {
    pendingRef.current = null
    setPending(null)
  }
  const leave = () => {
    const next = pendingRef.current
    pendingRef.current = null
    setPending(null)
    if (next) navigate(next.to)
  }

  if (!pending) return null
  return (
    <UnsavedChangesDialog
      getChanges={getChanges}
      saveAll={saveAll}
      onStay={stay}
      onLeave={leave}
    />
  )
}

/**
 * The bespoke unsaved panel: a scrollable list of changed fields grouped by
 * card, with three actions. Stay is the default and owns Enter/Escape on
 * purpose — the destructive and the saving actions are reached by a click.
 * `ConfirmDialog` is frozen to two actions and no footer slot, so this keeps
 * its own layout and borrows only `useFocusTrap` for focus, Escape and the
 * scroll lock.
 */
function UnsavedChangesDialog({
  getChanges,
  saveAll,
  onStay,
  onLeave,
}: {
  getChanges: () => SettingsChangeGroup[]
  saveAll: (onSaving: (sectionTitle: string) => void) => Promise<void>
  onStay: () => void
  onLeave: () => void
}) {
  const panelRef = useRef<HTMLDivElement>(null)
  // Snapshotted on open: the panel is modal, so no draft can change under it.
  const [groups] = useState(getChanges)
  const [busy, setBusy] = useState(false)
  const [savingSection, setSavingSection] = useState('')
  const [error, setError] = useState('')

  useFocusTrap(true, panelRef, {
    onEscape: () => {
      if (!busy) onStay()
    },
  })

  const saveLabel = savingSection === '' ? 'Saving…' : `Saving ${savingSection}…`

  const saveAndLeave = async () => {
    setBusy(true)
    setError('')
    try {
      await saveAll(setSavingSection)
      onLeave()
    } catch (err) {
      setError(err instanceof Error ? err.message : 'could not save the unsaved changes')
      setBusy(false)
      setSavingSection('')
    }
  }

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 p-4">
      <div
        ref={panelRef}
        role="dialog"
        aria-modal="true"
        aria-label="Unsaved changes"
        tabIndex={-1}
        onKeyDown={(event) => {
          // Stay is the default action: a focused button must not make Enter
          // save or discard. Escape comes from the focus trap.
          if (event.key !== 'Enter') return
          event.preventDefault()
          if (!busy) onStay()
        }}
        className="flex max-h-[85vh] w-full max-w-md flex-col rounded-xl border border-ink-700 bg-ink-900 shadow-2xl outline-none"
      >
        <header className="shrink-0 border-b border-ink-800 px-5 py-3">
          <h2 className="text-sm font-semibold text-zinc-100">Unsaved changes</h2>
        </header>

        <div className="min-h-0 flex-1 space-y-4 overflow-y-auto px-5 py-4">
          {groups.length === 0 ? (
            <p className="text-sm text-zinc-300">
              Leaving Settings discards the unsaved edits on this page.
            </p>
          ) : (
            groups.map((group) => (
              <section key={group.key} className="space-y-1.5">
                <h3 className="text-xs font-semibold uppercase tracking-wider text-zinc-400">
                  {group.title}
                </h3>
                <ul className="space-y-1">
                  {group.rows.map((row, index) => (
                    <li
                      key={`${row.label}-${index}`}
                      className="text-sm leading-relaxed text-zinc-300"
                    >
                      <span className="text-zinc-400">{row.label}: </span>
                      <span>{row.before}</span>
                      <span aria-hidden="true"> → </span>
                      <span className="text-zinc-100">{row.after}</span>
                    </li>
                  ))}
                </ul>
              </section>
            ))
          )}

          {error !== '' && <Alert>{error}</Alert>}
        </div>

        <footer className="flex shrink-0 flex-wrap justify-end gap-2 border-t border-ink-800 px-5 py-3">
          <Button type="button" variant="secondary" size="sm" onClick={onStay} disabled={busy}>
            Stay
          </Button>
          <Button type="button" variant="ghost" size="sm" onClick={onLeave} disabled={busy}>
            Discard and leave
          </Button>
          {groups.length > 0 && (
            <Button
              type="button"
              size="sm"
              onClick={() => void saveAndLeave()}
              disabled={busy}
              aria-busy={busy ? true : undefined}
            >
              {busy ? saveLabel : 'Save and leave'}
            </Button>
          )}
        </footer>
        <span className="sr-only" aria-live="polite">
          {busy ? saveLabel : ''}
        </span>
      </div>
    </div>
  )
}
