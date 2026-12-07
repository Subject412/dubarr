import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { PageHeader } from '../components/ui'

describe('PageHeader', () => {
  it('renders the title and description with no right cluster when nothing else is given', () => {
    const { container, rerender } = render(
      <PageHeader title="Library" description="Everything Dubarr owns." />,
    )

    expect(screen.getByRole('heading', { level: 1, name: 'Library' })).toBeInTheDocument()
    expect(screen.getByText('Everything Dubarr owns.')).toBeInTheDocument()
    // Title block only: optional slots never leave an empty wrapper behind.
    expect(container.firstElementChild?.children).toHaveLength(1)

    // A conditionally hidden slot (`cond && <Control/>`) is absent, not a wrapper.
    rerender(<PageHeader title="Library" description="Everything Dubarr owns." mode={false} />)
    expect(container.firstElementChild?.children).toHaveLength(1)
  })

  it('renders a description node, not only a string', () => {
    render(
      <PageHeader
        title="Library"
        description={
          <span data-testid="rich-description">
            Mirrored <strong>read-only</strong>
          </span>
        }
      />,
    )

    expect(screen.getByTestId('rich-description')).toBeInTheDocument()
  })

  it('renders a status pill next to the title, neutral by default', () => {
    const { container } = render(<PageHeader title="Mux Queue" status={{ label: '3 waiting' }} />)

    const badge = screen.getByText('3 waiting')
    expect(badge).toHaveAttribute('data-tone', 'neutral')
    // The pill sits beside the heading, not in the right cluster.
    const heading = screen.getByRole('heading', { level: 1 })
    expect(heading.parentElement?.contains(badge)).toBe(true)
    expect(container.firstElementChild?.children).toHaveLength(1)
  })

  it('applies the requested status tone', () => {
    render(<PageHeader title="Mux Queue" status={{ label: '2 failed', tone: 'danger' }} />)

    expect(screen.getByText('2 failed')).toHaveAttribute('data-tone', 'danger')
  })

  it('renders mode, primaryAction and the menu in that order', () => {
    render(
      <PageHeader
        title="Mux Queue"
        mode={<span data-testid="mode">Auto-mux</span>}
        primaryAction={<button type="button">Refresh</button>}
        menu={{
          label: 'More actions',
          items: [{ id: 'export', label: 'Export', onSelect: vi.fn() }],
        }}
      />,
    )

    const mode = screen.getByTestId('mode')
    const primary = screen.getByRole('button', { name: 'Refresh' })
    const trigger = screen.getByRole('button', { name: 'More actions' })
    const cluster = mode.parentElement

    expect(cluster).toBe(primary.parentElement)
    expect(cluster).toBe(trigger.parentElement?.parentElement)
    expect(Array.from(cluster!.children)).toEqual([mode, primary, trigger.parentElement])
  })

  it('renders exactly one wrapper for a single optional slot', () => {
    const { container, rerender } = render(
      <PageHeader title="System" primaryAction={<button type="button">Recheck</button>} />,
    )
    expect(container.firstElementChild?.children).toHaveLength(2)

    rerender(<PageHeader title="System" mode={<span data-testid="mode">Auto</span>} />)
    expect(screen.getByTestId('mode').parentElement).toBe(
      container.firstElementChild?.children[1],
    )
  })

  it('prefers primaryAction over the transitional actions alias', () => {
    render(
      <PageHeader
        title="Tokens"
        actions={<button type="button">Old action</button>}
        primaryAction={<button type="button">New action</button>}
      />,
    )

    expect(screen.getByRole('button', { name: 'New action' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Old action' })).not.toBeInTheDocument()
  })

  it('still renders the transitional actions alias when primaryAction is absent', () => {
    render(<PageHeader title="Tokens" actions={<button type="button">Legacy</button>} />)

    expect(screen.getByRole('button', { name: 'Legacy' })).toBeInTheDocument()
  })

  it('renders no menu trigger and no cluster for an empty menu', () => {
    const { container } = render(
      <PageHeader title="Logs" menu={{ label: 'More actions', items: [] }} />,
    )

    expect(screen.queryByRole('button', { name: 'More actions' })).not.toBeInTheDocument()
    expect(container.firstElementChild?.children).toHaveLength(1)
  })

  it('drives the menu from the keyboard', async () => {
    const user = userEvent.setup()
    const onSelect = vi.fn()
    render(
      <PageHeader
        title="Logs"
        menu={{
          label: 'More actions',
          items: [{ id: 'download', label: 'Download log', onSelect }],
        }}
      />,
    )
    const trigger = screen.getByRole('button', { name: 'More actions' })

    trigger.focus()
    await user.keyboard('{Enter}')
    expect(screen.getByRole('menu', { name: 'More actions' })).toBeInTheDocument()
    expect(screen.getByRole('menuitem', { name: 'Download log' })).toHaveFocus()

    await user.keyboard('{Enter}')
    expect(onSelect).toHaveBeenCalledTimes(1)
    expect(screen.queryByRole('menu')).not.toBeInTheDocument()
    expect(trigger).toHaveFocus()
  })
})
