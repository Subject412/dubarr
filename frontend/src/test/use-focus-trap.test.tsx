import { StrictMode, useRef, type RefObject } from 'react'
import { fireEvent, render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { useFocusTrap } from '../components/useFocusTrap'

beforeEach(() => {
  document.body.style.overflow = ''
})

type TrapProps = {
  active: boolean
  label?: string
  onEscape?: () => void
  initialFocusRef?: RefObject<HTMLElement | null>
  returnFocusRef?: RefObject<HTMLElement | null>
  lockScroll?: boolean
}

/** A trap container with two usable buttons and three the filter must skip. */
function Trap({
  active,
  label = 'trap',
  onEscape,
  initialFocusRef,
  returnFocusRef,
  lockScroll,
}: TrapProps) {
  const ref = useRef<HTMLDivElement>(null)
  useFocusTrap(active, ref, { onEscape, initialFocusRef, returnFocusRef, lockScroll })
  return (
    <div ref={ref} tabIndex={-1} aria-label={`${label} container`}>
      <button type="button">{label}-first</button>
      <button type="button">{label}-second</button>
      <button type="button" disabled>
        {label}-disabled
      </button>
      <span aria-hidden="true">
        <button type="button">{label}-aria-hidden</button>
      </span>
      <button type="button" hidden>
        {label}-hidden
      </button>
      <button type="button" tabIndex={-1}>
        {label}-tabindex
      </button>
    </div>
  )
}

describe('useFocusTrap', () => {
  it('focuses the first focusable element on activation', () => {
    render(<Trap active />)
    expect(screen.getByRole('button', { name: 'trap-first' })).toHaveFocus()
  })

  it('prefers initialFocusRef over the first focusable element', () => {
    function Scene() {
      const initial = useRef<HTMLButtonElement>(null)
      return (
        <>
          <button type="button" ref={initial}>
            outside
          </button>
          <Trap active initialFocusRef={initial} />
        </>
      )
    }
    render(<Scene />)
    expect(screen.getByRole('button', { name: 'outside' })).toHaveFocus()
  })

  it('focuses the container when it has no focusable children', () => {
    function EmptyTrap({ active }: { active: boolean }) {
      const ref = useRef<HTMLDivElement>(null)
      useFocusTrap(active, ref)
      return <div ref={ref} tabIndex={-1} aria-label="empty container" />
    }
    render(<EmptyTrap active />)
    expect(screen.getByLabelText('empty container')).toHaveFocus()
  })

  it('wraps Tab at the last focusable and Shift+Tab at the first, skipping filtered elements', () => {
    render(<Trap active />)
    const first = screen.getByRole('button', { name: 'trap-first' })
    const second = screen.getByRole('button', { name: 'trap-second' })
    expect(first).toHaveFocus()

    second.focus()
    fireEvent.keyDown(second, { key: 'Tab' })
    expect(first).toHaveFocus()

    fireEvent.keyDown(first, { key: 'Tab', shiftKey: true })
    expect(second).toHaveFocus()
  })

  it('wraps Tab and Shift+Tab when the container itself has focus', () => {
    render(<Trap active />)
    const container = screen.getByLabelText('trap container')
    const first = screen.getByRole('button', { name: 'trap-first' })
    const second = screen.getByRole('button', { name: 'trap-second' })

    container.focus()
    fireEvent.keyDown(container, { key: 'Tab' })
    expect(first).toHaveFocus()

    container.focus()
    fireEvent.keyDown(container, { key: 'Tab', shiftKey: true })
    expect(second).toHaveFocus()
  })

  it('wraps from a trailing non-tabbable node inside the trap', () => {
    render(<Trap active />)
    const first = screen.getByRole('button', { name: 'trap-first' })
    const second = screen.getByRole('button', { name: 'trap-second' })
    const title = screen.getByRole('button', { name: 'trap-tabindex' })

    title.focus()
    expect(title).toHaveFocus()
    fireEvent.keyDown(title, { key: 'Tab' })
    expect(first).toHaveFocus()

    title.focus()
    fireEvent.keyDown(title, { key: 'Tab', shiftKey: true })
    expect(second).toHaveFocus()
  })

  it('moves to the directional neighbour from a mid-sequence non-tabbable node', () => {
    function MixedTrap() {
      const ref = useRef<HTMLDivElement>(null)
      useFocusTrap(true, ref)
      return (
        <div ref={ref} tabIndex={-1} aria-label="mixed container">
          <button type="button">mixed-first</button>
          <button type="button">mixed-second</button>
          <button type="button" tabIndex={-1}>
            mixed-title
          </button>
          <button type="button">mixed-third</button>
        </div>
      )
    }
    render(<MixedTrap />)
    const title = screen.getByRole('button', { name: 'mixed-title' })

    title.focus()
    fireEvent.keyDown(title, { key: 'Tab' })
    expect(screen.getByRole('button', { name: 'mixed-third' })).toHaveFocus()

    title.focus()
    fireEvent.keyDown(title, { key: 'Tab', shiftKey: true })
    expect(screen.getByRole('button', { name: 'mixed-second' })).toHaveFocus()
  })

  it('reads the latest options without re-registering the listener', () => {
    const add = vi.spyOn(document, 'addEventListener')
    const firstEscape = vi.fn()
    const nextEscape = vi.fn()
    const { rerender } = render(<Trap active onEscape={firstEscape} />)

    const keydownAdds = () => add.mock.calls.filter((call) => call[0] === 'keydown')
    expect(keydownAdds()).toHaveLength(1)

    rerender(<Trap active onEscape={nextEscape} />)
    expect(keydownAdds()).toHaveLength(1)

    fireEvent.keyDown(document.activeElement!, { key: 'Escape' })
    expect(nextEscape).toHaveBeenCalledTimes(1)
    expect(firstEscape).not.toHaveBeenCalled()
  })

  it('registers one document keydown listener and removes it on deactivation', () => {
    const add = vi.spyOn(document, 'addEventListener')
    const remove = vi.spyOn(document, 'removeEventListener')
    const { rerender } = render(<Trap active />)

    const adds = add.mock.calls.filter((call) => call[0] === 'keydown')
    expect(adds).toHaveLength(1)
    expect(remove.mock.calls.filter((call) => call[0] === 'keydown')).toHaveLength(0)

    rerender(<Trap active={false} />)
    const removes = remove.mock.calls.filter((call) => call[0] === 'keydown')
    expect(adds).toHaveLength(1)
    expect(removes).toHaveLength(1)
    expect(removes[0][1]).toBe(adds[0][1])
  })

  it('releases the scroll lock and listener on unmount', () => {
    const { unmount } = render(<Trap active />)
    expect(document.body.style.overflow).toBe('hidden')

    const remove = vi.spyOn(document, 'removeEventListener')
    unmount()
    expect(document.body.style.overflow).toBe('')
    expect(remove.mock.calls.filter((call) => call[0] === 'keydown')).toHaveLength(1)
  })

  it('calls onEscape only while active', () => {
    const onEscape = vi.fn()
    const { rerender } = render(<Trap active onEscape={onEscape} />)
    fireEvent.keyDown(document.activeElement!, { key: 'Escape' })
    expect(onEscape).toHaveBeenCalledTimes(1)

    rerender(<Trap active={false} onEscape={onEscape} />)
    fireEvent.keyDown(document.body, { key: 'Escape' })
    expect(onEscape).toHaveBeenCalledTimes(1)
  })

  it('restores focus to the element that was focused at activation', () => {
    const { rerender } = render(
      <>
        <button type="button">opener</button>
        <Trap active={false} />
      </>,
    )
    const opener = screen.getByRole('button', { name: 'opener' })
    opener.focus()

    rerender(
      <>
        <button type="button">opener</button>
        <Trap active />
      </>,
    )
    expect(screen.getByRole('button', { name: 'trap-first' })).toHaveFocus()

    rerender(
      <>
        <button type="button">opener</button>
        <Trap active={false} />
      </>,
    )
    expect(opener).toHaveFocus()
  })

  it('prefers returnFocusRef over the element captured at activation', () => {
    function Scene({ active }: { active: boolean }) {
      const returnRef = useRef<HTMLButtonElement>(null)
      return (
        <>
          <button type="button">opener</button>
          <button type="button" ref={returnRef}>
            return target
          </button>
          <Trap active={active} returnFocusRef={returnRef} />
        </>
      )
    }
    const { rerender } = render(<Scene active />)
    expect(screen.getByRole('button', { name: 'trap-first' })).toHaveFocus()
    rerender(<Scene active={false} />)
    expect(screen.getByRole('button', { name: 'return target' })).toHaveFocus()
  })

  it('does not throw or focus a detached return target', () => {
    function Scene({ active, showOpener }: { active: boolean; showOpener: boolean }) {
      return (
        <>
          {showOpener && <button type="button">opener</button>}
          <Trap active={active} />
        </>
      )
    }
    const { rerender } = render(<Scene active={false} showOpener />)
    screen.getByRole('button', { name: 'opener' }).focus()
    rerender(<Scene active showOpener />)
    rerender(<Scene active showOpener={false} />)
    expect(() => rerender(<Scene active={false} showOpener={false} />)).not.toThrow()
    // The saved opener is detached, so focus is left where the trap put it.
    expect(screen.getByRole('button', { name: 'trap-first' })).toHaveFocus()
  })

  it('locks body scroll while active and restores it afterwards', () => {
    const { rerender } = render(<Trap active={false} />)
    expect(document.body.style.overflow).toBe('')

    rerender(<Trap active />)
    expect(document.body.style.overflow).toBe('hidden')

    rerender(<Trap active={false} />)
    expect(document.body.style.overflow).toBe('')
  })

  it('reference-counts the scroll lock and honours lockScroll={false}', () => {
    const { rerender } = render(
      <>
        <Trap active label="a" />
        <Trap active label="b" />
      </>,
    )
    expect(document.body.style.overflow).toBe('hidden')

    rerender(
      <>
        <Trap active={false} label="a" />
        <Trap active label="b" />
      </>,
    )
    expect(document.body.style.overflow).toBe('hidden')

    rerender(
      <>
        <Trap active={false} label="a" />
        <Trap active={false} label="b" />
      </>,
    )
    expect(document.body.style.overflow).toBe('')

    rerender(<Trap active lockScroll={false} />)
    expect(document.body.style.overflow).toBe('')
  })

  it('lets only the top trap handle Escape and Tab, and keeps the lower trap active', () => {
    const lowerEscape = vi.fn()
    const upperEscape = vi.fn()
    const { rerender } = render(
      <>
        <Trap active label="lower" onEscape={lowerEscape} />
        <Trap active label="upper" onEscape={upperEscape} />
      </>,
    )
    expect(document.body.style.overflow).toBe('hidden')

    const upperSecond = screen.getByRole('button', { name: 'upper-second' })
    upperSecond.focus()
    fireEvent.keyDown(upperSecond, { key: 'Tab' })
    expect(screen.getByRole('button', { name: 'upper-first' })).toHaveFocus()

    fireEvent.keyDown(document.activeElement!, { key: 'Escape' })
    expect(upperEscape).toHaveBeenCalledTimes(1)
    expect(lowerEscape).not.toHaveBeenCalled()

    rerender(
      <>
        <Trap active label="lower" onEscape={lowerEscape} />
        <Trap active={false} label="upper" onEscape={upperEscape} />
      </>,
    )
    expect(document.body.style.overflow).toBe('hidden')

    fireEvent.keyDown(document.activeElement!, { key: 'Escape' })
    expect(lowerEscape).toHaveBeenCalledTimes(1)

    const lowerSecond = screen.getByRole('button', { name: 'lower-second' })
    lowerSecond.focus()
    fireEvent.keyDown(lowerSecond, { key: 'Tab' })
    expect(screen.getByRole('button', { name: 'lower-first' })).toHaveFocus()
  })

  it('is StrictMode-safe: two registrations, both removed, one live', () => {
    const add = vi.spyOn(document, 'addEventListener')
    const remove = vi.spyOn(document, 'removeEventListener')
    const onEscape = vi.fn()
    const { rerender } = render(
      <StrictMode>
        <Trap active onEscape={onEscape} />
      </StrictMode>,
    )
    expect(document.body.style.overflow).toBe('hidden')

    const adds = add.mock.calls.filter((call) => call[0] === 'keydown')
    const removes = remove.mock.calls.filter((call) => call[0] === 'keydown')
    expect(adds).toHaveLength(2)
    expect(removes).toHaveLength(1)
    expect(removes[0][1]).toBe(adds[0][1])
    expect(removes.some((call) => call[1] === adds[1][1])).toBe(false)

    fireEvent.keyDown(document.activeElement!, { key: 'Escape' })
    expect(onEscape).toHaveBeenCalledTimes(1)

    rerender(
      <StrictMode>
        <Trap active={false} onEscape={onEscape} />
      </StrictMode>,
    )
    const finalRemoves = remove.mock.calls.filter((call) => call[0] === 'keydown')
    expect(finalRemoves).toHaveLength(2)
    expect(finalRemoves[1][1]).toBe(adds[1][1])
    expect(document.body.style.overflow).toBe('')
  })
})
