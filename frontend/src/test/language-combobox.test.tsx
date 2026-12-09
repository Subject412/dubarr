import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { describe, expect, it, vi } from 'vitest'
import { LanguageCombobox } from '../components/LanguageCombobox'
import { jsonResponse, renderWithProviders } from './helpers'

/** A slice of the probe vocabulary, including the languages these tests type. */
const VOCABULARY = {
  languages: [
    { code: 'de', iso3: 'deu', iso2b: 'ger', name: 'German' },
    { code: 'en', iso3: 'eng', iso2b: 'eng', name: 'English' },
    { code: 'fr', iso3: 'fra', iso2b: 'fre', name: 'French' },
    { code: 'pl', iso3: 'pol', iso2b: 'pol', name: 'Polish' },
  ],
}

function languagesFetch(status = 200): ReturnType<typeof vi.fn> {
  return vi.fn(async (input: RequestInfo | URL) => {
    if (String(input).includes('/api/languages')) {
      return jsonResponse(VOCABULARY, status)
    }
    return jsonResponse({ error: 'unexpected' }, 404)
  })
}

/** The selected code is written beside the control, so a test can see the value. */
function Harness({
  initial = '',
  allowClear = false,
  disabled = false,
  describedBy,
  allowedCodes,
  invalid = false,
}: {
  initial?: string
  allowClear?: boolean
  disabled?: boolean
  describedBy?: string
  allowedCodes?: string[]
  invalid?: boolean
}) {
  const [value, setValue] = useState(initial)
  return (
    <div>
      <LanguageCombobox
        value={value}
        onChange={setValue}
        ariaLabel="Language"
        allowClear={allowClear}
        disabled={disabled}
        aria-describedby={describedBy}
        allowedCodes={allowedCodes}
        invalid={invalid}
      />
      <output data-testid="selected">{value}</output>
      <button type="button" data-testid="outside">
        elsewhere
      </button>
    </div>
  )
}

/** Two controls on one page share the one cached vocabulary read. */
function TwoControls() {
  const [first, setFirst] = useState('')
  const [second, setSecond] = useState('')
  return (
    <>
      <LanguageCombobox value={first} onChange={setFirst} ariaLabel="First language" />
      <LanguageCombobox value={second} onChange={setSecond} ariaLabel="Second language" />
    </>
  )
}

const selected = () => screen.getByTestId('selected').textContent

/** A DOMRect for stubbing the input's measured position. */
function rect({
  top,
  bottom,
  left = 100,
  width = 200,
}: {
  top: number
  bottom: number
  left?: number
  width?: number
}): DOMRect {
  return {
    x: left,
    y: top,
    width,
    height: bottom - top,
    top,
    right: left + width,
    bottom,
    left,
    toJSON: () => ({}),
  } as DOMRect
}

describe('LanguageCombobox (#322)', () => {
  it('opens the API vocabulary on click and shows each code with its display name', async () => {
    const fetchMock = languagesFetch()
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<Harness />)

    const input = screen.getByRole('combobox', { name: 'Language' })
    expect(input).toHaveAttribute('aria-expanded', 'false')
    await user.click(input)

    expect(input).toHaveAttribute('aria-expanded', 'true')
    const polish = await screen.findByRole('option', { name: 'Polish (pol)' })
    expect(polish).toBeInTheDocument()
    expect(screen.getByRole('option', { name: 'English (eng)' })).toBeInTheDocument()
    // The list is the vocabulary, not the row's languages.
    expect(screen.getAllByRole('option')).toHaveLength(4)
    // One page-level request, cached for every row.
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })

  it('portals the list to document.body so a clipped card cannot hide it', async () => {
    vi.stubGlobal('fetch', languagesFetch())
    const user = userEvent.setup()
    renderWithProviders(<Harness />)

    await user.click(screen.getByRole('combobox', { name: 'Language' }))
    const list = await screen.findByRole('listbox', { name: 'Language' })

    expect(list.parentElement).toBe(document.body)
    expect(screen.getByTestId('language-combobox')).not.toContainElement(list)
  })

  it('flips above a near-bottom input and re-anchors on scroll', async () => {
    vi.stubGlobal('fetch', languagesFetch())
    const user = userEvent.setup()
    renderWithProviders(<Harness />)

    const input = screen.getByRole('combobox', { name: 'Language' })
    const bounds = vi
      .spyOn(input, 'getBoundingClientRect')
      .mockReturnValue(rect({ top: 700, bottom: 724 }))
    await user.click(input)
    const list = await screen.findByRole('listbox', { name: 'Language' })

    // Little room below (32px) and 688px above: flip, and clamp horizontally.
    expect(list.style.position).toBe('fixed')
    expect(list.style.top).toBe('')
    expect(list.style.bottom).toBe('72px')
    expect(list.style.left).toBe('100px')

    bounds.mockReturnValue(rect({ top: 650, bottom: 674 }))
    fireEvent.scroll(window)
    await waitFor(() => expect(list.style.bottom).toBe('122px'))
  })

  it('keeps focus on the input after choosing an option', async () => {
    vi.stubGlobal('fetch', languagesFetch())
    const user = userEvent.setup()
    renderWithProviders(<Harness />)

    const input = screen.getByRole('combobox', { name: 'Language' })
    await user.click(input)
    await user.click(await screen.findByRole('option', { name: 'Polish (pol)' }))

    expect(input).toHaveFocus()
    expect(input).toHaveValue('Polish (pol)')
    expect(selected()).toBe('pl')
  })

  it('loads the vocabulary once for two controls on the same page', async () => {
    const fetchMock = languagesFetch()
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<TwoControls />)

    const first = screen.getByRole('combobox', { name: 'First language' })
    const second = screen.getByRole('combobox', { name: 'Second language' })
    await user.click(first)
    await screen.findByRole('option', { name: 'Polish (pol)' })
    await user.click(second)
    await waitFor(() => expect(second).toHaveAttribute('aria-expanded', 'true'))
    await screen.findByRole('option', { name: 'Polish (pol)' })

    expect(fetchMock).toHaveBeenCalledTimes(1)
  })

  it('filters on the typed code or display name without changing the value', async () => {
    vi.stubGlobal('fetch', languagesFetch())
    const user = userEvent.setup()
    renderWithProviders(<Harness />)

    const input = screen.getByRole('combobox', { name: 'Language' })
    await user.type(input, 'pol')
    expect(await screen.findByRole('option', { name: 'Polish (pol)' })).toBeInTheDocument()
    expect(screen.queryByRole('option', { name: /English/ })).not.toBeInTheDocument()
    expect(selected()).toBe('')

    await user.clear(input)
    await user.type(input, 'English')
    expect(await screen.findByRole('option', { name: 'English (eng)' })).toBeInTheDocument()
    expect(screen.queryByRole('option', { name: /Polish/ })).not.toBeInTheDocument()
    expect(selected()).toBe('')

    // ISO 639-3 (deu) and ISO 639-2/B (ger) both surface German; choosing it
    // still stores the canonical two-letter code.
    await user.clear(input)
    await user.type(input, 'deu')
    expect(await screen.findByRole('option', { name: 'German (deu)' })).toBeInTheDocument()
    expect(screen.queryByRole('option', { name: /Polish/ })).not.toBeInTheDocument()

    await user.clear(input)
    await user.type(input, 'ger')
    expect(await screen.findByRole('option', { name: 'German (deu)' })).toBeInTheDocument()
    await user.keyboard('{Enter}')
    expect(selected()).toBe('de')
  })

  it('filters on the two-letter code alone and stores it', async () => {
    vi.stubGlobal('fetch', languagesFetch())
    const user = userEvent.setup()
    renderWithProviders(<Harness />)

    const input = screen.getByRole('combobox', { name: 'Language' })
    await user.type(input, 'pl')

    // "pl" is Polish's ISO 639-1 code and appears in no other row's name,
    // iso3 or /B alias, so the two-letter query admits exactly one option.
    expect(await screen.findByRole('option', { name: 'Polish (pol)' })).toBeInTheDocument()
    expect(screen.getAllByRole('option')).toHaveLength(1)
    expect(screen.queryByRole('option', { name: /English/ })).not.toBeInTheDocument()
    expect(screen.queryByRole('option', { name: /German/ })).not.toBeInTheDocument()
    expect(screen.queryByRole('option', { name: /French/ })).not.toBeInTheDocument()
    expect(selected()).toBe('')

    await user.keyboard('{Enter}')
    expect(selected()).toBe('pl')
  })

  it('selects the highlighted option with ArrowDown and Enter', async () => {
    vi.stubGlobal('fetch', languagesFetch())
    const user = userEvent.setup()
    renderWithProviders(<Harness />)

    const input = screen.getByRole('combobox', { name: 'Language' })
    await user.type(input, 'pol')
    await screen.findByRole('option', { name: 'Polish (pol)' })
    await user.keyboard('{ArrowDown}{Enter}')

    expect(selected()).toBe('pl')
    expect(input).toHaveValue('Polish (pol)')
    expect(input).toHaveAttribute('aria-expanded', 'false')
  })

  it('keeps the active option in view as the highlight moves', async () => {
    vi.stubGlobal('fetch', languagesFetch())
    const original = Element.prototype.scrollIntoView
    const scroll = vi.fn()
    Element.prototype.scrollIntoView = scroll as unknown as typeof Element.prototype.scrollIntoView
    try {
      const user = userEvent.setup()
      renderWithProviders(<Harness />)

      const input = screen.getByRole('combobox', { name: 'Language' })
      await user.click(input)
      await screen.findByRole('option', { name: 'Polish (pol)' })
      await user.keyboard('{ArrowDown}{ArrowDown}')

      expect(scroll).toHaveBeenCalledWith({ block: 'nearest' })
      const activeId = input.getAttribute('aria-activedescendant')
      expect(activeId).toBe(screen.getByRole('option', { name: 'French (fra)' }).id)
    } finally {
      Element.prototype.scrollIntoView = original
    }
  })

  it('moves the active option with the arrow keys and Home/End', async () => {
    vi.stubGlobal('fetch', languagesFetch())
    const user = userEvent.setup()
    renderWithProviders(<Harness allowClear />)

    const input = screen.getByRole('combobox', { name: 'Language' })
    await user.click(input)
    const list = await screen.findByRole('listbox', { name: 'Language' })
    const options = within(list).getAllByRole('option')
    // "Any language" heads the list; the vocabulary follows.
    expect(options[0]).toHaveTextContent('Any language')
    expect(input).toHaveAttribute('aria-activedescendant', options[0].id)

    await user.keyboard('{ArrowDown}')
    expect(input).toHaveAttribute('aria-activedescendant', options[1].id)
    await user.keyboard('{End}{Enter}')
    expect(selected()).toBe('pl')
  })

  it('closes on Escape and leaves the selected value untouched', async () => {
    vi.stubGlobal('fetch', languagesFetch())
    const user = userEvent.setup()
    renderWithProviders(<Harness initial="pl" />)

    const input = screen.getByRole('combobox', { name: 'Language' })
    await waitFor(() => expect(input).toHaveValue('Polish (pol)'))
    await user.click(input)
    await user.type(input, 'zz')
    await user.keyboard('{Escape}')

    expect(screen.queryByRole('listbox')).not.toBeInTheDocument()
    expect(input).toHaveValue('Polish (pol)')
    expect(selected()).toBe('pl')
  })

  it('closes when the pointer goes down outside the control', async () => {
    vi.stubGlobal('fetch', languagesFetch())
    const user = userEvent.setup()
    renderWithProviders(<Harness />)

    await user.click(screen.getByRole('combobox', { name: 'Language' }))
    await screen.findByRole('listbox', { name: 'Language' })
    await user.click(screen.getByTestId('outside'))

    expect(screen.queryByRole('listbox')).not.toBeInTheDocument()
    expect(selected()).toBe('')
  })

  it('cannot store free text: an unmatched query has no option and blur reverts', async () => {
    vi.stubGlobal('fetch', languagesFetch())
    const user = userEvent.setup()
    renderWithProviders(<Harness initial="pl" />)

    const input = screen.getByRole('combobox', { name: 'Language' })
    await waitFor(() => expect(input).toHaveValue('Polish (pol)'))
    await user.click(input)
    await user.type(input, 'zz')

    expect(screen.getByText('No matching language')).toBeInTheDocument()
    expect(input).not.toHaveAttribute('aria-activedescendant')
    await user.keyboard('{Enter}')
    expect(selected()).toBe('pl')

    await user.tab()
    expect(input).toHaveValue('Polish (pol)')
    expect(selected()).toBe('pl')
  })

  it('reverts typed text on blur without touching the previous value', async () => {
    vi.stubGlobal('fetch', languagesFetch())
    const user = userEvent.setup()
    renderWithProviders(<Harness />)

    const input = screen.getByRole('combobox', { name: 'Language' })
    await user.type(input, 'pol')
    await screen.findByRole('option', { name: 'Polish (pol)' })
    // Nothing is chosen: clicking away must not store the typed text.
    await user.tab()

    expect(input).toHaveValue('')
    expect(selected()).toBe('')
  })

  it('offers Any language when allowClear is set and clears the value', async () => {
    vi.stubGlobal('fetch', languagesFetch())
    const user = userEvent.setup()
    renderWithProviders(<Harness initial="pl" allowClear />)

    const input = screen.getByRole('combobox', { name: 'Language' })
    await waitFor(() => expect(input).toHaveValue('Polish (pol)'))
    await user.click(input)
    await user.click(await screen.findByRole('option', { name: 'Any language' }))

    expect(selected()).toBe('')
    expect(input).toHaveValue('')
  })

  it('does not open or change when disabled', async () => {
    vi.stubGlobal('fetch', languagesFetch())
    renderWithProviders(<Harness initial="pl" disabled />)

    const input = screen.getByRole('combobox', { name: 'Language' })
    expect(input).toBeDisabled()
    fireEvent.click(input)
    fireEvent.keyDown(input, { key: 'ArrowDown' })
    fireEvent.focus(input)

    expect(input).toHaveAttribute('aria-expanded', 'false')
    expect(screen.queryByRole('listbox')).not.toBeInTheDocument()
    expect(selected()).toBe('pl')
  })

  it('forwards the help id Field passes as aria-describedby', () => {
    vi.stubGlobal('fetch', languagesFetch())
    renderWithProviders(<Harness describedBy="help-language-code" />)

    expect(screen.getByRole('combobox', { name: 'Language' })).toHaveAttribute(
      'aria-describedby',
      'help-language-code',
    )
  })

  it('limits the list to allowedCodes while keeping an outside selection visible', async () => {
    vi.stubGlobal('fetch', languagesFetch())
    const user = userEvent.setup()
    renderWithProviders(<Harness initial="fr" allowClear allowedCodes={['pl', 'en']} />)

    const input = screen.getByRole('combobox', { name: 'Language' })
    // The full vocabulary still names the current value, even though the list
    // does not offer it.
    await waitFor(() => expect(input).toHaveValue('French (fra)'))
    await user.click(input)

    expect(screen.getByRole('option', { name: 'Any language' })).toBeInTheDocument()
    expect(screen.getByRole('option', { name: 'Polish (pol)' })).toBeInTheDocument()
    expect(screen.getByRole('option', { name: 'English (eng)' })).toBeInTheDocument()
    expect(screen.queryByRole('option', { name: 'German (deu)' })).not.toBeInTheDocument()
    expect(screen.queryByRole('option', { name: 'French (fra)' })).not.toBeInTheDocument()
  })

  it('marks an invalid field and forwards the error id as aria-describedby', () => {
    vi.stubGlobal('fetch', languagesFetch())
    renderWithProviders(
      <Harness invalid describedBy="track-language-error-1" allowedCodes={['pl']} />,
    )

    const input = screen.getByRole('combobox', { name: 'Language' })
    expect(input).toHaveAttribute('aria-invalid', 'true')
    expect(input).toHaveAttribute('aria-describedby', 'track-language-error-1')
  })

  it('shows a retryable error when the vocabulary cannot be fetched', async () => {
    const fetchMock = languagesFetch(500)
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<Harness />)

    const error = await screen.findByTestId('language-combobox-error')
    expect(error).toHaveTextContent('Could not load languages.')
    const combobox = screen.getByRole('combobox', { name: 'Language' })
    expect(combobox).toHaveAttribute('aria-invalid', 'true')

    // A suppressed list must not claim to be expanded.
    await user.click(combobox)
    expect(combobox).toHaveAttribute('aria-expanded', 'false')
    expect(screen.queryByRole('listbox')).not.toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: 'Retry' }))
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(2))
  })
})
