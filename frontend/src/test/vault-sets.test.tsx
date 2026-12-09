import { act, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { VaultItem, VaultSetItem, VaultSetMemberItem } from '../lib/api'
import { queryKeys } from '../lib/hooks'
import { groupVaultTracks, LEGACY_SET_LABEL, setStateLabel } from '../lib/vault'
import { VaultPage } from '../pages/Vault'
import { isMethod, jsonResponse, renderWithProviders } from './helpers'

/** One archived track; tests override only what the case is about. */
function track(overrides: Partial<VaultItem> = {}): VaultItem {
  return {
    id: 1,
    title: 'Shrek',
    media_type: 'movie',
    season_number: null,
    episode_number: null,
    filename: 'Shrek.2001.pl.mka',
    file_size: 1024,
    missing: false,
    sha256: 'deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef',
    language: 'pl',
    variant: 'dubbing',
    codec: 'eac3',
    channels: '5.1',
    channel_count: 6,
    source_release_name: 'Shrek.2001.PL.DUB.mkv',
    created_at: '2026-11-22 10:00:00',
    folder: 'Shrek (2001)',
    path: 'Shrek (2001)/Shrek.2001.pl.mka',
    expected_path: '',
    location_state: 'in_place',
    path_shape: 'relative',
    set_id: null,
    set_state: '',
    set_donor: '',
    track_role: 'archival',
    ...overrides,
  }
}

/** One member row of a set listing; the vault row carries the richer metadata. */
function member(overrides: Partial<VaultSetMemberItem> = {}): VaultSetMemberItem {
  return {
    id: 1,
    set_id: 5,
    vault_media_id: 1,
    season_number: null,
    episode_number: null,
    group_uuid: 'group-5',
    language: 'pl',
    variant: 'standard',
    import_queue_id: 9,
    source_release_name: 'Shrek.2001.PL.DUB.mkv',
    path: 'Shrek (2001)/Shrek.2001.pl.mka',
    sha256: 'deadbeef',
    missing: false,
    track_role: 'archival',
    ...overrides,
  }
}

/** One set listing; the page only reads the label, state and mixed flag. */
function set(overrides: Partial<VaultSetItem> = {}): VaultSetItem {
  return {
    id: 5,
    group_uuid: 'group-5',
    vault_media_id: 1,
    season_number: null,
    episode_number: null,
    state: 'active',
    detail: '',
    import_queue_id: 9,
    donor_label: 'Shrek.2001.PL.DUB',
    created_at: '2026-11-22 10:00:00',
    retired_at: '',
    mixed: false,
    mixed_dimensions: [],
    mixed_group_conflict: false,
    members: [member()],
    ...overrides,
  }
}

/** Two sets and one legacy row in the same folder — the grouping's whole point. */
const ITEMS: VaultItem[] = [
  track({ id: 1, filename: 'a.pl.mka', set_id: 5, set_state: 'active', set_donor: 'Shrek.2001.PL.DUB' }),
  track({
    id: 2,
    filename: 'b.en.mka',
    language: 'en',
    set_id: 5,
    set_state: 'active',
    set_donor: 'Shrek.2001.PL.DUB',
  }),
  track({
    id: 3,
    filename: 'c.pl.mka',
    set_id: 6,
    set_state: 'needs_attention',
    set_donor: 'Shrek.OTHER.mkv',
  }),
  // Sorts first by file name but is legacy, so it must still be the last group.
  track({ id: 4, filename: '0-legacy.pl.mka', set_id: null }),
]

const SETS: VaultSetItem[] = [
  set({ id: 6, donor_label: 'Shrek.OTHER.mkv', state: 'needs_attention', mixed: true, mixed_dimensions: ['source_release_name'], members: [member({ id: 3, set_id: 6 })] }),
  set({ id: 5, members: [member({ id: 1 }), member({ id: 2, language: 'en' })] }),
]

function vaultFetch(
  overrides: {
    items?: VaultItem[]
    missing?: number
    sets?: unknown
    anomalies?: unknown
    setsStatus?: number
    anomaliesStatus?: number
  } = {},
) {
  return vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    if (url.endsWith('/api/vault/organise/runs') && isMethod(init, 'GET')) {
      return jsonResponse({ items: [] })
    }
    if (url.endsWith('/api/vault/sets/anomalies') && isMethod(init, 'GET')) {
      if (overrides.anomaliesStatus) {
        return jsonResponse({ error: 'boom' }, overrides.anomaliesStatus)
      }
      return jsonResponse(overrides.anomalies ?? { conflicts: [], mixed_sets: [] })
    }
    if (url.endsWith('/api/vault/sets') && isMethod(init, 'GET')) {
      if (overrides.setsStatus) {
        return jsonResponse({ error: 'boom' }, overrides.setsStatus)
      }
      return jsonResponse(overrides.sets ?? { sets: SETS, legacy: [member({ id: 4, set_id: null })] })
    }
    if (url.endsWith('/api/vault') && isMethod(init, 'GET')) {
      return jsonResponse({
        items: overrides.items ?? ITEMS,
        missing: overrides.missing ?? 0,
        needs_organise: 0,
        no_arr_target: 0,
        outside_media_roots: 0,
      })
    }
    return jsonResponse({ error: 'unexpected' }, 404)
  })
}

describe('groupVaultTracks by Vault Set', () => {
  it('groups rows by set within a folder, legacy last, with label, state and member count', () => {
    const groups = groupVaultTracks(ITEMS, SETS)

    expect(groups).toHaveLength(1)
    expect(groups[0].folder).toBe('Shrek (2001)')
    expect(groups[0].items).toHaveLength(4)

    // Sets sort by donor label; the legacy bucket always sits last even though
    // its file name sorts first.
    expect(groups[0].sets.map((group) => group.label)).toEqual([
      'Shrek.2001.PL.DUB',
      'Shrek.OTHER.mkv',
      LEGACY_SET_LABEL,
    ])
    expect(groups[0].sets.map((group) => group.items.length)).toEqual([2, 1, 1])
    expect(groups[0].sets.map((group) => group.stateLabel)).toEqual([
      'Active',
      'Needs attention',
      '',
    ])
    expect(groups[0].sets[1].mixed).toBe(true)
    expect(groups[0].sets[2].legacy).toBe(true)
    expect(groups[0].sets[2].setID).toBeNull()
  })

  it('reads the set label and state from the rows when the set listing is absent', () => {
    const groups = groupVaultTracks(ITEMS)

    expect(groups[0].sets[0].label).toBe('Shrek.2001.PL.DUB')
    expect(groups[0].sets[0].state).toBe('active')
    expect(groups[0].sets[2].legacy).toBe(true)
  })

  it('names every lifecycle state, including needs_attention', () => {
    expect(setStateLabel('active')).toBe('Active')
    expect(setStateLabel('installing')).toBe('Installing')
    expect(setStateLabel('retiring')).toBe('Retiring')
    expect(setStateLabel('superseded')).toBe('Superseded')
    expect(setStateLabel('needs_attention')).toBe('Needs attention')
    expect(setStateLabel('')).toBe('')
  })
})

describe('the vault page grouped by set', () => {
  it('shows each set and the legacy bucket inside the folder', async () => {
    const user = userEvent.setup()
    vi.stubGlobal('fetch', vaultFetch())
    renderWithProviders(<VaultPage />, { route: '/vault' })

    const folder = await screen.findByTestId('vault-group-Shrek (2001)')
    // Collapsed, the folder still summarises its sets (donor, state, count).
    const chip = within(folder).getByTestId('vault-set-chip-Shrek (2001)::5')
    expect(within(chip).getByText('Shrek.2001.PL.DUB')).toBeInTheDocument()
    expect(within(chip).getByText('Active')).toBeInTheDocument()
    expect(within(chip).getByText('2 members')).toBeInTheDocument()

    await user.click(within(folder).getByRole('button'))

    const primary = within(folder).getByTestId('vault-set-Shrek (2001)::5')
    expect(within(primary).getByText('2 members')).toBeInTheDocument()
    // The header is a row-group header, not a stray data cell.
    const setHeader = primary.querySelector('th')
    expect(setHeader).not.toBeNull()
    expect(setHeader).toHaveAttribute('scope', 'rowgroup')

    const other = within(folder).getByTestId('vault-set-Shrek (2001)::6')
    expect(within(other).getByText('Shrek.OTHER.mkv')).toBeInTheDocument()
    expect(within(other).getByText('Needs attention')).toBeInTheDocument()
    expect(within(other).getByText('Mixed set')).toBeInTheDocument()
    expect(within(other).getByText(/disagree on source_release_name/)).toBeInTheDocument()

    const legacy = within(folder).getByTestId('vault-set-Shrek (2001)::legacy')
    expect(within(legacy).getByText(LEGACY_SET_LABEL)).toBeInTheDocument()
    expect(within(legacy).getByText('No set')).toBeInTheDocument()
    expect(within(legacy).getByText(/never reused or upgraded/)).toBeInTheDocument()

    // Rows follow their own set header: two under set 5, the legacy row last.
    const headers = within(folder)
      .getAllByTestId(/^vault-set-Shrek/)
      .map((row) => row.getAttribute('data-testid'))
    expect(headers).toEqual([
      'vault-set-Shrek (2001)::5',
      'vault-set-Shrek (2001)::6',
      'vault-set-Shrek (2001)::legacy',
    ])
    expect(within(folder).getAllByTestId(/^vault-item-/)).toHaveLength(4)
  })

  it('reports mixed sets and recorded conflicts read-only', async () => {
    const fetchMock = vaultFetch({
      anomalies: {
        conflicts: [
          {
            id: 11,
            kind: 'duplicate_member',
            vault_media_id: 1,
            season_number: null,
            episode_number: null,
            language: 'pl',
            variant: 'standard',
            group_uuid: 'group-5',
            track_id: 77,
            detail: 'pre-0017 duplicate member; kept as legacy and excluded from set reuse',
            detected_at: '2026-11-22 10:00:00',
            resolved_at: '',
            path: 'Shrek (2001)/Shrek.2001.pl.mka',
          },
        ],
        mixed_sets: [set({ id: 6, donor_label: 'Shrek.OTHER.mkv', mixed: true })],
      },
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<VaultPage />, { route: '/vault' })

    const report = await screen.findByTestId('vault-set-anomalies')
    expect(within(report).getByText('Vault set conflicts')).toBeInTheDocument()
    expect(within(report).getByText('Mixed sets (1)')).toBeInTheDocument()
    expect(within(report).getByText('Recorded conflicts (1)')).toBeInTheDocument()
    expect(within(report).getByText('Duplicate member')).toBeInTheDocument()
    expect(within(report).getByText('Shrek (2001)/Shrek.2001.pl.mka')).toBeInTheDocument()
    expect(within(report).getByText(/pre-0017 duplicate member/)).toBeInTheDocument()
    // A report only: no apply/repair control and no write.
    expect(within(report).queryByRole('button')).toBeNull()
    expect(fetchMock.mock.calls.some(([, init]) => isMethod(init as RequestInit, 'POST'))).toBe(
      false,
    )
  })

  it('marks a missing file on its row, set header and the report', async () => {
    const user = userEvent.setup()
    vi.stubGlobal(
      'fetch',
      vaultFetch({
        items: ITEMS.map((item) => (item.id === 1 ? { ...item, missing: true } : item)),
        missing: 1,
        anomalies: {
          conflicts: [],
          mixed_sets: [],
          missing: [member({ id: 1 })],
        },
      }),
    )
    renderWithProviders(<VaultPage />, { route: '/vault' })

    const folder = await screen.findByTestId('vault-group-Shrek (2001)')
    await user.click(within(folder).getByRole('button'))

    const primary = within(folder).getByTestId('vault-set-Shrek (2001)::5')
    expect(within(primary).getByText('1 missing')).toBeInTheDocument()
    const other = within(folder).getByTestId('vault-set-Shrek (2001)::6')
    expect(within(other).queryByText(/missing/)).toBeNull()

    const lost = within(folder).getByTestId('vault-item-1')
    expect(within(lost).getByTitle('The archived file is missing from disk.')).toHaveTextContent(
      'File missing',
    )
    expect(within(within(folder).getByTestId('vault-item-2')).queryByText('File missing')).toBeNull()

    const report = await screen.findByTestId('vault-set-anomalies')
    expect(within(report).getByText('Missing files (1)')).toBeInTheDocument()
    expect(within(report).getByText('Shrek (2001)/Shrek.2001.pl.mka')).toBeInTheDocument()
    expect(screen.getByTestId('vault-location-summary')).toHaveTextContent(
      '1 track is missing from disk and cannot be muxed.',
    )
  })

  it('keeps the vault rows when the set reads fail, with one-line notices', async () => {
    const user = userEvent.setup()
    vi.stubGlobal('fetch', vaultFetch({ setsStatus: 500, anomaliesStatus: 500 }))
    renderWithProviders(<VaultPage />, { route: '/vault' })

    // The archive itself still renders every row.
    const folder = await screen.findByTestId('vault-group-Shrek (2001)')
    await user.click(within(folder).getByRole('button'))
    expect(within(folder).getAllByTestId(/^vault-item-/)).toHaveLength(4)

    // The failure is named once, not silently swallowed into `Set #N`, and the
    // missing conflict report is covered rather than reading as "no conflicts".
    expect(screen.getByTestId('vault-sets-error')).toHaveTextContent(
      'Set details unavailable (set headers or the conflict report)',
    )
    expect(screen.getByTestId('vault-sets-error')).toHaveTextContent(
      'the archive below is still current.',
    )
    expect(screen.queryByTestId('vault-set-anomalies')).toBeNull()
  })

  it('names a failed conflict report instead of reading as no conflicts', async () => {
    vi.stubGlobal('fetch', vaultFetch({ anomaliesStatus: 500 }))
    renderWithProviders(<VaultPage />, { route: '/vault' })

    // The set listing is fine, so the archive still carries its headers.
    const folder = await screen.findByTestId('vault-group-Shrek (2001)')
    await userEvent.setup().click(within(folder).getByRole('button'))
    expect(within(folder).getByText('Shrek.2001.PL.DUB')).toBeInTheDocument()

    // The vanished panel is stated, not left to look like an empty report.
    expect(await screen.findByTestId('vault-sets-error')).toHaveTextContent('the conflict report')
    expect(screen.queryByTestId('vault-set-anomalies')).toBeNull()
  })

  it('keeps the set headers without a notice when a background refetch fails', async () => {
    const base = vaultFetch()
    let failSets = false
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        if (failSets && String(input).endsWith('/api/vault/sets') && isMethod(init, 'GET')) {
          return jsonResponse({ error: 'boom' }, 500)
        }
        return base(input, init)
      }),
    )
    const user = userEvent.setup()
    const { client } = renderWithProviders(<VaultPage />, { route: '/vault' })

    const folder = await screen.findByTestId('vault-group-Shrek (2001)')
    await user.click(within(folder).getByRole('button'))
    expect(within(folder).getByText('Shrek.2001.PL.DUB')).toBeInTheDocument()

    failSets = true
    await act(async () => {
      await client.refetchQueries({ queryKey: queryKeys.vaultSets, exact: true })
    })

    // The failure left the cached answer in place: the headers are still real,
    // so claiming the details are unavailable would be a lie.
    expect(screen.queryByTestId('vault-sets-error')).toBeNull()
    expect(within(folder).getByText('Shrek.2001.PL.DUB')).toBeInTheDocument()
  })
})
