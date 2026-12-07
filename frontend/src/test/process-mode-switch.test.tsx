import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { ProcessModeSwitch } from '../components/ProcessModeSwitch'
import { isMethod, jsonResponse, renderWithProviders } from '../test/helpers'

type Mode = 'manual' | 'automatic'

const NOTICE =
  'Automatic analyses and muxes each job as soon as it is approved. Manual waits for Start sync.'

function settingsEnvelope(mode?: Mode) {
  return {
    settings: {
      'mux.options': {
        output_mode: 'replace',
        ...(mode ? { process_mode: mode } : {}),
      },
    },
  }
}

function mockSettings(
  { mode, getStatus = 200, putStatus = 200, putGate }: {
    mode?: Mode
    getStatus?: number
    putStatus?: number
    putGate?: Promise<void>
  } = {},
) {
  const puts: Record<string, unknown>[] = []
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    if (url.includes('/api/settings') && isMethod(init, 'GET')) {
      if (getStatus !== 200) return jsonResponse({ error: 'settings unavailable' }, getStatus)
      return jsonResponse(settingsEnvelope(mode))
    }
    if (url.includes('/api/settings') && isMethod(init, 'PUT')) {
      if (putGate) await putGate
      if (putStatus !== 200) return jsonResponse({ error: 'save rejected' }, putStatus)
      const body = JSON.parse(String(init?.body)) as {
        settings: Record<string, unknown>
      }
      puts.push(body.settings)
      return jsonResponse({ settings: body.settings })
    }
    return jsonResponse({ error: `unexpected ${url}` }, 500)
  })
  return { fetchMock, puts }
}

function renderSwitch() {
  return renderWithProviders(
    <ProcessModeSwitch section="mux.options" label="Auto-mux" notice={NOTICE} />,
  )
}

const off = () => screen.getByRole('button', { name: 'Off' })
const on = () => screen.getByRole('button', { name: 'On' })

describe('ProcessModeSwitch', () => {
  it('renders Off/On under its label and wires the notice to the group', async () => {
    const { fetchMock } = mockSettings({ mode: 'manual' })
    vi.stubGlobal('fetch', fetchMock)
    renderSwitch()

    await waitFor(() => expect(off()).toBeEnabled())
    expect(off()).toHaveAttribute('aria-pressed', 'true')
    expect(on()).toHaveAttribute('aria-pressed', 'false')

    const group = screen.getByRole('group', { name: 'Auto-mux' })
    expect(group).toHaveAttribute('aria-describedby', 'help-auto-mux')
    expect(screen.getByTestId('process-mode-notice')).toHaveTextContent(NOTICE)
    expect(screen.getByRole('button', { name: 'About Auto-mux' })).toBeInTheDocument()
  })

  it('reads Off when the legacy payload omits process_mode', async () => {
    const { fetchMock } = mockSettings()
    vi.stubGlobal('fetch', fetchMock)
    renderSwitch()

    await waitFor(() => expect(off()).toBeEnabled())
    expect(off()).toHaveAttribute('aria-pressed', 'true')
    expect(on()).toHaveAttribute('aria-pressed', 'false')
  })

  it('saves the complete mux.options section when On is chosen', async () => {
    const { fetchMock, puts } = mockSettings({ mode: 'manual' })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderSwitch()

    await waitFor(() => expect(off()).toBeEnabled())
    await user.click(on())

    await waitFor(() => expect(on()).toHaveAttribute('aria-pressed', 'true'))
    expect(puts.at(-1)?.['mux.options']).toMatchObject({
      output_mode: 'replace',
      process_mode: 'automatic',
    })
  })

  it('shows the pending choice and disables the control while saving', async () => {
    let release!: () => void
    const putGate = new Promise<void>((resolve) => {
      release = resolve
    })
    const { fetchMock } = mockSettings({ mode: 'manual', putGate })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderSwitch()

    await waitFor(() => expect(off()).toBeEnabled())
    await user.click(on())

    expect(on()).toHaveAttribute('aria-pressed', 'true')
    expect(off()).toBeDisabled()
    expect(on()).toBeDisabled()

    release()
    await waitFor(() => expect(on()).toBeEnabled())
  })

  it('reverts to Off and reports a save failure', async () => {
    const { fetchMock } = mockSettings({ mode: 'manual', putStatus: 500 })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderSwitch()

    await waitFor(() => expect(off()).toBeEnabled())
    await user.click(on())

    expect(await screen.findByTestId('process-mode-save-error')).toHaveTextContent(
      /Could not save the process mode/,
    )
    expect(off()).toHaveAttribute('aria-pressed', 'true')
    expect(on()).toHaveAttribute('aria-pressed', 'false')
  })

  it('reports a settings load failure and disables the control', async () => {
    const { fetchMock } = mockSettings({ getStatus: 500 })
    vi.stubGlobal('fetch', fetchMock)
    renderSwitch()

    expect(await screen.findByTestId('process-mode-error')).toHaveTextContent(
      /Could not load the process mode/,
    )
    expect(off()).toBeDisabled()
    expect(on()).toBeDisabled()
  })
})
