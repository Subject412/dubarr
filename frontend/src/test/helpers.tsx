import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, within, type RenderResult } from '@testing-library/react'
import type { ReactElement } from 'react'
import { MemoryRouter } from 'react-router-dom'
import type {
  ArrConnection,
  LibraryRoot,
  LibraryRootsInstance,
  LibraryRootsResponse,
} from '../lib/api'

export function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

/**
 * One root folder as GET /api/library/roots serves it. The defaults are a
 * healthy, mounted Radarr root; a test overrides only what it is about.
 */
export function libraryRoot(overrides: Partial<LibraryRoot> = {}): LibraryRoot {
  return {
    path: '/media/movies',
    arr_accessible: true,
    visible: true,
    free_space: 0,
    titles: 1,
    stale: false,
    ...overrides,
  }
}

/** One kind's half of the roots answer; both kinds are always present. */
export function rootsInstance(
  kind: 'radarr' | 'sonarr',
  overrides: Partial<LibraryRootsInstance> = {},
): LibraryRootsInstance {
  return {
    kind,
    name: kind === 'radarr' ? 'Radarr' : 'Sonarr',
    configured: true,
    reachable: true,
    error: '',
    roots: [libraryRoot({ path: kind === 'radarr' ? '/media/movies' : '/media/tv' })],
    ...overrides,
  }
}

/**
 * The full roots response: the given instances, and the other kind as an
 * unconfigured placeholder, because the endpoint never omits a kind.
 */
export function libraryRootsResponse(
  instances: Partial<Record<'radarr' | 'sonarr', Partial<LibraryRootsInstance>>> = {},
): LibraryRootsResponse {
  const of = (kind: 'radarr' | 'sonarr'): LibraryRootsInstance =>
    instances[kind]
      ? rootsInstance(kind, instances[kind])
      : rootsInstance(kind, { configured: false, roots: [] })
  return { instances: [of('radarr'), of('sonarr')] }
}

/** One saved arr connection as GET /api/settings/arr returns it (masked key). */
export function arrConnection(
  kind: 'radarr' | 'sonarr',
  overrides: Partial<ArrConnection> = {},
): ArrConnection {
  return {
    kind,
    base_url: kind === 'radarr' ? 'http://radarr.lan:7878' : 'http://sonarr.lan:8989',
    enabled: true,
    api_key: '********abcd',
    ...overrides,
  }
}

export function renderWithProviders(
  ui: ReactElement,
  { route = '/' }: { route?: string } = {},
): RenderResult & { client: QueryClient } {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  const result = render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[route]}>{ui}</MemoryRouter>
    </QueryClientProvider>,
  )
  return Object.assign(result, { client })
}

export function isMethod(init: RequestInit | undefined, method: string): boolean {
  return (init?.method ?? 'GET').toUpperCase() === method
}

/** The section Save control in any of its three states, by card title. */
export function sectionSaveButton(
  title: string,
  scope: HTMLElement = document.body,
): HTMLElement {
  const escaped = title.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
  return within(scope).getByRole('button', {
    name: new RegExp(`^(?:Save|Saving) ${escaped}$|^No Changes — ${escaped}$`),
  })
}
