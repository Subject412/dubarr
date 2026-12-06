import { act, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { SETTINGS_HELP } from '../lib/settings-help'
import { SettingsPage } from '../pages/Settings'
import { isMethod, jsonResponse, renderWithProviders } from '../test/helpers'

const HELP = SETTINGS_HELP['vault.options'].compress_references

function mockSettings(compressReferences: boolean): ReturnType<typeof vi.fn> {
  const settings = { 'vault.options': { compress_references: compressReferences } }
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    if (url.includes('/api/settings') && isMethod(init, 'PUT')) {
      return jsonResponse({ settings })
    }
    if (url.includes('/api/settings')) {
      return jsonResponse({ settings })
    }
    return jsonResponse({ error: 'unexpected' }, 404)
  })
  vi.stubGlobal('fetch', fetchMock)
  return fetchMock
}

async function renderSettings(compressReferences: boolean) {
  const fetchMock = mockSettings(compressReferences)
  renderWithProviders(<SettingsPage />, { route: '/settings' })
  expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()
  return fetchMock
}

describe('reference compression setting (#261)', () => {
  it('renders the toggle with its label and help, off by default', async () => {
    await renderSettings(false)

    const control = await screen.findByRole('switch', {
      name: 'Compress reference-only tracks',
    })
    expect(control).toHaveAttribute('aria-checked', 'false')

    const helpId = control.getAttribute('aria-describedby') ?? ''
    expect(helpId).not.toBe('')

    act(() =>
      screen.getByRole('button', { name: 'About Compress reference-only tracks' }).focus(),
    )
    const tooltip = await screen.findByRole('tooltip')
    expect(tooltip).toHaveAttribute('id', helpId)
    expect(tooltip).toHaveTextContent(HELP)
    expect(HELP).toMatch(/Opus 96 kbps/)
    expect(HELP).toMatch(/never rewritten/i)
  })

  it('submits compress_references = true when flipped and saved', async () => {
    const user = userEvent.setup()
    const fetchMock = await renderSettings(false)

    const control = await screen.findByRole('switch', {
      name: 'Compress reference-only tracks',
    })
    expect(control).toHaveAttribute('aria-checked', 'false')

    await user.click(control)
    expect(control).toHaveAttribute('aria-checked', 'true')

    await user.click(screen.getByLabelText('Save Vault options'))
    await waitFor(() => {
      expect(fetchMock.mock.calls.some(([, init]) => isMethod(init, 'PUT'))).toBe(true)
    })

    const put = fetchMock.mock.calls.find(([, init]) => isMethod(init, 'PUT'))
    const body = JSON.parse(String(put?.[1]?.body)) as {
      settings: { 'vault.options': { compress_references: boolean } }
    }
    expect(body.settings['vault.options']).toEqual({ compress_references: true })
  })

  it('renders a served true as checked', async () => {
    await renderSettings(true)

    expect(
      await screen.findByRole('switch', { name: 'Compress reference-only tracks' }),
    ).toHaveAttribute('aria-checked', 'true')
  })
})
