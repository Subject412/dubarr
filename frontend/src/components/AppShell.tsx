import { Fragment, useEffect, useRef, useState } from 'react'
import { Link, NavLink, Outlet, useLocation, useNavigate } from 'react-router-dom'
import { useLogout, useMe } from '../lib/hooks'
import { cn } from '../lib/cn'
import {
  resolveSettingsSectionKey,
  SETTINGS_GROUPS,
  settingsSectionsInGroup,
} from '../lib/settings-sections'
import { DESKTOP_NAV_QUERY, useMediaQuery } from '../lib/use-media-query'
import { readNavCollapsed, writeNavCollapsed } from '../lib/nav-preference'
import { AppShellNav, visibleNavItems } from './AppShellNav'
import { NavDrawer } from './NavDrawer'
import { Badge } from './ui'
import { ChangePasswordDialog } from './ChangePasswordDialog'
import { ThemeSelector } from './ThemeSelector'

export function AppShell() {
  const navigate = useNavigate()
  const me = useMe()
  const logout = useLogout()
  const location = useLocation()
  const visibleNav = visibleNavItems(me.data?.is_admin)

  // #465: one header button drives the sticky column at `md`+ (remembered for
  // the browser session) and the overlay drawer below it (never remembered).
  const isDesktop = useMediaQuery(DESKTOP_NAV_QUERY)
  const [desktopNavVisible, setDesktopNavVisible] = useState(() => !readNavCollapsed())
  const [drawerOpen, setDrawerOpen] = useState(false)
  const navButtonRef = useRef<HTMLButtonElement>(null)
  const navExpanded = isDesktop ? desktopNavVisible : drawerOpen
  const navControls = isDesktop ? 'app-sidebar-nav' : 'app-nav-drawer'

  const toggleNavigation = () => {
    if (isDesktop) {
      const next = !desktopNavVisible
      setDesktopNavVisible(next)
      writeNavCollapsed(!next)
    } else {
      setDrawerOpen((open) => !open)
    }
  }

  // A resize across `md` unmounts the drawer (and its focus trap); resizing
  // back must not reopen it.
  // oxlint-disable react/set-state-in-effect
  useEffect(() => {
    if (isDesktop) setDrawerOpen(false)
  }, [isDesktop])
  // oxlint-enable react/set-state-in-effect

  const onSettings = location.pathname === '/settings'
  const sectionParam = new URLSearchParams(location.search).get('section')
  // A legacy `?section=arr.connections` highlights the card that replaced it.
  const activeSection = resolveSettingsSectionKey(sectionParam)

  // `null` follows the route (expanded on /settings, collapsed elsewhere);
  // the chevron overrides it until the next top-level navigation.
  const [manuallyExpanded, setManuallyExpanded] = useState<boolean | null>(null)
  const settingsExpanded = manuallyExpanded ?? onSettings

  // Account menu: the username badge is its trigger.
  const [menuOpen, setMenuOpen] = useState(false)
  const [passwordOpen, setPasswordOpen] = useState(false)
  const menuRef = useRef<HTMLDivElement>(null)

  // Close on outside click and on Escape, as the menu has no backdrop.
  useEffect(() => {
    if (!menuOpen) return
    const onPointerDown = (event: MouseEvent) => {
      if (menuRef.current && !menuRef.current.contains(event.target as Node)) setMenuOpen(false)
    }
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') setMenuOpen(false)
    }
    document.addEventListener('mousedown', onPointerDown)
    document.addEventListener('keydown', onKeyDown)
    return () => {
      document.removeEventListener('mousedown', onPointerDown)
      document.removeEventListener('keydown', onKeyDown)
    }
  }, [menuOpen])

  const signOut = () => {
    logout.mutate(undefined, {
      onSettled: () => navigate('/login', { replace: true }),
    })
  }

  return (
    <div className="flex h-dvh bg-ink-950 text-zinc-200">
      {isDesktop && desktopNavVisible && (
        <aside className="z-30 hidden w-60 shrink-0 flex-col border-r border-ink-800 bg-ink-900 md:sticky md:top-0 md:h-dvh md:flex md:self-start">
          <div className="flex h-16 items-center gap-2 border-b border-ink-800 px-5">
            <img
              src="/icon-512.png"
              alt=""
              aria-hidden="true"
              className="h-8 w-8 object-contain"
            />
            <div>
              <p className="text-sm font-semibold tracking-wide text-zinc-100">Dubarr</p>
              <p className="text-[11px] uppercase tracking-wider text-zinc-500">dubbing sync</p>
            </div>
          </div>
          <AppShellNav
            id="app-sidebar-nav"
            isAdmin={me.data?.is_admin}
            settingsExpanded={settingsExpanded}
            onToggleSettings={() => setManuallyExpanded(!settingsExpanded)}
            activeSection={activeSection}
            onSettings={onSettings}
            onNavigate={() => setManuallyExpanded(null)}
          />
          <div className="border-t border-ink-800 p-4 text-xs text-zinc-500">
            <p>self-hosted</p>
          </div>
        </aside>
      )}

      {!isDesktop && (
        <NavDrawer
          open={drawerOpen}
          onClose={() => setDrawerOpen(false)}
          returnFocusRef={navButtonRef}
        >
          <AppShellNav
            id="app-nav-drawer"
            isAdmin={me.data?.is_admin}
            settingsExpanded={settingsExpanded}
            onToggleSettings={() => setManuallyExpanded(!settingsExpanded)}
            activeSection={activeSection}
            onSettings={onSettings}
            onNavigate={() => {
              setManuallyExpanded(null)
              setDrawerOpen(false)
            }}
          />
        </NavDrawer>
      )}

      {/* #464: the boundary a portalled row menu clamps to (never under the
          z-30 nav). When the column is absent this element spans the viewport. */}
      <div className="flex min-h-0 min-w-0 flex-1 flex-col" data-menu-boundary>
        <header className="flex h-16 items-center justify-between gap-4 border-b border-ink-800 bg-ink-900/70 px-5 backdrop-blur">
          <div className="flex items-center gap-3">
            <button
              ref={navButtonRef}
              type="button"
              aria-label={navExpanded ? 'Close navigation' : 'Open navigation'}
              aria-expanded={navExpanded}
              aria-controls={navControls}
              onClick={toggleNavigation}
              className="-ml-2 inline-flex h-9 w-9 items-center justify-center rounded-md text-zinc-400 hover:bg-ink-800 hover:text-zinc-100 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-400"
            >
              <span aria-hidden="true" className="text-lg leading-none">☰</span>
            </button>
            <img
              src="/icon-512.png"
              alt=""
              aria-hidden="true"
              className="h-7 w-7 object-contain md:hidden"
            />
            <h1 className="text-sm font-semibold tracking-wide text-zinc-200">Dubarr</h1>
          </div>
          <div className="flex items-center gap-3">
            <div className="relative" ref={menuRef}>
              <button
                type="button"
                aria-expanded={menuOpen}
                aria-controls="account-menu"
                onClick={() => setMenuOpen((open) => !open)}
                className="inline-flex items-center gap-1 rounded-full border border-ink-600 bg-ink-800 px-2.5 py-0.5 text-xs font-medium text-zinc-300 hover:bg-ink-700 hover:text-zinc-100 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-400"
              >
                {me.data?.username ?? 'signed in'}
                <span aria-hidden className={cn('text-[10px] transition-transform', menuOpen && 'rotate-180')}>
                  ▾
                </span>
              </button>
              {menuOpen && (
                <div
                  id="account-menu"
                  role="group"
                  aria-label="Account menu"
                  className="absolute right-0 z-40 mt-2 w-72 max-w-[calc(100vw-2rem)] rounded-lg border border-ink-700 bg-ink-800 p-3 shadow-2xl"
                >
                  {/* A <select> is not a legal ARIA menu child, so the panel is
                      a labelled group; Escape and outside click still close it. */}
                  <ThemeSelector />
                  <div className="my-2 border-t border-ink-700" />
                  <button
                    type="button"
                    className="block w-full rounded-md px-3 py-2 text-left text-sm text-zinc-300 hover:bg-ink-700 hover:text-zinc-100"
                    onClick={() => {
                      setMenuOpen(false)
                      setPasswordOpen(true)
                    }}
                  >
                    Change password
                  </button>
                  <button
                    type="button"
                    disabled={logout.isPending}
                    className="block w-full rounded-md px-3 py-2 text-left text-sm text-zinc-300 hover:bg-ink-700 hover:text-zinc-100 disabled:opacity-60"
                    onClick={() => {
                      setMenuOpen(false)
                      signOut()
                    }}
                  >
                    {logout.isPending ? 'Signing out…' : 'Log out'}
                  </button>
                </div>
              )}
            </div>
            {me.data?.is_admin && (
              // Hidden below `sm` so the hamburger fits a 320 px header; the
              // account button still names the user.
              <span className="hidden sm:inline-flex">
                <Badge tone="accent">Administrator</Badge>
              </span>
            )}
          </div>
        </header>

        <nav className="flex gap-1 overflow-x-auto border-b border-ink-800 bg-ink-900 px-3 py-2 md:hidden">
          {visibleNav.map((item) => (
            <NavLink
              key={item.to}
              to={item.to}
              onClick={() => setManuallyExpanded(null)}
              className={({ isActive }) =>
                cn(
                  'whitespace-nowrap rounded-md px-3 py-1.5 text-xs',
                  isActive ? 'bg-accent-500/10 text-accent-400' : 'text-zinc-400',
                )
              }
            >
              {item.label}
            </NavLink>
          ))}
        </nav>

        {onSettings && (
          <nav
            aria-label="Settings categories"
            className="flex gap-1 overflow-x-auto border-b border-ink-800 bg-ink-900 px-3 pb-2 md:hidden"
          >
            {/* #338: the same four group labels separate the chips. They are
                non-link labels — the row must stay one scrollable line. */}
            {SETTINGS_GROUPS.map((group, index) => (
              <Fragment key={group.key}>
                <span
                  data-settings-group={group.key}
                  className={cn(
                    'whitespace-nowrap py-1 text-[10px] font-semibold uppercase tracking-wider text-zinc-300',
                    index > 0 ? 'border-l border-ink-700 pl-2 pr-1' : 'px-1',
                  )}
                >
                  {group.title}
                </span>
                {settingsSectionsInGroup(group.key).map((section) => (
                  <Link
                    key={section.key}
                    to={`/settings?section=${section.key}`}
                    replace={onSettings}
                    aria-current={activeSection === section.key ? 'page' : undefined}
                    className={cn(
                      'whitespace-nowrap rounded-full border px-3 py-1 text-xs',
                      activeSection === section.key
                        ? 'border-accent-500/40 bg-accent-500/10 text-accent-400'
                        : 'border-ink-700 text-zinc-400',
                    )}
                  >
                    {section.title}
                  </Link>
                ))}
              </Fragment>
            ))}
          </nav>
        )}

        <main className="min-h-0 flex-1 overflow-y-auto p-5 md:p-8">
          <div className="mx-auto w-full max-w-5xl">
            <Outlet />
          </div>
        </main>
      </div>

      {passwordOpen && <ChangePasswordDialog onClose={() => setPasswordOpen(false)} />}
    </div>
  )
}
