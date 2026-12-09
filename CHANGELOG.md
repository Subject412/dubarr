# Changelog

All notable changes to Dubarr are recorded here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project is
pre-1.0, so it follows the 0.x reading of
[Semantic Versioning](https://semver.org/spec/v2.0.0.html) — see
[docs/RELEASING.md](docs/RELEASING.md) for what a minor and patch release may
change.

## [0.11.0] - 2026-12-09

### Sync

- **Short clips no longer fail under Maximum accuracy.** A film shorter than one
  dense window runs the ordinary six-checkpoint plan and records
  `analysis_fallback: dense-plan-short` instead of failing the job.
- **New installs start at Maximum accuracy, with cut handling on.** A fresh
  install seeds `sync.strategy` with the `maximum_accuracy` preset — waveform
  plus MFCC below confidence 0.15, and piecewise sync enabled — so a cut dub is
  segmented instead of receiving one compromise offset. Existing installs keep
  their stored strategy byte for byte; nothing is migrated or rewritten. Expect
  denser analysis and more films landing in Needs a hand, which is the feature
  working.
- **Balanced remains the previous release's section** and is still selectable;
  Fast and Balanced leave piecewise off.

### Extraction

- **Vault files are real Matroska.** After extraction the track is wrapped into a
  Matroska container with a copy operation (`ffmpeg -c copy`), so the audio is
  never re-encoded and a `.mka` in the vault actually is a Matroska file. Files
  written by earlier versions stay raw elementary streams under `.mka` and are
  not rewritten; readers keep accepting both shapes (ADR-0029, #242).
- **New extractions record the measured packet-span length** in
  `audio_tracks.duration_ms`; existing rows keep the old bitrate estimate until
  the track is replaced or re-extracted, with no backfill.

### Donors

- **A donor track can be heard before it is named.** Every audio track of a
  pending donor row carries a Play control that streams a bounded 30 s excerpt
  of that track, with ±30 s window shifts and the server's refusal shown inline.
  The preview is a read-only GET: it never writes the donor, the vault or the
  queue row, and language picks and row removal stop playback (#467).

### Sync and mux

- **A job can be withdrawn before it runs.** `POST /api/sync/jobs/{id}/cancel`
  accepts a `queued` or `held` job as well as one in review, and the Mux Queue
  offers Cancel on those rows. An operator cancel records its own reason, so
  History no longer says the import approval was rejected (#500, #508, #519).
- **The Studio and the mux refuse a pair that cannot be right.** A vault track
  and library target from different titles, a language the target already
  carries, and a reference-only track used as a dub source are all refused with
  a named 409 — at create, at Publish and at the mux itself (#498, #501, #507).
- **The measured tempo is cross-checked against the containers.** The donor
  video's frame rate is recorded at ingest, so ADR-0032's snap/keep/fail
  decision actually runs; rates outside 1–240 fps are treated as unknown
  (#509).
- **A failed ffmpeg or mkvmerge step reports the real cause.** The stored error
  keeps the meaningful end of the tool output (bounded, redacted) instead of
  only the first banner line (#496).
- The Sync panel renders `Tag gate: enforced` as a constant rather than reading
  the retired `enforce_tag_filter` key (#504).

### Donors and the queue

- **A rejected donor is recoverable.** Rejection is a declared move to
  `pending_approval` again, the Donors page shows a Rejected group with a
  Restore action, and the file stays visible while it exists (#503).
- **A target with no audio is refused before the donor is consumed.** Approval,
  auto-accept and the upgrade preview probe the matched file and answer a named
  409 for a video-only target (#516).
- **Two donors for one language can no longer collide.** Approvals are serialised
  on the vault member key and re-read the vault after checking what a rival is
  extracting; the second donor waits and stays pending instead of becoming a
  failed extraction (#514).
- **Automatic mode no longer strands a post-switch donor.** The retry matcher
  offers a freshly matched row to the auto-accept gate when the row was created
  after the current `automatic` setting was written; pre-switch backlog stays
  matched-only (ADR-0026 amendment, #497).
- **One contract for the force override.** Approve refuses a force request with
  the Studio's 409 instead of answering 200 and dropping it, and reopening a
  row clears stale force intent (#506).
- **A vault file that vanished is never approved as a reuse.** Approval, the
  upgrade preview and job creation refuse with the language, path and the
  Replace action, and the donor listing flags `reuse_vault_file_missing` (#512).
- The donor card's settings link, both-failed arr wording, empty-policy sentence
  and freshness text are corrected, and the audio preview harness, argv
  assertion and live region are tightened (#482, #483).

### Vault

- **Missing files are visible.** Vault items, set members and anomalies carry a
  `missing` flag, the Vault page badges the row, adds a summary line and a
  "Missing files" section, and Organise reports `missing_file` instead of
  "unchanged". Replacing a track whose old file is already gone publishes the
  new bytes, skips the Trash move it cannot perform and audits
  `old_file_missing` (#512).
- **Reference-only tracks are marked everywhere.** `track_role` is exposed, the
  Studio selector disables a reference track with "reference only — not a mux
  source", and the Vault page badges it (#520).
- An already-organised vault now says "Nothing would move or be rewritten, so
  there is nothing to apply." instead of asking for a preview that never changes
  (#518).

### Settings

- **No accepted value can fail a job later.** Checkpoint positions are 1–99,
  need at least two distinct entries and may not repeat; `max_offset_sec` is
  1–3600 — one shared validator serves both the analyser and the settings API
  (#510, #515).
- **Two dead keys are retired.** `sync.defaults.preview_window_sec` and
  `languages.policy.export_mode` are gone from the API, defaults and UI; a stored
  row is served without them and a write that sends them is a 400 naming the key
  (#502, #505).
- **The store folder can no longer live inside the watch tree.** `output_dir`
  and `work_dir` are refused there at save time, and the mux repeats the
  canonical check, so a separate-mode mux cannot re-ingest its own output as a
  donor (#513).
- **Clearing a numeric field no longer saves a blank.** The field shows "… is
  required", restores the stored value on blur and can never save a silent 0
  (#492).

### Audio transcoding

- **A default Opus rule works on ordinary 5.1(side) material.** The layout is
  normalised to the codec's canonical layout for the probed channel count in the
  same pass; a layout with no Opus equivalent fails with a readable message.
  Both the single-pass and the segmented render path are covered (#495).
- **A new rule starts disabled**, and a rule with no conditions shows an inline
  "matches every track" warning. The layout list is filtered per codec (#494).

### Security and API

- Security headers on the SPA and the API (CSP with a hash-pinned inline theme
  script, `nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy`,
  `Permissions-Policy`); `no-store` on the authenticated JSON that lacked it;
  a same-origin gate on the two state-changing GETs and `SameSite=Strict`
  session cookies; a cached, single-flight health probe; and a login throttle
  (5 failures, doubling lock up to 15 minutes, `Retry-After`, audit lines) whose
  writes survive a client disconnect (#488, #489, #490, #491, #499).
- A deleted arr connection now disables its instance and its library: health says
  `enabled:false, configured:false`, and the library pages, search, matching,
  approval, Studio creation and mux target lookup stop using it (#511).
- A library `page` whose offset would overflow returns an empty page instead of
  page 1 (#517).
- **Create token** is guarded against a double submit and an empty name now shows
  a visible error (#493).

### Upgrade notes

- **Migration 0023 adds `login_throttle`** (additive, applied automatically on
  start). No existing data is rewritten.
- **Two settings keys are retired.** `preview_window_sec` and `export_mode` are
  stripped from a served row and refused on write; remove them from any scripted
  settings payload.
- **`output_dir` or `work_dir` inside the watch folder is now a 400.** Move the
  output outside the watch tree.
- **A refused force override is now a 409 on approve**, matching the Studio
  route.
- **Deleting an arr connection disables that library** until a connection is
  configured again; previously the instance stayed enabled and muxable.
- **Approval refuses a target with no audio, a reference-only reuse, a missing
  vault file and a same-language extraction in flight** with named 409s.

## [0.10.0] - 2026-12-01

A release about the other half of the library: donor files that belong to a
series are no longer a dead end.

### Donors

- **Series donors are processed.** A dropped episode file is matched to its
  episode coordinate, approved, extracted into the Audio Vault under the
  series/season template and given a sync job — the path a movie donor already
  took. It used to read *"Series donors are not yet supported. This file stays in
  the queue; reject it to clear it."* and stay there.
- **Multi-episode donors have their own state.** A file naming more than one
  episode (`S01E01E02`, a season pack) cannot be muxed into one target: it stays
  parked, shows every parsed number, and is refused at approve/upgrade before any
  work starts.
- **The manual library search takes a coordinate**: `Title S01E02`,
  `Title.S01E02` or `TitleS01E01` pins the search to that episode, which is the
  way past the 20-row cap to the season-1 row. Needed because Sonarr's parse of a
  localised title returns no candidates at all.
- **Auto-accept is unchanged and still movie-only.** An exact episode match waits
  for the operator (ADR-0026, amended to say so).

No migration: the queue's status vocabulary and the cached `media_type` already
covered episodes, and the new state is a projection rather than a stored status.

### Extraction

- **A complete extraction is no longer refused for being "short".** The duration
  guard compared the donor's duration against a *bitrate estimate* of the
  extracted file — for raw elementary streams (`mkvextract` writes ADTS, not
  Matroska) that estimate can be 15 s off a ten-minute track, so a correct
  extraction failed. The guard now measures the extracted audio from its packet
  timings; the tolerance, the extraction command and the bytes written to the
  vault are unchanged, and a genuinely truncated extraction is still rejected.

### Tooling

- **CI rejects a stale or hand-made SPA bundle.** The committed `backend/web` is
  what the Go binary embeds, so the frontend job now clears the emitted paths,
  builds, and fails if the result differs from what is committed — naming every
  drifted path.

### Known limits

- A full dub that shares no language with the target still cannot be proven by
  the sync engine and stays refused (`out_of_range`) rather than muxed; that is
  the evidence rule, not a media-type limit.
- The vault row still records the bitrate-estimated duration and stores raw ADTS
  under a `.mka` extension (#242), and the image's `mkvmerge` 74 fails to parse
  identification JSON for one donor that v103 handles (#243).

## [0.9.0] - 2026-11-30

A release about the library telling the truth: monitored means what Radarr and
Sonarr mean by it, and each of them is configured on its own card.

### Upgrade notes — read these two

- **Monitored is read at its own level.** An episode row now carries the
  episode's flag, and the series' flag travels separately. The next sync after
  upgrading rewrites every episode row; until it runs, statuses read as they did
  before. Migration `0015` backfills the series flag, so nothing is lost.
- **The \*arr options card is gone.** Its poll interval moved into
  **Radarr** and **Sonarr**, each with its own cadence, and a saved value is
  kept — an install that chose 60 s still polls at 60 s.

### Library

- **A series is ready when its monitored episodes are.** Eight monitored,
  eligible episodes plus three unmonitored specials now read **Ready**, "8 of 8
  ready", not Partial over eleven. Unmonitored episodes never contribute to the
  readiness count.
- **Nothing monitored** is its own state: a series whose every episode is off in
  Sonarr says so instead of reading Partial or No file.
- **Hide unmonitored episodes** and **Hide unmonitored movies** (both on by
  default, one per product) decide what the lists show. What is hidden is said
  out loud — "3 unmonitored episodes hidden", "4 unmonitored movies hidden" —
  and a hidden movie still opens by its id.
- **Titles outside the arr's root folders are named for what they are.** The tab
  that read "No root folder recorded" is now "Outside the arr's root folders",
  with the count, the likely causes and each title's real folder.
- **The library opens on a tab that has titles** instead of whichever root the
  arr lists first.

### Settings

- **Radarr and Sonarr are configured separately**: each card owns its
  connection, its root folders, its polling interval and its monitored filter.
  A legacy `?section=arr.options` link lands on Radarr.
- **Each product polls at its own interval.** The loop wakes at the shorter
  value and passes only the product that is due; the other keeps its rows and
  its last-seen time untouched. Manual Refresh still passes what it names.

### Fixed

- **No milestone placeholders in the UI.** The `M3`/`M5` nav badges, the "M1
  shell" footer and an unused "coming in M…" page are gone.



## [0.8.0] - 2026-11-30

A release about the two queues becoming the normal way through, and about
Dubarr finally showing you what it has done.

### Upgrade notes — read these three

- **Muxing is manual by default.** `mux.options.process_mode` is new and
  defaults to `manual`: analysis finishes, the job parks at **Ready to mux**,
  and the mux runs when you start it in the Mux Queue. Set it to `automatic`
  for the old one-pass behaviour.
- **An untagged donor track must be named.** A track whose language is `und`
  can no longer be approved silently: choose its language first, and that
  language is what the vault stores and the muxed track carries. Changing a
  track that already has a real tag now asks for confirmation.
- **Non-Matroska donors work.** MP4/M4A dubs are extracted with ffmpeg instead
  of failing with "not a valid Matroska file". Matroska donors are unchanged.

### Queues

- **The Donor Queue shows only work that needs you**: pending rows, failed rows
  until you dismiss one, and files that just landed. Finished rows leave on
  refresh; a dismissed failure keeps its error.
- **A language picker on every untagged track**, with the row refetched as you
  type, so the preview is what approval will do.
- **A Mux Queue page** listing every job that has not finished: title,
  language, `offset ± precision`, verdict and what it is waiting for. Start mux
  only where the server would accept it, and a request survives a reload.
- **Sync Studio is the experiment surface**, not the normal path: it names both
  queues, links to the Mux Queue, and shows `Ready to mux` honestly.
- A failed extraction can be requeued over the API, and its refusals arrive as
  conflicts rather than server errors.

### Library

- **Root folders come from Radarr/Sonarr** instead of being typed by hand; the
  pages say plainly that the mounts must match.
- The Audio Library groups tracks per media folder, collapsed by default, and
  drops the SHA-256 and "In place" columns. A row shows a badge only when it
  needs attention.
- **"Open in Radarr/Sonarr" opens the item**, not the product's home page: the
  mirror now stores the title slug (migration `0014`).
- The vault mirrors the arr's folder tree, and a donor is paired to its library
  entry by the arr's own id rather than filename markers.

### History

- **One History page** with two ledgers, **Audio extraction** and **Media
  muxing**, newest first, paged by keyset. It is read-only: start and dismiss
  stay on the queues.
- **Per-file history** on every Radarr/Sonarr detail page.
- Renames and location changes are not Dubarr's history and are not mirrored;
  the page links to the arr for those.

### Fixes

- Vault robustness from the #185 review: no half-written archives, honest
  refusals, and a clear answer when a file disappears mid-job.
- One typed lifecycle per queue and per sync job; a finished row cannot be moved
  again, and the report is written in the same transaction as the status.
- Settings no longer strands you when a link blocks navigation.
- A donor the extractor cannot read reports why, naming the file.


## [0.7.0] - 2026-11-28

A release about the library saying what it means at a glance, and about the
queue picking the obvious match itself.

### Upgrade notes — read these three

- **The Processing Gate is always enforced now.** `enforce_tag_filter` is still
  stored and still defaults to `true`, but it is no longer read, so an install
  that saved `false` starts enforcing its criteria. Clear the tag lists to admit
  everything, or use the per-approval force override (`Allow force tag
  override`).
- **The arr original language is always used.** The "Original language from
  *arr" setting is accepted, still stored, and ignored. New installs also
  default Extra reference languages to `org` instead of `en`.
- **A donor can be matched automatically**, but only when exactly one candidate
  is exact: a movie's title and year, or an episode's title and season/episode.
  Ties and near matches stay unmatched, approval is still required, and an
  automatic match can be replaced with **Change match**.

### Setup and connections

- **Save refuses an unreachable instance.** Saving a Radarr/Sonarr connection
  runs the draft test first, in the setup wizard and in Settings, and nothing is
  persisted when the test fails. Flipping `enabled` with an unchanged URL and a
  blank key still saves without a network call.
- The Sonarr card no longer suggests Radarr's address and port.

### Library

- **Half-ready series read Partial** instead of `Missing target` when some of
  their episodes are eligible.
- **Sync status replaces Eligibility**: Ready, Partial, Waiting for tag and No
  file, on the column, the badges and the filter chips.
- **The TV tab rescans**: every series and episode row has a button. A series
  rescan re-reads all its episodes in one pass rather than one request per
  episode, and a failed re-read is reported instead of claimed as success.
- **Refresh is disabled while a pass runs**, says so on hover, and the page
  follows the pass to its end. A finished Sonarr sync no longer reads `Never
  synced` until you reload the page.
- A missing movie no longer shows `No file` twice.

### Queue

- **Automatic exact match**, at ingest and again after every library sync. It
  records `parse_confidence = exact`, never overwrites a manual match, and never
  picks a tie. The card names how it was matched and offers Change match.
- Retries rotate through unmatched rows, so one permanently unmatchable card
  cannot starve the rest.

### Settings

- The tag section is now **Target selection**, and the Enforce toggle is gone.
- The mux output folder sits next to Output mode and appears only when that mode
  is saved as `separate`; saving it no longer touches unrelated storage paths.
- "Exclude commentary tracks" now explains how a commentary track is detected.

### Documentation

- `GLOSSARY.md` records the library vocabulary, the series **Partial** state and
  **Automatic Match**; ADR-0005 and ADR-0012 note the retired enforce toggle.

## [0.6.1] - 2026-11-28

A patch about paths you could not reach, names that dropped their ids, and two refusals that named the wrong thing.

### Setup

- **The first-run picker no longer refuses every folder.** A fresh install seeds its temp folder under the data directory and creates it at boot, so that folder counted as the only storage root and the Browse button answered "path is outside the configured storage roots" for everything else, including `/media`. The picker is now an admin-only root chooser: it lists any absolute directory, and the configured paths only decide where it opens. Processing paths stay confined to the configured roots (ADR-0024).
- README rewritten for operators: what Dubarr is, Docker and Linux-binary installs, and links to the detail instead of the build essay.

### Settings

- **Naming style** gains **Full (all metadata and IDs)**. Movies render `Title (Year) [Variant Codec Channels] [tmdb imdb]`; episodes use the TVDB id. An absent id takes its bracket group with it, so a name never ends in a dangling `[tmdb]`.
- **An unused arr tag no longer blocks a save.** In REGEX mode the arr criteria are compiled only when the tag source includes arr; the filename criterion is always compiled, because the watch path always runs it. Closes #162.

### Queue

- **A queue row whose target file has vanished reports `missing_target`** and drops the stale reason, instead of telling you to fix a pattern for a file that is gone. The list projects the new status and never writes it back. Closes #160.

## [0.6.0] - 2026-11-28

Mostly a release about **telling the truth**: about what the arrs report, about
what a number on screen means, and about what a control will do when you touch
it. Three of the owner's long-standing complaints — series with no files, a
header count that matched nothing, a Movies tab full of episodes — turned out to
be one habit each: reading a legal "you did not ask for that" as a "no".

### Upgrade notes — read these three

1. **Sonarr 5.x is required.** Dubarr now speaks `/api/v5` (Radarr stays
   `/api/v3`) and does not probe for a version. A Sonarr 3.x instance fails its
   connection test with
   `sonarr: this instance does not serve /api/v5 (404) — dubarr 0.6.0 requires Sonarr 5`.
2. **The first sync after upgrading fills new columns.** `monitored` and the
   audio-language lists are written by the sync, so until one pass completes
   those rows read `monitored: false` and no languages. Nothing is lost; it is
   simply not yet known.
3. **Two settings are gone and two behaviours moved.** `imports.options`
   (editable donor markers) and `mux.options.track_title_in_mkv` (track title)
   are retired: stored values are kept but inert, and a request still sending
   them is refused with the key named. The work folder now defaults to
   `<data>/temp` (existing installs keep what they stored), and fresh installs
   scan the watch folder every **60 s** instead of 10 s.

### Sonarr v5, and the episodes that were never there

- The episode list returns `episodeFile: null` unless the caller asks for it —
  a legal answer meaning "you did not request the file". Dubarr asked for
  neither the sub-resource nor the right version, so every one of ~12 000
  episodes read as "no file" while the movies were fine. The client now requests
  `includeSubresources=episodeFile`, and `arrmock` answers 404 on any other API
  base so a regression fails a test instead of passing quietly.
- ADR-0023 records why there is no version probe: no probe would have caught it,
  because the response was valid for the request that was made.

### Library

- **Audio languages, original language, `monitored` and `available`** now come
  from what the arrs report about the file (`audioStreams[].language`, or the
  legacy `audioLanguages` string), normalised to ISO 639-1 in stream order. A
  language that cannot be resolved is dropped, not guessed.
- `available` means the mirror holds a target path — it does **not** stat the
  disk, and the UI says "No file", never "on disk".
- The header reads `486 movies · 166 series` instead of `12 909 titles cached`
  (that was movies plus one row per episode). The strip and the Series tab now
  derive the number from the same definition.
- The Movies tab reads `/api/library/movies` instead of `/api/library/items`,
  which returned movies and episode rows alike — the cause of both "series under
  Movies" and "every row missing its target". The Kind filter is gone (the tabs
  are the filter) and an Eligibility/Year narrowing now says *"on this page"*
  because that is what it does.
- Closes #127 (a `needs_attention` vault run names the files to inspect) and
  #128.

### Sync

- A short dub now reports the silence it leaves at the end of the film
  (`tail_silence_ms`), with its own row under the job. Closes #129.
- The muxed track is named for its language (`Polish`), not by a configured
  string; a target language mkvmerge cannot resolve writes `und` with the legacy
  `ZZ DUB` title and logs one line, instead of failing the job at the muxer.

### Identify

- Identify was POSTing an endpoint that only accepts GET, so it answered
  `HTTP 405` every time. It now issues `GET {apiBase}/parse?title=…` with the
  release name escaped properly.
- When the parser cannot read a name, identify no longer gives up: it searches
  dubarr's own mirrored library with a bounded term ladder, and mirror matches
  are capped at 0.5 confidence so a parsed hit always outranks them. A failed
  parse with mirror hits returns 200 with `parse.error`; 502 is reserved for a
  failed parse with nothing to offer.
- The dialog distinguishes the two: the amber "could not parse" advice appears
  only when there is no `parse.error`.

### Settings

- **Vault naming** gains `{TmdbId}`, `{TvdbId}` and `{ImdbId}`. An id the mirror
  does not hold renders empty and takes its group with it, so a template gives
  `Title [2024]`, never `Title (0) [2024]`; an id token refuses a padding
  modifier.
- **Naming style** shows "Custom (edited)" as a disabled status instead of a
  choice that did nothing when picked.
- **Checkpoints** are no longer editable percentages: a preset sets them, the
  card reads the stored list back, and a list matching no preset says so instead
  of looking broken. Stored values round-trip untouched.
- **Tag source** is a real choice (`Filename tags` · `*arr metadata` · `Both`)
  with editable criteria. The comment claiming *arr criteria were "stored but
  not applied" had been false since the arr-source path landed; ADR-0017 is
  corrected.
- **Donor markers** (`PL.DUB`, `LEKTOR.PL`, `DUB.PL`) are fixed and labelled a
  fallback until donors are paired by release identity (#130).
- **Languages** are accepted in any form the lookup resolves (`pol`, `polish`,
  `Polish`, `pt-BR`, `deu`) and stored as ISO 639-1. A value that resolves to
  nothing is refused with the forms that would work. A list stored by an older
  version is served back unchanged and refuses *that section's* save until
  corrected — nothing is silently rewritten. The wizard now shows the same help
  and presets as the Settings page.
- **Filename-tag regex**: the mode shows an example the app actually compiles
  (RE2, matched against the filename), a pattern that cannot compile is refused
  on save with the engine's message, and a job already stuck on one says why.
- **Work folder** defaults to `<data>/temp`, is created `0700` on first boot with
  a write probe, and a folder inside the vault is refused — the next organise
  pass would otherwise move staged files out from under a running job.
- The first-run wizard no longer asks a fresh install to choose security options
  (`allowed_hosts`, bind): the one step whose wrong answer can lock the operator
  out belongs on the Settings page, where it is reversible and explained.

### Everything else

- The app wears its own logo — transparent outside the mark, with favicon and
  apple-touch icons.

## [0.5.0] - 2026-11-27

Pre-1.0. The sync engine learned to say how sure it is, to tell a speed drift
from a cut, to run a chosen set of matchers, and to fix a dub that was cut
differently from your copy. Approving a job stopped being a promise the app
could not keep, and the library stopped being a flat list.

Settings, jobs, the library and the Audio Vault all migrate forward on start. One behaviour
change is worth reading twice: **no preset turns the new piecewise sync on**,
not even Maximum accuracy, because a saved preset must never start re-encoding
dub copies behind your back.

### Sync engine

- **Confidence is a z-score** over the whole lag curve, not a fit through three
  numbers, and the peak is interpolated between samples — so a checkpoint now
  reports both how sure it is and how precisely it could place the offset
  (±0.125 ms at 8 kHz). The thresholds live in one table; nothing that was `ok`
  in a 0.4.0 library reclassifies.
- **Drift is separated from a cut** by fitting a line through the checkpoint
  offsets. A high-R² line means the two releases run at different speeds; a
  step means the film was re-cut. A clean drift is corrected in one ffmpeg pass
  with `atempo = 1 − slope/1000` — for 25.000 → 23.976 fps that is exactly
  0.95904 — and the residual offset is scaled by the same factor.
- **You choose which techniques run, and in what order.** Each technique is a
  rule: waveform, or MFCC, fired always or only when an earlier answer was
  below a confidence. Presets are `balanced`, `fast` and `maximum_accuracy`;
  Fast measures fewer checkpoints rather than measuring them worse. A preset
  press writes the technique list and the checkpoint positions in one save, and
  a refused save stores neither.
- **MFCC correlation** as a second matcher behind the same contract. On a
  codec-degraded pair it scores **0.188 quality against the waveform's 0.017**,
  because a spectrally-smeared encode hurts a sample-domain correlator far more
  than a mel-cepstral one. Its z-scores are not on the waveform's scale, so the
  sigma gate became per-technique.
- **Piecewise sync** for a dub that was cut differently: with *Handle films
  with a cut or an inserted scene* enabled, the analysis samples the whole film,
  a split-penalty dynamic program finds the joins, and each part of the dub is
  shifted on its own. The dub copy is re-encoded **once** (lossless when no rule
  asks for anything else) and muxed at zero offset because the track is already
  aligned. A join is only accepted where both neighbouring windows are confident
  and the step clears the floor — otherwise the plan is rejected, nothing is
  transcoded, and the job surfaces for review with the reason. A film with no
  cut stays an ordinary single-offset job.

Two defects were found in review and are worth naming, because both would have
lost audio silently: the segment plan stopped at the last analysed window (the
published track ended ~37.5 s early, and the render check could not see it
because the expected total was built from the truncated plan), and segments were
positioned by concatenation order alone, so a quiet opening — checkpoints below
the quality floor — shifted the whole track earlier while the job recorded a
zero offset. An accepted plan now **tiles the film** (first segment at 0, last at
the film's own duration, interiors contiguous) and a render refuses anything
else with `ErrInvalidPlan`. `TestPiecewiseEndToEndKeepsTailAndHead` proves it on
generated media with real ffmpeg: published 200.005 s against a 200.000 s target,
head marker Δ0 ms, post-join marker Δ1 ms, video stream hash unchanged.

### Workflow

- **Approve records intent.** It no longer asks the tag gate anything — it keeps
  only the four honest refusals (no identity match, no target file, unreadable
  target folder, no donor) and lets extraction run. The sync job is created where
  the track finally exists, as `queued` when the pair is eligible or `held` with
  a reason (`waiting_for_tags`, `missing_target`, `target_changed`,
  `cancelled_by_rejection`). Release is a projection at every epoch — each arr
  sync pass, after a rescan, once at boot, and again when a worker claims the
  job — so a held job promotes itself the moment its tags arrive. Migration 0008
  rebuilds `sync_mux_jobs` for the new states and is tested against a populated
  pre-0008 database.
- A practical consequence: an ineligible film no longer blocks **extraction**,
  so the expensive half of the work happens while the pair waits for tags.

### Library

- **Series, seasons and episodes.** The library was a flat list of files, which
  is fine for films and useless for television. Five read endpoints now serve the
  hierarchy with one aggregate query per level and no N+1: films, series (with
  season and episode counts and the **worst** eligibility in the tree, so one
  unprocessable episode surfaces at the series level), a series, its seasons with
  `percent_of_episodes`, and a season's episodes with paging. A season too long
  to show at once is paged and says so rather than silently ending. Migration
  0009 adds the three indexes the drill-down and search need.
- The flat `/api/library/items` view is unchanged.

### Vault

- **Organise the Audio Vault with arr-style templates.** Film, episode and
  season-folder patterns you can read, a preview that writes nothing, and an
  apply that is the only thing that ever moves a file. When a plan has a
  conflict there is no plan to submit; when a file changed since the preview the
  apply refuses (`stale_plan`) instead of moving the wrong thing. Preflight
  refuses a swap, a destination outside the vault, a cross-device move or an
  occupied destination *before* touching anything. The apply itself is three
  phases — create parents, rename (undone in reverse on the first error), then a
  single transaction of guarded `UPDATE … WHERE file_path = <source>` with audit
  rows; if a rename-back also fails it reconciles the database to whichever path
  exists and records a run that needs attention, listing the paths to inspect.
  No file is ever deleted or rewritten: the only removals target directories the
  request itself created, deepest first, and only while empty. Migration 0010
  adds the two audit tables.
- A template that would produce `….mka.pl.mka`, a reserved name, or a stem over
  200 bytes is refused when you type it, against the field that caused it.

### Upgrade notes

- **Nothing to migrate by hand.** Settings rows load unchanged; missing keys are
  served with their defaults. Migrations 0008, 0009 and 0010 run on start.
- **Piecewise sync is off** until you turn it on, in every preset.
- **Vault organising is opt-in per action**: setting a template never moves a
  file. Nothing inside the vault changes until you preview a plan and apply it.
- **A held job is not a failure.** If the queue shows a job waiting for tags, it
  was approved and is waiting for its target to become eligible; it releases
  itself, no second press needed.
- Reports from 0.4.0 render unchanged in Sync Studio; jobs created before 0.5.0
  keep their stored offsets.

## [0.4.0] - 2026-11-27

Pre-1.0. This is a minor release and the largest internal change since 0.2.0:
the sync engine is no longer a separate program, and a sync job no longer
decodes the whole film.

Nothing has to be migrated. Settings rows load unchanged, the two new keys are
served with their defaults when absent, and `sync-engine/` was never part of the
installed application — if you put `dubarr-sync` on `PATH` yourself, delete it;
nothing reads it.

The correlator is now Go code inside `dubarr`, reproducing the previous engine's
offsets exactly on the committed fixtures and on both real films through the
whole pipeline — and it is **faster than the engine it replaced**: a 190 s
checkpoint costs ~425 ms against the Rust engine's 687 ms, because the median
lag score is now selected instead of found by sorting 2.9 M values.

A sync job now analyses 190 s windows by default. Measured on the two reference
films: **3.5× and 3.6× faster** end to end, **4.7× less audio decoded**, with the
same verdict, the same checkpoint plan and |Δquality| 0.000. When a plan cannot
be built, or a window still looks wrong after its one re-decode, the job falls
back to a whole-track decode rather than failing; `full` stays selectable for an
operator who would rather never fall back.

### Upgrade notes

- **The DSP engine is no longer a separate program.** Dubarr is now a single
  binary: `dubarr-sync` is gone, the release archives contain `dubarr` only, and
  `/api/health` no longer reports the engine. If you installed `dubarr-sync` on
  `PATH` yourself, you can delete it — nothing reads it. A missing engine is no
  longer a way for the appliance to look degraded, because it cannot be missing.
- **Container images are smaller and build faster** for the same reason: the
  Rust build stage is gone.

### Added

- `sync.defaults.parallel_checkpoints` (1..8, default `1`): how many checkpoints
  one sync job analyses at once. The queue still runs one job at a time — this is
  concurrency inside a job, never between jobs. The app lowers the number itself
  when memory is short, reading the container's own limit rather than the host's.
  Expect roughly 400 MB per worker during a job; a 4 GB container yields four.

### Changed

- **The shipped analysis mode is now windowed.** `sync.defaults.analysis_source`
  defaults to `windows`: a sync job analyses 190 s windows with a 2.0 s pre-roll
  instead of decoding both tracks whole, so it finishes sooner and decodes about
  4.7× less audio — measured 3.5× and 3.6× faster end-to-end on the two
  reference films, with the same verdict as before (same offsets, same drift,
  |Δquality| 0.000 on both). When a window plan cannot be built, or a window
  still looks wrong after its one re-decode, the job falls back to a whole-track
  decode rather than failing; `full` stays selectable for operators who would
  rather never fall back.
- The correlator is now pure Go and runs in-process. It reproduces the previous
  engine's offsets exactly on the committed fixtures and on both real films
  through the whole pipeline — the recorded reference values live in
  `backend/internal/dsp/testdata` and are checked in CI.
- **Correlation is ~2.3× cheaper.** The median lag score used to be found by
  sorting ~2.9 M values, which was 51 % of a checkpoint and nearly three times
  the transforms it summarises; it is now an exact selection that returns the
  same value. A 190 s checkpoint went from ~981 ms to ~425 ms, faster than the
  Rust engine's 687 ms rather than slower. No reported number changes: the
  goldens still match with exact offsets.

### Removed

- `sync-engine/` (the Rust CLI), its CI job, its Docker build stage, and its
  release-archive entry.

## [0.3.1] - 2026-11-26

Pre-1.0. This is a patch release: it removes settings that never did anything,
tightens what a mux will publish, and fixes three failures that could strand a
job. No API route was removed and no settings key was renamed, but several keys
are gone — read the upgrade notes before pulling.

### Upgrade notes

- **`.bak` files are no longer written.** If you relied on the copy beside the
  target, it stops appearing after this upgrade. Existing `.bak` files are left
  exactly as they are; Dubarr does not delete them.
- **Five settings keys were removed:** `mux.options.keep_bak`,
  `security.options.vault_read_only`, `security.options.require_av1_warning`,
  `security.options.require_av1_strict` and `arr.options.manual_sync`. A stored
  row carrying one still loads and is served without it; writing one back is
  rejected with `400` naming the field. Nothing else in the row changes.
- **The tag filter now offers filename tags only.** A filter stored with
  `source_mode: arr` or `both` is shown as stored-but-not-applied and keeps its
  `required_arr_tags`, `excluded_arr_tags` and `root_folder_paths` — they simply
  do not filter anything, because no code ever read them.

### Fixed

- **A mux refuses a non-Matroska target.** `.mkv` and `.mka` only; `.mp4`, `.avi`
  and `.m2ts` are refused before any work copy is made, and the refusal is
  terminal for the job instead of being retried forever.
- **A target that changed mid-mux is no longer overwritten.** The target's
  identity (size, mtime, inode) is re-checked immediately before the atomic
  rename; a mismatch drops the temp and requeues the job, so an arr upgrade that
  lands while Dubarr is working is not silently destroyed.
- **`GET /api/health` reports `degraded` instead of panicking** when the store
  has been closed during shutdown.
- **The watch folder's cadence and stability window are read live** from
  settings, and a settled file whose queue row was deleted is no longer stranded.
- **Subsystems start when their settings arrive** during setup, not only at boot.

### Changed

- **Windows support dropped.** The release workflow no longer builds or publishes
  a `windows_amd64` archive, and no document describes Windows as supported or
  planned (ADR-0016).
- `IDEA.md` is replaced by `VISION.md`. The WebSocket, 60-second preview slices
  and `POST /api/mux` documented there were never built and are no longer
  described anywhere.
- **Folder labels say what the folders are:** "Work folder" is now "Temp folder"
  and "Vault folder" is now "Audio Vault". The temp folder's help explains the
  trade-off an operator actually has to make — same pool means the publish is an
  atomic rename, a faster separate pool means a copy across filesystems.
- **`Mux output folder` is absent, not disabled,** when the saved mux mode is
  replace. A greyed-out control invites you to look for the switch that enables
  it, and there is none.

### Removed

- `mux.options.keep_bak` and the `.bak` copy it controlled. Safety is validating
  the muxed file before the atomic rename, not a sidecar in a directory Dubarr
  does not own.
- `security.options.vault_read_only` — a switch with no backend consumer at all;
  the vault has always written read-only files regardless of it.
- `security.options.require_av1_warning` and `require_av1_strict` — muxing audio
  does not depend on the video codec, so an AV1 target was never a special case.
- `arr.options.manual_sync` — manual refresh has been unconditional since 0.3.0.

### Added

- ADR-0014: metadata is delegated to the media managers — Dubarr mirrors
  Radarr/Sonarr and has no TMDB/TVDB client of its own.
- ADR-0015: vault lifecycle — remove a track to the Vault Trash, replace its
  audio with a better source in place, and mark tracks orphaned when their title
  leaves arr. Amends ADR-0002: write-once still protects the vault from the
  pipeline, not from the operator.
- ADR-0016: Linux only.
- ADR-0017: a target that the media manager replaces is re-muxed automatically,
  because an arr upgrade (WEBDL to BluRay to remux) discards the dub every time.
  A mux is additive, so the worst case is a wrong audio track, not lost video.
- ADR-0018: publish by validated temp and atomic rename, written beside the
  target so the swap is atomic across pools.


## [0.3.0]

Pre-1.0. The HTTP API, settings schema and on-disk layout may still change before
1.0, which stays reserved for the point at which those are stable. Read the
upgrade notes before moving from 0.2.0 — two behaviour changes can surprise an
existing install.

### Added

- **Library page** — browse what Radarr and Sonarr report, paginated and
  filterable, with per-instance sync health so a never-synced or failing
  connection is visible instead of looking like an empty library.
- **Manual refresh** — sync the arr library on demand. A manual pass shares one
  in-flight slot with the scheduled poller, so the two can never overlap.
- **Per-item rescan** — ask arr to look at a single item again and re-read it,
  reporting the command's acceptance separately from whether the re-read landed.
- **Queue triage** — every release carries a state (unmatched, no donor, waiting
  for tags, ready) and a machine-readable blocker, plus an instruction for what
  to do next. An empty queue distinguishes no instance configured, never synced,
  a failed sync, a partly synced library, an empty library and a genuinely clear
  queue.
- **Identify** — when the library cache is cold, ask the row's own arr instance
  to parse the release name and rank library candidates. The operator's pick is
  what gets stored; nothing is auto-matched.
- **Arr connection diagnostics** — a failed connection test now says what failed
  (auth, status, kind mismatch, DNS, timeout, TLS, network) with the host and
  port, secrets redacted.
- **Draft connection test** — test a base URL and API key before saving them.
- **Set up later** — the first-run wizard can be completed later, explicitly,
  without writing placeholder storage paths.

### Changed

- **Approve refuses an ineligible target.** Approving a target the processing
  gate has not cleared previously succeeded and then produced an approved queue
  row whose sync job creation was refused — a row that could never run. Approve
  now applies the same verdict the job would, with the reason shown on the card.
  The force tag override still admits such a target, and the queue reports it as
  ready while that override is on.
- **`arr.options.manual_sync` is enforced.** It was declared and defaulted but
  never read; with it off, manual refresh is now refused.
- **A human library pick records `parse_confidence = "manual"`.** It previously
  recorded `"ambiguous"`, which describes a release name the parser could not
  resolve — nothing is parsed when an operator chooses by hand.
- **Empty-state copy is counted, not absolute.** A partly synced install no
  longer claims the whole library has never synced, and a healthy instance's
  success time is no longer printed directly above "the last sync failed".
- The Docker Compose stack pulls `subject928/dubarr:latest` instead of building
  from source, and `/media` is mounted writable.

### Fixed

- A new administrator was bounced out of the setup wizard by an auth-status
  refetch that still reported the instance as uninitialised.
- The sidebar scrolled out of view on long pages, taking navigation with it.
- A replace-mode mux could not write to the library because `/media` was mounted
  read-only; a fresh `./media` created by Docker as root also failed, which the
  README now covers.
- A blank or whitespace-only API key in the connection form silently replaced the
  stored key.
- An unreachable arr host reported "DNS lookup failed" when the resolver had
  simply timed out, and IPv6 hosts rendered without brackets.

### Upgrade notes

- **Docker Compose changed.** `/media` must be writable and owned by `PUID`/`PGID`
  (`sudo chown -R 1000:1000 ./media`). If you built locally with `build:`, the
  file now pulls an image — set `DUBARR_IMAGE_TAG` to pin a version.
- **Database migrations run automatically on start** and are additive. A
  migration that cannot complete rolls back, leaving the previous database
  intact.
- **Approving an ineligible target now returns 409** instead of succeeding. If
  you scripted approvals, treat that status as "the gate has not cleared this
  target yet".
- Windows builds remain untested and unsupported.

## [0.2.0]

Earlier releases predate this changelog; see the GitHub release notes for
`v0.1.0` through `v0.2.0`.
