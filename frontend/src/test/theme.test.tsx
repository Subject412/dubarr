import { act, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import App from '../App'
import { ThemeSelector } from '../components/ThemeSelector'
import { ThemeProvider } from '../lib/ThemeProvider'
import { THEME_STORAGE_KEY } from '../lib/theme'
import { jsonResponse, renderWithProviders } from '../test/helpers'

const HELPER_TEXT = 'System will use your OS Theme to set Light or Dark mode.'

/** Minimal matchMedia stand-in with a controllable "OS is dark" switch. */
function stubMatchMedia(initialDark: boolean) {
  const listeners = new Set<(event: { matches: boolean }) => void>()
  const query = {
    matches: initialDark,
    media: '(prefers-color-scheme: dark)',
    onchange: null,
    addEventListener: (_: string, listener: (event: { matches: boolean }) => void) => {
      listeners.add(listener)
    },
    removeEventListener: (_: string, listener: (event: { matches: boolean }) => void) => {
      listeners.delete(listener)
    },
    addListener: () => {},
    removeListener: () => {},
    dispatchEvent: () => false,
  }
  vi.stubGlobal('matchMedia', vi.fn(() => query))
  return {
    setDark(dark: boolean) {
      query.matches = dark
      listeners.forEach((listener) => listener({ matches: dark }))
    },
  }
}

function renderSelector() {
  return renderWithProviders(
    <ThemeProvider>
      <ThemeSelector />
    </ThemeProvider>,
  )
}

function htmlTheme() {
  return document.documentElement.dataset.theme
}

function htmlColorScheme() {
  return document.documentElement.style.colorScheme
}

beforeEach(() => {
  localStorage.clear()
  document.documentElement.removeAttribute('data-theme')
  document.documentElement.style.colorScheme = ''
  // jsdom has no matchMedia; tests opt into the OS being light by default.
  stubMatchMedia(false)
})

describe('theme preference', () => {
  it('renders one labelled select defaulting to dark, with the arr-style helper', () => {
    renderSelector()

    const select = screen.getByLabelText('Theme')
    expect(select).toHaveValue('dark')
    expect(screen.getByRole('option', { name: 'Light' })).toBeInTheDocument()
    expect(screen.getByRole('option', { name: 'Dark' })).toBeInTheDocument()
    expect(screen.getByRole('option', { name: 'System' })).toBeInTheDocument()
    expect(screen.getByText(HELPER_TEXT)).toBeInTheDocument()
    // The select is the current value; no separate current-theme line.
    expect(screen.queryByText(/current theme/i)).not.toBeInTheDocument()

    expect(htmlTheme()).toBe('dark')
    expect(htmlColorScheme()).toBe('dark')
  })

  it('persists the selection in localStorage and restores it on the next load', async () => {
    const user = userEvent.setup()
    const first = renderSelector()

    await user.selectOptions(screen.getByLabelText('Theme'), 'light')

    expect(localStorage.getItem(THEME_STORAGE_KEY)).toBe('light')
    expect(htmlTheme()).toBe('light')
    expect(htmlColorScheme()).toBe('light')

    first.unmount()
    renderSelector()

    expect(screen.getByLabelText('Theme')).toHaveValue('light')
    expect(htmlTheme()).toBe('light')
    expect(htmlColorScheme()).toBe('light')
  })

  it('follows prefers-color-scheme live while System is selected', async () => {
    const user = userEvent.setup()
    const media = stubMatchMedia(false)
    renderSelector()

    await user.selectOptions(screen.getByLabelText('Theme'), 'system')
    expect(htmlTheme()).toBe('light')
    expect(localStorage.getItem(THEME_STORAGE_KEY)).toBe('system')

    act(() => media.setDark(true))
    expect(htmlTheme()).toBe('dark')
    expect(htmlColorScheme()).toBe('dark')

    act(() => media.setDark(false))
    expect(htmlTheme()).toBe('light')
  })

  it('applies the stored theme before authentication (login screen)', async () => {
    localStorage.setItem(THEME_STORAGE_KEY, 'light')
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.includes('/api/auth/status')) {
        return jsonResponse({ initialized: true, authenticated: false, keyring_available: true })
      }
      return jsonResponse({ error: 'not found' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)

    renderWithProviders(<App />, { route: '/login' })

    expect(await screen.findByRole('heading', { name: 'Sign in' })).toBeInTheDocument()
    await waitFor(() => expect(htmlTheme()).toBe('light'))
    expect(htmlColorScheme()).toBe('light')
    // The account menu (and its Theme select) is not rendered pre-auth.
    expect(screen.queryByLabelText('Theme')).not.toBeInTheDocument()

    // The logo beside the wordmark is decorative: it adds no accessible name,
    // so "Dubarr" is still exposed exactly once.
    const mark = document.querySelector('img[src="/icon-512.png"]')
    expect(mark?.getAttribute('aria-hidden')).toBe('true')
    expect(mark?.getAttribute('alt')).toBe('')
    expect(screen.getAllByRole('heading', { name: 'Dubarr' })).toHaveLength(1)
  })

  it('applies the stored theme on the first-run setup screen', async () => {
    localStorage.setItem(THEME_STORAGE_KEY, 'light')
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.includes('/api/auth/status')) {
        return jsonResponse({ initialized: false, authenticated: false, keyring_available: true })
      }
      if (url.includes('/api/settings')) return jsonResponse({ settings: {} })
      return jsonResponse({ error: 'not found' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)

    renderWithProviders(<App />, { route: '/setup' })

    expect(
      await screen.findByRole('heading', { name: 'Dubarr first-run setup' }),
    ).toBeInTheDocument()
    await waitFor(() => expect(htmlTheme()).toBe('light'))
    expect(htmlColorScheme()).toBe('light')
    expect(screen.queryByLabelText('Theme')).not.toBeInTheDocument()
  })
})
