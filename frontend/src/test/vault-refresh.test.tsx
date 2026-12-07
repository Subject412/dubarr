import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { VaultPage } from '../pages/Vault'
import { isMethod, jsonResponse, renderWithProviders } from '../test/helpers'
import { queryKeys } from '../lib/hooks'

const ITEM = {
  id: 1,
  title: 'Shrek',
  media_type: 'movie',
  season_number: null,
  episode_number: null,
  filename: 'Shrek.2001.pl.mka',
  file_size: 1024,
  sha256: 'aaaa1111',
  language: 'pl',
  variant: 'dubbing',
  codec: 'eac3',
  channels: '5.1',
  channel_count: 6,
  source_release_name: '',
  created_at: '2026-11-22 10:00:00',
  folder: 'Shrek (2001)',
  path: 'Shrek (2001)/Shrek.2001.pl.mka',
  expected_path: '',
  location_state: 'in_place',
  path_shape: 'relative',
}

/** A deferred promise the test resolves, so it owns when a refetch settles. */
function deferredGate(): { gate: Promise<void>; release: () => void } {
  let release = () => {}
  const gate = new Promise<void>((resolve) => {
    release = resolve
  })
  return { gate, release }
}

function mockVault(items: unknown[], gate: Promise<void>) {
  let vaultCalls = 0
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    if (url.endsWith('/api/vault') && isMethod(init, 'GET')) {
      vaultCalls += 1
      if (vaultCalls > 1) await gate
      return jsonResponse({ items, needs_organise: 0, no_arr_target: 0, outside_media_roots: 0 })
    }
    if (url.includes('/api/vault/organise/runs') && isMethod(init, 'GET')) {
      return jsonResponse({ items: [] })
    }
    return jsonResponse({ error: 'unexpected' }, 404)
  })
  vi.stubGlobal('fetch', fetchMock)
  return { fetchMock, vaultCalls: () => vaultCalls }
}

describe('vault refresh is user-initiated (#326)', () => {
  it('never shows Refreshing… on mount and owns the label for its own click', async () => {
    const { gate, release } = deferredGate()
    const mock = mockVault([ITEM], gate)
    const user = userEvent.setup()
    renderWithProviders(<VaultPage />, { route: '/vault' })

    // The initial read is not the operator's click.
    const button = screen.getByRole('button', { name: 'Refresh' })
    expect(button).toBeEnabled()
    await screen.findByTestId('vault-group-Shrek (2001)')
    expect(button).toHaveTextContent('Refresh')

    await user.click(button)
    await waitFor(() => expect(mock.vaultCalls()).toBe(2))
    const busy = screen.getByRole('button', { name: 'Refreshing…' })
    expect(busy).toBeDisabled()

    release()
    await waitFor(() => expect(screen.getByRole('button', { name: 'Refresh' })).toBeEnabled())
  })

  it('stays on Refresh while a background invalidation refetches the listing', async () => {
    const { gate, release } = deferredGate()
    const mock = mockVault([ITEM], gate)
    const { client } = renderWithProviders(<VaultPage />, { route: '/vault' })

    await screen.findByTestId('vault-group-Shrek (2001)')
    const refresh = screen.getByRole('button', { name: 'Refresh' })

    // An apply success invalidates `['vault']` behind the operator's back.
    const invalidated = client.invalidateQueries({ queryKey: queryKeys.vault })
    await waitFor(() => expect(mock.vaultCalls()).toBe(2))
    expect(refresh).toBeEnabled()
    expect(refresh).toHaveTextContent('Refresh')
    expect(screen.queryByRole('button', { name: 'Refreshing…' })).toBeNull()

    release()
    await invalidated
    expect(screen.getByRole('button', { name: 'Refresh' })).toBeEnabled()
  })
})
