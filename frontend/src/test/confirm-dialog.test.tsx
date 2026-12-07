import { useRef, useState } from 'react'
import { fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ConfirmDialog } from '../components/ConfirmDialog'
import { Drawer } from '../components/Drawer'
import { Menu } from '../components/Menu'

beforeEach(() => {
  document.body.style.overflow = ''
})

type SceneProps = {
  onConfirm?: () => void
  busy?: boolean
  tone?: 'danger' | 'default'
  description?: string | undefined
  returnFocusRef?: React.RefObject<HTMLElement | null>
  onCancel?: () => void
}

/** Opener + dialog, so focus restore has a real target. */
function Scene({
  onConfirm,
  busy,
  tone,
  description = 'This cannot be undone.',
  returnFocusRef,
  onCancel,
}: SceneProps) {
  const [open, setOpen] = useState(false)
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        Open confirm
      </button>
      <ConfirmDialog
        open={open}
        title="Remove track"
        description={description}
        confirmLabel="Remove"
        onConfirm={onConfirm ?? (() => {})}
        onCancel={() => {
          setOpen(false)
          onCancel?.()
        }}
        busy={busy}
        tone={tone}
        returnFocusRef={returnFocusRef}
      />
    </>
  )
}

function openConfirm(props: SceneProps = {}) {
  const view = render(<Scene {...props} />)
  const opener = screen.getByRole('button', { name: 'Open confirm' })
  // jsdom does not focus a button on a synthetic click; a real click does.
  opener.focus()
  fireEvent.click(opener)
  return view
}

describe('ConfirmDialog', () => {
  it('renders nothing while closed and portals open dialog semantics to body', () => {
    const { rerender } = render(
      <ConfirmDialog
        open={false}
        title="Remove track"
        confirmLabel="Remove"
        onConfirm={() => {}}
        onCancel={() => {}}
      />,
    )
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()

    rerender(
      <ConfirmDialog
        open
        title="Remove track"
        description="This cannot be undone."
        confirmLabel="Remove"
        onConfirm={() => {}}
        onCancel={() => {}}
      />,
    )
    const dialog = screen.getByRole('dialog')
    expect(dialog.parentElement).toBe(document.body)
    expect(dialog).toHaveAttribute('aria-modal', 'true')
    expect(dialog).toHaveAccessibleName('Remove track')
    expect(dialog).toHaveAccessibleDescription('This cannot be undone.')
    expect(screen.getByRole('heading', { level: 2, name: 'Remove track' })).toBeInTheDocument()
    // Cancel is the close control: there is no X button.
    expect(screen.queryByRole('button', { name: 'Close' })).not.toBeInTheDocument()
  })

  it('omits aria-describedby when there is no description', () => {
    render(
      <ConfirmDialog
        open
        title="Remove track"
        description={undefined}
        confirmLabel="Remove"
        onConfirm={() => {}}
        onCancel={() => {}}
      />,
    )
    expect(screen.getByRole('dialog')).not.toHaveAttribute('aria-describedby')
  })

  it('focuses Cancel on open', () => {
    openConfirm()
    expect(screen.getByRole('button', { name: 'Cancel' })).toHaveFocus()
  })

  it('cancels on Escape and restores focus to the opener', () => {
    const onCancel = vi.fn()
    function EscapeScene() {
      const [open, setOpen] = useState(false)
      return (
        <>
          <button type="button" onClick={() => setOpen(true)}>
            Open confirm
          </button>
          <ConfirmDialog
            open={open}
            title="Remove track"
            confirmLabel="Remove"
            onConfirm={() => {}}
            onCancel={() => {
              setOpen(false)
              onCancel()
            }}
          />
        </>
      )
    }
    render(<EscapeScene />)
    const opener = screen.getByRole('button', { name: 'Open confirm' })
    opener.focus()
    fireEvent.click(opener)
    expect(screen.getByRole('button', { name: 'Cancel' })).toHaveFocus()

    fireEvent.keyDown(document.activeElement!, { key: 'Escape' })
    expect(onCancel).toHaveBeenCalledTimes(1)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(opener).toHaveFocus()
  })

  it('never confirms on Enter, even when the confirm button is focused', async () => {
    const onConfirm = vi.fn()
    const user = userEvent.setup()
    openConfirm({ onConfirm })
    const confirm = screen.getByRole('button', { name: 'Remove' })
    confirm.focus()

    // user-event reproduces the browser's button activation, so this Enter
    // would click and confirm without the dialog's keydown guard.
    await user.keyboard('{Enter}')
    expect(onConfirm).not.toHaveBeenCalled()
    expect(screen.getByRole('dialog')).toBeInTheDocument()
  })

  it('confirms on Space and on click', () => {
    const onConfirm = vi.fn()
    openConfirm({ onConfirm })
    const confirm = screen.getByRole('button', { name: 'Remove' })
    confirm.focus()

    expect(fireEvent.keyDown(confirm, { key: ' ' })).toBe(false)
    expect(onConfirm).toHaveBeenCalledTimes(1)

    fireEvent.click(confirm)
    expect(onConfirm).toHaveBeenCalledTimes(2)
  })

  it('busy disables only confirm and still cancels on Escape', () => {
    const onCancel = vi.fn()
    const onConfirm = vi.fn()
    openConfirm({ busy: true, onCancel, onConfirm })
    const confirm = screen.getByRole('button', { name: 'Remove' })
    const cancel = screen.getByRole('button', { name: 'Cancel' })

    expect(confirm).toBeDisabled()
    expect(confirm).toHaveAttribute('aria-busy', 'true')
    expect(cancel).toBeEnabled()
    expect(cancel).toHaveFocus()

    fireEvent.keyDown(document.activeElement!, { key: 'Escape' })
    expect(onCancel).toHaveBeenCalledTimes(1)
    expect(onConfirm).not.toHaveBeenCalled()
  })

  it('traps Tab and Shift+Tab inside the dialog', () => {
    openConfirm()
    const cancel = screen.getByRole('button', { name: 'Cancel' })
    const confirm = screen.getByRole('button', { name: 'Remove' })

    expect(cancel).toHaveFocus()
    // Backwards from the first focusable wraps to the last.
    fireEvent.keyDown(cancel, { key: 'Tab', shiftKey: true })
    expect(confirm).toHaveFocus()
    fireEvent.keyDown(confirm, { key: 'Tab' })
    expect(cancel).toHaveFocus()
  })

  it('prefers returnFocusRef over the recorded opener', () => {
    function RefScene() {
      const ret = useRef<HTMLButtonElement>(null)
      const [open, setOpen] = useState(true)
      return (
        <>
          <button type="button" ref={ret}>
            return target
          </button>
          <ConfirmDialog
            open={open}
            title="Remove track"
            confirmLabel="Remove"
            onConfirm={() => {}}
            onCancel={() => setOpen(false)}
            returnFocusRef={ret}
          />
        </>
      )
    }
    render(<RefScene />)
    fireEvent.keyDown(document.activeElement!, { key: 'Escape' })
    expect(screen.getByRole('button', { name: 'return target' })).toHaveFocus()
  })

  it('uses the danger button by default and primary for tone="default"', () => {
    const { rerender } = render(
      <ConfirmDialog
        open
        title="Remove track"
        confirmLabel="Remove"
        onConfirm={() => {}}
        onCancel={() => {}}
      />,
    )
    expect(screen.getByRole('button', { name: 'Remove' })).toHaveClass('bg-red-600')

    rerender(
      <ConfirmDialog
        open
        title="Remove track"
        confirmLabel="Remove"
        tone="default"
        onConfirm={() => {}}
        onCancel={() => {}}
      />,
    )
    expect(screen.getByRole('button', { name: 'Remove' })).toHaveClass('bg-accent-500')
  })

  it('layers above a Drawer', () => {
    openConfirm()
    expect(screen.getByTestId('confirm-backdrop')).toHaveClass('fixed', 'inset-0', 'z-[60]')
    expect(screen.getByRole('dialog')).toHaveClass('z-[70]')
  })

  it('stacked over a Drawer, Escape closes only the dialog and leaves the drawer open', () => {
    const onDrawerClose = vi.fn()
    const onCancel = vi.fn()
    function Stacked() {
      const [open, setOpen] = useState(false)
      return (
        <Drawer open onClose={onDrawerClose} title="Job details">
          <button type="button" onClick={() => setOpen(true)}>
            Remove donor
          </button>
          <ConfirmDialog
            open={open}
            title="Remove donor"
            confirmLabel="Remove"
            onConfirm={() => {}}
            onCancel={() => {
              setOpen(false)
              onCancel()
            }}
          />
        </Drawer>
      )
    }
    render(<Stacked />)
    const opener = screen.getByRole('button', { name: 'Remove donor' })
    opener.focus()
    fireEvent.click(opener)

    expect(screen.getAllByRole('dialog')).toHaveLength(2)
    expect(screen.getByRole('button', { name: 'Cancel' })).toHaveFocus()

    fireEvent.keyDown(document.activeElement!, { key: 'Escape' })

    expect(onCancel).toHaveBeenCalledTimes(1)
    expect(onDrawerClose).not.toHaveBeenCalled()
    expect(screen.queryByRole('dialog', { name: 'Remove donor' })).not.toBeInTheDocument()
    expect(screen.getByRole('dialog', { name: 'Job details' })).toBeInTheDocument()
    expect(opener).toHaveFocus()
  })

  it('opens from a Menu item and Cancel restores focus to the menu trigger', () => {
    function MenuScene() {
      const [open, setOpen] = useState(false)
      return (
        <>
          <Menu
            label="More actions"
            items={[
              {
                id: 'remove',
                label: 'Remove track',
                destructive: true,
                onSelect: () => setOpen(true),
              },
            ]}
          />
          <ConfirmDialog
            open={open}
            title="Remove track"
            confirmLabel="Remove"
            onConfirm={() => {}}
            onCancel={() => setOpen(false)}
          />
        </>
      )
    }
    render(<MenuScene />)
    const trigger = screen.getByRole('button', { name: 'More actions' })
    trigger.focus()
    fireEvent.click(trigger)
    fireEvent.click(screen.getByRole('menuitem', { name: 'Remove track' }))

    const cancel = screen.getByRole('button', { name: 'Cancel' })
    expect(cancel).toHaveFocus()

    fireEvent.click(cancel)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(trigger).toHaveFocus()
  })
})
