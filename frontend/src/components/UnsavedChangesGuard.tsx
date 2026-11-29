import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import { Button } from './ui'

type Pending = { kind: 'link' | 'history'; to: string }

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
export function UnsavedChangesGuard({ dirty }: { dirty: boolean }) {
  const location = useLocation()
  const navigate = useNavigate()
  const [pending, setPending] = useState<Pending | null>(null)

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
      setPending({ kind: 'link', to: url.pathname + url.search + url.hash })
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
      setPending((current) =>
        current?.kind === 'history' && current.to === dest
          ? current
          : { kind: 'history', to: dest },
      )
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

  const stay = () => setPending(null)
  const leave = () => {
    const next = pending
    setPending(null)
    if (next) navigate(next.to)
  }

  if (!pending) return null
  return <UnsavedChangesDialog onStay={stay} onLeave={leave} />
}

/**
 * Two actions only: Stay (default) and Leave. Enter and Escape both resolve to
 * Stay on purpose — the destructive action never sits on the default key path;
 * Leave is reached by a click on the button.
 */
function UnsavedChangesDialog({
  onStay,
  onLeave,
}: {
  onStay: () => void
  onLeave: () => void
}) {
  const dialogRef = useRef<HTMLDivElement>(null)

  // Stay is the default action, so it takes focus as the dialog opens.
  useEffect(() => {
    dialogRef.current?.querySelector('button')?.focus()
  }, [])

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 p-4">
      <div
        ref={dialogRef}
        role="dialog"
        aria-modal="true"
        aria-label="Unsaved changes"
        onKeyDown={(event) => {
          if (event.key === 'Escape' || event.key === 'Enter') {
            event.preventDefault()
            onStay()
          }
        }}
        className="w-full max-w-sm rounded-xl border border-ink-700 bg-ink-900 shadow-2xl"
      >
        <header className="border-b border-ink-800 px-5 py-3">
          <h2 className="text-sm font-semibold text-zinc-100">Unsaved changes</h2>
        </header>

        <div className="space-y-4 px-5 py-4">
          <p className="text-sm text-zinc-300">
            Leaving Settings discards the unsaved edits on this page.
          </p>

          <div className="flex justify-end gap-2">
            <Button type="button" variant="secondary" size="sm" onClick={onStay}>
              Stay
            </Button>
            <Button type="button" variant="ghost" size="sm" onClick={onLeave}>
              Leave
            </Button>
          </div>
        </div>
      </div>
    </div>
  )
}
