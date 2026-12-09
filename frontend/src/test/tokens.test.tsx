import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { TokensPage } from '../pages/Tokens'
import { isMethod, jsonResponse, renderWithProviders } from './helpers'

type TokenRow = {
  id: number
  name: string
  prefix: string
  created_at: string
  last_used_at?: string | null
}

function tokenFetch(tokens: TokenRow[], overrides: Record<string, (init?: RequestInit) => Response | Promise<Response>> = {}) {
  let rows = [...tokens]
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    for (const [fragment, handler] of Object.entries(overrides)) {
      if (url.includes(fragment)) return handler(init)
    }
    if (url.endsWith('/api/auth/tokens') && isMethod(init, 'GET')) {
      return jsonResponse({ tokens: rows })
    }
    if (url.endsWith('/api/auth/tokens') && isMethod(init, 'POST')) {
      const body = JSON.parse(String(init?.body)) as { name: string }
      const created = {
        id: 99,
        name: body.name,
        prefix: 'dub_NEWTOKEN',
        created_at: '2026-01-02 10:30:00',
        token: 'dub_NEWTOKENsecretvalue',
      }
      rows = [...rows, created]
      return jsonResponse(created, 201)
    }
    const revoke = /\/api\/auth\/tokens\/(\d+)$/.exec(url)
    if (revoke && isMethod(init, 'DELETE')) {
      rows = rows.filter((row) => row.id !== Number(revoke[1]))
      return new Response(null, { status: 204 })
    }
    return jsonResponse({ error: 'unexpected' }, 404)
  })
  vi.stubGlobal('fetch', fetchMock)
  return fetchMock
}

const SAMPLE: TokenRow[] = [
  {
    id: 1,
    name: 'cli',
    prefix: 'dub_AbCdEfGh',
    created_at: '2026-01-02 10:30:00',
    last_used_at: '2026-01-03 08:15:00',
  },
  {
    id: 2,
    name: 'unused',
    prefix: 'dub_ZyXwVuTs',
    created_at: '2026-01-04 09:00:00',
    last_used_at: null,
  },
]

describe('token management', () => {
  it('shows the Authorization: Bearer header clients must send, and never X-Api-Key', async () => {
    tokenFetch(SAMPLE)
    renderWithProviders(<TokensPage />)

    expect(
      screen.getByText(/Tokens authenticate with the Authorization: Bearer header\./),
    ).toBeInTheDocument()
    expect(screen.getByText('Authorization: Bearer dub_…')).toBeInTheDocument()
    expect(screen.queryByText(/X-Api-Key/i)).not.toBeInTheDocument()
  })

  it('renders the token list with name, prefix, created and last used', async () => {
    tokenFetch(SAMPLE)
    renderWithProviders(<TokensPage />)

    const cli = await screen.findByRole('row', { name: /cli/ })
    expect(within(cli).getByText('dub_AbCdEfGh')).toBeInTheDocument()
    expect(within(cli).getByText('2026-01-02 10:30 UTC')).toBeInTheDocument()
    expect(within(cli).getByText('2026-01-03 08:15 UTC')).toBeInTheDocument()

    const unused = screen.getByRole('row', { name: /unused/ })
    expect(within(unused).getByText('Never')).toBeInTheDocument()
  })

  it('shows a newly created token exactly once, then hides it on dismiss', async () => {
    const user = userEvent.setup()
    tokenFetch(SAMPLE)
    renderWithProviders(<TokensPage />)

    await user.type(await screen.findByLabelText('Token name'), 'laptop')
    await user.click(screen.getByRole('button', { name: /create token/i }))

    const callout = await screen.findByRole('status', { name: /new api token/i })
    expect(within(callout).getByText('dub_NEWTOKENsecretvalue')).toBeInTheDocument()
    expect(within(callout).getByText(/will not be shown again/i)).toBeInTheDocument()
    expect(await screen.findByRole('row', { name: /laptop/ })).toBeInTheDocument()

    await user.click(within(callout).getByRole('button', { name: /dismiss/i }))
    await waitFor(() => {
      expect(screen.queryByText('dub_NEWTOKENsecretvalue')).not.toBeInTheDocument()
    })
  })

  it('creates exactly one token when the form is submitted twice before the request settles', async () => {
    const user = userEvent.setup()
    let resolvePost: (() => void) | undefined
    const rows: TokenRow[] = [...SAMPLE]
    const fetchMock = tokenFetch(SAMPLE, {
      '/api/auth/tokens': (init) => {
        if (isMethod(init, 'GET')) return jsonResponse({ tokens: rows })
        const body = JSON.parse(String(init?.body)) as { name: string }
        return new Promise<Response>((resolve) => {
          resolvePost = () => {
            const created = {
              id: 99,
              name: body.name,
              prefix: 'dub_NEWTOKEN',
              created_at: '2026-01-02 10:30:00',
              last_used_at: null,
              token: 'dub_NEWTOKENsecretvalue',
            }
            rows.push(created)
            resolve(jsonResponse(created, 201))
          }
        })
      },
    })
    renderWithProviders(<TokensPage />)

    const input = await screen.findByLabelText('Token name')
    await user.type(input, 'laptop')
    const form = input.closest('form')
    expect(form).not.toBeNull()

    fireEvent.submit(form!)
    fireEvent.submit(form!)

    const postCalls = () =>
      fetchMock.mock.calls.filter(([, init]) => isMethod(init as RequestInit, 'POST'))
    await waitFor(() => expect(postCalls()).toHaveLength(1), { timeout: 2000 })

    const button = await screen.findByRole('button', { name: /creating/i })
    expect(button).toBeDisabled()

    await waitFor(() => expect(resolvePost).toBeDefined(), { timeout: 2000 })
    resolvePost!()

    const callout = await screen.findByRole('status', { name: /new api token/i }, { timeout: 2000 })
    expect(within(callout).getByText('dub_NEWTOKENsecretvalue')).toBeInTheDocument()
    expect(postCalls()).toHaveLength(1)
    expect(screen.getAllByRole('status', { name: /new api token/i })).toHaveLength(1)
  })

  it('surfaces a failed create and releases the guard so a retry posts again', async () => {
    const user = userEvent.setup()
    let attempt = 0
    const fetchMock = tokenFetch(SAMPLE, {
      '/api/auth/tokens': (init) => {
        if (isMethod(init, 'GET')) return jsonResponse({ tokens: SAMPLE })
        attempt += 1
        if (attempt === 1) return jsonResponse({ error: 'mint failed' }, 500)
        return jsonResponse(
          {
            id: 99,
            name: 'laptop',
            prefix: 'dub_NEWTOKEN',
            created_at: '2026-01-02 10:30:00',
            last_used_at: null,
            token: 'dub_NEWTOKENsecretvalue',
          },
          201,
        )
      },
    })
    renderWithProviders(<TokensPage />)

    const input = await screen.findByLabelText('Token name')
    await user.type(input, 'laptop')
    const form = input.closest('form')
    expect(form).not.toBeNull()

    fireEvent.submit(form!)

    expect(await screen.findByText(/could not create token: mint failed/i)).toBeInTheDocument()

    const postCalls = () =>
      fetchMock.mock.calls.filter(([, init]) => isMethod(init as RequestInit, 'POST'))
    expect(postCalls()).toHaveLength(1)

    await user.click(screen.getByRole('button', { name: /create token/i }))

    await waitFor(() => expect(postCalls()).toHaveLength(2), { timeout: 2000 })
    const callout = await screen.findByRole('status', { name: /new api token/i }, { timeout: 2000 })
    expect(within(callout).getByText('dub_NEWTOKENsecretvalue')).toBeInTheDocument()
  })

  it('shows a required-name error and posts nothing for a blank name', async () => {
    const user = userEvent.setup()
    const fetchMock = tokenFetch(SAMPLE)
    renderWithProviders(<TokensPage />)

    const input = await screen.findByLabelText('Token name')
    await user.type(input, '   ')
    const form = input.closest('form')
    expect(form).not.toBeNull()

    fireEvent.submit(form!)

    expect(await screen.findByRole('alert', {}, { timeout: 2000 })).toHaveTextContent(
      'Token name is required',
    )
    expect(
      fetchMock.mock.calls.filter(([, init]) => isMethod(init as RequestInit, 'POST')),
    ).toHaveLength(0)

    await user.type(input, 'cli')
    expect(screen.queryByText('Token name is required')).not.toBeInTheDocument()
  })

  it('revokes a token after confirmation', async () => {
    const user = userEvent.setup()
    const fetchMock = tokenFetch(SAMPLE)
    renderWithProviders(<TokensPage />)

    const row = await screen.findByRole('row', { name: /cli/ })
    await user.click(within(row).getByRole('button', { name: /revoke cli/i }))
    await user.click(within(row).getByRole('button', { name: /confirm revoke/i }))

    await waitFor(() => {
      expect(fetchMock).toHaveBeenCalledWith(
        '/api/auth/tokens/1',
        expect.objectContaining({ method: 'DELETE' }),
      )
    })
    await waitFor(() => {
      expect(screen.queryByRole('row', { name: /cli/ })).not.toBeInTheDocument()
    })
  })

  it('surfaces API errors', async () => {
    tokenFetch([], {
      '/api/auth/tokens': () => jsonResponse({ error: 'could not list tokens' }, 500),
    })
    renderWithProviders(<TokensPage />)

    expect(await screen.findByText(/could not list tokens/i)).toBeInTheDocument()
  })
})
