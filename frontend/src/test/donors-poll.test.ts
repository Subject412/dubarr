import { describe, expect, it } from 'vitest'
import type { WatchFile, WatchFilesResponse } from '../lib/api'
import { donorQueuePollInterval } from '../lib/hooks'

function file(status: string | null): WatchFile {
  return {
    path: `/watch/${status ?? 'new'}.mkv`,
    filename: `${status ?? 'new'}.mkv`,
    file_size: 1,
    modified_at: '2026-01-02T03:04:05Z',
    candidate:
      status === null
        ? null
        : {
            id: 1,
            status,
            matched: true,
            state: 'approved',
            state_reason: '',
            library_title: 'Shrek',
            year: 2001,
            media_type: 'movie',
            season_number: null,
            episode_number: null,
            target_filename: 'Shrek (2001).mkv',
            target_path: '/media/Movies/Shrek (2001).mkv',
            arr_instance_id: 1,
            arr_instance_name: 'Radarr',
            root_folder: '/media/Movies',
            parsed_title: 'Shrek',
            parsed_year: 2001,
            target_languages: ['pl'],
            target_languages_known: true,
            vault_languages: [],
            tracks: [],
            language_assignments: [],
          },
  }
}

function listing(...statuses: Array<string | null>): WatchFilesResponse {
  return {
    watch_dir: '/watch',
    configured: true,
    scan_error: '',
    policy_error: '',
    items: statuses.map(file),
  }
}

// The donor poll policy is pure, so it needs no query client or fake timers:
// an in-flight extraction (and the completed grace that follows it) polls every
// 2 s; an idle queue stops entirely.
describe('donor queue poll interval', () => {
  it('polls while a row is extracting or inside the completed grace, and stops otherwise', () => {
    expect(donorQueuePollInterval(undefined)).toBe(false)
    expect(donorQueuePollInterval(listing())).toBe(false)

    expect(donorQueuePollInterval(listing('extracting'))).toBe(2_000)
    expect(donorQueuePollInterval(listing('completed'))).toBe(2_000)
    expect(donorQueuePollInterval(listing('pending_approval', 'extracting'))).toBe(2_000)

    expect(donorQueuePollInterval(listing('pending_approval'))).toBe(false)
    expect(donorQueuePollInterval(listing(null))).toBe(false)
    expect(donorQueuePollInterval(listing('failed', 'ignored'))).toBe(false)
  })
})
