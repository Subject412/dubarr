import { act, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { SYSTEM_HEALTH_HELP } from '../lib/system-help'
import { SystemPage } from '../pages/System'
import { jsonResponse, renderWithProviders } from '../test/helpers'

function stubHealth(overrides: Record<string, unknown> = {}) {
  vi.stubGlobal(
    'fetch',
    vi.fn(async () =>
      jsonResponse({
        status: 'ok',
        version: '0.1.0-test',
        db_ok: true,
        keyring_available: true,
        secrets_initialized: true,
        auth_initialized: true,
        tools: {
          ffmpeg: { available: true, version: '9.0', path: '/usr/bin/ffmpeg' },
          ffprobe: { available: true, version: '9.0', path: '/usr/bin/ffprobe' },
          mkvmerge: { available: true, version: '104', path: '/usr/bin/mkvmerge' },
        },
        ...overrides,
      }),
    ),
  )
}

describe('system health page', () => {
  it('states a healthy configuration in words', async () => {
    stubHealth()

    renderWithProviders(<SystemPage />, { route: '/system' })

    expect(await screen.findByText('ok')).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Health' })).toBeInTheDocument()
    expect(screen.getByText('No issues with your configuration')).toBeInTheDocument()
    expect(screen.queryByText(/Configuration needs attention/)).not.toBeInTheDocument()
  })

  it('warns with the existing db state when the configuration needs attention', async () => {
    stubHealth({ status: 'degraded', keyring_available: false })

    renderWithProviders(<SystemPage />, { route: '/system' })

    expect(await screen.findByText('degraded')).toBeInTheDocument()
    const attention = screen.getByText('Configuration needs attention — db ok.')
    expect(attention).toHaveAttribute('data-tone', 'warning')
    expect(attention).toHaveClass('text-amber-300')
    expect(screen.queryByText('No issues with your configuration')).not.toBeInTheDocument()
  })

  it('renders tool availability and flags a missing mkvmerge', async () => {
    stubHealth({
      status: 'degraded',
      keyring_available: false,
      tools: {
        ffmpeg: { available: true, version: '9.0', path: '/usr/bin/ffmpeg' },
        ffprobe: { available: true, version: '9.0', path: '/usr/bin/ffprobe' },
        mkvmerge: { available: false },
      },
    })

    renderWithProviders(<SystemPage />, { route: '/system' })

    expect(await screen.findByText('degraded')).toBeInTheDocument()
    expect(screen.getByText('0.1.0-test')).toBeInTheDocument()

    const mkvmerge = await screen.findByTestId('tool-mkvmerge')
    expect(within(mkvmerge).getByText('not available')).toBeInTheDocument()
    expect(within(mkvmerge).getByText('not built yet')).toBeInTheDocument()

    const ffmpeg = screen.getByTestId('tool-ffmpeg')
    expect(within(ffmpeg).getByText('available')).toBeInTheDocument()
    expect(within(ffmpeg).getByText('version 9.0')).toBeInTheDocument()
    expect(within(ffmpeg).getByText('/usr/bin/ffmpeg')).toBeInTheDocument()
  })

  it('explains the Keyring flag and closes the tooltip on Escape', async () => {
    const user = userEvent.setup()
    stubHealth({ keyring_available: false })
    renderWithProviders(<SystemPage />, { route: '/system' })

    const trigger = await screen.findByRole('button', { name: 'About Keyring' })
    await user.hover(trigger)
    const tooltip = await screen.findByRole('tooltip')
    expect(tooltip).toHaveTextContent(SYSTEM_HEALTH_HELP.keyring)
    expect(tooltip).toHaveTextContent(/not an error/i)
    expect(tooltip).toHaveAttribute('id', 'help-keyring')
    await user.unhover(trigger)
    expect(screen.queryByRole('tooltip')).not.toBeInTheDocument()

    act(() => trigger.focus())
    expect(await screen.findByRole('tooltip')).toBeInTheDocument()
    await user.keyboard('{Escape}')
    expect(screen.queryByRole('tooltip')).not.toBeInTheDocument()

    expect(
      screen.queryByRole('button', { name: 'About Secrets initialised' }),
    ).not.toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: 'About Auth initialised' }),
    ).not.toBeInTheDocument()
  })
})
