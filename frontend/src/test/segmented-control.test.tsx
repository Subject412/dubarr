import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { describe, expect, it, vi } from 'vitest'
import {
  SegmentedControl,
  type SegmentedControlProps,
  type SegmentedOption,
} from '../components/SegmentedControl'

type Mode = 'manual' | 'automatic'

const OPTIONS: readonly SegmentedOption<Mode>[] = [
  { value: 'manual', label: 'Off' },
  { value: 'automatic', label: 'On' },
]

/** Controlled wrapper so a selection is observable through aria-pressed. */
function Harness({
  initial = 'manual',
  onChange = () => {},
  ...rest
}: {
  initial?: Mode
  onChange?: (value: Mode) => void
} & Partial<Pick<SegmentedControlProps<Mode>, 'disabled' | 'describedBy'>>) {
  const [value, setValue] = useState<Mode>(initial)
  return (
    <SegmentedControl
      label="Auto-approve"
      value={value}
      options={OPTIONS}
      onChange={(next) => {
        setValue(next)
        onChange(next)
      }}
      {...rest}
    />
  )
}

const off = () => screen.getByRole('button', { name: 'Off' })
const on = () => screen.getByRole('button', { name: 'On' })

describe('SegmentedControl', () => {
  it('renders a labelled group whose segments report the pressed state', () => {
    render(<Harness />)

    expect(screen.getByRole('group', { name: 'Auto-approve' })).toBeInTheDocument()
    expect(screen.getByText('Auto-approve')).toBeVisible()
    expect(off()).toHaveAttribute('aria-pressed', 'true')
    expect(on()).toHaveAttribute('aria-pressed', 'false')
  })

  it('makes only the selected segment tabbable', () => {
    render(<Harness />)

    expect(off()).toHaveAttribute('tabindex', '0')
    expect(on()).toHaveAttribute('tabindex', '-1')
  })

  it('selects on click but ignores a click on the already-selected segment', async () => {
    const user = userEvent.setup()
    const onChange = vi.fn()
    render(<Harness onChange={onChange} />)

    await user.click(on())
    expect(onChange).toHaveBeenCalledExactlyOnceWith('automatic')
    expect(on()).toHaveAttribute('aria-pressed', 'true')
    expect(off()).toHaveAttribute('aria-pressed', 'false')

    await user.click(on())
    expect(onChange).toHaveBeenCalledTimes(1)
  })

  it('moves focus with arrows without changing the value', async () => {
    const user = userEvent.setup()
    const onChange = vi.fn()
    render(<Harness onChange={onChange} />)

    off().focus()
    await user.keyboard('{ArrowRight}')
    expect(on()).toHaveFocus()
    await user.keyboard('{ArrowLeft}')
    expect(off()).toHaveFocus()

    await user.keyboard('{ArrowDown}')
    expect(on()).toHaveFocus()
    await user.keyboard('{ArrowUp}')
    expect(off()).toHaveFocus()

    expect(onChange).not.toHaveBeenCalled()
    expect(off()).toHaveAttribute('aria-pressed', 'true')
  })

  it('moves focus to the first and last enabled segment with Home and End', async () => {
    const user = userEvent.setup()
    render(<Harness />)

    on().focus()
    await user.keyboard('{Home}')
    expect(off()).toHaveFocus()
    await user.keyboard('{End}')
    expect(on()).toHaveFocus()
  })

  it('selects the focused segment with Space and Enter', async () => {
    const user = userEvent.setup()
    const onChange = vi.fn()
    render(<Harness onChange={onChange} />)

    off().focus()
    await user.keyboard('{ArrowRight}')
    await user.keyboard('{Enter}')
    expect(onChange).toHaveBeenLastCalledWith('automatic')
    expect(on()).toHaveAttribute('aria-pressed', 'true')

    await user.keyboard('{ArrowLeft}')
    await user.keyboard(' ')
    expect(onChange).toHaveBeenLastCalledWith('manual')
    expect(off()).toHaveAttribute('aria-pressed', 'true')
  })

  it('skips disabled segments when moving focus', async () => {
    const user = userEvent.setup()
    const onChange = vi.fn()
    render(
      <SegmentedControl
        label="Auto-mux"
        value="manual"
        options={[
          { value: 'manual', label: 'Off' },
          { value: 'automatic', label: 'On', disabled: true },
        ]}
        onChange={onChange}
      />,
    )

    expect(on()).toBeDisabled()
    off().focus()
    await user.keyboard('{ArrowRight}')
    // The only enabled segment is Off, so focus stays put rather than landing
    // on the disabled one.
    expect(off()).toHaveFocus()
    expect(onChange).not.toHaveBeenCalled()
  })

  it('disables every segment when the control is disabled', () => {
    render(<Harness disabled />)

    expect(off()).toBeDisabled()
    expect(on()).toBeDisabled()
    expect(off()).toHaveAttribute('tabindex', '-1')
    expect(on()).toHaveAttribute('tabindex', '-1')
  })

  it('wires describedBy to the group', () => {
    render(
      <>
        <p id="mode-help">Auto-approve approves exact matches only.</p>
        <Harness describedBy="mode-help" />
      </>,
    )

    expect(screen.getByRole('group', { name: 'Auto-approve' })).toHaveAttribute(
      'aria-describedby',
      'mode-help',
    )
  })
})
