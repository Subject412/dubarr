import { useRef, useState } from 'react'
import { fireEvent, render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { Drawer } from '../components/Drawer'
import { Menu } from '../components/Menu'

function rectAt(top: number, left: number, width = 32, height = 24): DOMRect {
  return {
    top,
    bottom: top + height,
    left,
    right: left + width,
    width,
    height,
    x: left,
    y: top,
    toJSON: () => ({}),
  } as DOMRect
}

beforeEach(() => {
  document.body.style.overflow = ''
})

function Body({ name = 'body' }: { name?: string }) {
  return (
    <div>
      <button type="button">{name}-first</button>
      <button type="button">{name}-second</button>
    </div>
  )
}

function Harness({
  closeOnBackdrop,
  size,
  footer,
  headerActions,
  bodyClassName,
  description = 'A drawer description',
  initialFocusRef,
  returnFocusRef,
}: {
  closeOnBackdrop?: boolean
  size?: 'md' | 'lg' | 'xl'
  footer?: React.ReactNode
  headerActions?: React.ReactNode
  bodyClassName?: string
  description?: string
  initialFocusRef?: React.RefObject<HTMLElement | null>
  returnFocusRef?: React.RefObject<HTMLElement | null>
}) {
  const [open, setOpen] = useState(false)
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        Open drawer
      </button>
      <Drawer
        open={open}
        onClose={() => setOpen(false)}
        title="Job details"
        description={description}
        closeOnBackdrop={closeOnBackdrop}
        size={size}
        footer={footer}
        headerActions={headerActions}
        bodyClassName={bodyClassName}
        initialFocusRef={initialFocusRef}
        returnFocusRef={returnFocusRef}
      >
        <Body />
      </Drawer>
    </>
  )
}

function openDrawer(props: Parameters<typeof Harness>[0] = {}) {
  const view = render(<Harness {...props} />)
  const opener = screen.getByRole('button', { name: 'Open drawer' })
  // jsdom does not focus a button on a synthetic click; a real click does.
  opener.focus()
  fireEvent.click(opener)
  return view
}

describe('Drawer', () => {
  it('renders nothing while closed and unmounts its content', () => {
    const { rerender } = render(
      <Drawer open={false} onClose={() => {}} title="Job details">
        <p>drawer content</p>
      </Drawer>,
    )
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(screen.queryByText('drawer content')).not.toBeInTheDocument()

    rerender(
      <Drawer open onClose={() => {}} title="Job details">
        <p>drawer content</p>
      </Drawer>,
    )
    expect(screen.getByText('drawer content')).toBeInTheDocument()
  })

  it('portals the dialog to document.body and exposes dialog semantics', () => {
    const view = openDrawer()
    const dialog = screen.getByRole('dialog')

    expect(dialog.parentElement).toBe(document.body)
    expect(dialog).toHaveAttribute('aria-modal', 'true')
    expect(dialog).toHaveAccessibleName('Job details')
    expect(dialog).toHaveAccessibleDescription('A drawer description')
    expect(screen.getByRole('heading', { level: 2, name: 'Job details' })).toBeInTheDocument()
    // The render container holds only the opener; the panel left it.
    expect(view.container.contains(dialog)).toBe(false)
  })

  it('omits aria-describedby when there is no description', () => {
    render(
      <Drawer open onClose={() => {}} title="Job details" description={undefined}>
        <span>content</span>
      </Drawer>,
    )
    expect(screen.getByRole('dialog')).not.toHaveAttribute('aria-describedby')
  })

  it('moves focus into the panel on open and restores it to the opener on Escape', () => {
    openDrawer()
    const dialog = screen.getByRole('dialog')
    expect(dialog.contains(document.activeElement)).toBe(true)

    fireEvent.keyDown(document.activeElement!, { key: 'Escape' })
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Open drawer' })).toHaveFocus()
  })

  it('prefers initialFocusRef and returnFocusRef', () => {
    function Scene() {
      const initial = useRef<HTMLButtonElement>(null)
      const ret = useRef<HTMLButtonElement>(null)
      const [open, setOpen] = useState(true)
      return (
        <>
          <button type="button" ref={ret}>
            return target
          </button>
          <Drawer
            open={open}
            onClose={() => setOpen(false)}
            title="Job details"
            initialFocusRef={initial}
            returnFocusRef={ret}
          >
            <button type="button" ref={initial}>
              inside target
            </button>
          </Drawer>
        </>
      )
    }
    render(<Scene />)
    expect(screen.getByRole('button', { name: 'inside target' })).toHaveFocus()

    fireEvent.keyDown(document.activeElement!, { key: 'Escape' })
    expect(screen.getByRole('button', { name: 'return target' })).toHaveFocus()
  })

  it('closes via the close button', () => {
    const onClose = vi.fn()
    render(
      <Drawer open onClose={onClose} title="Job details">
        <p>drawer content</p>
      </Drawer>,
    )
    fireEvent.click(screen.getByRole('button', { name: 'Close' }))
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  it('traps Tab and Shift+Tab at the panel edges', () => {
    openDrawer({ footer: <button type="button">footer-action</button> })
    const close = screen.getByRole('button', { name: 'Close' })
    const footer = screen.getByRole('button', { name: 'footer-action' })

    expect(close).toHaveFocus()

    fireEvent.keyDown(close, { key: 'Tab', shiftKey: true })
    expect(footer).toHaveFocus()

    fireEvent.keyDown(footer, { key: 'Tab' })
    expect(close).toHaveFocus()
  })

  it('locks body scroll while open and restores it on close', () => {
    openDrawer()
    expect(document.body.style.overflow).toBe('hidden')

    fireEvent.keyDown(document.activeElement!, { key: 'Escape' })
    expect(document.body.style.overflow).toBe('')
  })

  it('ignores backdrop clicks by default and closes on them when opted in', () => {
    const onClose = vi.fn()
    const { rerender } = render(
      <Drawer open onClose={onClose} title="Job details">
        <Body />
      </Drawer>,
    )
    const backdrop = screen.getByTestId('drawer-backdrop')
    expect(backdrop).toHaveClass('fixed', 'inset-0', 'z-40')
    expect(backdrop).toHaveAttribute('aria-hidden', 'true')

    fireEvent.click(backdrop)
    expect(onClose).not.toHaveBeenCalled()

    rerender(
      <Drawer open onClose={onClose} title="Job details" closeOnBackdrop>
        <Body />
      </Drawer>,
    )
    fireEvent.click(screen.getByTestId('drawer-backdrop'))
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  it('renders header actions, footer and a custom body class', () => {
    openDrawer({
      headerActions: <button type="button">job-menu</button>,
      footer: <span>footer copy</span>,
      bodyClassName: 'p-0',
    })
    const dialog = screen.getByRole('dialog')
    expect(screen.getByRole('button', { name: 'job-menu' })).toBeInTheDocument()
    expect(screen.getByText('footer copy')).toBeInTheDocument()

    const body = screen.getByTestId('drawer-body')
    expect(dialog.contains(body)).toBe(true)
    expect(body).toHaveClass('p-0')
    expect(body).not.toHaveClass('px-5')
  })

  it('uses a responsive width per size with lg as the default', () => {
    const { rerender } = render(
      <Drawer open onClose={() => {}} title="Job details">
        <Body />
      </Drawer>,
    )
    expect(screen.getByRole('dialog')).toHaveClass('max-w-2xl')
    expect(screen.getByRole('dialog')).toHaveClass('right-0')
    expect(screen.getByRole('dialog')).toHaveClass('inset-y-0')

    rerender(
      <Drawer open onClose={() => {}} title="Job details" size="md">
        <Body />
      </Drawer>,
    )
    expect(screen.getByRole('dialog')).toHaveClass('max-w-md')

    rerender(
      <Drawer open onClose={() => {}} title="Job details" size="xl">
        <Body />
      </Drawer>,
    )
    expect(screen.getByRole('dialog')).toHaveClass('max-w-4xl')
  })

  it('clamps a drawer-hosted menu to the content boundary (#464)', () => {
    vi.stubGlobal('innerWidth', 1600)
    vi.stubGlobal('innerHeight', 420)
    // The content column marker lives in the app, not in the drawer's portal.
    const boundary = render(<div data-menu-boundary />).container
      .firstElementChild as HTMLElement
    boundary.getBoundingClientRect = () => rectAt(0, 240, 1360, 420)

    render(
      <Drawer
        open
        onClose={() => {}}
        title="Job details"
        headerActions={
          <Menu
            label="Bench actions"
            portal
            align="start"
            items={[{ id: 'rescan', label: 'Rescan', onSelect: vi.fn() }]}
          />
        }
      >
        <p>bench content</p>
      </Drawer>,
    )
    const trigger = screen.getByRole('button', { name: 'Bench actions' })
    // Simulate the drawer's left edge sitting under the nav column.
    trigger.getBoundingClientRect = () => rectAt(100, 100)

    fireEvent.click(trigger)

    const menu = screen.getByRole('menu', { name: 'Bench actions' })
    expect(menu.parentElement).toBe(document.body)
    expect(menu).toHaveStyle({ left: '248px' })
  })
})
