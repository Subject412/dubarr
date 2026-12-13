import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { Checkbox } from '../components/ui'

describe('Checkbox', () => {
  it('renders a native checkbox with the given accessible name', () => {
    render(<Checkbox label="Select Smerfy S01E01" checked={false} onChange={() => {}} />)

    const box = screen.getByRole('checkbox', { name: 'Select Smerfy S01E01' })
    expect(box).toHaveAttribute('type', 'checkbox')
    expect(box).not.toBeChecked()
  })

  it('sets the native indeterminate property for a partial selection', () => {
    const { rerender } = render(
      <Checkbox label="Select all rows" checked={false} indeterminate onChange={() => {}} />,
    )
    const box = screen.getByRole('checkbox', {
      name: 'Select all rows',
    }) as HTMLInputElement
    // The DOM property, not an attribute: assistive tech reads it as "mixed".
    expect(box.indeterminate).toBe(true)

    rerender(
      <Checkbox
        label="Select all rows"
        checked={false}
        indeterminate={false}
        onChange={() => {}}
      />,
    )
    expect(box.indeterminate).toBe(false)
  })

  it('reports a toggle and a disabled reason', async () => {
    const onChange = vi.fn()
    const user = userEvent.setup()
    render(<Checkbox label="Select row" checked={false} onChange={onChange} />)
    await user.click(screen.getByRole('checkbox', { name: 'Select row' }))
    expect(onChange).toHaveBeenCalledTimes(1)
  })

  it('is disabled with the reason as its title', () => {
    render(
      <Checkbox
        label="Select file"
        checked={false}
        disabled
        title="This file has not been picked up yet."
        onChange={() => {}}
      />,
    )
    const box = screen.getByRole('checkbox', { name: 'Select file' })
    expect(box).toBeDisabled()
    expect(box).toHaveAttribute('title', 'This file has not been picked up yet.')
  })
})
