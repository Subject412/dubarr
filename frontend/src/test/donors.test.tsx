import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import App from '../App'
import { DonorPreviewProvider, useDonorPreview } from '../components/DonorPreview'
import { DonorsPage } from '../pages/Donors'
import { queryKeys } from '../lib/hooks'
import { isMethod, jsonResponse, renderWithProviders } from '../test/helpers'

type User = ReturnType<typeof userEvent.setup>

/** Opens one row's `…` menu (U10: secondaries live behind it). */
async function openRowMenu(user: User, row: HTMLElement) {
  await user.click(within(row).getByRole('button', { name: /^Actions for/ }))
  return screen.findByRole('menu')
}

async function chooseRowAction(user: User, row: HTMLElement, name: string) {
  await openRowMenu(user, row)
  await user.click(await screen.findByRole('menuitem', { name }))
}

/** Opens the collapsed detail panel that holds match details and the track table. */
async function openTracks(user: User, row: HTMLElement) {
  await chooseRowAction(user, row, 'Choose tracks')
}

/** Opens the collapsed identify/library-search panel. */
async function openIdentify(user: User, row: HTMLElement) {
  // A not-identified row promotes Identify to the primary slot; every other row
  // keeps it in the menu.
  const primary = within(row).queryByRole('button', { name: 'Identify' })
  if (primary) {
    await user.click(primary)
    return
  }
  await chooseRowAction(user, row, 'Identify / search library')
}

const readyCandidate = {
  id: 7,
  status: 'pending_approval',
  matched: true,
  state: 'ready',
  state_reason: '1 of 3 donor tracks is wanted.',
  library_title: 'Minions and Monsters',
  year: 2026,
  media_type: 'movie',
  season_number: null,
  episode_number: null,
  target_filename: 'Minions and Monsters (2026) [ArcA310].mkv',
  target_path: '/media/Movies/Minions and Monsters (2026) [ArcA310].mkv',
  arr_instance_id: 1,
  arr_instance_name: 'Radarr',
  root_folder: '/media/Movies',
  parse_confidence: 'exact',
  matched_by: 'tmdb',
  parsed_title: 'Minions and Monsters',
  parsed_year: 2026,
  target_languages: ['pl', 'en'],
  target_languages_known: true,
  vault_languages: ['pl'],
  tracks: [
    {
      stream_index: 1,
      language: 'pl',
      language_raw: 'pol',
      title: 'Polski dubbing',
      codec: 'eac3',
      channels: 6,
      channel_layout: '5.1',
      wanted: true,
      mux: true,
      reuse_vault_track_id: 0,
      target_has: true,
      vault_has: true,
      reason: 'wanted_target_and_vault',
    },
    {
      stream_index: 2,
      language: 'en',
      language_raw: 'eng',
      title: 'English',
      codec: 'ac3',
      channels: 2,
      channel_layout: 'stereo',
      wanted: false,
      mux: false,
      reuse_vault_track_id: 0,
      target_has: true,
      vault_has: true,
      reason: 'target_and_vault_have_it',
    },
    {
      stream_index: 3,
      language: 'pl',
      language_raw: 'pol',
      title: 'Director commentary',
      codec: 'aac',
      channels: 2,
      channel_layout: 'stereo',
      wanted: false,
      mux: false,
      reuse_vault_track_id: 0,
      target_has: false,
      vault_has: false,
      reason: 'commentary',
    },
  ],
}

const readyFile = {
  path: '/watch/Minions and Monsters 2026 1080p.mp4',
  filename: 'Minions and Monsters 2026 1080p.mp4',
  file_size: 1024,
  modified_at: '2026-11-29T10:11:12Z',
  candidate: readyCandidate,
}

const shrekFile = {
  path: '/watch/Shrek 2001.mkv',
  filename: 'Shrek 2001.mkv',
  file_size: 512,
  modified_at: '2026-11-29T10:12:00Z',
  candidate: null,
}

/**
 * A donor whose only track is `und`: the server cannot want it until the
 * operator names it, so the row reads nothing-wanted and Approve stays shut.
 */
const untaggedCandidate = {
  ...readyCandidate,
  id: 21,
  state: 'nothing_wanted',
  state_reason: 'Nothing to take: the donor track has no language tag.',
  target_languages: ['en'],
  vault_languages: [],
  tracks: [
    {
      stream_index: 1,
      language: '',
      language_raw: 'und',
      title: 'Surround',
      codec: 'eac3',
      channels: 6,
      channel_layout: '5.1',
      wanted: false,
      mux: false,
      reuse_vault_track_id: 0,
      target_has: false,
      vault_has: false,
      reason: 'untagged',
    },
  ],
}

const untaggedFile = {
  path: '/watch/Untagged 2026.mkv',
  filename: 'Untagged 2026.mkv',
  file_size: 1024,
  modified_at: '2026-11-29T10:19:00Z',
  candidate: untaggedCandidate,
}

/** The same row as the server answers `?assign=21:1:pl`: now wanted. */
const assignedCandidate = {
  ...untaggedCandidate,
  state: 'ready',
  state_reason: '1 of 1 donor track is wanted.',
  tracks: [
    {
      ...untaggedCandidate.tracks[0],
      language: 'pl',
      wanted: true,
      mux: true,
      reason: 'wanted_vault_only',
    },
  ],
}

const assignedFile = { ...untaggedFile, candidate: assignedCandidate }

/**
 * A ready row whose Approve is live: two wanted tracks, so reassigning one
 * outside the donor policy visibly shuts Approve while the other stays valid.
 * This is the fixture that proves the #468 reason, unlike a nothing-wanted row
 * where Approve is disabled by the state alone.
 */
const reassignableCandidate = {
  ...readyCandidate,
  id: 23,
  state_reason: '2 of 2 donor tracks are wanted.',
  tracks: [
    { ...readyCandidate.tracks[0] },
    { ...readyCandidate.tracks[1], wanted: true, mux: true, reason: 'wanted_target_and_vault' },
  ],
}

const reassignableFile = {
  path: '/watch/Reassignable 2026.mkv',
  filename: 'Reassignable 2026.mkv',
  file_size: 1024,
  modified_at: '2026-11-29T10:20:00Z',
  candidate: reassignableCandidate,
}

/** The server's verdict after track 2 is assigned Albanian (out of policy). */
const refusedAssignmentCandidate = {
  ...reassignableCandidate,
  state_reason: '1 of 2 donor tracks is wanted.',
  tracks: [
    reassignableCandidate.tracks[0],
    {
      ...reassignableCandidate.tracks[1],
      language: 'sq',
      language_raw: 'alb',
      wanted: false,
      mux: false,
      reason: 'not_in_donor_languages',
    },
  ],
}

const refusedAssignmentFile = { ...reassignableFile, candidate: refusedAssignmentCandidate }

const nothingWantedCandidate = {
  ...readyCandidate,
  id: 8,
  state: 'nothing_wanted',
  state_reason:
    'Nothing to take: the target and the vault already have Polish; the Polish track is commentary.',
  tracks: [
    { ...readyCandidate.tracks[1] },
    { ...readyCandidate.tracks[2] },
  ],
}

const nothingWantedFile = {
  path: '/watch/Nothing Wanted 2026.mkv',
  filename: 'Nothing Wanted 2026.mkv',
  file_size: 900,
  modified_at: '2026-11-29T10:14:00Z',
  candidate: nothingWantedCandidate,
}

const notInLibraryFile = {
  path: '/watch/Kraina Lodu 2013.mkv',
  filename: 'Kraina Lodu 2013.mkv',
  file_size: 256,
  modified_at: '2026-11-29T10:13:00Z',
  candidate: {
    id: 3,
    status: 'pending_approval',
    matched: false,
    state: 'not_in_library',
    state_reason:
      'No mirrored title matches this release. Add it in Radarr/Sonarr and refresh the library, or pick the library item by hand.',
    library_title: '',
    year: 0,
    media_type: 'movie',
    season_number: null,
    episode_number: null,
    target_filename: '',
    target_path: '',
    arr_instance_id: 0,
    arr_instance_name: '',
    root_folder: '',
    parsed_title: 'Kraina Lodu',
    parsed_year: 2013,
    target_languages: [],
    target_languages_known: false,
    vault_languages: [],
    tracks: [],
  },
}

const notIdentifiedFile = {
  path: '/watch/Unknown Release 2024.mkv',
  filename: 'Unknown Release 2024.mkv',
  file_size: 300,
  modified_at: '2026-11-29T10:15:00Z',
  candidate: {
    ...notInLibraryFile.candidate,
    id: 4,
    state: 'not_identified',
    state_reason: 'arr has not proved a title; identify it or match it manually.',
    arr_status: 'reachable',
    parsed_title: '',
    parsed_year: 0,
  },
}

/**
 * #540: arr named a title but no usable identity (a year split into
 * coordinates, or a coordinate-less episode), so the row asks for a manual
 * match instead of advising the operator to add the title.
 */
const needsMatchFile = {
  path: '/watch/psig-encanto.2021.multi.1080p.br.x264.mkv',
  filename: 'psig-encanto.2021.multi.1080p.br.x264.mkv',
  file_size: 400,
  modified_at: '2026-11-29T10:15:30Z',
  candidate: {
    ...notInLibraryFile.candidate,
    id: 9,
    state: 'needs_match',
    state_reason: 'The filename could not be read as a title. Search the library and pick the item by hand.',
    parsed_title: 'encanto',
    parsed_year: 0,
    media_type: 'episode',
  },
}

/** A matched single-episode donor: the same path as a movie, one target file. */
const episodeReadyFile = {
  path: '/watch/Show S01E02 1080p.mkv',
  filename: 'Show S01E02 1080p.mkv',
  file_size: 700,
  modified_at: '2026-11-29T10:16:00Z',
  candidate: {
    ...readyCandidate,
    id: 5,
    media_type: 'episode',
    season_number: 1,
    episode_number: 2,
    library_title: 'Show',
    year: 2020,
    target_filename: 'Show S01E02.mkv',
    target_path: '/media/Shows/Show/S01/Show S01E02.mkv',
    arr_instance_id: 2,
    arr_instance_name: 'Sonarr',
    root_folder: '/media/tv',
    parsed_title: 'Show',
    parsed_year: 2020,
  },
}

const targetMissingFile = {
  path: '/watch/Target Missing 2019.mkv',
  filename: 'Target Missing 2019.mkv',
  file_size: 600,
  modified_at: '2026-11-29T10:17:00Z',
  candidate: {
    ...readyCandidate,
    id: 11,
    state: 'target_missing',
    state_reason: 'The matched target file is missing; refresh the library.',
    target_filename: '',
    target_path: '',
    tracks: [],
  },
}

const donorUnreadableFile = {
  path: '/watch/Unreadable 2018.mkv',
  filename: 'Unreadable 2018.mkv',
  file_size: 500,
  modified_at: '2026-11-29T10:18:00Z',
  candidate: {
    ...readyCandidate,
    id: 12,
    state: 'donor_unreadable',
    state_reason: 'ffprobe could not read this donor file.',
    tracks: [],
  },
}

const approvedFile = {
  path: '/watch/Approved 2021.mkv',
  filename: 'Approved 2021.mkv',
  file_size: 400,
  modified_at: '2026-11-28T09:00:00Z',
  candidate: {
    ...readyCandidate,
    id: 13,
    status: 'extracting',
    state: 'approved',
    state_reason: 'Approved; the extraction worker is acting on it.',
    tracks: [],
  },
}

const completedFile = {
  path: '/watch/Completed 2020.mkv',
  filename: 'Completed 2020.mkv',
  file_size: 100,
  modified_at: '2026-11-28T09:00:00Z',
  candidate: {
    ...readyCandidate,
    id: 9,
    status: 'completed',
    state: 'completed',
    state_reason: 'Completed.',
    tracks: [],
  },
}

/** A live extraction mid-verify: the row shows the stage and time since the claim. */
const extractingStageFile = {
  path: '/watch/Stage Verifying 2021.mkv',
  filename: 'Stage Verifying 2021.mkv',
  file_size: 420,
  modified_at: '2026-11-28T09:00:00Z',
  candidate: {
    ...approvedFile.candidate,
    id: 15,
    stage: 'verifying',
    started_at: new Date(Date.now() - 125_000).toISOString(),
  },
}

const failedFile = {
  path: '/watch/Failed 2022.mkv',
  filename: 'Failed 2022.mkv',
  file_size: 100,
  modified_at: '2026-11-28T09:00:00Z',
  candidate: {
    ...readyCandidate,
    id: 14,
    status: 'failed',
    state: 'failed',
    state_reason: 'no donor tracks were recorded for this approval',
    error_message: 'no donor tracks were recorded for this approval',
    tracks: [],
  },
}

const rejectedFile = {
  path: '/watch/Rejected 2023.mkv',
  filename: 'Rejected 2023.mkv',
  file_size: 100,
  modified_at: '2026-11-28T09:00:00Z',
  candidate: {
    ...readyCandidate,
    id: 10,
    status: 'ignored',
    state: 'rejected',
    state_reason: 'Rejected; restore it to review the donor again.',
    tracks: [],
  },
}

/** The rejected row after Restore: pending again, as the requeue route answers. */
const restoredRejectedFile = {
  ...rejectedFile,
  candidate: {
    ...rejectedFile.candidate,
    status: 'pending_approval',
    state: 'not_identified',
    state_reason: 'Not identified yet.',
  },
}

/** The same row after a manual pick: `manual` confidence and no evidence. */
const manualMatchFile = {
  path: '/watch/Manual Match 2026.mkv',
  filename: 'Manual Match 2026.mkv',
  file_size: 1024,
  modified_at: '2026-11-29T10:20:00Z',
  candidate: { ...readyCandidate, id: 31, parse_confidence: 'manual', matched_by: '' },
}

/** A row matched before `matched_by` was persisted: exact, but no source. */
const legacyExactFile = {
  path: '/watch/Legacy Exact 2026.mkv',
  filename: 'Legacy Exact 2026.mkv',
  file_size: 1024,
  modified_at: '2026-11-29T10:21:00Z',
  candidate: { ...readyCandidate, id: 32, matched_by: undefined },
}

/** A row whose identity came from the arr's own title lookup (#305). */
const lookupMatchFile = {
  path: '/watch/Lookup Match 2026.mkv',
  filename: 'Lookup Match 2026.mkv',
  file_size: 1024,
  modified_at: '2026-11-29T10:21:30Z',
  candidate: { ...readyCandidate, id: 35, matched_by: 'lookup' },
}

/** An auto-accepted extraction: the gate approved it without the operator. */
const autoAcceptedFile = {
  path: '/watch/Auto Accepted 2026.mkv',
  filename: 'Auto Accepted 2026.mkv',
  file_size: 1024,
  modified_at: '2026-11-29T10:22:00Z',
  candidate: { ...approvedFile.candidate, id: 33, auto_accepted: true },
}

/** A multi-episode donor: every parsed number, never an automatic match. */
const multiEpisodeFile = {
  path: '/watch/Show S01E01E02 1080p.mkv',
  filename: 'Show S01E01E02 1080p.mkv',
  file_size: 700,
  modified_at: '2026-11-29T10:23:00Z',
  candidate: {
    ...episodeReadyFile.candidate,
    id: 34,
    matched: false,
    state: 'multi_episode_parked',
    state_reason:
      'This donor names S01E01E02; it cannot be muxed into one target. Reject it to clear it.',
    parsed_season_numbers: [1],
    parsed_episode_numbers: [1, 2],
    multi_episode: true,
    tracks: [],
  },
}

/**
 * #541: a legacy row whose multi flag outlived its numbers. The server projects
 * it as "Needs a match" (not parked) and serves the flag without coordinates;
 * the card must not advertise it as multi.
 */
const legacyMultiFlagFile = {
  path: '/watch/Ice Age 1.mkv',
  filename: 'Ice Age 1.mkv',
  file_size: 400,
  modified_at: '2026-11-29T10:16:30Z',
  candidate: {
    ...needsMatchFile.candidate,
    id: 37,
    multi_episode: true,
    parsed_season_numbers: [],
    parsed_episode_numbers: [],
  },
}

/** GET /api/queue/7/upgrade: the archived track an upgrade would replace. */
const upgradePreview = {
  queue_id: 7,
  library_cache_id: 1,
  library_title: 'Minions and Monsters',
  year: 2026,
  target_path: '/media/Movies/Minions and Monsters (2026) [ArcA310].mkv',
  language: 'pl',
  old: {
    track_id: 41,
    file_path: '/vault/Movies/Minions and Monsters (2026).pl.mka',
    sha256: 'old-sha',
    codec: 'ac3',
    channels: '5.1',
    channel_count: 6,
    bitrate_bps: 640000,
    size: 104857600,
  },
  new: {
    stream_index: 1,
    language: 'pl',
    codec: 'eac3',
    channels: '5.1',
    channel_count: 6,
    bitrate_bps: 768000,
  },
  mux: true,
  affected_targets: [
    {
      job_id: 12,
      target_path: '/media/Movies/Minions and Monsters (2026) [ArcA310].mkv',
      status: 'completed',
    },
  ],
  preview_hash: 'preview-hash-1',
}

/** The same row's English track: a second, different preview. */
const upgradePreviewTrack2 = {
  ...upgradePreview,
  language: 'en',
  new: {
    stream_index: 2,
    language: 'en',
    codec: 'ac3',
    channels: 'stereo',
    channel_count: 2,
    bitrate_bps: 192000,
  },
  preview_hash: 'preview-hash-2',
}

/**
 * The whole Vault Set a complete donor replaces: two members, both supplied,
 * so no retirement is needed (#262).
 */
const completeSetPreview = {
  ...upgradePreview,
  set: {
    set_id: 9,
    state: 'active',
    members: [
      {
        track_id: 41,
        language: 'pl',
        variant: 'standard',
        file_path: '/vault/Movies/Minions and Monsters (2026)/Minions.pl.mka',
        sha256: 'old-pl-sha',
        codec: 'ac3',
        channels: '5.1',
        channel_count: 6,
        bitrate_bps: 640000,
        size: 104857600,
      },
      {
        track_id: 42,
        language: 'en',
        variant: 'standard',
        file_path: '/vault/Movies/Minions and Monsters (2026)/Minions.en.mka',
        sha256: 'old-en-sha',
        codec: 'ac3',
        channels: 'stereo',
        channel_count: 2,
        bitrate_bps: 192000,
        size: 52428800,
      },
    ],
    proposed: [
      {
        stream_index: 1,
        language: 'pl',
        probed_language: 'pl',
        variant: 'standard',
        replace_track_id: 41,
        mux: true,
        codec: 'eac3',
        channels: '5.1',
        channel_count: 6,
        bitrate_bps: 768000,
      },
      {
        stream_index: 2,
        language: 'en',
        probed_language: 'en',
        variant: 'standard',
        replace_track_id: 42,
        mux: false,
        codec: 'eac3',
        channels: '5.1',
        channel_count: 6,
        bitrate_bps: 768000,
      },
    ],
    missing: [],
    complete: true,
  },
}

/** A partial donor: it supplies Polish only, so English must be retired on purpose. */
const partialSetPreview = {
  ...completeSetPreview,
  set: {
    ...completeSetPreview.set,
    proposed: [completeSetPreview.set.proposed[0]],
    missing: [{ track_id: 42, language: 'en', variant: 'standard' }],
    complete: false,
  },
}

const libraryResults = [
  { id: 21, title: 'Kraina Lodu', year: 2013, media_type: 'movie', original_language_iso2: 'en' },
]

const identifiedRelease = {
  parse: { parsed: true, title: 'Kraina Lodu', year: 2013, quality: 'Bluray-1080p', confidence: 1 },
  candidates: [
    {
      library_cache_id: 21,
      title: 'Kraina Lodu',
      year: 2013,
      media_type: 'movie',
      external_item_id: 812,
      confidence: 1,
      matched_by: 'parse',
    },
  ],
}

/** arr resolved an id, the mirror spells the title differently: still clickable. */
const arrIdIdentify = {
  parse: {
    parsed: true,
    title: 'Minions and Monsters',
    year: 2026,
    quality: 'Bluray-1080p',
    confidence: 1,
    tmdb_id: 1315772,
    tvdb_id: 4242,
    imdb_id: 'tt1234567',
  },
  id_lookup: true,
  candidates: [
    {
      library_cache_id: 42,
      title: 'Minions & Monsters',
      year: 2026,
      media_type: 'movie',
      external_item_id: 912,
      confidence: 1,
      matched_by: 'parse_id',
    },
  ],
}

/** One candidate per evidence value, including one the page does not know. */
const evidenceIdentify = {
  parse: { parsed: true, title: 'Kraina Lodu', year: 2013, quality: 'Bluray-1080p', confidence: 1 },
  candidates: [
    {
      library_cache_id: 21,
      title: 'Kraina Lodu',
      year: 2013,
      media_type: 'movie',
      external_item_id: 812,
      confidence: 1,
      matched_by: 'parse_id',
    },
    {
      library_cache_id: 22,
      title: 'Kraina Lodu II',
      year: 2019,
      media_type: 'movie',
      external_item_id: 813,
      confidence: 0.8,
      matched_by: 'parse',
    },
    {
      library_cache_id: 23,
      title: 'Frozen',
      year: 2013,
      media_type: 'movie',
      external_item_id: 814,
      confidence: 0.4,
      matched_by: 'mirror',
    },
    {
      library_cache_id: 24,
      title: 'Kraina Lodu III',
      year: 2027,
      media_type: 'movie',
      external_item_id: 815,
      confidence: 0.2,
      matched_by: 'cast_guess',
    },
  ],
}

/** arr resolved an id the mirror has not synced: no candidate rows at all. */
const idOnlyIdentify = {
  parse: {
    parsed: true,
    title: 'Minions and Monsters',
    year: 2026,
    quality: 'Bluray-1080p',
    confidence: 1,
    tmdb_id: 1315772,
  },
  id_lookup: true,
  candidates: [],
}

/** An id-only verdict: arr resolved the id and named no title at all. */
const idOnlyVerdictIdentify = {
  parse: { parsed: false, title: '', year: 0, quality: '', confidence: 0, tmdb_id: 1315772 },
  id_lookup: true,
  candidates: [
    {
      library_cache_id: 42,
      title: 'Minions & Monsters',
      year: 2026,
      media_type: 'movie',
      external_item_id: 912,
      confidence: 1,
      matched_by: 'parse_id',
    },
  ],
}

/** An id that cannot identify one row: a series tvdb id names no episode. */
const unusableIdIdentify = {
  parse: {
    parsed: true,
    title: 'Kraina Lodu',
    year: 2013,
    quality: 'Bluray-1080p',
    confidence: 1,
    tvdb_id: 4242,
  },
  id_lookup: false,
  candidates: [],
}

const unparsableIdentify = {
  parse: { parsed: false, title: '', year: 0, quality: '', confidence: 0 },
  candidates: [],
}

const ambiguousIdentify = {
  error: 'Two arr libraries are configured; choose one.',
  code: 'ambiguous_kind',
  kinds: ['radarr', 'sonarr'],
}

/** A slice of the probe vocabulary, sorted by display name as the API serves it. */
const LANGUAGE_VOCABULARY = {
  languages: [
    { code: 'sq', iso3: 'sqi', iso2b: 'alb', name: 'Albanian', aliases: ['sqi'] },
    { code: 'en', iso3: 'eng', iso2b: 'eng', name: 'English' },
    { code: 'fr', iso3: 'fra', iso2b: 'fre', name: 'French', aliases: ['fra'] },
    { code: 'de', iso3: 'deu', iso2b: 'ger', name: 'German', aliases: ['deu'] },
    { code: 'pl', iso3: 'pol', iso2b: 'pol', name: 'Polish' },
    { code: 'pt', iso3: 'por', iso2b: 'por', name: 'Portuguese' },
    { code: 'es', iso3: 'spa', iso2b: 'spa', name: 'Spanish' },
  ],
}

function settingsBody(
  mode?: 'manual' | 'automatic',
  forceAllowed = false,
  donorLanguages?: string[],
) {
  return {
    settings: {
      'watch.options': {
        scan_interval_sec: 10,
        stability_check_interval_sec: 5,
        ...(mode ? { process_mode: mode } : {}),
      },
      'security.options': { allow_force_tag_override: forceAllowed },
      ...(donorLanguages
        ? {
            'languages.policy': {
              donor_languages: donorLanguages,
              target_languages: [],
              reference_languages: [],
              original_language_from_arr: false,
              prefer_original_language: false,
            },
          }
        : {}),
    },
  }
}

/** One `?describe=1` answer: the server sentence, or the descriptor body. */
type PreviewAnswer = { body?: unknown; status?: number }

/** The descriptor the mock serves for a window, clamped the way the route does. */
function previewBody(
  queueId: number,
  streamIndex: number,
  fromMs: number,
  toMs: number,
  trackMs: number,
) {
  let end = toMs
  if (trackMs > 0 && end > trackMs) end = trackMs
  if (end - fromMs < 1000) end = fromMs + 1000
  return {
    queue_id: queueId,
    stream_index: streamIndex,
    url: `/api/queue/${queueId}/tracks/${streamIndex}/audio?from_ms=${fromMs}&to_ms=${end}`,
    mime: 'audio/webm',
    from_ms: fromMs,
    excerpt_ms: end - fromMs,
    track_ms: trackMs,
  }
}

type DonorsFetchOptions = {
  files?: unknown[]
  /** The listing served after a successful match, so a test can model a row that gains tracks. */
  filesAfterMatch?: unknown[]
  /** The listing served after a successful approve, so a test can model the row moving on. */
  filesAfterApprove?: unknown[]
  /** The listing served after a successful requeue, so a test can model the row back in review. */
  filesAfterRequeue?: unknown[]
  /** The listing served for an `?assign=` preview, so a test can model the recomputed verdict. */
  assignedFiles?: unknown[]
  /** A per-language `?assign=` listing, so one test can refuse one pick and accept the next. */
  assignedByLanguage?: Record<string, unknown[]>
  /** The listing served on every read after the first, so a refetch visibly changes rows. */
  filesAfterRefresh?: unknown[]
  /** While unresolved, watch-file reads after the first wait, so a test owns the landing moment. */
  filesGate?: Promise<void>
  /** A non-200 status for watch-file reads after the first, modelling a failed refetch. */
  filesRefreshStatus?: number
  /** The approve route's answer; a 409 is the server's language refusal. */
  approve?: { body: unknown; status?: number }
  /**
   * The bulk approve answer; a function sees the request's rows so a test can
   * pin per-row outcomes. Absent, every row is applied.
   */
  bulkApprove?: (rows: Array<{ id: number; tracks: unknown[] }>) => {
    body: unknown
    status?: number
  }
  /** The bulk reject/requeue/dismiss answer; absent, every id is applied. */
  bulkIds?: (path: string, ids: number[]) => { body: unknown; status?: number }
  /**
   * The bulk language preview answer; a function sees the request body so a
   * test can pin each row's verdict and the plan id/hash.
   */
  bulkLanguagePreview?: (body: {
    ids: number[]
    stream_index: number
    language: string
  }) => { body: unknown; status?: number }
  /** The bulk language apply answer; a 409 models the spent stale plan. */
  bulkLanguageApply?: (body: {
    plan_id: string
    plan_hash: string
    confirm: boolean
  }) => { body: unknown; status?: number }
  /** The language vocabulary `GET /api/languages` serves; a status models a failed read. */
  languages?: { body?: unknown; status?: number }
  settings?: Record<string, unknown>
  settingsStatus?: number
  putStatus?: number
  scanError?: string
  policyError?: string
  /** The identify answer; a fixture can supply ids, evidence or an error envelope. */
  identify?: { body: unknown; status?: number }
  /** Manual library-search items; `specials` is served when include_specials=1. */
  librarySearch?: { default: unknown[]; specials: unknown[] }
  /** Status for the match route, so a test can model a refused pick. */
  matchStatus?: number
  /** The replacement preview; a fixture can model a refusal instead. */
  upgrade?: { body: unknown; status?: number }
  /** A per-stream preview, so two tracks can answer differently. */
  upgradeByStream?: Record<number, unknown>
  /** Delays (ms) keyed by stream index, to model a slow preview. */
  upgradeDelayMs?: Record<number, number>
  /** The GET answer after the first preview read; models a failed 409 refetch. */
  upgradeRefetch?: { body: unknown; status?: number }
  /** The replacement confirm's answer; a 409 models a stale preview. */
  upgradeApply?: { body: unknown; status?: number }
  /**
   * The donor track preview descriptor (#467). The default body is built from
   * the request's own window so a shift test sees the new `from_ms`; a per-stream
   * refusal models the server sentence.
   */
  preview?: {
    /** The track length the default descriptor reports; 0 models "unknown". */
    trackMs?: number
    default?: PreviewAnswer
    byStream?: Record<number, PreviewAnswer>
    /**
     * Awaited before the nth descriptor (1-based) answers, so a test can hold a
     * window open and look at the loading state, or abort it in flight.
     */
    gate?: (count: number) => Promise<void> | void
  }
  onPut?: (body: { settings: Record<string, unknown> }) => void
}

/**
 * One fetch mock for the page: the donor listing, the settings section the
 * switch reads, and the identify/match/approve/reject routes.
 */
function donorsFetch(options: DonorsFetchOptions = {}) {
  const files = options.files ?? [readyFile, shrekFile]
  const settings = options.settings ?? settingsBody('manual')
  let matched = false
  // A successful approve moves the row on, so a test can model the next listing.
  let approved = false
  // A successful requeue returns the row to the pending listing.
  let requeued = false
  let upgradeGets = 0
  // Descriptor reads, so a test can gate the nth window it opens.
  let descriptors = 0
  // The watch-file reads after the first are refetches: #307's subject.
  let fileGets = 0
  // A successful dismissal records the acknowledgement, so the next listing
  // omits the failed row exactly as the server's visibility rule does.
  let dismissed = false
  return vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    if (url.includes('/api/watch/files') && isMethod(init, 'GET')) {
      fileGets += 1
      if (fileGets > 1 && options.filesGate) await options.filesGate
      if (fileGets > 1 && options.filesRefreshStatus && options.filesRefreshStatus !== 200) {
        return jsonResponse(
          { error: 'the watch folder is unreadable' },
          options.filesRefreshStatus,
        )
      }
      if (url.includes('assign=')) {
        const assign = new URL(url, 'http://localhost').searchParams.get('assign') ?? ''
        const language = assign.split(':').pop() ?? ''
        return jsonResponse({
          watch_dir: '/watch',
          configured: true,
          scan_error: '',
          policy_error: '',
          items:
            options.assignedByLanguage?.[language] ?? options.assignedFiles ?? files,
        })
      }
      const listed = dismissed
        ? files.filter(
            (file) =>
              (file as { candidate?: { status?: string } | null }).candidate?.status !== 'failed',
          )
        : files
      const refreshed =
        fileGets > 1 && options.filesAfterRefresh ? options.filesAfterRefresh : null
      return jsonResponse({
        watch_dir: '/watch',
        configured: true,
        scan_error: options.scanError ?? '',
        policy_error: options.policyError ?? '',
        items:
          refreshed ??
          (matched && options.filesAfterMatch
            ? options.filesAfterMatch
            : requeued && options.filesAfterRequeue
              ? options.filesAfterRequeue
              : approved && options.filesAfterApprove
                ? options.filesAfterApprove
                : listed),
      })
    }
    if (url.includes('/api/languages')) {
      return jsonResponse(
        options.languages?.body ?? LANGUAGE_VOCABULARY,
        options.languages?.status ?? 200,
      )
    }
    if (url.includes('/api/settings') && isMethod(init, 'GET')) {
      return jsonResponse(settings, options.settingsStatus ?? 200)
    }
    if (url.includes('/api/settings') && isMethod(init, 'PUT')) {
      const body = JSON.parse(String(init?.body)) as {
        settings: Record<string, unknown>
      }
      if (options.onPut) options.onPut(body)
      if (options.putStatus && options.putStatus !== 200) {
        return jsonResponse({ error: 'could not save' }, options.putStatus)
      }
      // Echo what was stored, so a successful save updates the loaded mode the
      // way the real PUT's envelope does.
      return jsonResponse({ settings: body.settings })
    }
    if (url.includes('/api/imports/search-library')) {
      const includeSpecials =
        new URL(url, 'http://localhost').searchParams.get('include_specials') === '1'
      const items = options.librarySearch
        ? includeSpecials
          ? options.librarySearch.specials
          : options.librarySearch.default
        : libraryResults
      return jsonResponse({ items })
    }
    if (url.includes('/api/queue/3/identify') || url.includes('/api/queue/4/identify')) {
      const answer = options.identify
      return answer
        ? jsonResponse(answer.body, answer.status ?? 200)
        : jsonResponse(identifiedRelease)
    }
    if (/\/api\/queue\/\d+\/match/.test(url)) {
      if (options.matchStatus && options.matchStatus !== 200) {
        return jsonResponse({ error: 'the pick was refused' }, options.matchStatus)
      }
      matched = true
      return jsonResponse({ state: 'ready', state_reason: '1 of 2 donor tracks is wanted.' })
    }
    if (/\/api\/queue\/\d+\/upgrade/.test(url)) {
      if (isMethod(init, 'GET')) {
        const stream = Number(new URL(url, 'http://localhost').searchParams.get('stream_index'))
        const delay = options.upgradeDelayMs?.[stream] ?? 0
        if (delay > 0) await new Promise((resolve) => setTimeout(resolve, delay))
        upgradeGets += 1
        if (upgradeGets > 1 && options.upgradeRefetch) {
          return jsonResponse(options.upgradeRefetch.body, options.upgradeRefetch.status ?? 200)
        }
        const body = options.upgradeByStream?.[stream]
        if (body) return jsonResponse(body)
        const answer = options.upgrade
        return answer
          ? jsonResponse(answer.body, answer.status ?? 200)
          : jsonResponse(upgradePreview)
      }
      const answer = options.upgradeApply
      return answer
        ? jsonResponse(answer.body, answer.status ?? 200)
        : jsonResponse({ approved: true, replacing: true })
    }
    if (/\/api\/queue\/bulk\/language\/preview/.test(url)) {
      const body = JSON.parse(String(init?.body)) as {
        ids: number[]
        stream_index: number
        language: string
      }
      if (options.bulkLanguagePreview) {
        const answer = options.bulkLanguagePreview(body)
        return jsonResponse(answer.body, answer.status ?? 200)
      }
      return jsonResponse({
        rows: body.ids.map((id) => ({
          id,
          title: `Donor ${id}`,
          filename: `${id}.mkv`,
          stream_index: body.stream_index,
          current_language: '',
          language: body.language,
          apply: true,
        })),
        apply: body.ids.length,
        skip: 0,
        plan_id: 'bl-test',
        plan_hash: 'sha256:test',
      })
    }
    if (/\/api\/queue\/bulk\/language\/apply/.test(url)) {
      const body = JSON.parse(String(init?.body)) as {
        plan_id: string
        plan_hash: string
        confirm: boolean
      }
      if (options.bulkLanguageApply) {
        const answer = options.bulkLanguageApply(body)
        return jsonResponse(answer.body, answer.status ?? 200)
      }
      return jsonResponse({
        results: [{ id: 21, outcome: 'applied', status: 'pending_approval' }],
      })
    }
    if (/\/api\/queue\/bulk\/approve/.test(url)) {
      const body = JSON.parse(String(init?.body)) as {
        rows: Array<{ id: number; tracks: unknown[] }>
      }
      // A bulk approval moves the rows on exactly as the single route does.
      approved = true
      if (options.bulkApprove) {
        const answer = options.bulkApprove(body.rows)
        return jsonResponse(answer.body, answer.status ?? 200)
      }
      return jsonResponse({
        results: body.rows.map((row) => ({
          id: row.id,
          outcome: 'applied',
          status: 'extracting',
        })),
      })
    }
    if (/\/api\/queue\/bulk\/(reject|requeue|dismiss)/.test(url)) {
      const path = new URL(url, 'http://localhost').pathname
      const body = JSON.parse(String(init?.body)) as { ids: number[] }
      if (options.bulkIds) {
        const answer = options.bulkIds(path, body.ids)
        return jsonResponse(answer.body, answer.status ?? 200)
      }
      return jsonResponse({
        results: body.ids.map((id) => ({ id, outcome: 'applied', status: 'pending_approval' })),
      })
    }
    if (/\/api\/queue\/\d+\/approve/.test(url)) {
      approved = true
      return options.approve
        ? jsonResponse(options.approve.body, options.approve.status ?? 200)
        : jsonResponse({ approved: true })
    }
    if (/\/api\/queue\/\d+\/reject/.test(url)) {
      return jsonResponse({ id: 7, status: 'ignored' })
    }
    if (/\/api\/queue\/\d+\/requeue/.test(url)) {
      requeued = true
      return jsonResponse({ id: 33, status: 'pending_approval' })
    }
    if (/\/api\/queue\/\d+\/dismiss/.test(url)) {
      dismissed = true
      return jsonResponse({ id: 14, status: 'failed' })
    }
    if (/\/api\/queue\/\d+\/tracks\/\d+\/audio/.test(url)) {
      const match = /\/api\/queue\/(\d+)\/tracks\/(\d+)\/audio/.exec(url)
      const queueId = Number(match?.[1] ?? 0)
      const streamIndex = Number(match?.[2] ?? 0)
      const parsed = new URL(url, 'http://localhost')
      if (parsed.searchParams.get('describe') === '1') {
        descriptors += 1
        if (options.preview?.gate) await options.preview.gate(descriptors)
      }
      const answer =
        options.preview?.byStream?.[streamIndex] ?? options.preview?.default
      if (answer?.status && answer.status !== 200) {
        return jsonResponse(answer.body ?? { error: 'preview unavailable' }, answer.status)
      }
      if (answer?.body) return jsonResponse(answer.body)
      const fromMs = Number(parsed.searchParams.get('from_ms') ?? 0)
      const toMs = Number(parsed.searchParams.get('to_ms') ?? fromMs + 30000)
      return jsonResponse(
        previewBody(queueId, streamIndex, fromMs, toMs, options.preview?.trackMs ?? 7_263_000),
      )
    }
    if (url.includes('/api/auth/status')) {
      return jsonResponse({ initialized: true, authenticated: true, keyring_available: true })
    }
    if (url.includes('/api/auth/me')) {
      return jsonResponse({ id: 1, username: 'admin', is_admin: true })
    }
    return jsonResponse({ error: 'unexpected' }, 404)
  })
}

function calls(fetchMock: ReturnType<typeof vi.fn>, fragment: string, method: string) {
  return fetchMock.mock.calls.filter(
    ([url, init]) => String(url).includes(fragment) && isMethod(init as RequestInit | undefined, method),
  )
}

describe('donor queue navigation and routes', () => {
  it('redirects /queue to /donors and renders the Donor Queue', async () => {
    vi.stubGlobal('fetch', donorsFetch())
    renderWithProviders(<App />, { route: '/queue' })

    expect(await screen.findByRole('heading', { name: 'Donor Queue' })).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'Approval Queue' })).not.toBeInTheDocument()
  })
})

describe('Donor Queue frame', () => {
  it('renders the title, description and waiting count as the header status', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [readyFile] }))
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const heading = await screen.findByRole('heading', { name: 'Donor Queue' })
    expect(
      screen.getByText(/Every media file currently in the Watch Folder/),
    ).toBeInTheDocument()
    const status = await screen.findByText('1 waiting · 0 processing')
    expect(status).toHaveAttribute('data-tone', 'accent')
    // The count belongs to the title cluster, not the right-hand actions.
    expect(heading.parentElement).toContainElement(status)
  })

  it('renders a neutral count when nothing is waiting', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [] }))
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    await screen.findByTestId('donors-empty')
    expect(screen.getByText('0 waiting · 0 processing')).toHaveAttribute('data-tone', 'neutral')
  })

  it('puts the Auto-approve switch and Refresh in the header actions, with one Refresh', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [readyFile] }))
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    await screen.findByTestId('donor-item-7')
    const mode = screen.getByRole('group', { name: 'Auto-approve' })
    const refresh = screen.getByRole('button', { name: 'Refresh' })
    expect(screen.getAllByRole('button', { name: 'Refresh' })).toHaveLength(1)
    // mode and the primary action share the header's right-hand cluster.
    expect(refresh.parentElement).toContainElement(mode)
    expect(refresh.parentElement).not.toContainElement(screen.getByText('1 waiting · 0 processing'))
  })
})

describe('donor page states, tracks and explicit approval', () => {
  it('shows a ready row with its identity, languages and track table, and approves explicit indexes', async () => {
    const fetchMock = donorsFetch()
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    expect(within(row).getByText('Minions and Monsters (2026)')).toBeInTheDocument()
    expect(within(row).getByTestId('donor-selected-count')).toHaveTextContent('1 of 1 track')

    await openTracks(user, row)
    expect(within(row).getByTestId('donor-target')).toHaveTextContent(
      'Minions and Monsters (2026) [ArcA310].mkv',
    )
    expect(within(row).getByTestId('donor-target-languages')).toHaveTextContent('pl, en')
    expect(within(row).getByTestId('donor-vault-languages')).toHaveTextContent('pl')
    expect(within(row).getByTestId('donor-tracks')).toBeInTheDocument()

    const polish = within(row).getByRole('checkbox', { name: /Select track 1 \(pl\)/ })
    expect(polish).toBeChecked()
    expect(within(row).getByRole('checkbox', { name: /Select track 2 \(en\)/ })).toBeDisabled()
    expect(within(row).getByRole('checkbox', { name: /Select track 3 \(pl\)/ })).toBeDisabled()
    expect(within(row).getByText('Wanted · target and vault need it')).toBeInTheDocument()

    await user.click(within(row).getByRole('button', { name: 'Approve' }))

    await waitFor(() => {
      const [call] = calls(fetchMock, '/api/queue/7/approve', 'POST')
      expect(call).toBeTruthy()
      expect(JSON.parse(String((call?.[1] as RequestInit | undefined)?.body))).toEqual({
        tracks: [{ stream_index: 1, lang_iso2: 'pl', language_confirmed: false }],
      })
    })
  })

  it('a persisted language survives a refresh', async () => {
    // A bulk-set language is a durable assignment: the server merges it into
    // the plain read, so a fresh page shows the picker value without a local
    // pick and approves the persisted code as confirmed.
    const persistedFile = {
      ...assignedFile,
      candidate: {
        ...assignedCandidate,
        language_assignments: [{ stream_index: 1, language: 'pl' }],
      },
    }
    const fetchMock = donorsFetch({ files: [persistedFile] })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-21')
    await openTracks(user, row)
    expect(
      within(row).getByRole('combobox', { name: 'Language for track 1' }),
    ).toHaveValue('Polish (pol)')

    await user.click(within(row).getByRole('button', { name: 'Approve' }))

    await waitFor(() => {
      const [call] = calls(fetchMock, '/api/queue/21/approve', 'POST')
      expect(call).toBeTruthy()
      expect(JSON.parse(String((call?.[1] as RequestInit | undefined)?.body))).toEqual({
        tracks: [{ stream_index: 1, lang_iso2: 'pl', language_confirmed: true }],
      })
    })
  })

  it('sends the force override end-to-end when Start without waiting is ticked', async () => {
    const fetchMock = donorsFetch({
      files: [readyFile],
      settings: settingsBody('manual', true),
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    const force = await within(row).findByRole('checkbox', { name: 'Start without waiting' })
    expect(force).not.toBeChecked()

    await user.click(force)
    expect(force).toBeChecked()
    await user.click(within(row).getByRole('button', { name: 'Approve' }))

    await waitFor(() => {
      const [call] = calls(fetchMock, '/api/queue/7/approve', 'POST')
      expect(call).toBeTruthy()
      expect(JSON.parse(String((call?.[1] as RequestInit | undefined)?.body))).toEqual({
        tracks: [{ stream_index: 1, lang_iso2: 'pl', language_confirmed: false }],
        force_ignore_tag_filter: true,
      })
    })
  })

  it('offers no force checkbox while the setting is off and sends no key', async () => {
    const fetchMock = donorsFetch({ files: [readyFile], settings: settingsBody('manual', false) })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    expect(
      within(row).queryByRole('checkbox', { name: 'Start without waiting' }),
    ).not.toBeInTheDocument()

    await user.click(within(row).getByRole('button', { name: 'Approve' }))

    await waitFor(() => {
      const [call] = calls(fetchMock, '/api/queue/7/approve', 'POST')
      expect(call).toBeTruthy()
      expect(JSON.parse(String((call?.[1] as RequestInit | undefined)?.body))).toEqual({
        tracks: [{ stream_index: 1, lang_iso2: 'pl', language_confirmed: false }],
      })
    })
  })

  it('spends the one-job force tick, so a re-approved row sends no key', async () => {
    const extractingFile = {
      ...readyFile,
      candidate: {
        ...readyCandidate,
        status: 'extracting',
        state: 'approved',
        state_reason: 'Approved; the extraction worker is acting on it.',
        tracks: [],
      },
    }
    const fetchMock = donorsFetch({
      files: [readyFile],
      filesAfterApprove: [extractingFile],
      filesAfterRequeue: [readyFile],
      settings: settingsBody('manual', true),
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    await user.click(await within(row).findByRole('checkbox', { name: 'Start without waiting' }))
    await user.click(within(row).getByRole('button', { name: 'Approve' }))

    // The approval moves the row on; returning it to review brings the approve
    // controls back on the very same row, with no tick carried over. The row
    // re-mounts as it moves between sections, so every step re-finds it.
    await waitFor(() =>
      expect(
        within(screen.getByTestId('donor-item-7')).getByTestId('donor-state'),
      ).toHaveTextContent('Starting'),
    )
    await chooseRowAction(user, screen.getByTestId('donor-item-7'), 'Return to review')
    await waitFor(() =>
      expect(
        within(screen.getByTestId('donor-item-7')).getByTestId('donor-state'),
      ).toHaveTextContent('Ready'),
    )
    const backRow = screen.getByTestId('donor-item-7')
    const force = await within(backRow).findByRole('checkbox', { name: 'Start without waiting' })
    expect(force).not.toBeChecked()

    await user.click(within(backRow).getByRole('button', { name: 'Approve' }))

    await waitFor(() => {
      const approvals = calls(fetchMock, '/api/queue/7/approve', 'POST')
      expect(approvals).toHaveLength(2)
      expect(JSON.parse(String((approvals[1]?.[1] as RequestInit | undefined)?.body))).toEqual({
        tracks: [{ stream_index: 1, lang_iso2: 'pl', language_confirmed: false }],
      })
    })
  })

  it('disables Approve when the only wanted track is unticked and enables it again', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [readyFile] }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    await openTracks(user, row)
    const polish = within(row).getByRole('checkbox', { name: /Select track 1 \(pl\)/ })
    const approve = within(row).getByRole('button', { name: 'Approve' })
    expect(approve).toBeEnabled()

    await user.click(polish)
    expect(polish).not.toBeChecked()
    expect(approve).toBeDisabled()
    expect(within(row).getByTestId('donor-approve-blocked')).toHaveTextContent(
      /Select at least one donor track/,
    )

    await user.click(polish)
    expect(approve).toBeEnabled()
  })

  it('explains a nothing-wanted row per track and disables Approve but keeps Reject', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [nothingWantedFile] }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-8')
    expect(within(row).getByTestId('donor-state-reason')).toHaveTextContent(
      /Nothing to take: the target and the vault already have Polish/,
    )
    await openTracks(user, row)
    expect(within(row).getByTestId('donor-track-2')).toHaveTextContent(
      /Already in the target and the vault/,
    )
    expect(within(row).getByTestId('donor-track-3')).toHaveTextContent(/Commentary/)
    expect(within(row).getByRole('button', { name: 'Approve' })).toBeDisabled()
    const menu = await openRowMenu(user, row)
    expect(within(menu).getByRole('menuitem', { name: 'Reject' })).toBeEnabled()
  })

  it('shows a not-in-library row with its parsed title, the arr note and the match path but no Approve', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [notInLibraryFile] }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-3')
    expect(within(row).getByText('Kraina Lodu (2013)')).toBeInTheDocument()
    expect(within(row).getByTestId('donor-state-reason')).toHaveTextContent(
      /No mirrored title matches this release/,
    )
    expect(within(row).queryByRole('button', { name: 'Approve' })).not.toBeInTheDocument()
    await openIdentify(user, row)
    expect(within(row).getByRole('button', { name: /Identify with arr/ })).toBeInTheDocument()
    expect(
      within(row).getByPlaceholderText('Search the arr library… (title, or title S01E02)'),
    ).toBeInTheDocument()
    const menu = await openRowMenu(user, row)
    expect(within(menu).getByRole('menuitem', { name: 'Reject' })).toBeEnabled()
  })

  it('shows Needs a match with the library search and no Identify with arr', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [needsMatchFile] }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-9')
    expect(within(row).getByText('Needs a match')).toBeInTheDocument()
    expect(within(row).getByTestId('donor-state-reason')).toHaveTextContent(
      /The filename could not be read as a title/,
    )
    expect(within(row).queryByRole('button', { name: 'Approve' })).not.toBeInTheDocument()

    await chooseRowAction(user, row, 'Search library')
    expect(within(row).getByPlaceholderText(/Search the arr library/)).toBeInTheDocument()
    // The parse is what failed, so the arr is not asked to identify it again.
    expect(within(row).queryByRole('button', { name: /Identify with arr/ })).not.toBeInTheDocument()
    const menu = await openRowMenu(user, row)
    expect(within(menu).getByRole('menuitem', { name: 'Reject' })).toBeEnabled()
  })

  it('picking a library row leaves Needs a match', async () => {
    const fetchMock = donorsFetch({
      files: [needsMatchFile],
      librarySearch: {
        default: [
          { id: 21, title: 'Encanto', year: 2021, media_type: 'movie', original_language_iso2: 'en' },
        ],
        specials: [],
      },
      filesAfterMatch: [readyFile],
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-9')
    await chooseRowAction(user, row, 'Search library')
    await user.type(within(row).getByPlaceholderText(/Search the arr library/), 'encanto')
    const hit = await within(row).findByRole(
      'button',
      { name: /Encanto \(2021\)/i },
      { timeout: 2000 },
    )
    await user.click(hit)

    await waitFor(() => expect(calls(fetchMock, '/api/queue/9/match', 'POST')).toHaveLength(1))
    // The manual pick is the whole way out: the refreshed listing is the match.
    await waitFor(() => expect(screen.getByTestId('donor-item-7')).toBeInTheDocument())
    // The parked row is gone and the refreshed row reads its new state.
    expect(screen.queryByTestId('donor-item-9')).not.toBeInTheDocument()
    expect(within(screen.getByTestId('donor-item-7')).getByText('Ready')).toBeInTheDocument()
  })

  it('keeps identify and manual match for a not-identified row and offers no Approve', async () => {
    const fetchMock = donorsFetch({ files: [notIdentifiedFile] })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-4')
    expect(within(row).queryByRole('button', { name: 'Approve' })).not.toBeInTheDocument()
    const before = calls(fetchMock, '/api/watch/files', 'GET').length

    await openIdentify(user, row)
    await user.click(within(row).getByRole('button', { name: /Identify with arr/ }))
    const result = await within(row).findByTestId('identify-result')
    await user.click(within(result).getByRole('button', { name: /Kraina Lodu \(2013\)/ }))
    await waitFor(() => expect(calls(fetchMock, '/api/queue/4/match', 'POST')).toHaveLength(1))
    expect(calls(fetchMock, '/api/queue/4/identify', 'POST')).toHaveLength(1)
    await waitFor(() =>
      expect(calls(fetchMock, '/api/watch/files', 'GET').length).toBeGreaterThan(before),
    )

    await user.type(within(row).getByPlaceholderText(/Search the arr library/), 'kraina')
    const searchHit = await within(row).findByRole(
      'button',
      { name: /Kraina Lodu \(2013\)/i },
      { timeout: 2000 },
    )
    await user.click(searchHit)
    await waitFor(() => expect(calls(fetchMock, '/api/queue/4/match', 'POST')).toHaveLength(2))
  })

  // #304: Season-0 specials stay out of the window until the operator asks.
  it('include specials is unchecked by default and requests specials only when ticked', async () => {
    const s01e01 = {
      id: 41,
      title: 'Kraina Lodu',
      year: 2013,
      media_type: 'episode',
      season_number: 1,
      episode_number: 1,
      original_language_iso2: 'en',
    }
    const s01e02 = { ...s01e01, id: 42, episode_number: 2 }
    const s00e07 = { ...s01e01, id: 43, season_number: 0, episode_number: 7 }
    const fetchMock = donorsFetch({
      files: [notIdentifiedFile],
      librarySearch: { default: [s01e01, s01e02], specials: [s01e01, s01e02, s00e07] },
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-4')
    await openIdentify(user, row)
    const toggle = within(row).getByTestId('include-specials')
    expect(toggle).not.toBeChecked()
    expect(toggle).toHaveAttribute('aria-label', 'Include specials')

    await user.type(within(row).getByPlaceholderText(/Search the arr library/), 'kraina')
    await waitFor(() =>
      expect(calls(fetchMock, '/api/imports/search-library', 'GET').length).toBeGreaterThan(0),
    )
    const first = calls(fetchMock, '/api/imports/search-library', 'GET')[0]
    expect(
      new URL(String(first?.[0]), 'http://localhost').searchParams.has('include_specials'),
    ).toBe(false)

    const normal = await within(row).findByRole('button', { name: /S01E01/ })
    expect(within(row).queryByRole('button', { name: /S00E07/ })).not.toBeInTheDocument()

    await user.click(toggle)
    await waitFor(() => {
      const requests = calls(fetchMock, '/api/imports/search-library', 'GET')
      const last = requests[requests.length - 1]
      expect(
        new URL(String(last?.[0]), 'http://localhost').searchParams.get('include_specials'),
      ).toBe('1')
    })
    const special = await within(row).findByRole('button', { name: /S00E07/ })
    expect(normal.compareDocumentPosition(special) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  })

  // #362: the search box names its own minimum, and a miss says what to try.
  it('states the library-search minimum before typing and issues no one-character request', async () => {
    const fetchMock = donorsFetch({ files: [notIdentifiedFile] })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-4')
    await openIdentify(user, row)
    expect(within(row).getByText('Type at least 2 characters.')).toBeInTheDocument()

    const before = calls(fetchMock, '/api/imports/search-library', 'GET').length
    await user.type(within(row).getByPlaceholderText(/Search the arr library/), 'k')
    await new Promise((resolve) => setTimeout(resolve, 400))
    expect(calls(fetchMock, '/api/imports/search-library', 'GET')).toHaveLength(before)
  })

  it('explains a zero-result library search once the query reaches two characters', async () => {
    const fetchMock = donorsFetch({
      files: [notIdentifiedFile],
      librarySearch: { default: [], specials: [] },
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-4')
    await openIdentify(user, row)
    const input = within(row).getByPlaceholderText(/Search the arr library/)
    const miss = 'No library matches — check the title or refresh the Library.'

    expect(within(row).queryByText(miss)).not.toBeInTheDocument()
    await user.type(input, 'k')
    await new Promise((resolve) => setTimeout(resolve, 400))
    expect(within(row).queryByText(miss)).not.toBeInTheDocument()

    await user.type(input, 'r')
    await waitFor(() =>
      expect(calls(fetchMock, '/api/imports/search-library', 'GET').length).toBeGreaterThan(0),
    )
    expect(
      await within(row).findByText(miss, undefined, { timeout: 2000 }),
    ).toBeInTheDocument()
  })

  it('seeds the track selection from the tracks a manual match brings in', async () => {
    // The row starts not_identified with no tracks, then the manual match turns
    // it ready with two wanted tracks. The selection must follow the server's
    // wanted set, not stay stuck at the empty one the first render saw.
    const matchedCandidate = {
      ...readyCandidate,
      id: 4,
      state: 'ready',
      state_reason: '2 of 2 donor tracks are wanted.',
      library_title: 'Kraina Lodu',
      year: 2013,
      target_filename: 'Kraina Lodu (2013) [ArcA310].mkv',
      target_path: '/media/Movies/Kraina Lodu (2013) [ArcA310].mkv',
      parsed_title: 'Kraina Lodu',
      parsed_year: 2013,
      tracks: [
        { ...readyCandidate.tracks[0] },
        { ...readyCandidate.tracks[1], wanted: true, mux: false, reason: 'wanted_vault_only' },
      ],
    }
    const matchedFile = { ...notIdentifiedFile, candidate: matchedCandidate }
    const fetchMock = donorsFetch({
      files: [notIdentifiedFile],
      filesAfterMatch: [matchedFile],
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-4')
    await openIdentify(user, row)
    await user.click(within(row).getByRole('button', { name: /Identify with arr/ }))
    const result = await within(row).findByTestId('identify-result')
    await user.click(within(result).getByRole('button', { name: /Kraina Lodu \(2013\)/ }))
    await waitFor(() => expect(calls(fetchMock, '/api/queue/4/match', 'POST')).toHaveLength(1))

    const readyRow = await screen.findByTestId('donor-item-4')
    await openTracks(user, readyRow)
    const polish = within(readyRow).getByRole('checkbox', { name: /Select track 1 \(pl\)/ })
    const english = within(readyRow).getByRole('checkbox', { name: /Select track 2 \(en\)/ })
    await waitFor(() => expect(polish).toBeChecked())
    expect(english).toBeChecked()
    const approve = within(readyRow).getByRole('button', { name: 'Approve' })
    expect(approve).toBeEnabled()

    await user.click(approve)
    await waitFor(() => {
      const [call] = calls(fetchMock, '/api/queue/4/approve', 'POST')
      expect(call).toBeTruthy()
      expect(JSON.parse(String((call?.[1] as RequestInit | undefined)?.body))).toEqual({
        tracks: [
          { stream_index: 1, lang_iso2: 'pl', language_confirmed: false },
          { stream_index: 2, lang_iso2: 'en', language_confirmed: false },
        ],
      })
    })
  })

  it('shows a matched episode ready and approvable', async () => {
    const fetchMock = donorsFetch({ files: [episodeReadyFile] })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-5')
    expect(within(row).getByTestId('donor-state')).toHaveTextContent('Ready')
    expect(within(row).getByTestId('donor-state-reason')).toHaveTextContent(
      /1 of 3 donor tracks is wanted/,
    )
    expect(within(row).getByText('S01E02')).toBeInTheDocument()
    await openTracks(user, row)
    expect(within(row).getByTestId('donor-tracks')).toBeInTheDocument()
    expect(within(row).queryByRole('button', { name: /Identify with arr/ })).not.toBeInTheDocument()
    const approve = within(row).getByRole('button', { name: 'Approve' })
    expect(approve).toBeEnabled()

    await user.click(approve)
    await waitFor(() => {
      const [call] = calls(fetchMock, '/api/queue/5/approve', 'POST')
      expect(call).toBeTruthy()
      expect(JSON.parse(String((call?.[1] as RequestInit | undefined)?.body))).toEqual({
        tracks: [{ stream_index: 1, lang_iso2: 'pl', language_confirmed: false }],
      })
    })
  })

  it('shows the target-missing and donor-unreadable sentences without an Approve', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [targetMissingFile, donorUnreadableFile] }))
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const missing = await screen.findByTestId('donor-item-11')
    expect(within(missing).getByTestId('donor-state-reason')).toHaveTextContent(
      /The matched target file is missing/,
    )
    expect(within(missing).queryByRole('button', { name: 'Approve' })).not.toBeInTheDocument()

    const unreadable = screen.getByTestId('donor-item-12')
    expect(within(unreadable).getByTestId('donor-state-reason')).toHaveTextContent(
      /ffprobe could not read this donor file/,
    )
    expect(within(unreadable).queryByRole('button', { name: 'Approve' })).not.toBeInTheDocument()
  })

  it('shows terminal rows with no actions, the requeue undo on an extraction, and a failed row with its error and Dismiss', async () => {
    vi.stubGlobal(
      'fetch',
      donorsFetch({ files: [approvedFile, completedFile, failedFile, rejectedFile] }),
    )
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const approved = await screen.findByTestId('donor-item-13')
    expect(within(approved).getByTestId('donor-state')).toHaveTextContent('Starting')
    const requeueMenu = await openRowMenu(user, approved)
    expect(within(requeueMenu).getByRole('menuitem', { name: 'Return to review' })).toBeEnabled()
    await user.keyboard('{Escape}')

    const completed = await screen.findByTestId('donor-item-9')
    expect(within(completed).getByTestId('donor-state')).toHaveTextContent('Completed')
    expect(within(completed).queryByRole('button')).not.toBeInTheDocument()

    const failedGroup = await screen.findByTestId('donors-group-failed')
    const rejectedGroup = await screen.findByTestId('donors-group-rejected')
    expect(rejectedGroup).toContainElement(screen.getByTestId('donor-item-10'))
    // Rejected comes after Failed in document order.
    expect(
      failedGroup.compareDocumentPosition(rejectedGroup) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy()

    const rejected = screen.getByTestId('donor-item-10')
    expect(within(rejected).getByTestId('donor-state')).toHaveTextContent('Rejected')
    expect(within(rejected).getByTestId('donor-state-reason')).toHaveTextContent(
      'Rejected; restore it to review the donor again.',
    )
    expect(within(rejected).queryByRole('button', { name: 'Approve' })).not.toBeInTheDocument()
    const rejectMenu = await openRowMenu(user, rejected)
    expect(within(rejectMenu).getByRole('menuitem', { name: 'Restore to review' })).toBeEnabled()
    for (const name of ['Approve', 'Reject', 'Dismiss', 'Return to review']) {
      expect(within(rejectMenu).queryByRole('menuitem', { name })).not.toBeInTheDocument()
    }
    await user.keyboard('{Escape}')

    const failed = await screen.findByTestId('donor-item-14')
    expect(within(failed).getByTestId('donor-state')).toHaveTextContent('Failed')
    expect(failed).toHaveTextContent('no donor tracks were recorded for this approval')
    expect(within(failed).queryByRole('button', { name: 'Approve' })).not.toBeInTheDocument()
    const failMenu = await openRowMenu(user, failed)
    expect(within(failMenu).getByRole('menuitem', { name: 'Dismiss' })).toBeEnabled()
    expect(within(failMenu).queryByRole('menuitem', { name: 'Reject' })).not.toBeInTheDocument()
    expect(
      within(failMenu).queryByRole('menuitem', { name: 'Return to review' }),
    ).not.toBeInTheDocument()
  })

  it('restores a rejected donor to the approval queue', async () => {
    const fetchMock = donorsFetch({
      files: [readyFile, rejectedFile],
      filesAfterRequeue: [readyFile, restoredRejectedFile],
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const rejectedGroup = await screen.findByTestId('donors-group-rejected')
    const rejected = within(rejectedGroup).getByTestId('donor-item-10')
    expect(within(rejected).getByTestId('donor-state')).toHaveTextContent('Rejected')
    expect(screen.getByText('1 waiting · 0 processing · 1 rejected')).toBeInTheDocument()

    const menu = await openRowMenu(user, rejected)
    expect(within(menu).queryByRole('menuitem', { name: 'Reject' })).not.toBeInTheDocument()
    expect(within(menu).queryByRole('menuitem', { name: 'Dismiss' })).not.toBeInTheDocument()
    await user.click(within(menu).getByRole('menuitem', { name: 'Restore to review' }))

    await waitFor(() => expect(calls(fetchMock, '/api/queue/10/requeue', 'POST')).toHaveLength(1))
    const waiting = await screen.findByTestId('donors-group-waiting')
    await waitFor(() => expect(within(waiting).getByTestId('donor-item-10')).toBeInTheDocument())
    expect(screen.queryByTestId('donors-group-rejected')).not.toBeInTheDocument()
    expect(screen.getByText('2 waiting · 0 processing')).toBeInTheDocument()
  })

  it('says a file with no candidate is not picked up yet and offers no actions', async () => {
    vi.stubGlobal('fetch', donorsFetch())
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId(`donor-item-${shrekFile.path}`)
    expect(within(row).getByText('not picked up yet')).toBeInTheDocument()
    expect(within(row).queryByRole('button')).not.toBeInTheDocument()
  })

  it('renders scan and policy alerts above a list that still renders', async () => {
    vi.stubGlobal(
      'fetch',
      donorsFetch({
        scanError: 'Watch folder /watch is not readable.',
        policyError: 'languages.policy could not be read; the selection uses the default languages.',
      }),
    )
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    expect(await screen.findByTestId('donors-scan-error')).toHaveTextContent(
      /Watch folder \/watch is not readable/,
    )
    expect(screen.getByTestId('donors-policy-error')).toHaveTextContent(
      /languages.policy could not be read/,
    )
    expect(screen.getByTestId('donor-item-7')).toBeInTheDocument()
  })

  it('carries no gate, eligibility, missing-tag, force or filename-marker surface', async () => {
    vi.stubGlobal('fetch', donorsFetch())
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    await screen.findByTestId('donor-item-7')
    expect(screen.queryByText(/Processing Gate/i)).not.toBeInTheDocument()
    expect(screen.queryByText(/eligibility/i)).not.toBeInTheDocument()
    expect(screen.queryByText(/Missing filename tags/i)).not.toBeInTheDocument()
    expect(screen.queryByText(/Start without waiting for tags/i)).not.toBeInTheDocument()
    expect(screen.queryByText(/force/i)).not.toBeInTheDocument()
    expect(document.body.textContent).not.toMatch(
      /PL\.DUB|LEKTOR\.PL|DUB\.PL|matched_no_donor|sibling donor/i,
    )
  })

  it('keeps the Off/On switch and the empty states', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [] }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const empty = await screen.findByTestId('donors-empty')
    expect(within(empty).getByText('Nothing waiting')).toBeInTheDocument()
    expect(within(empty).getByRole('link', { name: /Storage paths/ })).toHaveAttribute(
      'href',
      '/settings?section=storage.paths',
    )

    const off = screen.getByRole('button', { name: 'Off' })
    await waitFor(() => expect(off).toBeEnabled())
    expect(off).toHaveAttribute('aria-pressed', 'true')
    await user.click(screen.getByRole('button', { name: 'On' }))
    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'On' })).toHaveAttribute('aria-pressed', 'true'),
    )
    expect(await screen.findByTestId('process-mode-notice')).toHaveTextContent(
      /vault upgrades are always manual/i,
    )
  })

  it('invalidates the watch-file query after approve, reject and match, and has no queue key', async () => {
    const fetchMock = donorsFetch({ files: [readyFile] })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    const before = calls(fetchMock, '/api/watch/files', 'GET').length

    await user.click(within(row).getByRole('button', { name: 'Approve' }))
    await waitFor(() => expect(calls(fetchMock, '/api/watch/files', 'GET').length).toBeGreaterThan(before))

    await chooseRowAction(user, row, 'Reject')
    await user.click(await screen.findByRole('button', { name: 'Reject donor' }))
    await waitFor(() =>
      expect(calls(fetchMock, '/api/watch/files', 'GET').length).toBeGreaterThan(before + 1),
    )

    expect(Object.keys(queryKeys)).not.toContain('queue')
    expect(Object.values(queryKeys)).not.toContainEqual(['queue'])
  })
})

describe('donor queue separates processing from waiting (#335)', () => {
  it('renders Processing above Waiting, counts both, and shows the stage and elapsed time', async () => {
    // The elapsed clock is the polled timestamp, so pin it relative to now.
    const live = {
      ...extractingStageFile,
      candidate: {
        ...extractingStageFile.candidate,
        started_at: new Date(Date.now() - 125_000).toISOString(),
      },
    }
    vi.stubGlobal('fetch', donorsFetch({ files: [readyFile, live] }))
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const processing = await screen.findByTestId('donors-group-processing')
    const waiting = screen.getByTestId('donors-group-waiting')
    expect(processing).toContainElement(screen.getByTestId('donor-item-15'))
    expect(waiting).toContainElement(screen.getByTestId('donor-item-7'))
    expect(screen.queryByTestId('donors-group-failed')).not.toBeInTheDocument()
    expect(screen.queryByTestId('donors-group-rejected')).not.toBeInTheDocument()
    // Processing comes first in document order.
    expect(
      processing.compareDocumentPosition(waiting) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy()
    expect(screen.getByText('1 waiting · 1 processing')).toHaveAttribute('data-tone', 'accent')

    const row = screen.getByTestId('donor-item-15')
    expect(within(row).getByTestId('donor-state')).toHaveTextContent('Verifying')
    expect(within(row).getByTestId('donor-elapsed')).toHaveTextContent(/^2:0\d$/)
  })

  it('shows an unrecorded stage as Starting and a completed grace row as Moving to History', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [approvedFile, completedFile] }))
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const approved = await screen.findByTestId('donor-item-13')
    expect(within(approved).getByTestId('donor-state')).toHaveTextContent('Starting')
    expect(within(approved).queryByTestId('donor-elapsed')).toBeNull()

    const completed = screen.getByTestId('donor-item-9')
    expect(within(completed).getByTestId('donor-state')).toHaveTextContent('Completed')
    expect(within(completed).getByTestId('donor-moving')).toHaveTextContent('Moving to History…')

    expect(screen.getByText('0 waiting · 2 processing')).toBeInTheDocument()
  })

  it('keeps a failed row visible with its reason and Dismiss in its own group', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [readyFile, failedFile] }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const failedGroup = await screen.findByTestId('donors-group-failed')
    const failed = within(failedGroup).getByTestId('donor-item-14')
    expect(failed).toHaveTextContent('no donor tracks were recorded for this approval')
    const menu = await openRowMenu(user, failed)
    expect(within(menu).getByRole('menuitem', { name: 'Dismiss' })).toBeEnabled()
    expect(screen.getByText('1 waiting · 0 processing · 1 failed')).toBeInTheDocument()
  })
})

describe('donor queue shows only waiting work (#196)', () => {
  it('renders one row for the waiting item and counts it as 1 waiting', async () => {
    // The server now omits completed rows (Phase 2), so the payload is the
    // pending file alone; the completed fixture is the work the page must not
    // resurrect from the listing.
    vi.stubGlobal('fetch', donorsFetch({ files: [readyFile] }))
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    expect(within(row).getByText('Minions and Monsters (2026)')).toBeInTheDocument()
    expect(screen.getByText('1 waiting · 0 processing')).toBeInTheDocument()
    expect(screen.queryByTestId('donor-item-9')).not.toBeInTheDocument()
    expect(screen.queryByText(/Completed 2020/)).not.toBeInTheDocument()
  })

  it('shows a failed row with its error and dismisses it through the server', async () => {
    const fetchMock = donorsFetch({ files: [failedFile] })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-14')
    expect(row).toHaveTextContent('no donor tracks were recorded for this approval')
    const before = calls(fetchMock, '/api/watch/files', 'GET').length

    await chooseRowAction(user, row, 'Dismiss')

    await waitFor(() => expect(calls(fetchMock, '/api/queue/14/dismiss', 'POST')).toHaveLength(1))
    await waitFor(() =>
      expect(calls(fetchMock, '/api/watch/files', 'GET').length).toBeGreaterThan(before),
    )
    // The refetched listing omits the acknowledged row.
    await waitFor(() => expect(screen.queryByTestId('donor-item-14')).not.toBeInTheDocument())
  })

  it('says Nothing waiting when the queue is empty and keeps the set-watch-dir variant', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [] }))
    const configured = renderWithProviders(<DonorsPage />, { route: '/donors' })

    const empty = await screen.findByTestId('donors-empty')
    expect(within(empty).getByText('Nothing waiting')).toBeInTheDocument()
    expect(within(empty).queryByText(/watch_dir/)).not.toBeInTheDocument()
    configured.unmount()

    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input)
        if (url.endsWith('/api/watch/files')) {
          return jsonResponse({
            watch_dir: '',
            configured: false,
            scan_error: '',
            policy_error: '',
            items: [],
          })
        }
        if (url.includes('/api/settings')) return jsonResponse(settingsBody('manual'), 200)
        return jsonResponse({ error: 'unexpected' }, 404)
      }),
    )
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const unconfigured = await screen.findByTestId('donors-empty')
    expect(within(unconfigured).getByText(/Set storage\.paths\.watch_dir first/)).toBeInTheDocument()
    expect(within(unconfigured).queryByText('Nothing waiting')).not.toBeInTheDocument()
  })
})

describe('donor identify evidence', () => {
  it('an arr-id identify result is selectable', async () => {
    const fetchMock = donorsFetch({ files: [notIdentifiedFile], identify: { body: arrIdIdentify } })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-4')
    await openIdentify(user, row)
    await user.click(within(row).getByRole('button', { name: /Identify with arr/ }))
    const result = await within(row).findByTestId('identify-result')
    // The parse and the mirror disagree on the title; the evidence says why the
    // row is offered, and the click must not be suppressed.
    const candidate = within(result).getByRole('button', { name: /Minions & Monsters \(2026\)/ })
    expect(candidate).toHaveTextContent(/arr id/)

    await user.click(candidate)
    await waitFor(() => {
      const [call] = calls(fetchMock, '/api/queue/4/match', 'POST')
      expect(call).toBeTruthy()
      expect(JSON.parse(String((call?.[1] as RequestInit | undefined)?.body))).toEqual({
        library_cache_id: 42,
      })
    })
  })

  it('the identify sentence names the ids arr returned', async () => {
    vi.stubGlobal(
      'fetch',
      donorsFetch({ files: [notIdentifiedFile], identify: { body: arrIdIdentify } }),
    )
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-4')
    await openIdentify(user, row)
    await user.click(within(row).getByRole('button', { name: /Identify with arr/ }))
    const result = await within(row).findByTestId('identify-result')
    expect(result).toHaveTextContent(/tmdb 1315772/)
    expect(result).toHaveTextContent(/tvdb 4242/)
    expect(result).toHaveTextContent(/imdb tt1234567/)
  })

  it('each candidate states its evidence', async () => {
    vi.stubGlobal(
      'fetch',
      donorsFetch({ files: [notIdentifiedFile], identify: { body: evidenceIdentify } }),
    )
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-4')
    await openIdentify(user, row)
    await user.click(within(row).getByRole('button', { name: /Identify with arr/ }))
    const result = await within(row).findByTestId('identify-result')
    const evidence = within(result).getAllByTestId('candidate-evidence')
    expect(evidence.map((node) => node.textContent)).toEqual([
      '100% · movie · arr id',
      '80% · movie · arr title',
      '40% · movie · library search',
      '20% · movie · cast_guess',
    ])
  })

  it('ids but no candidates', async () => {
    vi.stubGlobal(
      'fetch',
      donorsFetch({ files: [notIdentifiedFile], identify: { body: idOnlyIdentify } }),
    )
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-4')
    await openIdentify(user, row)
    await user.click(within(row).getByRole('button', { name: /Identify with arr/ }))
    const result = await within(row).findByTestId('identify-result')

    expect(within(result).getByTestId('identify-id-not-in-library')).toHaveTextContent(
      /not in the synced library/,
    )
    expect(result).toHaveTextContent(/tmdb 1315772/)
    expect(result).toHaveTextContent(/Refresh the Library/)
    expect(result).not.toHaveTextContent(/could not parse/)
  })

  it('an id-only verdict is not an unparsable release', async () => {
    vi.stubGlobal(
      'fetch',
      donorsFetch({ files: [notIdentifiedFile], identify: { body: idOnlyVerdictIdentify } }),
    )
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-4')
    await openIdentify(user, row)
    await user.click(within(row).getByRole('button', { name: /Identify with arr/ }))
    const result = await within(row).findByTestId('identify-result')

    // arr named no title but resolved an id: that is evidence, not a failure.
    expect(within(result).queryByTestId('identify-unparsable')).not.toBeInTheDocument()
    expect(result).not.toHaveTextContent(/could not parse/)
    expect(within(result).getByTestId('identify-id-only')).toHaveTextContent(/tmdb 1315772/)
    expect(within(result).getByRole('button', { name: /Minions & Monsters \(2026\)/ })).toBeEnabled()
  })

  it('an unusable id does not claim the library is missing the row', async () => {
    vi.stubGlobal(
      'fetch',
      donorsFetch({ files: [notIdentifiedFile], identify: { body: unusableIdIdentify } }),
    )
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-4')
    await openIdentify(user, row)
    await user.click(within(row).getByRole('button', { name: /Identify with arr/ }))
    const result = await within(row).findByTestId('identify-result')

    expect(within(result).getByTestId('identify-id-unusable')).toHaveTextContent(/tvdb 4242/)
    expect(within(result).queryByTestId('identify-id-not-in-library')).not.toBeInTheDocument()
    expect(result).not.toHaveTextContent(/not in the synced library/)
    expect(result).not.toHaveTextContent(/Refresh the Library/)
  })

  it('keeps not_identified, not_in_library, ambiguous-kind and pick-error behaviour', async () => {
    const user = userEvent.setup()

    const ambiguousFetch = donorsFetch({
      files: [notInLibraryFile],
      identify: { body: ambiguousIdentify, status: 409 },
    })
    vi.stubGlobal('fetch', ambiguousFetch)
    const ambiguousRender = renderWithProviders(<DonorsPage />, { route: '/donors' })
    const libraryRow = await screen.findByTestId('donor-item-3')
    expect(within(libraryRow).getByTestId('donor-state-reason')).toHaveTextContent(
      /Add it in Radarr\/Sonarr and refresh the library/,
    )
    await openIdentify(user, libraryRow)
    await user.click(within(libraryRow).getByRole('button', { name: /Identify with arr/ }))
    const panel = await within(libraryRow).findByTestId('identify-ambiguous')
    expect(panel).toHaveTextContent(/choose one/)
    expect(within(panel).getByRole('button', { name: 'Radarr' })).toBeEnabled()
    expect(within(panel).getByRole('button', { name: 'Sonarr' })).toBeEnabled()
    expect(within(libraryRow).queryByTestId('identify-result')).not.toBeInTheDocument()
    ambiguousRender.unmount()

    const pickFetch = donorsFetch({
      files: [notIdentifiedFile],
      matchStatus: 500,
    })
    vi.stubGlobal('fetch', pickFetch)
    const pickRender = renderWithProviders(<DonorsPage />, { route: '/donors' })
    const pickRow = await screen.findByTestId('donor-item-4')
    expect(within(pickRow).getByTestId('donor-state-reason')).toHaveTextContent(
      /identify it or match it manually/,
    )
    await openIdentify(user, pickRow)
    await user.click(within(pickRow).getByRole('button', { name: /Identify with arr/ }))
    const pickResult = await within(pickRow).findByTestId('identify-result')
    await user.click(within(pickResult).getByRole('button', { name: /Kraina Lodu \(2013\)/ }))
    expect(await within(pickRow).findByText(/Could not match: the pick was refused/)).toBeInTheDocument()
    expect(calls(pickFetch, '/api/queue/4/match', 'POST')).toHaveLength(1)
    pickRender.unmount()

    const unparsableFetch = donorsFetch({
      files: [notIdentifiedFile],
      identify: { body: unparsableIdentify },
    })
    vi.stubGlobal('fetch', unparsableFetch)
    const unparsableRender = renderWithProviders(<DonorsPage />, { route: '/donors' })
    const unparsableRow = await screen.findByTestId('donor-item-4')
    await openIdentify(user, unparsableRow)
    await user.click(within(unparsableRow).getByRole('button', { name: /Identify with arr/ }))
    expect(await within(unparsableRow).findByTestId('identify-unparsable')).toHaveTextContent(
      /arr could not parse this release name/,
    )
    unparsableRender.unmount()
  })
})

describe('donor match evidence and multi-episode', () => {
  it('shows the persisted match evidence', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [readyFile] }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    await openTracks(user, row)
    expect(within(row).getByTestId('donor-match-source')).toHaveTextContent(
      'Matched automatically by TMDB id.',
    )
  })

  it('shows matched by hand for a manual pick', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [manualMatchFile] }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-31')
    await openTracks(user, row)
    expect(within(row).getByTestId('donor-match-source')).toHaveTextContent('Matched by hand.')
  })

  it('shows — for a legacy exact match', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [legacyExactFile] }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-32')
    await openTracks(user, row)
    expect(within(row).getByTestId('donor-match-source')).toHaveTextContent('Match evidence: —')
  })

  it('names the arr title lookup as the match source', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [lookupMatchFile] }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-35')
    await openTracks(user, row)
    expect(within(row).getByTestId('donor-match-source')).toHaveTextContent(
      'Matched automatically by arr title lookup.',
    )
  })

  it('shows the claimed numbers in the multi reason and offers the match path and Reject', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [multiEpisodeFile] }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-34')
    expect(within(row).getByTestId('donor-state')).toHaveTextContent('Multi-episode')
    expect(within(row).getByTestId('donor-state-reason')).toHaveTextContent(
      'This donor names S01E01E02; it cannot be muxed into one target. Reject it to clear it.',
    )
    expect(within(row).getByText('S01E01E02')).toBeInTheDocument()
    expect(within(row).getByTestId('donor-multi-episode-hint')).toHaveTextContent(
      'Multi-episode files are never auto-matched.',
    )
    expect(within(row).queryByRole('button', { name: 'Approve' })).not.toBeInTheDocument()
    const menu = await openRowMenu(user, row)
    // Every pending row offers the match path, a parked one included: the
    // numbers are the reason it is parked, not a reason it cannot be corrected.
    expect(within(menu).getAllByRole('menuitem').map((item) => item.textContent)).toEqual([
      'Identify / search library',
      'Reject',
    ])
    expect(within(menu).getByRole('menuitem', { name: 'Reject' })).toBeEnabled()
  })

  it('does not park a pending row whose multi flag has no numbers', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [legacyMultiFlagFile] }))
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-37')
    // The state comes from the server projection; the flag alone never parks.
    expect(within(row).getByTestId('donor-state')).toHaveTextContent('Needs a match')
    expect(within(row).getByTestId('donor-state')).not.toHaveTextContent('Multi-episode')
    expect(within(row).getByTestId('donor-state-reason')).toHaveTextContent(
      /The filename could not be read as a title/,
    )
    expect(within(row).getByTestId('donor-state-reason')).not.toHaveTextContent('Reject it to clear it')
    // No numbers, no multi claim: the hint is not advertised either.
    expect(within(row).queryByTestId('donor-multi-episode-hint')).not.toBeInTheDocument()
  })

  it('separates seasons for a multi-season donor', async () => {
    const multiSeasonFile = {
      ...multiEpisodeFile,
      candidate: {
        ...multiEpisodeFile.candidate,
        id: 35,
        parsed_season_numbers: [1, 2],
        parsed_episode_numbers: [1, 2],
        state_reason:
          'This donor names S01 S02 E01E02; it cannot be muxed into one target. Reject it to clear it.',
      },
    }
    vi.stubGlobal('fetch', donorsFetch({ files: [multiSeasonFile] }))
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-35')
    expect(within(row).getByText('S01 S02 E01E02')).toBeInTheDocument()
    expect(within(row).queryByText('S01S02E01E02')).not.toBeInTheDocument()
    expect(within(row).getByTestId('donor-state-reason')).toHaveTextContent(
      'This donor names S01 S02 E01E02;',
    )
  })

  it('automatic notice names the 3× yes rule', async () => {
    vi.stubGlobal(
      'fetch',
      donorsFetch({ files: [readyFile], settings: settingsBody('automatic') }),
    )
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const notice = await screen.findByTestId('process-mode-notice')
    expect(notice).toHaveTextContent(
      'Automatic approves a donor only when the match is exact, exactly one track is wanted, the target file exists, and both the target and the vault lack the language. Everything else waits for you; vault upgrades are always manual.',
    )
    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'On' })).toHaveAttribute('aria-pressed', 'true'),
    )
  })

  it('badges an auto-accepted extraction', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [autoAcceptedFile] }))
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-33')
    expect(within(row).getByTestId('donor-auto-accepted')).toHaveTextContent(
      'Approved automatically',
    )
  })

  it('offers requeue as the undo for an automatic approval', async () => {
    const pendingFile = {
      ...autoAcceptedFile,
      candidate: {
        ...readyCandidate,
        id: 33,
        status: 'pending_approval',
        auto_accepted: false,
        state: 'ready',
        state_reason: '1 of 3 donor tracks is wanted.',
      },
    }
    const fetchMock = donorsFetch({
      files: [autoAcceptedFile],
      filesAfterRequeue: [pendingFile],
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-33')
    expect(within(row).getByTestId('donor-auto-accepted')).toHaveTextContent(
      'Approved automatically',
    )
    const before = calls(fetchMock, '/api/watch/files', 'GET').length

    await chooseRowAction(user, row, 'Return to review')

    await waitFor(() =>
      expect(calls(fetchMock, '/api/queue/33/requeue', 'POST')).toHaveLength(1),
    )
    await waitFor(() =>
      expect(calls(fetchMock, '/api/watch/files', 'GET').length).toBeGreaterThan(before),
    )
    // The row leaves Processing for Waiting, so it re-mounts; re-find it.
    await waitFor(() =>
      expect(within(screen.getByTestId('donor-item-33')).queryByTestId('donor-auto-accepted'))
        .not.toBeInTheDocument(),
    )
    const back = screen.getByTestId('donor-item-33')
    expect(within(back).getByTestId('donor-state')).toHaveTextContent('Ready')
    expect(within(back).queryByRole('button', { name: 'Return to review' })).not.toBeInTheDocument()
  })
})

describe('vault audio upgrade', () => {
  it('upgrade preview shows old and new audio', async () => {
    vi.stubGlobal(
      'fetch',
      donorsFetch({ files: [readyFile], upgrade: { body: upgradePreview } }),
    )
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    await openTracks(user, row)
    await user.click(
      within(within(row).getByTestId('donor-track-1')).getByRole('button', {
        name: /Replace vault audio/,
      }),
    )

    const panel = await within(row).findByTestId('upgrade-preview')
    expect(panel).toHaveAttribute('role', 'status')
    expect(
      within(panel).getByRole('heading', { name: /Replace vault audio for track 1/ }),
    ).toHaveFocus()
    expect(within(panel).getByTestId('upgrade-old')).toHaveTextContent('ac3')
    expect(within(panel).getByTestId('upgrade-old')).toHaveTextContent('5.1')
    expect(within(panel).getByTestId('upgrade-old')).toHaveTextContent('640 kbps')
    expect(within(panel).getByTestId('upgrade-old')).toHaveTextContent('100.0 MiB')
    expect(within(panel).getByTestId('upgrade-new')).toHaveTextContent('eac3')
    expect(within(panel).getByTestId('upgrade-new')).toHaveTextContent('768 kbps')
    expect(within(panel).getByTestId('upgrade-mux')).toHaveTextContent(
      /target still lacks this language/i,
    )
    expect(within(panel).getByTestId('upgrade-targets')).toHaveTextContent(
      '/media/Movies/Minions and Monsters (2026) [ArcA310].mkv',
    )
  })

  it('upgrade confirm posts the preview hash and refetches', async () => {
    const fetchMock = donorsFetch({
      files: [readyFile],
      upgrade: { body: upgradePreview },
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    const before = calls(fetchMock, '/api/watch/files', 'GET').length
    await openTracks(user, row)
    await user.click(
      within(within(row).getByTestId('donor-track-1')).getByRole('button', {
        name: /Replace vault audio/,
      }),
    )
    await within(row).findByTestId('upgrade-preview')
    await user.click(within(row).getByRole('button', { name: /Confirm replacement/ }))

    await waitFor(() => {
      const [call] = calls(fetchMock, '/api/queue/7/upgrade', 'POST')
      expect(call).toBeTruthy()
      expect(JSON.parse(String((call?.[1] as RequestInit | undefined)?.body))).toEqual({
        stream_index: 1,
        language: 'pl',
        preview_hash: 'preview-hash-1',
      })
    })
    await waitFor(() =>
      expect(calls(fetchMock, '/api/watch/files', 'GET').length).toBeGreaterThan(before),
    )
  })

  it('upgrade conflict shows the server sentence', async () => {
    const fetchMock = donorsFetch({
      files: [readyFile],
      upgrade: { body: upgradePreview },
      upgradeApply: {
        status: 409,
        body: { error: 'the upgrade preview is stale; refresh it' },
      },
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    await openTracks(user, row)
    await user.click(
      within(within(row).getByTestId('donor-track-1')).getByRole('button', {
        name: /Replace vault audio/,
      }),
    )
    await within(row).findByTestId('upgrade-preview')
    const previews = calls(fetchMock, '/api/queue/7/upgrade', 'GET').length
    await user.click(within(row).getByRole('button', { name: /Confirm replacement/ }))

    expect(await within(row).findByTestId('upgrade-error')).toHaveTextContent(
      'the upgrade preview is stale; refresh it',
    )
    expect(within(row).getByTestId('upgrade-error')).toHaveAttribute('role', 'alert')
    await waitFor(() =>
      expect(calls(fetchMock, '/api/queue/7/upgrade', 'GET').length).toBeGreaterThan(previews),
    )
  })

  it('ignores a preview that resolves after another track was opened', async () => {
    const fetchMock = donorsFetch({
      files: [readyFile],
      upgradeByStream: { 1: upgradePreview, 2: upgradePreviewTrack2 },
      upgradeDelayMs: { 1: 200 },
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    await openTracks(user, row)
    await user.click(
      within(within(row).getByTestId('donor-track-1')).getByRole('button', {
        name: /Replace vault audio/,
      }),
    )
    await user.click(
      within(within(row).getByTestId('donor-track-2')).getByRole('button', {
        name: /Replace vault audio/,
      }),
    )

    const panel = await within(row).findByTestId('upgrade-preview')
    await waitFor(() =>
      expect(within(panel).getByTestId('upgrade-new')).toHaveTextContent('192 kbps'),
    )
    // The slower track-1 answer arrives after the panel moved to track 2; it
    // must not overwrite the panel or the hash the confirm posts.
    await new Promise((resolve) => setTimeout(resolve, 260))
    expect(within(panel).getByTestId('upgrade-new')).not.toHaveTextContent('768 kbps')
    expect(
      within(panel).getByRole('heading', { name: /Replace vault audio for track 2/ }),
    ).toBeInTheDocument()

    await user.click(within(panel).getByRole('button', { name: /Confirm replacement/ }))
    await waitFor(() => {
      const [call] = calls(fetchMock, '/api/queue/7/upgrade', 'POST')
      expect(call).toBeTruthy()
      expect(JSON.parse(String((call?.[1] as RequestInit | undefined)?.body))).toEqual({
        stream_index: 2,
        language: 'en',
        preview_hash: 'preview-hash-2',
      })
    })
  })

  it('closes the panel when the conflict refetch fails', async () => {
    const fetchMock = donorsFetch({
      files: [readyFile],
      upgrade: { body: upgradePreview },
      upgradeRefetch: { status: 500, body: { error: 'could not preview the upgrade' } },
      upgradeApply: {
        status: 409,
        body: { error: 'the upgrade preview is stale; refresh it' },
      },
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    await openTracks(user, row)
    await user.click(
      within(within(row).getByTestId('donor-track-1')).getByRole('button', {
        name: /Replace vault audio/,
      }),
    )
    const panel = await within(row).findByTestId('upgrade-preview')
    await user.click(within(panel).getByRole('button', { name: /Confirm replacement/ }))

    await waitFor(() =>
      expect(calls(fetchMock, '/api/queue/7/upgrade', 'GET')).toHaveLength(2),
    )
    // No fresh preview means nothing safe to confirm: the panel closes instead
    // of leaving an enabled Confirm on the stale hash.
    await waitFor(() =>
      expect(screen.queryByTestId('upgrade-preview')).not.toBeInTheDocument(),
    )
    expect(screen.queryByRole('button', { name: /Confirm replacement/ })).not.toBeInTheDocument()
  })
})

describe('whole-set upgrade preview (#262)', () => {
  async function openSetUpgrade(preview: unknown) {
    const fetchMock = donorsFetch({ files: [readyFile], upgrade: { body: preview } })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    await openTracks(user, row)
    await user.click(
      within(within(row).getByTestId('donor-track-1')).getByRole('button', {
        name: /Replace vault audio/,
      }),
    )
    const panel = await within(row).findByTestId('upgrade-preview')
    return { fetchMock, user, row, panel }
  }

  it('lists every set member and the proposed donor track for each', async () => {
    const { panel } = await openSetUpgrade(completeSetPreview)

    expect(within(panel).getByTestId('upgrade-set-summary')).toHaveTextContent('2 members')
    const table = within(panel).getByRole('table', { name: 'Vault set replacement' })
    const polish = within(table).getByTestId('upgrade-member-41')
    expect(within(polish).getByText('pl/standard')).toBeInTheDocument()
    expect(within(polish).getByText(/ac3 · 5.1 · 640 kbps/)).toBeInTheDocument()
    expect(within(polish).getByText(/eac3 · 5.1 · 768 kbps/)).toBeInTheDocument()
    expect(within(polish).getByText('Replace')).toBeInTheDocument()

    const english = within(table).getByTestId('upgrade-member-42')
    expect(within(english).getByText('en/standard')).toBeInTheDocument()
    expect(within(english).getByText(/192 kbps/)).toBeInTheDocument()

    // A complete donor has nothing to retire, so no partial-donor choices and
    // no retire badge: it only ever qualifies a member this donor cannot replace.
    expect(within(panel).queryByTestId('upgrade-missing')).toBeNull()
    expect(within(panel).queryByText(/Retire to Trash/)).toBeNull()
    expect(within(panel).queryByRole('button', { name: /Keep the current set/ })).toBeNull()
  })

  it('never sends retire_missing for a complete donor', async () => {
    const { fetchMock, user, row } = await openSetUpgrade(completeSetPreview)

    await user.click(within(row).getByRole('button', { name: /Confirm replacement/ }))

    await waitFor(() => {
      const [call] = calls(fetchMock, '/api/queue/7/upgrade', 'POST')
      expect(call).toBeTruthy()
      expect(JSON.parse(String((call?.[1] as RequestInit | undefined)?.body))).toEqual({
        stream_index: 1,
        language: 'pl',
        preview_hash: 'preview-hash-1',
      })
    })
  })

  it('names the missing member and offers exactly two choices for a partial donor', async () => {
    const { fetchMock, user, row, panel } = await openSetUpgrade(partialSetPreview)

    const missing = within(panel).getByTestId('upgrade-missing')
    expect(within(missing).getByText(/does not supply en\/standard/)).toBeInTheDocument()
    expect(within(missing).getByText(/partial donor/)).toBeInTheDocument()
    expect(within(panel).getByTestId('upgrade-member-42')).toHaveTextContent(
      'Retire to Trash — only if you replace',
    )

    const keep = within(panel).getByRole('button', { name: 'Keep the current set' })
    expect(
      within(panel).getByRole('button', {
        name: 'Replace the whole set and retire the missing member',
      }),
    ).toBeInTheDocument()
    // No third, mixed-set option and no plain confirm on a partial donor.
    expect(within(panel).queryByRole('button', { name: /Confirm replacement/ })).toBeNull()
    expect(
      within(panel).queryByRole('button', { name: /new set|keep the supplied/i }),
    ).toBeNull()

    await user.click(keep)
    await waitFor(() =>
      expect(screen.queryByTestId('upgrade-preview')).not.toBeInTheDocument(),
    )
    expect(calls(fetchMock, '/api/queue/7/upgrade', 'POST')).toHaveLength(0)
    expect(within(row).queryByTestId('upgrade-preview')).toBeNull()
  })

  it('sends retire_missing when the operator chooses to replace a partial set', async () => {
    const { fetchMock, user, row } = await openSetUpgrade(partialSetPreview)

    await user.click(
      within(row).getByRole('button', {
        name: 'Replace the whole set and retire the missing member',
      }),
    )

    await waitFor(() => {
      const [call] = calls(fetchMock, '/api/queue/7/upgrade', 'POST')
      expect(call).toBeTruthy()
      expect(JSON.parse(String((call?.[1] as RequestInit | undefined)?.body))).toEqual({
        stream_index: 1,
        language: 'pl',
        preview_hash: 'preview-hash-1',
        retire_missing: true,
      })
    })
  })
})

describe('process mode switch', () => {
  it('reads Off when the legacy payload omits process_mode', async () => {
    vi.stubGlobal('fetch', donorsFetch({ settings: settingsBody() }))
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const off = await screen.findByRole('button', { name: 'Off' })
    await waitFor(() => expect(off).toBeEnabled())
    expect(off).toHaveAttribute('aria-pressed', 'true')
    expect(screen.getByRole('button', { name: 'On' })).toHaveAttribute('aria-pressed', 'false')
  })

  it('saves the complete watch.options section when On is chosen', async () => {
    const fetched: unknown[] = []
    const fetchMock = donorsFetch({
      onPut: (body) => fetched.push(body),
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    await screen.findByTestId('donor-item-7')
    await waitFor(() => expect(screen.getByRole('button', { name: 'Off' })).toBeEnabled())
    await user.click(screen.getByRole('button', { name: 'On' }))

    await waitFor(() => expect(calls(fetchMock, '/api/settings', 'PUT')).toHaveLength(1))
    expect(fetched[0]).toEqual({
      settings: {
        'watch.options': {
          scan_interval_sec: 10,
          stability_check_interval_sec: 5,
          process_mode: 'automatic',
        },
      },
    })
    // The mock echoes the response envelope, so the control reads On.
    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'On' })).toHaveAttribute(
        'aria-pressed',
        'true',
      ),
    )
  })

  it('reverts the visible selection when the save fails', async () => {
    vi.stubGlobal('fetch', donorsFetch({ putStatus: 500 }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    await screen.findByTestId('donor-item-7')
    await waitFor(() => expect(screen.getByRole('button', { name: 'Off' })).toBeEnabled())
    await user.click(screen.getByRole('button', { name: 'On' }))

    expect(await screen.findByTestId('process-mode-save-error')).toHaveTextContent(
      /Could not save the process mode/,
    )
    expect(screen.getByRole('button', { name: 'Off' })).toHaveAttribute('aria-pressed', 'true')
    expect(screen.getByRole('button', { name: 'On' })).toHaveAttribute('aria-pressed', 'false')
  })

  it('disables the switch on a settings load failure without blocking the file list', async () => {
    vi.stubGlobal('fetch', donorsFetch({ settingsStatus: 500 }))
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    expect(await screen.findByTestId('process-mode-error')).toHaveTextContent(
      /Could not load the process mode/,
    )
    expect(screen.getByRole('button', { name: 'Off' })).toBeDisabled()
    expect(screen.getByTestId('donor-item-7')).toBeInTheDocument()
  })
})

describe('donor track language assignment (#197)', () => {
  it('opens the vocabulary for an untagged track and keeps Approve shut until one is picked', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [untaggedFile] }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-21')
    expect(within(row).getByText('Choose a language')).toBeInTheDocument()
    const input = within(row).getByLabelText('Language for track 1')
    expect(input).toHaveValue('')

    await user.click(input)
    const list = await screen.findByRole('listbox', { name: 'Language for track 1' })
    // The list is the full vocabulary, not the row's own target/vault languages.
    expect(within(list).getByRole('option', { name: 'Polish (pol)' })).toBeInTheDocument()
    expect(within(list).getByRole('option', { name: 'English (eng)' })).toBeInTheDocument()
    // The popup is portalled out of the card/table, so no overflow can clip it.
    expect(list.parentElement).toBe(document.body)
    expect(within(row).getByTestId('donor-approve-blocked')).toHaveTextContent(
      /Choose a language for track 1 before approval/,
    )
    expect(row.querySelector('datalist')).toBeNull()
    expect(within(row).getByRole('button', { name: 'Approve' })).toBeDisabled()
  })

  it('refetches with ?assign=<queue>:<stream>:<lang> and approves the named language as confirmed', async () => {
    const fetchMock = donorsFetch({ files: [untaggedFile], assignedFiles: [assignedFile] })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-21')
    await user.click(within(row).getByLabelText('Language for track 1'))
    await user.click(await screen.findByRole('option', { name: 'Polish (pol)' }))

    await waitFor(() =>
      expect(calls(fetchMock, '/api/watch/files?assign=21:1:pl', 'GET')).toHaveLength(1),
    )
    // The server's recomputed answer is the one that makes the track wanted.
    await openTracks(user, row)
    await waitFor(() =>
      expect(within(row).getByText('Wanted · archive only')).toBeInTheDocument(),
    )
    const approve = within(row).getByRole('button', { name: 'Approve' })
    await waitFor(() => expect(approve).toBeEnabled())
    await user.click(approve)

    await waitFor(() => {
      const [call] = calls(fetchMock, '/api/queue/21/approve', 'POST')
      expect(call).toBeTruthy()
      expect(JSON.parse(String((call?.[1] as RequestInit | undefined)?.body))).toEqual({
        tracks: [{ stream_index: 1, lang_iso2: 'pl', language_confirmed: true }],
      })
    })
  })

  it('shows a vocabulary failure beside the language control without blocking the row', async () => {
    vi.stubGlobal(
      'fetch',
      donorsFetch({ files: [untaggedFile], languages: { status: 500 } }),
    )
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-21')
    expect(await within(row).findByTestId('language-combobox-error')).toHaveTextContent(
      'Could not load languages.',
    )
    // Only the language control is blocked; the listing and the row still render.
    expect(within(row).getByRole('combobox', { name: 'Language for track 1' })).toHaveAttribute(
      'aria-invalid',
      'true',
    )
    expect(within(row).getByTestId('donor-approve-blocked')).toHaveTextContent(
      /Choose a language for track 1 before approval/,
    )
    expect(within(row).getByRole('button', { name: 'Approve' })).toBeDisabled()
  })

  it('keeps a tagged track read-only until a change is confirmed, and cancels without a change', async () => {
    const fetchMock = donorsFetch({ files: [readyFile] })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    await openTracks(user, row)
    const track = within(row).getByTestId('donor-track-1')
    expect(within(track).queryByLabelText('Language for track 1')).not.toBeInTheDocument()

    await user.click(within(track).getByRole('button', { name: 'Change language' }))
    expect(within(track).getByText("Change this track's language?")).toBeInTheDocument()
    await user.click(within(track).getByRole('button', { name: 'Cancel' }))
    expect(within(track).queryByLabelText('Language for track 1')).not.toBeInTheDocument()
    expect(calls(fetchMock, 'assign=', 'GET')).toHaveLength(0)

    await user.click(within(track).getByRole('button', { name: 'Change language' }))
    await user.click(within(track).getByRole('button', { name: 'Confirm change' }))
    const input = within(track).getByLabelText('Language for track 1')
    expect(input).toHaveValue('Polish (pol)')

    // A change is a vocabulary pick, never typed text.
    await user.click(input)
    await user.click(await screen.findByRole('option', { name: 'English (eng)' }))
    await user.click(within(row).getByRole('button', { name: 'Approve' }))

    await waitFor(() => {
      const [call] = calls(fetchMock, '/api/queue/7/approve', 'POST')
      expect(call).toBeTruthy()
      expect(JSON.parse(String((call?.[1] as RequestInit | undefined)?.body))).toEqual({
        tracks: [{ stream_index: 1, lang_iso2: 'en', language_confirmed: true }],
      })
    })
  })

  it('shows a 409 from approve verbatim beside the row instead of a generic alert', async () => {
    vi.stubGlobal(
      'fetch',
      donorsFetch({
        files: [readyFile],
        approve: {
          status: 409,
          body: { error: 'donor track 1 has no language tag; choose one' },
        },
      }),
    )
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    await user.click(within(row).getByRole('button', { name: 'Approve' }))

    expect(await within(row).findByTestId('donor-approve-error')).toHaveTextContent(
      'donor track 1 has no language tag; choose one',
    )
    expect(screen.queryByText(/Could not update the donor/)).not.toBeInTheDocument()
  })

  it('disables Approve for a refused assignment on a ready row and clears it on a valid pick (#468)', async () => {
    const fetchMock = donorsFetch({
      files: [reassignableFile],
      assignedByLanguage: { sq: [refusedAssignmentFile], pl: [reassignableFile] },
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-23')
    // The fixture is approvable before the pick, so a later disabled Approve is
    // the assignment's doing, not the row's state.
    expect(within(row).getByRole('button', { name: 'Approve' })).toBeEnabled()
    expect(within(row).getByTestId('donor-selected-count')).toHaveTextContent('2 of 2 tracks')

    await openTracks(user, row)
    const cell = within(row).getByTestId('donor-track-2')
    await user.click(within(cell).getByRole('button', { name: 'Change language' }))
    await user.click(within(cell).getByRole('button', { name: 'Confirm change' }))
    await user.click(within(cell).getByLabelText('Language for track 2'))
    await user.click(await screen.findByRole('option', { name: 'Albanian (sqi)' }))

    await waitFor(() =>
      expect(calls(fetchMock, '/api/watch/files?assign=23:2:sq', 'GET')).toHaveLength(1),
    )
    const input = within(cell).getByLabelText('Language for track 2')
    await waitFor(() => expect(input).toHaveValue('Albanian (sqi)'))
    expect(input).toHaveAttribute('aria-invalid', 'true')
    const error = within(cell).getByTestId('track-language-error-2')
    expect(error).toHaveTextContent('Albanian is not in Donor languages')
    expect(within(error).getByRole('link', { name: 'Settings → Donor languages' })).toHaveAttribute(
      'href',
      '/settings?section=languages.policy',
    )
    expect(within(row).getByRole('button', { name: 'Approve' })).toBeDisabled()
    // Track 1 is still wanted and valid: the blocker is the refused assignment.
    expect(within(row).getByTestId('donor-selected-count')).toHaveTextContent('1 of 1 track')

    await user.click(input)
    await user.click(await screen.findByRole('option', { name: 'Polish (pol)' }))
    // The stale server reason is not allowed to outlive the pick: only the
    // value the server actually judged (`sq`) can carry that verdict.
    expect(within(cell).queryByTestId('track-language-error-2')).not.toBeInTheDocument()
    await waitFor(() =>
      expect(calls(fetchMock, '/api/watch/files?assign=23:2:pl', 'GET')).toHaveLength(1),
    )
    await waitFor(() => expect(input).toHaveValue('Polish (pol)'))
    expect(within(cell).queryByTestId('track-language-error-2')).not.toBeInTheDocument()
    await waitFor(() =>
      expect(within(row).getByRole('button', { name: 'Approve' })).toBeEnabled(),
    )
  })

  it('judges an assignment against the loaded donor policy without a server reason (#468)', async () => {
    // No `assignedByLanguage`: every `?assign=` read answers with the listing
    // unchanged, so nothing here carries the server's `not_in_donor_languages`.
    // Both verdicts can only come from the client-side admitted set.
    vi.stubGlobal(
      'fetch',
      donorsFetch({
        files: [reassignableFile],
        settings: settingsBody('manual', false, ['pl']),
      }),
    )
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-23')
    expect(within(row).getByRole('button', { name: 'Approve' })).toBeEnabled()

    await openTracks(user, row)
    const cell = within(row).getByTestId('donor-track-2')
    await user.click(within(cell).getByRole('button', { name: 'Change language' }))
    await user.click(within(cell).getByRole('button', { name: 'Confirm change' }))

    // The track's own tag (`en`) is outside the policy, so the set refuses it.
    expect(await within(cell).findByTestId('track-language-error-2')).toHaveTextContent(
      'English is not in Donor languages',
    )
    expect(within(row).getByRole('button', { name: 'Approve' })).toBeDisabled()

    // A canonicalised pick the policy admits clears the refusal again.
    await user.click(within(cell).getByLabelText('Language for track 2'))
    await user.click(await screen.findByRole('option', { name: 'Polish (pol)' }))
    await waitFor(() =>
      expect(within(cell).queryByTestId('track-language-error-2')).not.toBeInTheDocument(),
    )
    await waitFor(() =>
      expect(within(row).getByRole('button', { name: 'Approve' })).toBeEnabled(),
    )
  })

  it('clears the refusal on a valid pick and leaves the picker editable', async () => {
    const fetchMock = donorsFetch({ files: [untaggedFile], assignedFiles: [assignedFile] })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-21')
    await user.click(within(row).getByLabelText('Language for track 1'))
    await user.click(await screen.findByRole('option', { name: 'Polish (pol)' }))

    await waitFor(() =>
      expect(calls(fetchMock, '/api/watch/files?assign=21:1:pl', 'GET')).toHaveLength(1),
    )
    const input = within(row).getByLabelText('Language for track 1')
    await waitFor(() => expect(input).toHaveValue('Polish (pol)'))
    expect(within(row).queryByTestId('track-language-error-1')).not.toBeInTheDocument()
    await waitFor(() =>
      expect(within(row).getByRole('button', { name: 'Approve' })).toBeEnabled(),
    )
  })

  it('normalises stored donor-policy spellings to the vocabulary codes (#468)', async () => {
    vi.stubGlobal(
      'fetch',
      donorsFetch({
        files: [untaggedFile],
        settings: settingsBody('manual', false, ['pol', 'Polish', 'pt-BR']),
      }),
    )
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-21')
    await user.click(within(row).getByLabelText('Language for track 1'))
    // `pol` (ISO 639-2/B), `Polish` (name) and `pt-BR` (BCP-47) all resolve
    // through the same table the server uses, so the picker is not narrowed to
    // spellings the operator never typed.
    expect(await screen.findByRole('option', { name: 'Polish (pol)' })).toBeInTheDocument()
    expect(screen.getByRole('option', { name: 'Portuguese (por)' })).toBeInTheDocument()
    expect(screen.queryByRole('option', { name: 'English (eng)' })).not.toBeInTheDocument()
  })

  it('offers the Donor languages settings link when the policy admits nothing (#468)', async () => {
    vi.stubGlobal(
      'fetch',
      donorsFetch({ files: [untaggedFile], settings: settingsBody('manual', false, []) }),
    )
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-21')
    const hint = within(row).getByTestId('track-language-policy-1')
    expect(hint).toHaveTextContent('No donor languages are configured.')
    expect(within(hint).getByRole('link', { name: 'Settings → Donor languages' })).toHaveAttribute(
      'href',
      '/settings?section=languages.policy',
    )
    await user.click(within(row).getByLabelText('Language for track 1'))
    expect(await screen.findByRole('option', { name: 'Any language' })).toBeInTheDocument()
    expect(screen.queryByRole('option', { name: 'Polish (pol)' })).not.toBeInTheDocument()
  })

  it('says the policy resolves to nothing when donor languages are configured but unusable (#483)', async () => {
    // `org` alone admits only the matched title's original language; this row
    // has none, so the resolved set is empty while the policy is not.
    vi.stubGlobal(
      'fetch',
      donorsFetch({ files: [untaggedFile], settings: settingsBody('manual', false, ['org']) }),
    )
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-21')
    const hint = within(row).getByTestId('track-language-policy-1')
    expect(hint).toHaveTextContent('The donor-language policy admits no language for this title.')
    expect(hint).not.toHaveTextContent('No donor languages are configured.')
    expect(within(hint).getByRole('link', { name: 'Settings → Donor languages' })).toHaveAttribute(
      'href',
      '/settings?section=languages.policy',
    )
  })

  it('offers the same settings link on a read-only row when the policy admits nothing (#468)', async () => {
    vi.stubGlobal(
      'fetch',
      donorsFetch({ files: [readyFile], settings: settingsBody('manual', false, []) }),
    )
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    // Every track of this row carries a file tag, so the cell is read-only: the
    // hint must not live only beside the (absent) picker.
    await openTracks(user, row)
    const track = within(row).getByTestId('donor-track-1')
    expect(within(track).queryByLabelText('Language for track 1')).not.toBeInTheDocument()
    const hint = within(track).getByTestId('track-language-policy-1')
    expect(within(hint).getByRole('link', { name: 'Settings → Donor languages' })).toHaveAttribute(
      'href',
      '/settings?section=languages.policy',
    )
  })

  it('changes a valid pick without a reload', async () => {
    const fetchMock = donorsFetch({ files: [untaggedFile], assignedFiles: [assignedFile] })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-21')
    const input = within(row).getByLabelText('Language for track 1')
    await user.click(input)
    await user.click(await screen.findByRole('option', { name: 'Polish (pol)' }))
    await waitFor(() => expect(input).toHaveValue('Polish (pol)'))

    await user.click(input)
    await user.click(await screen.findByRole('option', { name: 'English (eng)' }))
    await waitFor(() =>
      expect(calls(fetchMock, '/api/watch/files?assign=21:1:en', 'GET')).toHaveLength(1),
    )
    await waitFor(() => expect(input).toHaveValue('English (eng)'))
  })

  it('clears the assignment back to untagged and stops sending it', async () => {
    const fetchMock = donorsFetch({ files: [untaggedFile], assignedFiles: [assignedFile] })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-21')
    const input = within(row).getByLabelText('Language for track 1')
    await user.click(input)
    await user.click(await screen.findByRole('option', { name: 'Polish (pol)' }))
    await waitFor(() => expect(input).toHaveValue('Polish (pol)'))
    // The pick is debounced, so wait for its `?assign=` read before counting.
    await waitFor(() =>
      expect(calls(fetchMock, '/api/watch/files?assign=', 'GET')).toHaveLength(1),
    )
    const assignsBeforeClear = calls(fetchMock, '/api/watch/files?assign=', 'GET').length

    await user.click(input)
    await user.click(await screen.findByRole('option', { name: 'Any language' }))

    // Clearing deletes the stream from the page state, so the next read omits
    // `assign` instead of sending an empty language. The row settles back to
    // the untagged file once the debounced read drops the assignment, so wait
    // for the picker to reappear empty before counting.
    await waitFor(() => expect(input).toHaveValue(''))
    await waitFor(() =>
      expect(within(row).getByText('Choose a language')).toBeInTheDocument(),
    )
    await waitFor(() =>
      expect(within(row).getByRole('button', { name: 'Approve' })).toBeDisabled(),
    )
    // The clear must not send another `assign`: the count stays where the
    // Polish pick left it.
    expect(calls(fetchMock, '/api/watch/files?assign=', 'GET')).toHaveLength(assignsBeforeClear)
  })

  it('limits the picker to donor_languages and expands org from the title', async () => {
    vi.stubGlobal(
      'fetch',
      donorsFetch({
        files: [untaggedFile],
        settings: settingsBody('manual', false, ['pl', 'en']),
      }),
    )
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const first = await screen.findByTestId('donor-item-21')
    await user.click(within(first).getByLabelText('Language for track 1'))
    expect(await screen.findByRole('option', { name: 'Polish (pol)' })).toBeInTheDocument()
    expect(screen.getByRole('option', { name: 'English (eng)' })).toBeInTheDocument()
    expect(screen.queryByRole('option', { name: 'German (deu)' })).not.toBeInTheDocument()
    expect(screen.queryByRole('option', { name: 'French (fra)' })).not.toBeInTheDocument()
    expect(screen.queryByRole('option', { name: 'Spanish (spa)' })).not.toBeInTheDocument()
    expect(screen.queryByRole('option', { name: 'Albanian (sqi)' })).not.toBeInTheDocument()
  })

  it('expand org offers the matched title original language', async () => {
    const orgFile = {
      ...untaggedFile,
      candidate: { ...untaggedCandidate, original_language: 'de' },
    }
    vi.stubGlobal(
      'fetch',
      donorsFetch({ files: [orgFile], settings: settingsBody('manual', false, ['pl', 'org']) }),
    )
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-21')
    await user.click(within(row).getByLabelText('Language for track 1'))
    expect(await screen.findByRole('option', { name: 'Polish (pol)' })).toBeInTheDocument()
    expect(screen.getByRole('option', { name: 'German (deu)' })).toBeInTheDocument()
    expect(screen.queryByRole('option', { name: 'English (eng)' })).not.toBeInTheDocument()
  })
})

describe('empty donor states', () => {
  it('names a missing watch_dir in the empty state', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input)
        if (url.endsWith('/api/watch/files')) {
          return jsonResponse({
            watch_dir: '',
            configured: false,
            scan_error: '',
            policy_error: '',
            items: [],
          })
        }
        if (url.includes('/api/settings')) return jsonResponse(settingsBody('manual'), 200)
        return jsonResponse({ error: 'unexpected' }, 404)
      }),
    )
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const empty = await screen.findByTestId('donors-empty')
    expect(within(empty).getByText(/watch_dir/)).toBeInTheDocument()
    expect(within(empty).getByRole('link', { name: /Storage paths/ })).toHaveAttribute(
      'href',
      '/settings?section=storage.paths',
    )
  })
})

/** A deferred promise the test resolves, so it owns when a refetch settles. */
function deferredGate(): { gate: Promise<void>; release: () => void } {
  let release = () => {}
  const gate = new Promise<void>((resolve) => {
    release = resolve
  })
  return { gate, release }
}

describe('donor refresh is user-initiated (#307)', () => {
  it('keeps the button enabled and reads Refresh while a background invalidation refetches', async () => {
    const { gate, release } = deferredGate()
    const fetchMock = donorsFetch({
      files: [readyFile],
      filesGate: gate,
      filesAfterRefresh: [readyFile, shrekFile],
    })
    vi.stubGlobal('fetch', fetchMock)
    const { client } = renderWithProviders(<DonorsPage />, { route: '/donors' })

    await screen.findByTestId('donor-item-7')
    expect(screen.getByText('1 waiting · 0 processing')).toBeInTheDocument()
    const button = screen.getByRole('button', { name: 'Refresh' })

    // A mutation invalidates the listing behind the operator's back.
    const invalidated = client.invalidateQueries({ queryKey: queryKeys.watchFiles })
    await waitFor(() => expect(calls(fetchMock, '/api/watch/files', 'GET')).toHaveLength(2))
    // The second read is in flight; only the listing may react to it.
    expect(button).toBeEnabled()
    expect(button).toHaveTextContent('Refresh')

    release()
    await invalidated
    // The listing itself still updates from the invisible refetch.
    await waitFor(() => expect(screen.getByText('2 waiting · 0 processing')).toBeInTheDocument())
    expect(screen.getByRole('button', { name: 'Refresh' })).toBeEnabled()
  })

  it('shows Refreshing… only for the click and restores Refresh when it settles', async () => {
    const { gate, release } = deferredGate()
    const fetchMock = donorsFetch({ files: [readyFile], filesGate: gate })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    await screen.findByTestId('donor-item-7')
    await user.click(screen.getByRole('button', { name: 'Refresh' }))
    await waitFor(() => expect(calls(fetchMock, '/api/watch/files', 'GET')).toHaveLength(2))

    const busy = screen.getByRole('button', { name: 'Refreshing…' })
    expect(busy).toBeDisabled()
    // The click owns the label for exactly its own refetch.
    release()
    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'Refresh' })).toBeEnabled(),
    )
  })

  it('restores Refresh after a failed refetch and leaves the error surface intact', async () => {
    const { gate, release } = deferredGate()
    const fetchMock = donorsFetch({
      files: [readyFile],
      filesGate: gate,
      filesRefreshStatus: 500,
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    await screen.findByTestId('donor-item-7')
    await user.click(screen.getByRole('button', { name: 'Refresh' }))
    await waitFor(() => expect(calls(fetchMock, '/api/watch/files', 'GET')).toHaveLength(2))
    expect(screen.getByRole('button', { name: 'Refreshing…' })).toBeDisabled()

    release()
    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'Refresh' })).toBeEnabled(),
    )
    expect(await screen.findByText(/Could not load the donor queue/)).toBeInTheDocument()
  })
})

describe('donor badge column (#331)', () => {
  const longFilename =
    'An Extremely Long Watch Folder Filename That Would Push The Badge Off The Row If It Could 2026 2160p HDR.mkv'
  const longFile = {
    ...readyFile,
    path: `/watch/${longFilename}`,
    filename: longFilename,
  }

  it('truncates a long watch filename with the full value on hover and keeps the badge in a fixed column', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [longFile] }))
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    const filename = within(row).getByText(longFilename)
    expect(filename).toHaveAttribute('title', longFilename)
    expect(filename).toHaveClass('truncate')

    const metaLine = filename.closest('div')
    expect(metaLine).toHaveClass('flex', 'min-w-0')
    expect(
      within(metaLine as HTMLElement).getByTestId('donor-selected-count'),
    ).toBeInTheDocument()

    // The state pill lives in a shrink-0 column, independent of the filename.
    const column = within(row).getByTestId('donor-state').closest('.shrink-0')
    expect(column).not.toBeNull()
    expect(column).toHaveClass('justify-end')

    const header = row.querySelector('.flex.items-start')
    expect(header).not.toHaveClass('flex-wrap')
    expect(row.querySelector('.min-w-0.flex-1')).not.toBeNull()
  })
})

describe('compact donor row (#344)', () => {
  it('offers Approve as the only primary action and hides the rest in the menu', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [readyFile] }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    expect(within(row).getAllByRole('button', { name: 'Approve' })).toHaveLength(1)
    expect(within(row).queryByRole('button', { name: 'Reject' })).not.toBeInTheDocument()
    expect(within(row).queryByRole('button', { name: /Identify with arr/ })).not.toBeInTheDocument()
    expect(within(row).queryByTestId('donor-detail')).not.toBeInTheDocument()
    expect(within(row).queryByTestId('donor-tracks')).not.toBeInTheDocument()
    // Language is not row content unless it blocks approval.
    expect(
      within(row).queryByRole('combobox', { name: 'Language for track 1' }),
    ).not.toBeInTheDocument()

    const menu = await openRowMenu(user, row)
    expect(within(menu).getAllByRole('menuitem').map((item) => item.textContent)).toEqual([
      'Choose tracks',
      'Change match',
      'Reject',
    ])
  })

  it('offers Identify as the primary action on a reachable parked row', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [notIdentifiedFile] }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-4')
    expect(within(row).queryByRole('button', { name: 'Approve' })).not.toBeInTheDocument()
    expect(within(row).getByRole('button', { name: 'Identify' })).toBeInTheDocument()
    expect(within(row).queryByRole('link', { name: 'Fix connection' })).not.toBeInTheDocument()

    const menu = await openRowMenu(user, row)
    expect(within(menu).getAllByRole('menuitem').map((item) => item.textContent)).toEqual(['Reject'])
  })

  it('confirms a reject before moving the row', async () => {
    const fetchMock = donorsFetch({ files: [readyFile] })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    await chooseRowAction(user, row, 'Reject')
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText('Reject this donor?')).toBeInTheDocument()
    expect(within(dialog).getByText(/the file stays in the Watch Folder/)).toBeInTheDocument()
    await user.click(within(dialog).getByRole('button', { name: 'Cancel' }))
    expect(calls(fetchMock, '/api/queue/7/reject', 'POST')).toHaveLength(0)

    await chooseRowAction(user, row, 'Reject')
    await user.click(await screen.findByRole('button', { name: 'Reject donor' }))
    await waitFor(() => expect(calls(fetchMock, '/api/queue/7/reject', 'POST')).toHaveLength(1))
  })

  it('dismisses a failed row and returns an extraction in one click, with no dialog', async () => {
    const fetchMock = donorsFetch({ files: [failedFile, approvedFile] })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const failed = await screen.findByTestId('donor-item-14')
    await chooseRowAction(user, failed, 'Dismiss')
    await waitFor(() => expect(calls(fetchMock, '/api/queue/14/dismiss', 'POST')).toHaveLength(1))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()

    const approved = await screen.findByTestId('donor-item-13')
    await chooseRowAction(user, approved, 'Return to review')
    await waitFor(() => expect(calls(fetchMock, '/api/queue/13/requeue', 'POST')).toHaveLength(1))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('keeps the changed selection when the track panel is collapsed', async () => {
    const fetchMock = donorsFetch({ files: [readyFile] })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    await openTracks(user, row)
    await user.click(within(row).getByRole('checkbox', { name: /Select track 1 \(pl\)/ }))
    expect(within(row).getByTestId('donor-selected-count')).toHaveTextContent('0 of 1 track')

    await chooseRowAction(user, row, 'Hide tracks')
    expect(within(row).queryByTestId('donor-tracks')).not.toBeInTheDocument()
    expect(within(row).getByTestId('donor-selected-count')).toHaveTextContent('0 of 1 track')

    await openTracks(user, row)
    expect(within(row).getByRole('checkbox', { name: /Select track 1 \(pl\)/ })).not.toBeChecked()
    await user.click(within(row).getByRole('checkbox', { name: /Select track 1 \(pl\)/ }))
    await user.click(within(row).getByRole('button', { name: 'Approve' }))

    await waitFor(() => {
      const [call] = calls(fetchMock, '/api/queue/7/approve', 'POST')
      expect(call).toBeTruthy()
      expect(JSON.parse(String((call?.[1] as RequestInit | undefined)?.body))).toEqual({
        tracks: [{ stream_index: 1, lang_iso2: 'pl', language_confirmed: false }],
      })
    })
  })

  it('keeps the force checkbox explanation as its accessible description', async () => {
    vi.stubGlobal(
      'fetch',
      donorsFetch({ files: [readyFile], settings: settingsBody('manual', true) }),
    )
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    const force = within(row).getByRole('checkbox', { name: 'Start without waiting' })
    const helpId = force.getAttribute('aria-describedby')
    expect(helpId).toBeTruthy()
    expect(document.getElementById(helpId as string)).toHaveTextContent(
      'Bypass the tag filter for this one job; it queues now and is never re-held.',
    )
    // Below `sm` the words collapse to the checkbox, so the fixed column fits
    // a 320 px viewport; the accessible name and description survive.
    expect(within(row).getByText('Start without waiting')).toHaveClass(
      'sr-only',
      'sm:not-sr-only',
    )
  })

  it('renders one language control for an untagged track, whether the detail is open or closed', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [untaggedFile] }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-21')
    expect(within(row).getAllByRole('combobox', { name: 'Language for track 1' })).toHaveLength(1)

    await openTracks(user, row)
    // The open detail table owns the control; the inline blocker would otherwise
    // duplicate the same accessible name and testid.
    expect(within(row).getAllByRole('combobox', { name: 'Language for track 1' })).toHaveLength(1)
    expect(within(row).getAllByTestId('track-language-1')).toHaveLength(1)

    await chooseRowAction(user, row, 'Hide tracks')
    expect(within(row).getAllByRole('combobox', { name: 'Language for track 1' })).toHaveLength(1)
  })

  it('counts only selectable tracks in the meta line and matches the mux row padding', async () => {
    vi.stubGlobal(
      'fetch',
      donorsFetch({ files: [readyFile], settings: settingsBody('manual', true) }),
    )
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    // One of the three donor tracks is selectable, so M is that one, not 3.
    expect(within(row).getByTestId('donor-selected-count')).toHaveTextContent('1 of 1 track')

    // The card body uses the mux row's 12 px rhythm instead of Card's p-5.
    const card = row.querySelector('section')
    expect(card).toHaveClass('[&>div]:p-3')

    const header = row.querySelector('.flex.items-start')
    expect(header).toHaveClass('justify-between')
    expect(header).not.toHaveClass('flex-wrap')
    expect(header?.lastElementChild).toHaveClass('shrink-0')
  })
})

describe('not-identified arr diagnosis (#463)', () => {
  it('names a missing arr connection and links to settings, not one product card', async () => {
    const file = {
      ...notIdentifiedFile,
      candidate: {
        ...notIdentifiedFile.candidate,
        state_reason:
          'No Radarr or Sonarr connection is set up or enabled; set one up or enable it in Settings → Radarr/Sonarr.',
        arr_status: 'not_configured',
        arr_kind: '',
      },
    }
    vi.stubGlobal('fetch', donorsFetch({ files: [file] }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-4')
    expect(within(row).getByTestId('donor-state-reason')).toHaveTextContent(
      'No Radarr or Sonarr connection is set up or enabled',
    )
    const fix = within(row).getByRole('link', { name: 'Fix connections' })
    expect(fix).toHaveAttribute('href', '/settings')
    expect(within(row).queryByRole('button', { name: /Identify/ })).not.toBeInTheDocument()

    const menu = await openRowMenu(user, row)
    expect(within(menu).getAllByRole('menuitem').map((item) => item.textContent)).toEqual([
      'Match manually',
      'Reject',
    ])
    await user.click(within(menu).getByRole('menuitem', { name: 'Match manually' }))
    expect(within(row).getByRole('textbox', { name: 'Search the arr library' })).toBeInTheDocument()
    expect(within(row).queryByRole('button', { name: /Identify/ })).not.toBeInTheDocument()
  })

  it('does not link only Radarr when both arr reads failed (#483)', async () => {
    const file = {
      ...notIdentifiedFile,
      candidate: {
        ...notIdentifiedFile.candidate,
        state_reason:
          'The Radarr and Sonarr connections failed. Check them in Settings → Radarr/Sonarr.',
        arr_status: 'connection_failed',
        arr_kind: '',
      },
    }
    vi.stubGlobal('fetch', donorsFetch({ files: [file] }))
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-4')
    expect(within(row).getByTestId('donor-state-reason')).toHaveTextContent(
      'The Radarr and Sonarr connections failed',
    )
    const fix = within(row).getByRole('link', { name: 'Fix connections' })
    expect(fix).toHaveAttribute('href', '/settings')
    expect(within(row).queryByRole('link', { name: 'Fix connection' })).not.toBeInTheDocument()
  })

  it('names a failed Sonarr connection and links to the Sonarr card', async () => {
    const file = {
      ...notIdentifiedFile,
      candidate: {
        ...notIdentifiedFile.candidate,
        state_reason:
          'The Sonarr connection failed: the API key was rejected. Check the Sonarr card in Settings → Radarr/Sonarr.',
        arr_status: 'connection_failed',
        arr_kind: 'sonarr',
      },
    }
    vi.stubGlobal('fetch', donorsFetch({ files: [file] }))
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-4')
    expect(within(row).getByTestId('donor-state-reason')).toHaveTextContent(
      'the API key was rejected',
    )
    const fix = within(row).getByRole('link', { name: 'Fix connection' })
    expect(fix).toHaveAttribute('href', '/settings?section=arr.sonarr')
    expect(within(row).queryByRole('button', { name: /Identify/ })).not.toBeInTheDocument()
  })

  it('opens the identify panel from the primary action on a reachable row', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [notIdentifiedFile] }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-4')
    expect(within(row).getByTestId('donor-state-reason')).toHaveTextContent(
      'arr has not proved a title',
    )
    await user.click(within(row).getByRole('button', { name: 'Identify' }))
    expect(within(row).getByRole('button', { name: 'Identify with arr' })).toBeInTheDocument()
    expect(within(row).queryByRole('link', { name: 'Fix connection' })).not.toBeInTheDocument()
  })
})

describe('donor track preview (#467)', () => {
  /** The one hidden element the provider owns; there is never a second. */
  function pageAudio(): HTMLAudioElement {
    return screen.getByTestId('donor-preview-audio') as HTMLAudioElement
  }

  it('offers a Play button on every audio track with one page audio element', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [readyFile] }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    await openTracks(user, row)

    expect(
      within(row).getByRole('button', { name: 'Play preview of track 1 (pl)' }),
    ).toBeInTheDocument()
    expect(
      within(row).getByRole('button', { name: 'Play preview of track 2 (en)' }),
    ).toBeInTheDocument()
    // The commentary track is still a track: it gets the control too.
    expect(
      within(row).getByRole('button', { name: 'Play preview of track 3 (pl)' }),
    ).toBeInTheDocument()
    expect(screen.getAllByTestId('donor-preview-audio')).toHaveLength(1)
  })

  it('names an untagged track and leaves its language picker in place', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [untaggedFile] }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-21')
    await openTracks(user, row)

    expect(
      within(row).getByRole('button', { name: 'Play preview of track 1 (untagged)' }),
    ).toBeInTheDocument()
    const track = within(row).getByTestId('donor-track-1')
    expect(within(track).getByLabelText('Language for track 1')).toBeInTheDocument()
  })

  it('plays the descriptor URL and takes the total from excerpt_ms, not duration', async () => {
    const fetchMock = donorsFetch({ files: [readyFile] })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    await openTracks(user, row)
    await user.click(within(row).getByRole('button', { name: 'Play preview of track 1 (pl)' }))

    await waitFor(() =>
      expect(
        calls(fetchMock, '/api/queue/7/tracks/1/audio?describe=1', 'GET'),
      ).toHaveLength(1),
    )
    const audio = pageAudio()
    await waitFor(() =>
      expect(audio.getAttribute('src')).toBe(
        '/api/queue/7/tracks/1/audio?from_ms=0&to_ms=30000',
      ),
    )
    expect(within(row).getByTestId('donor-preview-status-1')).toHaveTextContent(
      'Loading preview…',
    )

    // A live WebM reports Infinity; the total must still be the descriptor's.
    Object.defineProperty(audio, 'duration', { configurable: true, value: Infinity })
    fireEvent.playing(audio)
    expect(within(row).getByTestId('donor-preview-clock-1')).toHaveTextContent('0:00 / 0:30')

    audio.currentTime = 12
    fireEvent.timeUpdate(audio)
    expect(within(row).getByTestId('donor-preview-clock-1')).toHaveTextContent('0:12 / 0:30')
    expect(within(row).getByTestId('donor-preview-clock-1')).not.toHaveTextContent('Infinity')
  })

  it('keeps one status region mounted and toggles its text', async () => {
    const fetchMock = donorsFetch({ files: [readyFile] })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    await openTracks(user, row)
    await user.click(within(row).getByRole('button', { name: 'Play preview of track 1 (pl)' }))

    // The region is mounted already populated: it is the live region for this
    // row's whole session, not a node created when the descriptor lands.
    const status = await within(row).findByTestId('donor-preview-status-1')
    expect(status).toHaveAttribute('role', 'status')
    expect(status).toHaveTextContent('Loading preview…')

    const audio = pageAudio()
    await waitFor(() => expect(audio.getAttribute('src')).toContain('/tracks/1/audio'))
    fireEvent.playing(audio)

    expect(within(row).getByTestId('donor-preview-status-1')).toBe(status)
    expect(status).not.toHaveTextContent('Loading preview…')
    expect(status).toHaveTextContent('Preview ready.')
  })

  it('moves the single player to another track and stops the first', async () => {
    const fetchMock = donorsFetch({ files: [readyFile] })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    await openTracks(user, row)
    await user.click(within(row).getByRole('button', { name: 'Play preview of track 1 (pl)' }))
    const audio = pageAudio()
    await waitFor(() => expect(audio.getAttribute('src')).toContain('/tracks/1/audio'))
    fireEvent.playing(audio)
    expect(
      within(row).getByRole('button', { name: 'Pause preview of track 1 (pl)' }),
    ).toBeInTheDocument()

    await user.click(within(row).getByRole('button', { name: 'Play preview of track 2 (en)' }))

    await waitFor(() =>
      expect(audio.getAttribute('src')).toContain('/tracks/2/audio'),
    )
    expect(within(row).queryByTestId('donor-preview-player-1')).toBeNull()
    expect(within(row).getByTestId('donor-preview-player-2')).toBeInTheDocument()
    expect(
      within(row).getByRole('button', { name: 'Play preview of track 1 (pl)' }),
    ).toBeInTheDocument()
    expect(document.querySelectorAll('audio')).toHaveLength(1)
  })

  it('stops on a language pick and on a clear, and never resumes after the refetch', async () => {
    const fetchMock = donorsFetch({ files: [untaggedFile], assignedFiles: [assignedFile] })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-21')
    await openTracks(user, row)
    await user.click(
      within(row).getByRole('button', { name: 'Play preview of track 1 (untagged)' }),
    )
    const audio = pageAudio()
    await waitFor(() => expect(audio.getAttribute('src')).toContain('/tracks/1/audio'))
    fireEvent.playing(audio)

    await user.click(within(row).getByLabelText('Language for track 1'))
    await user.click(await screen.findByRole('option', { name: 'Polish (pol)' }))

    await waitFor(() =>
      expect(calls(fetchMock, '/api/watch/files?assign=21:1:pl', 'GET')).toHaveLength(1),
    )
    expect(within(row).queryByTestId('donor-preview-player-1')).toBeNull()
    expect(audio.paused).toBe(true)
    expect(audio.getAttribute('src')).toBeNull()
    // The refetched row must not restart the old preview on its own.
    await new Promise((resolve) => setTimeout(resolve, 300))
    expect(within(row).queryByTestId('donor-preview-player-1')).toBeNull()
    expect(audio.paused).toBe(true)
    expect(calls(fetchMock, '/tracks/1/audio?describe=1', 'GET')).toHaveLength(1)

    // A second, deliberate play survives the picker; clearing stops it again.
    await user.click(within(row).getByRole('button', { name: 'Play preview of track 1 (pl)' }))
    await waitFor(() =>
      expect(calls(fetchMock, '/tracks/1/audio?describe=1', 'GET')).toHaveLength(2),
    )
    await waitFor(() => expect(audio.getAttribute('src')).toContain('/tracks/1/audio'))
    fireEvent.playing(audio)
    expect(within(row).getByTestId('donor-preview-player-1')).toBeInTheDocument()

    await user.click(within(row).getByLabelText('Language for track 1'))
    await user.click(await screen.findByRole('option', { name: 'Any language' }))
    expect(within(row).queryByTestId('donor-preview-player-1')).toBeNull()
    expect(audio.paused).toBe(true)
    expect(calls(fetchMock, '/tracks/1/audio?describe=1', 'GET')).toHaveLength(2)
  })

  it.each([
    [404, 'queue item not found'],
    [409, 'the donor is being extracted; the preview is unavailable'],
    [503, 'ffmpeg is not available, so the preview cannot be transcoded'],
    [500, 'the donor file could not be probed'],
  ])('renders the server sentence for a %i descriptor refusal and stays retryable', async (status, message) => {
    const fetchMock = donorsFetch({
      files: [readyFile],
      preview: { byStream: { 1: { status, body: { error: message } } } },
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    await openTracks(user, row)
    await user.click(within(row).getByRole('button', { name: 'Play preview of track 1 (pl)' }))

    const alert = await within(row).findByTestId('donor-preview-error-1')
    expect(alert).toHaveAttribute('role', 'alert')
    expect(alert).toHaveTextContent(message)
    expect(pageAudio().getAttribute('src')).toBeNull()

    const retry = within(row).getByRole('button', { name: 'Play preview of track 1 (pl)' })
    expect(retry).toBeEnabled()
    await user.click(retry)
    await waitFor(() =>
      expect(calls(fetchMock, '/tracks/1/audio?describe=1', 'GET')).toHaveLength(2),
    )
  })

  it('explains a media error after the descriptor without a status code', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [readyFile] }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    await openTracks(user, row)
    await user.click(within(row).getByRole('button', { name: 'Play preview of track 1 (pl)' }))
    const audio = pageAudio()
    await waitFor(() => expect(audio.getAttribute('src')).toContain('/tracks/1/audio'))

    fireEvent.error(audio)

    const alert = within(row).getByTestId('donor-preview-error-1')
    expect(alert).toHaveTextContent('The preview could not be played')
    expect(alert.textContent ?? '').not.toMatch(/\b(?:404|409|500|503)\b/)
    expect(audio.paused).toBe(true)
    expect(
      within(row).getByRole('button', { name: 'Play preview of track 1 (pl)' }),
    ).toBeInTheDocument()
  })

  it('seeks inside the excerpt when the stream is seekable', async () => {
    const fetchMock = donorsFetch({ files: [readyFile] })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    await openTracks(user, row)
    await user.click(within(row).getByRole('button', { name: 'Play preview of track 1 (pl)' }))
    const audio = pageAudio()
    await waitFor(() => expect(audio.getAttribute('src')).toContain('/tracks/1/audio'))
    fireEvent.playing(audio)
    Object.defineProperty(audio, 'seekable', {
      configurable: true,
      value: { length: 1, start: () => 0, end: () => 30 },
    })

    const slider = within(row).getByRole('slider', {
      name: 'Seek within preview of track 1 (pl)',
    })
    fireEvent.change(slider, { target: { value: '12000' } })

    expect(audio.currentTime).toBe(12)
    expect(calls(fetchMock, '/tracks/1/audio?describe=1', 'GET')).toHaveLength(1)
  })

  it('restarts the stream at the offset when the WebM is not seekable', async () => {
    const fetchMock = donorsFetch({ files: [readyFile] })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    await openTracks(user, row)
    await user.click(within(row).getByRole('button', { name: 'Play preview of track 1 (pl)' }))
    const audio = pageAudio()
    await waitFor(() => expect(audio.getAttribute('src')).toContain('/tracks/1/audio'))
    fireEvent.playing(audio)
    Object.defineProperty(audio, 'seekable', {
      configurable: true,
      value: { length: 0, start: () => 0, end: () => 0 },
    })

    const slider = within(row).getByRole('slider', {
      name: 'Seek within preview of track 1 (pl)',
    })
    fireEvent.change(slider, { target: { value: '6000' } })

    await waitFor(() => {
      const reads = calls(fetchMock, '/tracks/1/audio?describe=1', 'GET')
      expect(reads).toHaveLength(2)
      expect(String(reads[1]?.[0])).toContain('from_ms=6000')
    })
  })

  it('clamps a scrub to the track end instead of requesting a window past it', async () => {
    const fetchMock = donorsFetch({ files: [readyFile], preview: { trackMs: 120_000 } })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    await openTracks(user, row)
    await user.click(within(row).getByRole('button', { name: 'Play preview of track 1 (pl)' }))
    const audio = pageAudio()
    await waitFor(() => expect(audio.getAttribute('src')).toContain('/tracks/1/audio'))
    fireEvent.playing(audio)
    // A live WebM may report no seekable ranges, so a scrub is a new window.
    Object.defineProperty(audio, 'seekable', {
      configurable: true,
      value: { length: 0, start: () => 0, end: () => 0 },
    })

    // Two shifts put the loaded window at 1:00, so scrubbing to its end asks
    // for the last whole window (1:30) and not for one past the track.
    for (const fromMs of ['30000', '60000']) {
      await user.click(within(row).getByRole('button', { name: 'Forward 30 seconds' }))
      await waitFor(() => expect(audio.getAttribute('src')).toContain(`from_ms=${fromMs}`))
      fireEvent.playing(audio)
    }
    const slider = within(row).getByRole('slider', {
      name: 'Seek within preview of track 1 (pl)',
    })
    fireEvent.change(slider, { target: { value: '30000' } })

    await waitFor(() => {
      const reads = calls(fetchMock, '/tracks/1/audio?describe=1', 'GET')
      expect(reads).toHaveLength(4)
      expect(String(reads[3]?.[0])).toContain('from_ms=90000')
    })
    await waitFor(() => expect(audio.getAttribute('src')).toContain('from_ms=90000'))
    fireEvent.playing(audio)

    // The last window has nowhere further to go: a second scrub is not a
    // request, it is a clamp that lands on the window already loaded.
    fireEvent.change(slider, { target: { value: '30000' } })
    expect(calls(fetchMock, '/tracks/1/audio?describe=1', 'GET')).toHaveLength(4)
  })


  it('shifts the window by 30 s and refuses at the track ends', async () => {
    const fetchMock = donorsFetch({ files: [readyFile], preview: { trackMs: 60_000 } })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    await openTracks(user, row)
    await user.click(within(row).getByRole('button', { name: 'Play preview of track 1 (pl)' }))
    const audio = pageAudio()
    await waitFor(() => expect(audio.getAttribute('src')).toContain('/tracks/1/audio'))
    fireEvent.playing(audio)

    // Out-of-window is exposed with aria-disabled, not `disabled`: a disabled
    // control would drop the focus of the button the operator just used.
    const back = within(row).getByRole('button', { name: 'Back 30 seconds' })
    expect(back).toHaveAttribute('aria-disabled', 'true')
    expect(back).not.toHaveAttribute('disabled')
    // Blocked still reads as blocked: the class list carries the dimmed look.
    expect(back.className).toContain('aria-disabled:opacity-60')
    await user.click(within(row).getByRole('button', { name: 'Forward 30 seconds' }))

    await waitFor(() => {
      const reads = calls(fetchMock, '/tracks/1/audio?describe=1', 'GET')
      expect(reads).toHaveLength(2)
      expect(String(reads[1]?.[0])).toContain('from_ms=30000')
    })
    await waitFor(() => expect(audio.getAttribute('src')).toContain('from_ms=30000'))
    fireEvent.playing(audio)

    expect(within(row).getByTestId('donor-preview-from-1')).toHaveTextContent('from 0:30')
    expect(
      within(row).getByRole('button', { name: 'Forward 30 seconds' }),
    ).toHaveAttribute('aria-disabled', 'true')
    expect(within(row).getByRole('button', { name: 'Back 30 seconds' })).not.toHaveAttribute(
      'aria-disabled',
      'true',
    )

    await user.click(within(row).getByRole('button', { name: 'Back 30 seconds' }))
    await waitFor(() => {
      const reads = calls(fetchMock, '/tracks/1/audio?describe=1', 'GET')
      expect(reads).toHaveLength(3)
      expect(String(reads[2]?.[0])).toContain('from_ms=0')
    })
  })

  it('refuses the shifts when track_ms is unknown', async () => {
    const fetchMock = donorsFetch({ files: [readyFile], preview: { trackMs: 0 } })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    await openTracks(user, row)
    await user.click(within(row).getByRole('button', { name: 'Play preview of track 1 (pl)' }))
    const audio = pageAudio()
    await waitFor(() => expect(audio.getAttribute('src')).toContain('/tracks/1/audio'))
    fireEvent.playing(audio)

    const forward = within(row).getByRole('button', { name: 'Forward 30 seconds' })
    expect(within(row).getByRole('button', { name: 'Back 30 seconds' })).toHaveAttribute(
      'aria-disabled',
      'true',
    )
    expect(forward).toHaveAttribute('aria-disabled', 'true')
    // Without a length there is no other window to ask for, so the press is
    // refused in the handler rather than by an attribute that moves focus.
    await user.click(forward)
    expect(calls(fetchMock, '/tracks/1/audio?describe=1', 'GET')).toHaveLength(1)
    expect(within(row).getByTestId('donor-preview-clock-1')).toHaveTextContent('0:00 / 0:30')
  })

  it('stops playback when the detail panel closes', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [readyFile] }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    await openTracks(user, row)
    await user.click(within(row).getByRole('button', { name: 'Play preview of track 1 (pl)' }))
    const audio = pageAudio()
    await waitFor(() => expect(audio.getAttribute('src')).toContain('/tracks/1/audio'))
    fireEvent.playing(audio)
    expect(within(row).getByTestId('donor-preview-player-1')).toBeInTheDocument()

    await chooseRowAction(user, row, 'Hide tracks')

    expect(within(row).queryByTestId('donor-preview-player-1')).toBeNull()
    expect(audio.paused).toBe(true)
    expect(audio.getAttribute('src')).toBeNull()
  })

  it('previews with GET only and never refetches the listing or mutates the row', async () => {
    const fetchMock = donorsFetch({ files: [readyFile] })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    await openTracks(user, row)
    await user.click(within(row).getByRole('button', { name: 'Play preview of track 1 (pl)' }))
    const audio = pageAudio()
    await waitFor(() => expect(audio.getAttribute('src')).toContain('/tracks/1/audio'))
    fireEvent.playing(audio)

    expect(calls(fetchMock, '/tracks/1/audio', 'GET').length).toBeGreaterThanOrEqual(1)
    expect(calls(fetchMock, '/api/watch/files', 'GET')).toHaveLength(1)
    expect(calls(fetchMock, '/api/queue/7/approve', 'POST')).toHaveLength(0)
    expect(calls(fetchMock, '/api/queue/7/reject', 'POST')).toHaveLength(0)
  })

  it('stops playback when an approved row loses the tracks it was playing from', async () => {
    const extractingFile = {
      ...readyFile,
      candidate: {
        ...readyCandidate,
        status: 'extracting',
        state: 'approved',
        state_reason: 'Approved; the extraction worker is acting on it.',
        tracks: [],
      },
    }
    vi.stubGlobal(
      'fetch',
      donorsFetch({ files: [readyFile], filesAfterApprove: [extractingFile] }),
    )
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    await openTracks(user, row)
    await user.click(within(row).getByRole('button', { name: 'Play preview of track 1 (pl)' }))
    const audio = pageAudio()
    await waitFor(() => expect(audio.getAttribute('src')).toContain('/tracks/1/audio'))
    fireEvent.playing(audio)
    expect(within(row).getByTestId('donor-preview-player-1')).toBeInTheDocument()

    await user.click(within(row).getByRole('button', { name: 'Approve' }))

    await waitFor(() =>
      expect(screen.queryByTestId('donor-preview-player-1')).not.toBeInTheDocument(),
    )
    expect(audio.paused).toBe(true)
    expect(audio.getAttribute('src')).toBeNull()
  })

  it('aborts an in-flight descriptor when a language is assigned mid-flight', async () => {
    let release: () => void = () => {}
    const gate = new Promise<void>((resolve) => {
      release = resolve
    })
    const fetchMock = donorsFetch({
      files: [untaggedFile],
      assignedFiles: [assignedFile],
      preview: { gate: (count) => (count === 1 ? gate : undefined) },
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-21')
    await openTracks(user, row)
    await user.click(
      within(row).getByRole('button', { name: 'Play preview of track 1 (untagged)' }),
    )
    await waitFor(() =>
      expect(calls(fetchMock, '/tracks/1/audio?describe=1', 'GET')).toHaveLength(1),
    )
    const [read] = calls(fetchMock, '/tracks/1/audio?describe=1', 'GET')
    const signal = (read?.[1] as RequestInit | undefined)?.signal
    expect(signal?.aborted).toBe(false)

    await user.click(within(row).getByLabelText('Language for track 1'))
    await user.click(await screen.findByRole('option', { name: 'Polish (pol)' }))

    // The assignment ends the session, so the server must stop transcoding the
    // window nobody asked for any more.
    await waitFor(() => expect(signal?.aborted).toBe(true))
    release()
    expect(within(row).queryByTestId('donor-preview-player-1')).toBeNull()
    expect(pageAudio().paused).toBe(true)
  })

  it('reports a refused autoplay instead of staying on loading', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [readyFile] }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    await openTracks(user, row)
    // This one case stubs the element: the shared harness always resolves play.
    vi.spyOn(pageAudio(), 'play').mockRejectedValue(
      new DOMException('play() refused', 'NotAllowedError'),
    )

    await user.click(within(row).getByRole('button', { name: 'Play preview of track 1 (pl)' }))

    const alert = await within(row).findByTestId('donor-preview-error-1')
    expect(alert).toHaveTextContent('Playback could not start; press play again.')
    // The live region stays mounted but is silent, so the alert is not spoken twice.
    expect(within(row).getByTestId('donor-preview-status-1').textContent).toBe('')
  })

  it('ignores a stale media error from the previous src when another track opens', async () => {
    let release: () => void = () => {}
    const gate = new Promise<void>((resolve) => {
      release = resolve
    })
    const fetchMock = donorsFetch({
      files: [readyFile],
      preview: { gate: (count) => (count === 2 ? gate : undefined) },
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    await openTracks(user, row)
    await user.click(within(row).getByRole('button', { name: 'Play preview of track 1 (pl)' }))
    const audio = pageAudio()
    await waitFor(() => expect(audio.getAttribute('src')).toContain('/tracks/1/audio'))
    fireEvent.playing(audio)

    await user.click(within(row).getByRole('button', { name: 'Play preview of track 2 (en)' }))
    await waitFor(() =>
      expect(calls(fetchMock, '/tracks/2/audio?describe=1', 'GET')).toHaveLength(1),
    )
    // Track 1's src is still attached: its failure is not track 2's.
    fireEvent.error(audio)
    release()

    await waitFor(() => expect(audio.getAttribute('src')).toContain('/tracks/2/audio'))
    expect(within(row).queryByTestId('donor-preview-error-2')).not.toBeInTheDocument()
    fireEvent.playing(audio)
    expect(
      within(row).getByRole('slider', { name: 'Seek within preview of track 2 (en)' }),
    ).toBeEnabled()
    expect(
      within(row).getByRole('button', { name: 'Pause preview of track 2 (en)' }),
    ).toBeInTheDocument()
  })

  it('aborts the held descriptor and releases the element when the provider unmounts', async () => {
    let release: () => void = () => {}
    const gate = new Promise<void>((resolve) => {
      release = resolve
    })
    const fetchMock = donorsFetch({
      files: [readyFile],
      preview: { gate: (count) => (count === 2 ? gate : undefined) },
    })
    vi.stubGlobal('fetch', fetchMock)

    // No player row is mounted here, so only the provider's own cleanup can
    // cancel the in-flight window: the row's `stop` never runs.
    function BarePreview() {
      const { open } = useDonorPreview()
      return (
        <>
          <button onClick={() => open(7, 1, 0)}>open first</button>
          <button onClick={() => open(7, 1, 30_000)}>open second</button>
        </>
      )
    }

    const user = userEvent.setup()
    const view = renderWithProviders(
      <DonorPreviewProvider>
        <BarePreview />
      </DonorPreviewProvider>,
    )
    const audio = pageAudio()
    await user.click(screen.getByRole('button', { name: 'open first' }))
    await waitFor(() => expect(audio.getAttribute('src')).toContain('from_ms=0'))
    expect(audio.paused).toBe(false)

    await user.click(screen.getByRole('button', { name: 'open second' }))
    await waitFor(() =>
      expect(calls(fetchMock, '/tracks/1/audio?describe=1', 'GET')).toHaveLength(2),
    )
    const held = calls(fetchMock, '/tracks/1/audio?describe=1', 'GET')[1]
    const signal = (held?.[1] as RequestInit | undefined)?.signal
    expect(signal?.aborted).toBe(false)

    // A route change disposes the provider: the descriptor outliving the page
    // would keep the server transcoding for an excerpt nobody can hear.
    view.unmount()

    expect(signal?.aborted).toBe(true)
    expect(audio.paused).toBe(true)
    expect(audio.getAttribute('src')).toBeNull()
    release()
  })

  it('keeps focus on the shift and scrub controls while a new window loads', async () => {
    let hold = false
    let release: () => void = () => {}
    let gate: Promise<void> = Promise.resolve()
    const fetchMock = donorsFetch({
      files: [readyFile],
      preview: {
        trackMs: 120_000,
        gate: () => (hold ? gate : undefined),
      },
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    await openTracks(user, row)
    await user.click(within(row).getByRole('button', { name: 'Play preview of track 1 (pl)' }))
    const audio = pageAudio()
    await waitFor(() => expect(audio.getAttribute('src')).toContain('/tracks/1/audio'))
    fireEvent.playing(audio)

    // The next window is held open: the row must stay mounted, busy and focused.
    hold = true
    gate = new Promise<void>((resolve) => {
      release = resolve
    })
    const forward = within(row).getByRole('button', { name: 'Forward 30 seconds' })
    forward.focus()
    expect(forward).toHaveFocus()
    // Keyboard activation of the focused control, which is what the review
    // reported: the loading state must not disable the node under the caret.
    fireEvent.click(forward)

    expect(within(row).getByTestId('donor-preview-status-1')).toHaveAttribute('role', 'status')
    expect(forward).not.toHaveAttribute('disabled')
    expect(forward).toHaveAttribute('aria-disabled', 'true')
    expect(forward).toHaveFocus()

    // The descriptor lands while the element is still starting: `READY` keeps
    // the phase at "loading" but now knows the track length, so this is the
    // window where a second press must be refused by the handler.
    release()
    await waitFor(() => expect(audio.getAttribute('src')).toContain('from_ms=30000'))
    expect(within(row).getByTestId('donor-preview-status-1')).toHaveAttribute('role', 'status')

    fireEvent.click(forward)
    expect(forward).toHaveFocus()
    expect(forward).toHaveAttribute('aria-disabled', 'true')
    expect(calls(fetchMock, '/tracks/1/audio?describe=1', 'GET')).toHaveLength(2)

    // The scrub control is the other way focus is dropped while loading.
    Object.defineProperty(audio, 'seekable', {
      configurable: true,
      value: { length: 0, start: () => 0, end: () => 0 },
    })
    const slider = within(row).getByRole('slider', {
      name: 'Seek within preview of track 1 (pl)',
    })
    slider.focus()
    expect(slider).toHaveFocus()
    fireEvent.change(slider, { target: { value: '6000' } })
    expect(slider).toHaveFocus()
    expect(slider).not.toHaveAttribute('disabled')
    expect(slider).toHaveAttribute('aria-disabled', 'true')
    expect(calls(fetchMock, '/tracks/1/audio?describe=1', 'GET')).toHaveLength(2)

    // Playback started: the same controls answer again.
    fireEvent.playing(audio)
    hold = false
    fireEvent.click(forward)
    await waitFor(() => expect(audio.getAttribute('src')).toContain('from_ms=60000'))
  })
})


describe('match correction (#542)', () => {
  it('offers Change match on a matched pending row and shows the current match', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [episodeReadyFile] }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-5')
    // The old state gate refused a ready row; every pending row can correct.
    const menu = await openRowMenu(user, row)
    await user.click(within(menu).getByRole('menuitem', { name: 'Change match' }))

    const current = within(row).getByTestId('current-match')
    expect(current).toHaveTextContent('Show S01E02')
    expect(current).toHaveTextContent('Matched automatically by TMDB id.')
    expect(within(row).getByPlaceholderText(/Search the arr library/)).toBeInTheDocument()
    // The arr re-parse stays reachable in the same panel, alongside the manual
    // pick: either route can replace a stale identity.
    expect(
      within(row).getByRole('button', { name: /Identify with arr/ }),
    ).toBeInTheDocument()
  })

  it('replaces the automatic match from the menu', async () => {
    const fetchMock = donorsFetch({
      files: [readyFile],
      librarySearch: {
        default: [
          {
            id: 88,
            title: 'Minions and Monsters: Rise of Gru',
            year: 2022,
            media_type: 'movie',
            original_language_iso2: 'en',
          },
        ],
        specials: [],
      },
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    await chooseRowAction(user, row, 'Change match')
    await user.type(within(row).getByPlaceholderText(/Search the arr library/), 'rise')
    const hit = await within(row).findByRole(
      'button',
      { name: /Rise of Gru/i },
      { timeout: 2000 },
    )
    await user.click(hit)

    await waitFor(() => expect(calls(fetchMock, '/api/queue/7/match', 'POST')).toHaveLength(1))
    const [call] = calls(fetchMock, '/api/queue/7/match', 'POST')
    expect(JSON.parse(String((call[1] as RequestInit).body))).toMatchObject({
      library_cache_id: 88,
    })
  })

  it('keeps the arr identify path on a parked multi row', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [multiEpisodeFile] }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-34')
    await chooseRowAction(user, row, 'Identify / search library')
    // A legacy flag-only multi row is cleared by a re-parse, so the arr path
    // stays reachable; the manual search is offered alongside it.
    expect(within(row).getByRole('button', { name: /Identify with arr/ })).toBeInTheDocument()
    expect(within(row).getByPlaceholderText(/Search the arr library/)).toBeInTheDocument()
  })

  it('hides Change match once the row is extracting', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [approvedFile] }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-13')
    const menu = await openRowMenu(user, row)
    expect(
      within(menu).queryByRole('menuitem', { name: 'Change match' }),
    ).not.toBeInTheDocument()
    expect(
      within(menu).queryByRole('menuitem', { name: /search library/i }),
    ).not.toBeInTheDocument()
  })
})

describe('Donor Queue filters (#543)', () => {
  it('filters by series and title from the URL and shows the count', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [readyFile, episodeReadyFile] }))
    renderWithProviders(<DonorsPage />, { route: '/donors?media=series&title=Show' })

    await screen.findByTestId('donor-item-5')
    // The movie row does not answer the series+title composition.
    await waitFor(() => expect(screen.queryByTestId('donor-item-7')).not.toBeInTheDocument())
    expect(screen.getByTestId('queue-filter-count')).toHaveTextContent('Showing 1 of 2')
  })

  it('removes a filter chip and restores the rows', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [readyFile, episodeReadyFile] }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors?media=series' })

    await screen.findByTestId('donor-item-5')
    await waitFor(() => expect(screen.queryByTestId('donor-item-7')).not.toBeInTheDocument())
    expect(screen.getByTestId('queue-filter-count')).toHaveTextContent('Showing 1 of 2')

    await user.click(
      screen.getByRole('button', { name: 'Remove filter Media: Series (Sonarr target)' }),
    )

    await screen.findByTestId('donor-item-7')
    expect(screen.getByTestId('donor-item-5')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Remove filter Media/ })).toBeNull()
    await waitFor(() =>
      expect(screen.getByTestId('queue-filter-count')).toHaveTextContent('Showing 2 of 2'),
    )
  })

  it('keeps a space typed into the title field', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [readyFile, episodeReadyFile] }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    await screen.findByTestId('donor-item-7')
    const field = screen.getByLabelText('Title')
    await user.type(field, 'Minions and')

    // The space survives the round trip through the URL, so the controlled
    // field is not reset mid-word...
    expect(field).toHaveValue('Minions and')
    // ...and the row matches the phrase, not the space-less "Minionsand".
    await waitFor(() => expect(screen.queryByTestId('donor-item-5')).not.toBeInTheDocument())
    expect(screen.getByTestId('donor-item-7')).toBeInTheDocument()
    expect(screen.getByTestId('queue-filter-count')).toHaveTextContent('Showing 1 of 2')
  })
})

describe('Donor Queue selection and bulk actions', () => {
  it('select-all covers the filtered rows and names the count', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [readyFile, episodeReadyFile] }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    await screen.findByTestId('donor-item-7')
    const selectAll = screen.getByTestId('queue-select-all')
    expect(selectAll).toHaveAttribute('aria-label', 'Select all 2 selectable filtered rows')

    await user.click(selectAll)

    await waitFor(() =>
      expect(screen.getByTestId('bulk-selection-count')).toHaveTextContent('2 selected rows'),
    )
    expect(screen.getByTestId('bulk-action-approve')).toHaveTextContent('Approve 2 filtered rows')
  })

  it('the header checkbox is indeterminate for a partial selection', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [readyFile, episodeReadyFile] }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    await screen.findByTestId('donor-item-7')
    await user.click(screen.getByRole('checkbox', { name: 'Select Minions and Monsters (2026)' }))

    const selectAll = screen.getByTestId('queue-select-all') as HTMLInputElement
    expect(selectAll.indeterminate).toBe(true)
    expect(selectAll).not.toBeChecked()
    expect(screen.getByTestId('bulk-selection-count')).toHaveTextContent('1 selected row')
  })

  it('clearing a filter keeps the selected ids and reports hidden ones', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [readyFile, episodeReadyFile] }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    await screen.findByTestId('donor-item-7')
    await user.click(screen.getByTestId('queue-select-all'))
    await screen.findByTestId('bulk-selection-count')

    // Narrow the list to the series row: the selected movie id is now hidden
    // but must stay selected, and the bar must say so.
    await user.selectOptions(screen.getByLabelText('Media'), 'series')

    await waitFor(() =>
      expect(screen.getByTestId('bulk-hidden-selected')).toHaveTextContent(
        '1 selected row is hidden by the current filters.',
      ),
    )
    expect(screen.getByTestId('bulk-selection-count')).toHaveTextContent('2 selected rows')
    // The action still covers the hidden movie: the selection, not the filter,
    // is what a bulk action acts on.
    expect(screen.getByTestId('bulk-action-approve')).toHaveTextContent('Approve 2 selected rows')

    await user.click(screen.getByRole('button', { name: 'Clear filters' }))

    await waitFor(() =>
      expect(screen.queryByTestId('bulk-hidden-selected')).not.toBeInTheDocument(),
    )
    expect(screen.getByTestId('bulk-selection-count')).toHaveTextContent('2 selected rows')
  })

  it('bulk approve sends one row per selected donor and reports each outcome', async () => {
    const fetchMock = donorsFetch({
      files: [readyFile, episodeReadyFile],
      // The approved row leaves the pending listing the refetch reads.
      filesAfterApprove: [episodeReadyFile],
      bulkApprove: () => ({
        body: {
          results: [
            { id: 7, outcome: 'applied', status: 'extracting' },
            {
              id: 5,
              outcome: 'skipped',
              reason: 'donor track 1 has no language tag; choose one',
            },
          ],
        },
      }),
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    await screen.findByTestId('donor-item-7')
    await user.click(screen.getByTestId('queue-select-all'))
    await user.click(screen.getByTestId('bulk-action-approve'))

    const posts = calls(fetchMock, '/api/queue/bulk/approve', 'POST')
    expect(posts).toHaveLength(1)
    const body = JSON.parse(String(posts[0][1]?.body)) as {
      rows: Array<{
        id: number
        tracks: Array<{ stream_index: number; lang_iso2: string; language_confirmed: boolean }>
      }>
    }
    expect(body.rows.map((row) => row.id)).toEqual([7, 5])
    expect(body.rows[0].tracks).toEqual([
      { stream_index: 1, lang_iso2: 'pl', language_confirmed: false },
    ])

    // One entry per row, the skip carrying the server's own sentence, and no
    // toast: the panel is the report.
    await waitFor(() =>
      expect(screen.getByTestId('bulk-result-summary')).toHaveTextContent(
        'Approve: 1 applied, 1 skipped, 0 failed.',
      ),
    )
    expect(screen.getByTestId('bulk-result-5')).toHaveTextContent(
      'donor track 1 has no language tag; choose one',
    )

    // The applied row left the pending list and the selection; the skipped one
    // stayed selected and the panel stayed up.
    await waitFor(() =>
      expect(screen.getByTestId('bulk-selection-count')).toHaveTextContent('1 selected row'),
    )
    expect(screen.queryByTestId('donor-item-7')).not.toBeInTheDocument()
    expect(screen.getByTestId('bulk-result-panel')).toBeInTheDocument()

    await user.click(within(screen.getByTestId('bulk-result-panel')).getByRole('button', { name: 'Dismiss' }))
    expect(screen.queryByTestId('bulk-result-panel')).not.toBeInTheDocument()
  })

  it('bulk reject confirms once and reports per row', async () => {
    const fetchMock = donorsFetch({
      files: [readyFile, episodeReadyFile],
      bulkIds: (_path, ids) => ({
        body: {
          results: ids.map((id) => ({ id, outcome: 'applied', status: 'ignored' })),
        },
      }),
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    await screen.findByTestId('donor-item-7')
    await user.click(screen.getByTestId('queue-select-all'))
    await user.click(screen.getByTestId('bulk-action-reject'))

    expect(screen.getByRole('heading', { name: 'Reject 2 donors?' })).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Reject 2 donors' }))

    const posts = calls(fetchMock, '/api/queue/bulk/reject', 'POST')
    expect(posts).toHaveLength(1)
    expect(JSON.parse(String(posts[0][1]?.body))).toEqual({ ids: [7, 5] })
    await waitFor(() =>
      expect(screen.getByTestId('bulk-result-summary')).toHaveTextContent(
        'Reject: 2 applied, 0 skipped, 0 failed.',
      ),
    )
    // Every applied row left the selection, so the bar is gone.
    await waitFor(() => expect(screen.queryByTestId('bulk-action-bar')).not.toBeInTheDocument())
  })

  it('previews track 1 as Polish, skips tagged rows and applies the plan', async () => {
    const frenchFile = {
      ...readyFile,
      path: '/watch/French 2026.mkv',
      filename: 'French 2026.mkv',
      candidate: {
        ...readyCandidate,
        id: 41,
        library_title: 'French Film',
        tracks: [{ ...readyCandidate.tracks[0], language: 'fr', language_raw: 'fra' }],
      },
    }
    const fetchMock = donorsFetch({
      files: [readyFile, untaggedFile, frenchFile],
      bulkLanguagePreview: (body) => ({
        body: {
          rows: [
            {
              id: 7,
              title: 'Minions and Monsters',
              filename: readyFile.filename,
              stream_index: 1,
              current_language: 'pl',
              language: body.language,
              apply: false,
              code: 'already_tagged',
              detail: 'track 1 is already tagged pl',
            },
            {
              id: 21,
              title: 'Untagged',
              filename: untaggedFile.filename,
              stream_index: 1,
              current_language: '',
              language: body.language,
              apply: true,
            },
            {
              id: 41,
              title: 'French Film',
              filename: frenchFile.filename,
              stream_index: 1,
              current_language: 'fr',
              language: body.language,
              apply: false,
              code: 'tagged_differently',
              detail: 'track 1 is tagged fr; a bulk set never overwrites a tag',
            },
          ],
          apply: 1,
          skip: 2,
          plan_id: 'bl-1',
          plan_hash: 'sha256:1',
        },
      }),
      bulkLanguageApply: () => ({
        body: { results: [{ id: 21, outcome: 'applied', status: 'pending_approval' }] },
      }),
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    await screen.findByTestId('donor-item-7')
    await user.click(screen.getByTestId('queue-select-all'))
    await user.click(screen.getByTestId('bulk-action-language'))

    // The track select is the union of the captured rows, not the page's
    // current selection.
    expect(screen.getByLabelText('Track')).toHaveValue('1')
    expect(screen.getByRole('option', { name: 'Track 1 — 3 of 3 rows' })).toBeInTheDocument()

    await user.click(screen.getByRole('combobox', { name: 'Language for the bulk set' }))
    await user.click(await screen.findByRole('option', { name: 'Polish (pol)' }))
    await user.click(screen.getByRole('button', { name: 'Preview' }))

    const previews = calls(fetchMock, '/api/queue/bulk/language/preview', 'POST')
    expect(previews).toHaveLength(1)
    expect(JSON.parse(String(previews[0][1]?.body))).toEqual({
      ids: [7, 21, 41],
      stream_index: 1,
      language: 'pl',
    })

    // One row per captured donor, with the server's own skip sentence.
    expect(screen.getByTestId('bulk-language-row-7')).toHaveTextContent(
      'Skipped — track 1 is already tagged pl',
    )
    expect(screen.getByTestId('bulk-language-row-41')).toHaveTextContent(
      'Skipped — track 1 is tagged fr; a bulk set never overwrites a tag',
    )
    expect(screen.getByTestId('bulk-language-row-21')).toHaveTextContent('Will apply')
    expect(screen.getByTestId('bulk-language-summary')).toHaveTextContent('1 will apply, 2 skipped')

    await user.click(screen.getByRole('button', { name: 'Apply plan' }))
    expect(
      screen.getByRole('heading', { name: 'Set track 1 to Polish on 1 donor?' }),
    ).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Set language' }))

    const applies = calls(fetchMock, '/api/queue/bulk/language/apply', 'POST')
    expect(applies).toHaveLength(1)
    expect(JSON.parse(String(applies[0][1]?.body))).toEqual({
      plan_id: 'bl-1',
      plan_hash: 'sha256:1',
      confirm: true,
    })

    // The dialog closes; the page's result panel keeps the per-row outcome.
    await waitFor(() =>
      expect(screen.getByTestId('bulk-result-summary')).toHaveTextContent(
        'Set language: 1 applied, 0 skipped, 0 failed.',
      ),
    )
    expect(screen.queryByRole('heading', { name: /Set track 1 to Polish/ })).not.toBeInTheDocument()
  })

  it('a stale language plan re-previews instead of writing', async () => {
    const fetchMock = donorsFetch({
      files: [untaggedFile],
      bulkLanguagePreview: (body) => ({
        body: {
          rows: [
            {
              id: 21,
              title: 'Untagged',
              filename: untaggedFile.filename,
              stream_index: 1,
              current_language: '',
              language: body.language,
              apply: true,
            },
          ],
          apply: 1,
          skip: 0,
          plan_id: 'bl-stale',
          plan_hash: 'sha256:stale',
        },
      }),
      bulkLanguageApply: () => ({
        body: { error: 'the queue changed since the preview; preview again', code: 'stale_plan' },
        status: 409,
      }),
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    await screen.findByTestId('donor-item-21')
    await user.click(screen.getByTestId('queue-select-all'))
    await user.click(screen.getByTestId('bulk-action-language'))
    await user.click(screen.getByRole('combobox', { name: 'Language for the bulk set' }))
    await user.click(await screen.findByRole('option', { name: 'Polish (pol)' }))
    await user.click(screen.getByRole('button', { name: 'Preview' }))
    await screen.findByTestId('bulk-language-row-21')

    await user.click(screen.getByRole('button', { name: 'Apply plan' }))
    await user.click(screen.getByRole('button', { name: 'Set language' }))

    // The server's sentence is shown and the plan is probed again; no result
    // panel appears because nothing was written.
    await waitFor(() =>
      expect(calls(fetchMock, '/api/queue/bulk/language/preview', 'POST')).toHaveLength(2),
    )
    expect(screen.getByText(/the queue changed since the preview; preview again/)).toBeInTheDocument()
    expect(screen.queryByTestId('bulk-result-panel')).not.toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: /Set track 1 to Polish/ })).not.toBeInTheDocument()
  })
})
