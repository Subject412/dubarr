import { describe, expect, it } from 'vitest'
import type { MuxQueueItem, MuxQueueResponse } from '../lib/api'
import { muxQueuePollInterval } from '../lib/hooks'

function row(state: string): MuxQueueItem {
  return {
    id: 1,
    state,
    media_title: 'Shrek',
    media_year: 2001,
    media_type: 'movie',
    target_filename: 'Shrek (2001).mkv',
    target_path: '/media/Movies/Shrek (2001).mkv',
    donor_filename: '',
    arr_instance_id: 0,
    arr_instance_name: '',
    root_folder: '',
    language: 'pl',
    language_name: 'Polish',
    calculated_offset_ms: 0,
    verdict: '',
    precision_ms: 0,
    state_reason: '',
    can_start: false,
    can_dismiss: false,
    can_hint: false,
    can_cancel: false,
    anchor_film_time_ms: 0,
    hint_count: 0,
    requested: false,
  }
}

function queue(...states: string[]): MuxQueueResponse {
  return { items: states.map(row) }
}

// The queue poll policy is pure, so it needs no query client or fake timers.
// Empty is a slow poll (an open page must still notice a newly parked job);
// a live row is fast; a waiting-only list stops entirely.
describe('mux queue poll interval', () => {
  it('polls slowly when empty, fast while a row moves, and stops when only waiting rows remain', () => {
    expect(muxQueuePollInterval(undefined)).toBe(12_000)
    expect(muxQueuePollInterval(queue())).toBe(12_000)

    expect(muxQueuePollInterval(queue('queued'))).toBe(3_000)
    expect(muxQueuePollInterval(queue('analyzing'))).toBe(3_000)
    expect(muxQueuePollInterval(queue('needs_review'))).toBe(3_000)
    expect(muxQueuePollInterval(queue('ready_for_review'))).toBe(3_000)
    expect(muxQueuePollInterval(queue('muxing'))).toBe(3_000)
    expect(muxQueuePollInterval(queue('held', 'muxing'))).toBe(3_000)

    expect(muxQueuePollInterval(queue('failed'))).toBe(false)
    expect(muxQueuePollInterval(queue('held'))).toBe(false)
    expect(muxQueuePollInterval(queue('failed', 'held', 'completed', 'cancelled'))).toBe(false)
  })
})
