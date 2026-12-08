import { act, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useLocation } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import App from '../App'
import { NAV_COLLAPSED_STORAGE_KEY } from '../lib/nav-preference'
import { DESKTOP_NAV_QUERY } from '../lib/use-media-query'
import { jsonResponse, libraryRootsResponse, renderWithProviders } from '../test/helpers'

/** #465: the column preference is per-session and the drawer locks body scroll. */
beforeEach(() => {
  sessionStorage.clear()
  document.body.style.overflow = ''
})

/** Controllable media query so a test can cross the `md` boundary mid-flight. */
function stubMedia(initialDesktop: boolean) {
  let listeners: Array<{ query: string; listener: (event: { matches: boolean }) => void }> = []
  let desktop = initialDesktop
  const matchesFor = (query: string) => (query === DESKTOP_NAV_QUERY ? desktop : false)
  vi.stubGlobal(
    'matchMedia',
    vi.fn((query: string) => ({
      get matches() {
        return matchesFor(query)
      },
      media: query,
      onchange: null,
      dispatchEvent: () => false,
      addEventListener: (_: string, listener: (event: { matches: boolean }) => void) => {
        listeners.push({ query, listener })
      },
      removeEventListener: (_: string, listener: (event: { matches: boolean }) => void) => {
        listeners = listeners.filter((candidate) => candidate.listener !== listener)
      },
      addListener: () => {},
      removeListener: () => {},
    })),
  )
  return {
    setDesktop(next: boolean) {
      desktop = next
      listeners.forEach(({ query, listener }) => listener({ matches: matchesFor(query) }))
    },
  }
}

/** Proves a nav link actually routed, without asserting page content. */
function LocationProbe() {
  const location = useLocation()
  return <div data-testid="location">{location.pathname}</div>
}

function mockAuthenticatedAdmin(): void {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.includes('/api/auth/status')) {
        return jsonResponse({ initialized: true, authenticated: true, keyring_available: true })
      }
      if (url.includes('/api/auth/me')) {
        return jsonResponse({ id: 1, username: 'admin', is_admin: true })
      }
      if (url.includes('/api/library/roots')) {
        return jsonResponse(libraryRootsResponse({ radarr: {} }))
      }
      return jsonResponse({ error: 'not found' }, 404)
    }),
  )
}

describe('AppShell navigation', () => {
  it('shows the admin-only Logs tab', async () => {
    mockAuthenticatedAdmin()
    renderWithProviders(<App />, { route: '/library' })

    // Wait for /api/auth/me: admin-only items appear only once it resolves.
    await screen.findByText('Administrator')
    const links = await screen.findAllByRole('link', { name: /Logs/ })
    expect(links.some((link) => link.getAttribute('href') === '/logs')).toBe(true)
  })

  it('orders the primary routes Library, Donor Queue, Mux Queue, History, Radarr, Sonarr, Sync Studio', async () => {
    mockAuthenticatedAdmin()
    renderWithProviders(<App />, { route: '/library' })

    await screen.findByText('Administrator')
    const aside = screen.getByRole('complementary')
    const hrefs = within(aside)
      .getAllByRole('link')
      .map((link) => link.getAttribute('href'))
    expect(hrefs.slice(0, 7)).toEqual([
      '/vault',
      '/donors',
      '/mux',
      '/history',
      '/library/radarr',
      '/library/sonarr',
      '/sync',
    ])
    // History is the terminal ledger, directly after the live Mux Queue.
    expect(within(aside).getByRole('link', { name: /History/ })).toHaveAttribute(
      'href',
      '/history',
    )
    // The audio archive is the nav's "Library"; the arr mirror is two pages
    // named after the product each reads (#193).
    expect(within(aside).getByRole('link', { name: /Library/ })).toHaveAttribute('href', '/vault')
    expect(within(aside).queryByRole('link', { name: /Audio Vault/ })).not.toBeInTheDocument()
  })

  it('keeps Radarr active on a movie detail route, without an `end` match', async () => {
    mockAuthenticatedAdmin()
    renderWithProviders(<App />, { route: '/library/radarr/1' })

    await screen.findByText('Administrator')
    const aside = screen.getByRole('complementary')
    const radarr = within(aside).getByRole('link', { name: /Radarr/ })
    expect(radarr).toHaveAttribute('aria-current', 'page')
    expect(within(aside).getByRole('link', { name: /Library/ })).not.toHaveAttribute(
      'aria-current',
    )
  })

  it('lands /library on Radarr', async () => {
    mockAuthenticatedAdmin()
    renderWithProviders(<App />, { route: '/library' })

    expect(await screen.findByRole('heading', { name: 'Radarr' })).toBeInTheDocument()
  })

  it('points Donor Queue at /donors, not the retired /queue', async () => {
    mockAuthenticatedAdmin()
    renderWithProviders(<App />, { route: '/library' })

    await screen.findByText('Administrator')
    const aside = screen.getByRole('complementary')
    const donor = within(aside).getByRole('link', { name: /Donor Queue/ })
    expect(donor).toHaveAttribute('href', '/donors')
    expect(within(aside).queryByRole('link', { name: /Approval Queue/ })).not.toBeInTheDocument()
  })
})

describe('AppShell sidebar', () => {
  // #330: the Settings scroll-spy watches `main`, so `main` must be the real
  // scroll container. A viewport-height host plus `min-h-0` on the column and
  // the main region stops the document from scrolling instead.
  it('makes main the scrolling region under a viewport-height shell', async () => {
    mockAuthenticatedAdmin()
    renderWithProviders(<App />, { route: '/library' })

    await screen.findByText('Administrator')

    const main = document.querySelector('main')
    if (main === null) throw new Error('the shell renders no main region')
    expect(main.className).toContain('min-h-0')
    expect(main.className).toContain('overflow-y-auto')

    const column = main.parentElement
    expect(column).not.toBeNull()
    expect(column?.className).toContain('min-h-0')
    // #464: the portalled menu clamps to this column, not the viewport.
    expect(column).toHaveAttribute('data-menu-boundary')

    const host = screen.getByRole('complementary').parentElement
    expect(host).not.toBeNull()
    expect(host?.className).toContain('flex')
    expect(host?.className).toContain('h-dvh')
  })

  it('pins the aside with a viewport-height cap and scrolls the nav internally', async () => {
    mockAuthenticatedAdmin()
    renderWithProviders(<App />, { route: '/library' })

    // Wait for /api/auth/me so the full nav (incl. admin entries) has settled.
    await screen.findByText('Administrator')

    const aside = screen.getByRole('complementary')
    expect(aside.className).toContain('md:sticky')
    expect(aside.className).toContain('md:top-0')
    expect(aside.className).toContain('md:h-dvh')
    expect(aside.className).toContain('md:self-start')
    // #465: the nav has an explicit layer below the drawer/menu stack.
    expect(aside.className).toContain('z-30')

    // The nav must be able to shrink below its content and scroll on short viewports.
    const nav = within(aside).getByRole('navigation')
    expect(nav.className).toContain('min-h-0')
    expect(nav.className).toContain('overflow-y-auto')
  })
})

describe('AppShell top bar', () => {
  it('labels the admin role by name instead of repeating the username', async () => {
    mockAuthenticatedAdmin()
    renderWithProviders(<App />, { route: '/library' })

    expect(await screen.findByRole('heading', { name: 'Radarr' })).toBeInTheDocument()
    expect(
      screen.getByText(
        'Movies from Radarr, one tab per root folder. Dubarr mirrors this library read-only.',
      ),
    ).toBeInTheDocument()
    expect(await screen.findByText('Administrator')).toBeInTheDocument()
    // The username badge stays, but the bare role badge no longer duplicates it.
    expect(screen.getAllByText('admin')).toHaveLength(1)
  })
})

describe('navigation toggle (#465)', () => {
  const labelledPages = [
    'Library',
    'Donor Queue',
    'Mux Queue',
    'History',
    'Radarr',
    'Sonarr',
    'Sync Studio',
    'Settings',
  ]

  it('shows the sticky column by default and labels the button with its state', async () => {
    mockAuthenticatedAdmin()
    renderWithProviders(<App />, { route: '/library' })

    await screen.findByText('Administrator')
    const button = screen.getByRole('button', { name: 'Close navigation' })
    expect(button).toHaveAttribute('aria-expanded', 'true')
    expect(button).toHaveAttribute('aria-controls', 'app-sidebar-nav')

    const aside = screen.getByRole('complementary')
    expect(within(aside).getByRole('navigation')).toHaveAttribute('id', 'app-sidebar-nav')
  })

  it('hides the column without a gutter and remembers it for the session', async () => {
    const user = userEvent.setup()
    mockAuthenticatedAdmin()
    const first = renderWithProviders(<App />, { route: '/library' })

    await screen.findByText('Administrator')
    await user.click(screen.getByRole('button', { name: 'Close navigation' }))

    expect(screen.queryByRole('complementary')).toBeNull()
    const hidden = screen.getByRole('button', { name: 'Open navigation' })
    expect(hidden).toHaveAttribute('aria-expanded', 'false')
    expect(sessionStorage.getItem(NAV_COLLAPSED_STORAGE_KEY)).toBe('1')

    // A remount in the same browser session stays collapsed.
    first.unmount()
    renderWithProviders(<App />, { route: '/library' })
    await screen.findByText('Administrator')
    expect(screen.queryByRole('complementary')).toBeNull()

    await user.click(screen.getByRole('button', { name: 'Open navigation' }))
    expect(screen.getByRole('complementary')).toBeInTheDocument()
    expect(sessionStorage.getItem(NAV_COLLAPSED_STORAGE_KEY)).toBe('0')
  })

  it('opens an overlay drawer with every page below md', async () => {
    stubMedia(false)
    const user = userEvent.setup()
    mockAuthenticatedAdmin()
    renderWithProviders(<App />, { route: '/library' })

    await screen.findByText('Administrator')
    expect(screen.queryByRole('complementary')).toBeNull()

    const button = screen.getByRole('button', { name: 'Open navigation' })
    expect(button).toHaveAttribute('aria-expanded', 'false')
    expect(button).toHaveAttribute('aria-controls', 'app-nav-drawer')
    expect(screen.queryByRole('dialog')).toBeNull()

    await user.click(button)
    const dialog = await screen.findByRole('dialog', { name: 'Navigation' })
    expect(dialog.contains(document.activeElement)).toBe(true)
    expect(document.body.style.overflow).toBe('hidden')
    for (const name of labelledPages) {
      expect(within(dialog).getByRole('link', { name })).toBeInTheDocument()
    }
  })

  it('closes on Escape, the backdrop and a nav link, returning focus', async () => {
    stubMedia(false)
    const user = userEvent.setup()
    mockAuthenticatedAdmin()
    renderWithProviders(
      <>
        <App />
        <LocationProbe />
      </>,
      { route: '/library' },
    )

    await screen.findByText('Administrator')
    const button = screen.getByRole('button', { name: 'Open navigation' })

    await user.click(button)
    await screen.findByRole('dialog', { name: 'Navigation' })
    await user.keyboard('{Escape}')
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(document.body.style.overflow).toBe('')
    expect(document.activeElement).toBe(button)

    await user.click(button)
    await screen.findByRole('dialog', { name: 'Navigation' })
    await user.click(screen.getByTestId('nav-backdrop'))
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(document.body.style.overflow).toBe('')
    expect(document.activeElement).toBe(button)

    await user.click(button)
    const reopened = await screen.findByRole('dialog', { name: 'Navigation' })
    await user.click(within(reopened).getByRole('link', { name: 'History' }))
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(screen.getByTestId('location')).toHaveTextContent('/history')
  })

  it('traps focus inside the drawer', async () => {
    stubMedia(false)
    const user = userEvent.setup()
    mockAuthenticatedAdmin()
    renderWithProviders(<App />, { route: '/library' })

    await screen.findByText('Administrator')
    await user.click(screen.getByRole('button', { name: 'Open navigation' }))
    const dialog = await screen.findByRole('dialog', { name: 'Navigation' })

    const links = within(dialog).getAllByRole('link')
    const last = links[links.length - 1]
    last.focus()
    await user.tab()
    expect(within(dialog).getByRole('button', { name: 'Close' })).toHaveFocus()
  })

  it('closes the drawer when crossing md and does not reopen it', async () => {
    const media = stubMedia(false)
    const user = userEvent.setup()
    mockAuthenticatedAdmin()
    renderWithProviders(<App />, { route: '/library' })

    await screen.findByText('Administrator')
    await user.click(screen.getByRole('button', { name: 'Open navigation' }))
    await screen.findByRole('dialog', { name: 'Navigation' })

    act(() => media.setDesktop(true))
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(screen.getByRole('complementary')).toBeInTheDocument()

    act(() => media.setDesktop(false))
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(screen.queryByRole('complementary')).toBeNull()
  })
})

describe('AppShell brand mark', () => {
  it('shows the decorative logo instead of the old "D" chip', async () => {
    mockAuthenticatedAdmin()
    const { container } = renderWithProviders(<App />, { route: '/library' })

    // Wait for /api/auth/me so the whole shell has settled.
    await screen.findByText('Administrator')

    // The purple "D" chip is gone: no element in the chrome renders a bare "D".
    const aside = screen.getByRole('complementary')
    // The shell's top bar is the first <header> in the document; the page
    // headers rendered inside <main> come after it.
    const header = container.querySelector<HTMLElement>('header')
    if (header === null) throw new Error('the shell renders no top bar')
    expect(within(aside).queryByText('D')).toBeNull()
    expect(within(header).queryByText('D')).toBeNull()

    // The sidebar mark and the mobile-only mark, both decorative (alt="" +
    // aria-hidden) and letterboxed so the wider-than-tall mark never distorts.
    const asideMark = aside.querySelector('img[aria-hidden="true"]')
    expect(asideMark?.getAttribute('src')).toBe('/icon-512.png')
    expect(asideMark?.getAttribute('alt')).toBe('')
    expect(asideMark?.className).toContain('h-8 w-8')
    expect(asideMark?.className).toContain('object-contain')

    const headerMark = header.querySelector('img[aria-hidden="true"]')
    expect(headerMark?.getAttribute('src')).toBe('/icon-512.png')
    expect(headerMark?.getAttribute('alt')).toBe('')
    expect(headerMark?.className).toContain('h-7 w-7')
    expect(headerMark?.className).toContain('object-contain')

    // Exactly the two brand marks; the page body adds none.
    expect(
      Array.from(container.querySelectorAll('img')).filter((img) =>
        (img.getAttribute('src') ?? '').endsWith('icon-512.png'),
      ),
    ).toHaveLength(2)
  })
})
