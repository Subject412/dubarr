import { act, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useEffect } from 'react'
import { Route, Routes, useLocation, useNavigationType } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { AppShell } from '../components/AppShell'
import {
  SETTINGS_GROUPS,
  SETTINGS_SECTIONS,
  settingsSectionId,
  settingsSectionsInGroup,
} from '../lib/settings-sections'
import { SettingsPage } from '../pages/Settings'
import { isMethod, jsonResponse, renderWithProviders } from '../test/helpers'

const SETTINGS = {
  'storage.paths': {
    watch_dir: '/watch',
    vault_dir: '/vault',
    work_dir: '/work',
  },
  'languages.policy': {
    donor_languages: ['pl', 'en', 'org'],
    target_languages: ['pl', 'org'],
    reference_languages: ['en', 'org'],
    original_language_from_arr: true,
    export_mode: 'rule_based',
  },
  'target.tag_filter': {
    required_filename_tags: ['[ArcA310]'],
    tag_match_mode: 'ANY',
    tag_case_sensitive: false,
    excluded_filename_tags: [],
    enforce_tag_filter: true,
  },
  'sync.defaults': {
    max_offset_sec: 180,
    checkpoint_positions_pct: [10, 25],
    checkpoint_window_sec: 150,
    preview_positions_pct: [10],
    preview_window_sec: 60,
  },
  'security.options': {
    allow_force_tag_override: false,
  },
  'mux.options': { output_mode: 'replace' },
  'watch.options': { scan_interval_sec: 10, stability_check_interval_sec: 4 },
  'arr.radarr.options': { poll_interval_sec: 300, hide_unmonitored_movies: true },
  'arr.sonarr.options': { poll_interval_sec: 300, hide_unmonitored_episodes: true },
}

/** jsdom has no IntersectionObserver; tests drive entries through this stub. */
class FakeIntersectionObserver {
  static instances: FakeIntersectionObserver[] = []
  readonly options: IntersectionObserverInit | undefined
  private callback: IntersectionObserverCallback

  constructor(callback: IntersectionObserverCallback, options?: IntersectionObserverInit) {
    this.callback = callback
    this.options = options
    FakeIntersectionObserver.instances.push(this)
  }

  observe() {}
  unobserve() {}
  disconnect() {}
  takeRecords(): IntersectionObserverEntry[] {
    return []
  }

  emit(entries: Array<{ target: Element; isIntersecting: boolean }>) {
    this.callback(
      entries.map(
        (entry) =>
          ({
            ...entry,
            boundingClientRect: entry.target.getBoundingClientRect(),
            intersectionRatio: entry.isIntersecting ? 1 : 0,
          }) as IntersectionObserverEntry,
      ),
      this as unknown as IntersectionObserver,
    )
  }
}

function mockFetch(): ReturnType<typeof vi.fn> {
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    if (url.includes('/api/auth/me')) {
      return jsonResponse({ id: 1, username: 'admin', is_admin: true })
    }
    if (url.includes('/api/settings') && isMethod(init, 'GET')) {
      return jsonResponse({ settings: SETTINGS })
    }
    if (url.includes('/api/settings') && isMethod(init, 'PUT')) {
      return jsonResponse({ settings: SETTINGS })
    }
    return jsonResponse({ error: 'unexpected' }, 404)
  })
  vi.stubGlobal('fetch', fetchMock)
  return fetchMock
}

function renderShell(route = '/settings') {
  return renderWithProviders(
    <Routes>
      <Route element={<><AppShell /><NavigationTypeProbe /></>}>
        <Route path="/settings" element={<><SettingsPage /><LocationProbe /></>} />
        <Route path="/vault" element={<p>library page</p>} />
        <Route path="/library" element={<p>library page</p>} />
      </Route>
    </Routes>,
    { route },
  )
}

function submenu() {
  const element = document.getElementById('settings-submenu')
  expect(element).not.toBeNull()
  return element as HTMLElement
}

/** Mirrors the router's location so a test can prove the URL was not rewritten. */
function LocationProbe() {
  const location = useLocation()
  return (
    <div data-testid="settings-location" hidden>
      {location.pathname + location.search}
    </div>
  )
}

/**
 * Every navigation type the router reports, in order. `useNavigationType` is
 * the router's own signal ('POP' | 'PUSH' | 'REPLACE'), so a section click can
 * be proven to replace rather than push without poking at `window.history`,
 * which the jsdom MemoryRouter does not model.
 */
const navigationTypes: string[] = []

function NavigationTypeProbe() {
  const navigationType = useNavigationType()
  useEffect(() => {
    if (navigationTypes[navigationTypes.length - 1] !== navigationType) {
      navigationTypes.push(navigationType)
    }
  }, [navigationType])
  return null
}

beforeEach(() => {
  FakeIntersectionObserver.instances = []
  navigationTypes.length = 0
  vi.stubGlobal('IntersectionObserver', FakeIntersectionObserver)
  Element.prototype.scrollIntoView = vi.fn()
})

describe('settings submenu (issue #13)', () => {
  it('renders one submenu link per shared settings-section registry entry', async () => {
    mockFetch()
    renderShell('/settings')
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    const links = within(submenu()).getAllByRole('link')
    expect(links).toHaveLength(SETTINGS_SECTIONS.length)
    expect(links.map((link) => link.textContent)).toEqual(SETTINGS_SECTIONS.map((s) => s.title))
  })

  // #338: one submenu list, four labelled blocks. The heading is a label, never
  // a link, and each block holds exactly its own group's cards in registry
  // order.
  it('renders the four group headings above their submenu links', async () => {
    mockFetch()
    renderShell('/settings')
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    expect(within(submenu()).getAllByRole('link')).toHaveLength(SETTINGS_SECTIONS.length)
    for (const group of SETTINGS_GROUPS) {
      const heading = within(submenu()).getByText(group.title)
      const item = heading.closest('li')
      expect(item).not.toBeNull()
      expect(within(item as HTMLElement).getAllByRole('link').map((link) => link.textContent)).toEqual(
        settingsSectionsInGroup(group.key).map((section) => section.title),
      )
      expect(within(submenu()).queryByRole('link', { name: group.title })).toBeNull()
    }
  })

  // #338: the content carries the same four headings as sticky labels, and the
  // DOM order of the cards is the registry order, group by group.
  it('renders four sticky group headings and the cards in registry order', async () => {
    mockFetch()
    renderShell('/settings')
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    const levelTwo = screen.getAllByRole('heading', { level: 2 })
    for (const group of SETTINGS_GROUPS) {
      const heading = levelTwo.find((node) => node.id === `settings-group-${group.key}`)
      expect(heading).toBeDefined()
      expect(heading).toHaveTextContent(group.title)
      expect(heading).toHaveClass('sticky')
    }

    const groupedNodes = Array.from(
      document.querySelectorAll('main h2[id^="settings-group-"], main section[id^="settings-"]'),
    ).map((node) => node.id)
    expect(groupedNodes).toEqual(
      SETTINGS_GROUPS.flatMap((group) => [
        `settings-group-${group.key}`,
        ...settingsSectionsInGroup(group.key).map((section) => settingsSectionId(section.key)),
      ]),
    )
    expect(
      Array.from(document.querySelectorAll('section[id^="settings-"]')).map((node) => node.id),
    ).toEqual(SETTINGS_SECTIONS.map((section) => settingsSectionId(section.key)))
  })

  // U11: the donor markers are fixed in the backend, so the category is gone
  // from the nav and from the page — the operator picks a donor by hand when no
  // sibling carries one of the three markers.
  it('has no donor-patterns category', async () => {
    mockFetch()
    renderShell('/settings')
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    expect(within(submenu()).queryByRole('link', { name: 'Donor patterns' })).not.toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'Donor patterns' })).not.toBeInTheDocument()
    expect(document.getElementById('settings-imports-options')).toBeNull()
    expect(within(submenu()).getAllByRole('link')).toHaveLength(SETTINGS_SECTIONS.length)
  })

  it('gives every rendered section the id derived from its section key', async () => {
    mockFetch()
    renderShell('/settings')
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    for (const section of SETTINGS_SECTIONS) {
      expect(document.getElementById(settingsSectionId(section.key))).not.toBeNull()
    }
  })

  it('expands on /settings and collapses/expands through the aria toggle', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderShell('/settings')
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    const toggle = screen.getByRole('button', { name: /settings categories/i })
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
    expect(toggle).toHaveAttribute('aria-controls', 'settings-submenu')
    expect(within(submenu()).getAllByRole('link')).toHaveLength(SETTINGS_SECTIONS.length)

    await user.click(toggle)
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    expect(within(submenu()).queryAllByRole('link')).toHaveLength(0)

    await user.click(toggle)
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
    expect(within(submenu()).getAllByRole('link')).toHaveLength(SETTINGS_SECTIONS.length)
  })

  it('stays collapsed outside /settings', async () => {
    mockFetch()
    renderShell('/library')
    expect(await screen.findByText('library page')).toBeInTheDocument()

    const toggle = screen.getByRole('button', { name: /settings categories/i })
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    expect(within(submenu()).queryAllByRole('link')).toHaveLength(0)
  })

  it('jumps to ?section= on load and marks that category active', async () => {
    mockFetch()
    renderShell('/settings?section=mux.options')
    expect(await screen.findByRole('heading', { name: 'Mux options' })).toBeInTheDocument()

    const mux = document.getElementById(settingsSectionId('mux.options'))
    expect(mux).not.toBeNull()
    await waitFor(() => {
      expect(Element.prototype.scrollIntoView).toHaveBeenCalled()
    })
    expect((Element.prototype.scrollIntoView as ReturnType<typeof vi.fn>).mock.instances).toContain(mux)

    const link = within(submenu()).getByRole('link', { name: 'Mux options' })
    expect(link).toHaveAttribute('aria-current', 'page')
    expect(within(submenu()).getByRole('link', { name: 'Storage paths' })).not.toHaveAttribute(
      'aria-current',
    )
  })

  // #330: the issue's deep link is the short `?section=storage`; it must land
  // on storage.paths and keep the operator's URL (no canonicalising redirect).
  it('resolves the ?section=storage shorthand to the Storage paths card', async () => {
    mockFetch()
    renderShell('/settings?section=storage')
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    const storage = document.getElementById(settingsSectionId('storage.paths'))
    expect(storage).not.toBeNull()
    await waitFor(() => {
      expect(
        (Element.prototype.scrollIntoView as ReturnType<typeof vi.fn>).mock.instances,
      ).toContain(storage)
    })
    expect(within(submenu()).getByRole('link', { name: 'Storage paths' })).toHaveAttribute(
      'aria-current',
      'page',
    )

    // The card is jumped to and highlighted, but the shorthand stays in the
    // URL: no rewrite to `storage.paths` and no extra history entry.
    await waitFor(() => {
      expect(screen.getByTestId('settings-location')).toHaveTextContent(
        '/settings?section=storage',
      )
    })
  })

  it('keeps unsaved drafts and does not remount cards when switching category', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderShell('/settings')
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    const watch = screen.getByLabelText('Watch folder')
    await user.clear(watch)
    await user.type(watch, '/draft/watch')

    await user.click(within(submenu()).getByRole('link', { name: 'Mux options' }))

    const watchAfter = await screen.findByLabelText('Watch folder')
    expect(watchAfter).toBe(watch)
    expect(watchAfter).toHaveValue('/draft/watch')
    await waitFor(() => {
      expect(within(submenu()).getByRole('link', { name: 'Mux options' })).toHaveAttribute(
        'aria-current',
        'page',
      )
    })
  })

  it('tracks the active category through IntersectionObserver scrolling', async () => {
    mockFetch()
    renderShell('/settings')
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    const observer = FakeIntersectionObserver.instances[0]
    expect(observer).toBeDefined()
    const sync = document.getElementById(settingsSectionId('sync.defaults'))
    expect(sync).not.toBeNull()

    act(() => {
      observer.emit([
        { target: sync as Element, isIntersecting: true },
        { target: document.getElementById(settingsSectionId('storage.paths')) as Element, isIntersecting: false },
      ])
    })

    await waitFor(() => {
      expect(within(submenu()).getByRole('link', { name: 'Sync defaults' })).toHaveAttribute(
        'aria-current',
        'page',
      )
    })
  })

  // #330: the spy must watch the shell's real scroller, or `rootMargin` clips
  // against the wrong box and every card looks visible at once.
  it('observes the cards inside the shell main with the bottom-60% root margin', async () => {
    mockFetch()
    renderShell('/settings')
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    const observer = FakeIntersectionObserver.instances[0]
    expect(observer).toBeDefined()
    const main = document.querySelector('main')
    expect(main).not.toBeNull()
    expect(observer.options?.root).toBe(main)
    expect(observer.options?.rootMargin).toBe('0px 0px -60% 0px')
  })

  // #330: after a category click scrolls the card into view, the observer's
  // own entries arrive mid-scroll. They must be ignored for ~500 ms so the
  // click's highlight is not overwritten by a card passing through the top.
  it('ignores observer entries for 500 ms after a category click', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderShell('/settings')
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    const observer = FakeIntersectionObserver.instances[0]
    expect(observer).toBeDefined()
    const storage = document.getElementById(settingsSectionId('storage.paths'))
    expect(storage).not.toBeNull()

    // A movable clock, close enough to real time that waitFor's own timeout
    // arithmetic keeps working.
    let fakeNow = Date.now()
    vi.spyOn(Date, 'now').mockImplementation(() => fakeNow)
    await user.click(within(submenu()).getByRole('link', { name: 'Mux options' }))
    await waitFor(() => {
      expect(within(submenu()).getByRole('link', { name: 'Mux options' })).toHaveAttribute(
        'aria-current',
        'page',
      )
    })

    fakeNow += 100
    act(() => {
      observer.emit([{ target: storage as Element, isIntersecting: true }])
    })
    expect(within(submenu()).getByRole('link', { name: 'Mux options' })).toHaveAttribute(
      'aria-current',
      'page',
    )

    fakeNow += 500
    await act(async () => {
      observer.emit([{ target: storage as Element, isIntersecting: true }])
    })
    expect(within(submenu()).getByRole('link', { name: 'Storage paths' })).toHaveAttribute(
      'aria-current',
      'page',
    )
  })

  it('renders the matching-techniques card between Sync defaults and Mux options', async () => {
    mockFetch()
    renderShell('/settings')
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    // #82: the list editor is its own category, right after the bounds it
    // complements, and the settings anchors follow the registry order.
    const order = Array.from(document.querySelectorAll('section[id^="settings-"]')).map(
      (node) => node.id,
    )
    const defaults = order.indexOf(settingsSectionId('sync.defaults'))
    const strategy = order.indexOf(settingsSectionId('sync.strategy'))
    const mux = order.indexOf(settingsSectionId('mux.options'))
    expect(defaults).toBeGreaterThanOrEqual(0)
    expect(strategy).toBe(defaults + 1)
    expect(mux).toBe(strategy + 1)
    expect(within(submenu()).getByRole('link', { name: 'Matching techniques' })).toBeInTheDocument()
  })

  it('offers the categories as a second chip row on mobile', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderShell('/settings')
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    const chips = screen.getByRole('navigation', { name: 'Settings categories' })
    const chipLinks = within(chips).getAllByRole('link')
    expect(chipLinks).toHaveLength(SETTINGS_SECTIONS.length)
    expect(chipLinks.map((link) => link.textContent)).toEqual(
      SETTINGS_SECTIONS.map((section) => section.title),
    )

    // #338: the same four group headings separate the chips, in order, as
    // non-link labels — the row stays one scrollable line.
    const labels = Array.from(chips.querySelectorAll('[data-settings-group]'))
    expect(labels.map((label) => label.getAttribute('data-settings-group'))).toEqual(
      SETTINGS_GROUPS.map((group) => group.key),
    )
    expect(labels.map((label) => label.textContent)).toEqual(
      SETTINGS_GROUPS.map((group) => group.title),
    )
    for (const group of SETTINGS_GROUPS) {
      expect(within(chips).queryByRole('link', { name: group.title })).toBeNull()
    }

    await user.click(within(chips).getByRole('link', { name: 'Watch options' }))
    await waitFor(() => {
      expect(within(chips).getByRole('link', { name: 'Watch options' })).toHaveAttribute(
        'aria-current',
        'page',
      )
    })
  })
})

describe('section navigation replaces history (#330)', () => {
  // A category click is a move within one page. Pushing a history entry per
  // click makes Back walk through every category instead of leaving Settings,
  // which is the acceptance failure (#330 U1: "browser history does not grow").
  it('replaces the history entry when a submenu category is clicked', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderShell('/settings')
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    expect(navigationTypes).toEqual(['POP'])

    await user.click(within(submenu()).getByRole('link', { name: 'Mux options' }))

    await waitFor(() => {
      expect(navigationTypes).toEqual(['POP', 'REPLACE'])
    })
    expect(screen.getByTestId('settings-location')).toHaveTextContent(
      '/settings?section=mux.options',
    )
  })

  it('replaces the history entry when a mobile chip category is clicked', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderShell('/settings')
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    const chips = screen.getByRole('navigation', { name: 'Settings categories' })
    expect(navigationTypes).toEqual(['POP'])
    await user.click(within(chips).getByRole('link', { name: 'Watch options' }))

    await waitFor(() => {
      expect(navigationTypes).toEqual(['POP', 'REPLACE'])
    })
    expect(screen.getByTestId('settings-location')).toHaveTextContent(
      '/settings?section=watch.options',
    )
  })

  // The submenu can be expanded off Settings with the chevron. Entering
  // Settings from another page is a real move — pushing keeps Back on the page
  // the operator came from instead of skipping it.
  it('pushes when a category is clicked from another page', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderShell('/vault')
    expect(await screen.findByText('library page')).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: /settings categories/i }))
    const toggle = screen.getByRole('button', { name: /settings categories/i })
    expect(toggle).toHaveAttribute('aria-expanded', 'true')

    expect(navigationTypes).toEqual(['POP'])
    await user.click(within(submenu()).getByRole('link', { name: 'Mux options' }))

    await waitFor(() => {
      expect(navigationTypes).toEqual(['POP', 'PUSH'])
    })
    expect(await screen.findByTestId('settings-location')).toHaveTextContent(
      '/settings?section=mux.options',
    )
    expect(within(submenu()).getByRole('link', { name: 'Mux options' })).toHaveAttribute(
      'aria-current',
      'page',
    )
  })

  // The `replace` is scoped to section links: leaving Settings still pushes, so
  // Back returns to the page the operator was reading.
  it('still pushes for the primary navigation', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderShell('/settings')
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    // The desktop sidebar and the narrow-screen row both render the link.
    const [desktopLibrary] = screen.getAllByRole('link', { name: 'Library' })
    await user.click(desktopLibrary)

    expect(await screen.findByText('library page')).toBeInTheDocument()
    expect(navigationTypes).toEqual(['POP', 'PUSH'])
  })
})

describe('separate Radarr and Sonarr sections (#194)', () => {
  it('renders one card per kind and no combined connections card', async () => {
    mockFetch()
    renderShell('/settings')
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    expect(document.getElementById(settingsSectionId('arr.radarr'))).not.toBeNull()
    expect(document.getElementById(settingsSectionId('arr.sonarr'))).not.toBeNull()
    expect(document.getElementById('settings-arr-connections')).toBeNull()
    expect(within(submenu()).getByRole('link', { name: 'Radarr' })).toBeInTheDocument()
    expect(within(submenu()).getByRole('link', { name: 'Sonarr' })).toBeInTheDocument()
  })

  // A bookmarked pre-0.8 link still lands on a card: the alias resolves to the
  // Radarr section, and the submenu highlights that entry.
  it('maps a bookmarked ?section=arr.connections to the Radarr card', async () => {
    mockFetch()
    renderShell('/settings?section=arr.connections')
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    await waitFor(() => {
      expect(within(submenu()).getByRole('link', { name: 'Radarr' })).toHaveAttribute(
        'aria-current',
        'page',
      )
    })
  })

  it('renders 13 cards and no *arr options category', async () => {
    mockFetch()
    renderShell('/settings')
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    // 0.9 retires the shared card: its fields moved into the two product cards.
    expect(SETTINGS_SECTIONS).toHaveLength(13)
    expect(within(submenu()).queryByRole('link', { name: '*arr options' })).toBeNull()
    expect(document.getElementById('settings-arr-options')).toBeNull()
    expect(document.querySelectorAll('section[id^="settings-"]')).toHaveLength(13)
  })

  // A 0.9 upgrade keeps the retired deep link alive: it lands on Radarr, whose
  // card now holds the interval and the movies toggle.
  it('maps a bookmarked ?section=arr.options to the Radarr card', async () => {
    mockFetch()
    renderShell('/settings?section=arr.options')
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    await waitFor(() => {
      expect(within(submenu()).getByRole('link', { name: 'Radarr' })).toHaveAttribute(
        'aria-current',
        'page',
      )
    })
  })

  it('maps ?section=arr.sonarr.options to the Sonarr card', async () => {
    mockFetch()
    renderShell('/settings?section=arr.sonarr.options')
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    await waitFor(() => {
      expect(within(submenu()).getByRole('link', { name: 'Sonarr' })).toHaveAttribute(
        'aria-current',
        'page',
      )
    })
  })
})

// #466: the group titles read as labels, not items, and the item rows are
// tighter than the block rhythm. Every assertion here is scoped to the desktop
// submenu or to the narrow chip row on purpose.
describe('settings submenu hierarchy (#466)', () => {
  it('separates each Settings group title from its items', async () => {
    mockFetch()
    renderShell('/settings')
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    const labels = Array.from(submenu().querySelectorAll('p[data-settings-group]'))
    expect(labels).toHaveLength(SETTINGS_GROUPS.length)
    for (const label of labels) {
      expect(label).toHaveClass('text-zinc-300')
      expect(label).toHaveClass('font-semibold')
      expect(label).toHaveClass('uppercase')
      expect(label).toHaveClass('tracking-wider')
      expect(label).not.toHaveClass('text-zinc-500')
      expect(label.closest('a')).toBeNull()
      expect(label.className).not.toMatch(/(^|\s)hover:/)
    }
  })

  it('rules off every group after the first', async () => {
    mockFetch()
    renderShell('/settings')
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    const labels = Array.from(submenu().querySelectorAll('p[data-settings-group]'))
    expect(labels).toHaveLength(SETTINGS_GROUPS.length)
    labels.forEach((label, index) => {
      const item = label.closest('li')
      expect(item).not.toBeNull()
      if (index === 0) {
        expect(item).not.toHaveClass('border-t')
        expect(item).not.toHaveClass('pt-2')
      } else {
        expect(item).toHaveClass('border-t')
        expect(item).toHaveClass('pt-2')
      }
    })
  })

  it('tightens the items under the group title', async () => {
    mockFetch()
    renderShell('/settings')
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    const links = within(submenu()).getAllByRole('link')
    expect(links).toHaveLength(SETTINGS_SECTIONS.length)
    for (const link of links) {
      expect(link).toHaveClass('py-1')
      expect(link).not.toHaveClass('py-1.5')
    }

    const innerLists = Array.from(submenu().querySelectorAll('ul')).filter(
      (list) => list.id !== 'settings-submenu',
    )
    expect(innerLists).toHaveLength(SETTINGS_GROUPS.length)
    for (const list of innerLists) {
      expect(list).toHaveClass('space-y-0.5')
    }
  })

  it('keeps the active row the only fill', async () => {
    mockFetch()
    renderShell('/settings?section=mux.options')
    expect(await screen.findByRole('heading', { name: 'Mux options' })).toBeInTheDocument()

    const links = within(submenu()).getAllByRole('link')
    const current = links.filter((link) => link.getAttribute('aria-current') === 'page')
    expect(current).toHaveLength(1)
    expect(current[0]).toHaveClass('bg-accent-500/10')
    for (const link of links.filter((candidate) => candidate !== current[0])) {
      expect(link).not.toHaveClass('bg-accent-500/10')
    }
  })

  it('marks the chip-row groups', async () => {
    mockFetch()
    renderShell('/settings')
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()

    const chips = screen.getByRole('navigation', { name: 'Settings categories' })
    const labels = Array.from(chips.querySelectorAll('[data-settings-group]'))
    expect(labels).toHaveLength(SETTINGS_GROUPS.length)
    labels.forEach((label, index) => {
      expect(label).toHaveClass('text-zinc-300')
      expect(label).not.toHaveClass('text-zinc-500')
      if (index > 0) {
        expect(label).toHaveClass('border-l')
        expect(label).toHaveClass('pl-2')
      } else {
        expect(label).not.toHaveClass('border-l')
      }
    })
  })
})
