/**
 * Browser-session memory for the desktop navigation column. Deliberately not
 * a server setting and not `localStorage`: the choice lasts for the tab.
 */
export const NAV_COLLAPSED_STORAGE_KEY = 'dubarr.nav.collapsed'

/** sessionStorage can throw (privacy mode, disabled storage) — never break boot. */
function storage(): Storage | null {
  try {
    return typeof window === 'undefined' ? null : window.sessionStorage
  } catch {
    return null
  }
}

/** Default is visible: only the explicit `'1'` hides the column. */
export function readNavCollapsed(): boolean {
  try {
    return storage()?.getItem(NAV_COLLAPSED_STORAGE_KEY) === '1'
  } catch {
    return false
  }
}

export function writeNavCollapsed(collapsed: boolean): void {
  try {
    storage()?.setItem(NAV_COLLAPSED_STORAGE_KEY, collapsed ? '1' : '0')
  } catch {
    // A blocked storage must not stop the toggle working for this tab.
  }
}
