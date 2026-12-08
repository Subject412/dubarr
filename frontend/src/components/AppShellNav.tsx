import { Link, NavLink } from 'react-router-dom'
import { cn } from '../lib/cn'
import {
  SETTINGS_GROUPS,
  SETTINGS_SECTIONS,
  type SettingsSection,
} from '../lib/settings-sections'

type NavChild = {
  to: string
  label: string
  section: SettingsSection['key']
  group: SettingsSection['group']
}

type NavItem = {
  to: string
  label: string
  icon: string
  admin?: boolean
  children?: NavChild[]
}

/**
 * Primary navigation. The `NavLink`s below deliberately omit `end`: keeping the
 * prefix match means `/library/radarr/:id` (and `/library/sonarr/:id`) keeps
 * the product's own tab active.
 */
const navItems: NavItem[] = [
  // "Library" is the audio archive (`/vault`, route unchanged); the arr mirror
  // is two pages named after the product they read (#193).
  { to: '/vault', label: 'Library', icon: '♫' },
  { to: '/donors', label: 'Donor Queue', icon: '✓' },
  { to: '/mux', label: 'Mux Queue', icon: '⇄' },
  { to: '/history', label: 'History', icon: '◷' },
  { to: '/library/radarr', label: 'Radarr', icon: '▤' },
  { to: '/library/sonarr', label: 'Sonarr', icon: '▥' },
  { to: '/sync', label: 'Sync Studio', icon: '◉' },
  {
    to: '/settings',
    label: 'Settings',
    icon: '⚙',
    // Generated from the same registry the Settings page renders, so the
    // submenu can never offer a category that has no section card.
    children: SETTINGS_SECTIONS.map((section) => ({
      to: `/settings?section=${section.key}`,
      label: section.title,
      section: section.key,
      group: section.group,
    })),
  },
  { to: '/system', label: 'System', icon: '♥' },
  { to: '/logs', label: 'Logs', icon: '≡', admin: true },
  { to: '/tokens', label: 'API Tokens', icon: '⚿', admin: true },
]

/** The shared admin filter; the wide primary row and the drawer both use it. */
// oxlint-disable-next-line react/only-export-components -- nav data, not a component
export function visibleNavItems(isAdmin: boolean | undefined): NavItem[] {
  return navItems.filter((item) => !item.admin || isAdmin)
}

export type AppShellNavProps = {
  id: string
  isAdmin: boolean | undefined
  settingsExpanded: boolean
  onToggleSettings: () => void
  activeSection: SettingsSection['key'] | null
  onSettings: boolean
  /** Called by every link (never the chevron); closes the drawer. */
  onNavigate?: () => void
}

/**
 * The navigation landmark, rendered unchanged in the sticky column at `md`+
 * and in the overlay drawer below it (#465). One component keeps the two
 * presentations from drifting: same labels, ids, active classes and submenu.
 */
export function AppShellNav({
  id,
  isAdmin,
  settingsExpanded,
  onToggleSettings,
  activeSection,
  onSettings,
  onNavigate,
}: AppShellNavProps) {
  return (
    <nav id={id} className="min-h-0 flex-1 space-y-1 overflow-y-auto p-3">
      {visibleNavItems(isAdmin).map((item) => {
        const hasChildren = Boolean(item.children?.length)
        const expanded = hasChildren && settingsExpanded
        return (
          <div key={item.to}>
            <div className="flex items-center gap-1">
              <NavLink
                to={item.to}
                onClick={onNavigate}
                className={({ isActive }) =>
                  cn(
                    'flex flex-1 items-center gap-3 rounded-lg px-3 py-2 text-sm transition-colors',
                    isActive
                      ? 'bg-accent-500/10 text-accent-400'
                      : 'text-zinc-400 hover:bg-ink-800 hover:text-zinc-100',
                  )
                }
              >
                <span aria-hidden className="w-4 text-center">
                  {item.icon}
                </span>
                <span className="flex-1">{item.label}</span>
              </NavLink>
              {hasChildren && (
                <button
                  type="button"
                  aria-label="Settings categories"
                  aria-expanded={expanded}
                  aria-controls="settings-submenu"
                  onClick={onToggleSettings}
                  className="rounded-md px-1.5 py-2 text-xs text-zinc-500 hover:bg-ink-800 hover:text-zinc-200"
                >
                  <span aria-hidden className={cn('inline-block transition-transform', expanded && 'rotate-180')}>
                    ▾
                  </span>
                </button>
              )}
            </div>
            {hasChildren && (
              <ul
                id="settings-submenu"
                hidden={!expanded}
                className="mt-1 space-y-1 border-l border-ink-800 pl-3"
              >
                {/* #338: the submenu is four labelled blocks, in the same
                    order as the content headings. A group heading is a
                    label, never a link. */}
                {SETTINGS_GROUPS.map((group, index) => {
                  const children =
                    item.children?.filter((child) => child.group === group.key) ?? []
                  if (children.length === 0) return null
                  return (
                    <li
                      key={group.key}
                      className={cn(index > 0 && 'border-t border-ink-800 pt-2')}
                    >
                      {/* #466: the group title is a label, not an item — a
                          heavier, lighter tone with no bottom padding, and
                          a rule before every block after the first. */}
                      <p
                        data-settings-group={group.key}
                        className="px-3 pb-0 text-[10px] font-semibold uppercase tracking-wider text-zinc-300"
                      >
                        {group.title}
                      </p>
                      <ul className="space-y-0.5">
                        {children.map((child) => (
                          <li key={child.to}>
                            <Link
                              to={child.to}
                              replace={onSettings}
                              aria-current={activeSection === child.section ? 'page' : undefined}
                              onClick={onNavigate}
                              className={cn(
                                'block rounded-md px-3 py-1 text-xs transition-colors',
                                activeSection === child.section
                                  ? 'bg-accent-500/10 text-accent-400'
                                  : 'text-zinc-500 hover:bg-ink-800 hover:text-zinc-100',
                              )}
                            >
                              {child.label}
                            </Link>
                          </li>
                        ))}
                      </ul>
                    </li>
                  )
                })}
              </ul>
            )}
          </div>
        )
      })}
    </nav>
  )
}
