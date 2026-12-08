# Donor queue: truthful `not_identified` reasons and recoverable language assignment

Two phases, one per issue. Phase 1 is #463 (a `not_identified` row always says
"arr has not proved a title", whatever the real cause). Phase 2 is #468 (an
invalid language assignment hides the picker and soft-locks the row).

Baseline: `main @ 42ac669`. Read with `AGENTS.md`, `VISION.md`, `GLOSSARY.md`,
ADR-0007 (mock-first arr), ADR-0014 (metadata delegated), ADR-0023 (newest arr
API only). Nothing here adds a metadata client, writes the mirror, dials arr
from the donor listing, or adds a donor state.

## Goal

- **#463** — for a `not_identified` row, `state_reason` names the true blocker
  from the server: no enabled arr connection; a connection that failed (with a
  short cause when cheap); or arr reached without a single title match. The
  row's visible action matches: **Identify** only in the last case, a
  **Fix connection** link in the first two. Once per listing, never per row.
- **#468** — a language assignment that the donor policy refuses keeps the
  picker, shows an inline field error, and keeps Approve shut; a valid pick
  clears it and the picker remains editable; clearing returns to the track's
  own (possibly untagged) value; the option list reflects `donor_languages`;
  the approval 409 names the setting that would accept the language.

## Non-goals

- No new donor state and no new persisted column. `state`, `state_reason` and
  the track `reason` keep their closed vocabularies; `arr_status` below is a
  read-time diagnostic, not a lifecycle.
- No arr network call while rendering the donor list (no live ping, no version
  probe, no parse). The health/config read is settings plus SQLite only.
- No metadata client and no write to `arr_library_cache` (ADR-0014). No
  migration. `schema.sql`/applied migrations untouched.
- No change to `not_in_library` wording/actions, to Identify's own failure
  reporting, or to auto-accept (#454 rules). #467 (audio preview) untouched.

---

# Phase 1 — #463: say why arr cannot identify, and act accordingly

## Current behaviour

`backend/internal/queue/watch_files.go:522` `donorReason` words every projected
state; its default branch (`:559`) collapses both `not_identified` and the
UI-only `not_picked_up` to one sentence:

```
arr has not proved a title; identify it or match it manually.
```

The listing (`handleWatchFiles`, `:160`) projects each row through
`watchFileCandidate` (`:406`) → `donorStateForAssigned` (`:457`) →
`projectDonor` (`:473`) → `donorReason`. There is no arr-config or arr-health
input anywhere in that path, so no row can tell "nothing configured" from "key
rejected" from "arr parsed nothing".

What exists to answer the question without dialling arr:

- `arr.ConfiguredConnections(ctx, s.settings)` (`backend/internal/arr/connections.go:22`)
  reads `settings.arr.connections` (`settings.ArrConnection{Kind, BaseURL,
  Enabled}`, `backend/internal/settings/settings.go:581`). It is the single owner
  of "which instances are configured"; the queue already uses it in
  `resolveIdentifyKind` (`identify.go:520`) and `autoMatchKinds`
  (`automatch.go:680`).
- `arr_instances.last_sync_ok` / `last_sync_error` / `last_attempt_at` are the
  persisted last sync verdict (migration 0005; written by
  `arrsync/syncInstance`, `poller.go:425-462`, via
  `store.RecordArrInstanceSyncFailure`, `store/arr_library_sync.go:212`). The
  store read `store.ArrLibraryHealth` (`store/library_read.go:327`) returns them
  for all instances in one query with the tri-state `LastOK` (`sql.NullBool`;
  NULL = never attempted).

Note the health is a cache of the last sync pass: it can be stale, and a fresh
connection is NULL until the first pass. The design must not over-claim.

## Design

### 1. One read per listing: `arrAvailability`

New file `backend/internal/queue/arr_status.go` (queue-owned; no route change):

```go
// arrReadiness is how the media manager stood for a not_identified row at read
// time. It is a projection of settings.arr.connections plus arr_instances'
// last sync verdict; nothing here dials arr or writes a row.
type arrReadiness string

const (
    arrReachable        arrReadiness = "reachable"
    arrUnchecked        arrReadiness = "unchecked"
    arrNotConfigured    arrReadiness = "not_configured"
    arrConnectionFailed arrReadiness = "connection_failed"
    arrUnknown          arrReadiness = "unknown"
)

type arrAvailability struct {
    Readiness arrReadiness
    // Kinds are the instances the sentence is about, in identifyKindOrder
    // (radarr, sonarr), so the wording is deterministic.
    Kinds []string
    // Cause is a fixed short clause for a single failed instance ("" when the
    // stored error is not one we classify, or when both kinds failed).
    Cause string
}
```

- `func (s *Service) arrAvailability(ctx context.Context) arrAvailability`:
  1. `arr.ConfiguredConnections` — on error return `{Readiness: arrUnknown}`
     (the listing must still answer 200; this is a diagnostic).
  2. `enabled` = entries with `Enabled && strings.TrimSpace(BaseURL) != ""`.
     None → `{arrNotConfigured, Kinds: configured kinds}`.
  3. `s.store.ArrLibraryHealth(ctx)` — on error `arrUnknown`.
  4. For each enabled kind in `identifyKindOrder`: row missing or
     `!LastOK.Valid` → unchecked; `LastOK.Bool` true → reachable; false →
     failed.
  5. **Any reachable** → `{arrReachable}`. Else **any unchecked** →
     `{arrUnchecked, Kinds: unchecked kinds}` (an instance we never asked may
     still work, so Identify stays allowed). Else all failed →
     `{arrConnectionFailed, Kinds: failed kinds, Cause: ...}`; the cause is
     only taken when exactly one kind failed.
- `func classifyArrAvailability(conns []settings.ArrConnection, rows []store.ArrInstanceHealth) arrAvailability`
  is the pure table-testable half; the method is just the two reads.
- `func arrFailureCause(lastError string) string` maps the already-scrubbed
  `last_sync_error` to one fixed clause (the caller never echoes the stored
  text):
  - contains `authentication failed` / `HTTP 401` / `HTTP 403` →
    `the API key was rejected`
  - contains `network error` → `it could not be reached`
  - contains `does not serve /api/` → `it does not serve the API version
    dubarr requires`
  - contains `has no API key` → `its API key is missing`
  - otherwise `""` (generic sentence, no cause).
- `func (a arrAvailability) notIdentifiedReason() string` is the **only** place
  these sentences are worded (the closed set, plus the two defensive cases):

| readiness | sentence |
| --- | --- |
| `not_configured` | `No Radarr or Sonarr connection is set up or enabled; set one up or enable it in Settings → Radarr/Sonarr.` |
| `connection_failed`, one kind + cause | `The Radarr connection failed: the API key was rejected. Check the Radarr card in Settings → Radarr/Sonarr.` |
| `connection_failed`, one kind, no cause | `The Radarr connection failed. Check the Radarr card in Settings → Radarr/Sonarr.` |
| `connection_failed`, both kinds | `The Radarr and Sonarr connections failed. Check them in Settings → Radarr/Sonarr.` |
| `unchecked`, one kind | `The Radarr connection has not been checked yet; identify the release, or test it in Settings → Radarr/Sonarr.` |
| `unchecked`, both kinds | `The Radarr and Sonarr connections have not been checked yet; identify the release, or test them in Settings → Radarr/Sonarr.` |
| `reachable` | `arr has not proved a title; identify it or match it manually.` (tonight's sentence, now only this case) |
| `unknown` (defensive) | `dubarr could not read the arr connection state; check Settings → Radarr/Sonarr.` |

  The zero value (`arrReadiness("")`) returns the `reachable` sentence: paths
  that never took a diagnosis (match response, auto-match gate) keep the
  neutral wording.
- `kindLabel`: "Radarr"/"Sonarr"; the plural list is "Radarr and Sonarr" in
  `identifyKindOrder`. The card name in the failed sentence is `the Radarr
  card` / `the Sonarr card`; plural uses `them`.

### 2. Carry the diagnosis through the projection

- `donorView` (`watch_files.go:390`) gains `Arr arrAvailability`.
- `projectDonor` (`:473`) takes `arr arrAvailability` and calls
  `donorReason(view.State, row, decisions, arr)`.
- `donorReason` (`:522`) gains the `arr` parameter; its
  `StateNotIdentified` branch returns `arr.notIdentifiedReason()`. Update the
  doc comment ("Every state ... worded here") to say the not-identified
  sentence depends on the read-time arr diagnosis.
- `donorStateForAssigned` / `donorStateFor` / `watchFileCandidate`
  (`:406-465`) take and forward `arr`.
- `handleWatchFiles` computes `avail := s.arrAvailability(r.Context())` **once**
  after the store guard, before the walk, and passes the same value to both
  `watchFileCandidate` calls (`:242`, `:263`). That is one `arr.connections`
  settings read plus one `ArrLibraryHealth` query per request; zero per row.
- `handleMatch` (`identify.go:419`), `automatch.go:830` and the two
  `donorReason` test calls (`queue_test.go:1178`, `upgrade_test.go:478`) pass
  the zero `arrAvailability{}`.

### 3. Server contract: `GET /api/watch/files`

Additive fields on `WatchFileCandidate` (`watch_files.go:57`), set **only**
when `State == donor.StateNotIdentified` (omitted elsewhere, so approval-relevant
rows keep their payload):

```go
// ArrStatus is how the media manager stood when this row was read:
// "reachable" | "unchecked" | "not_configured" | "connection_failed" |
// "unknown". It is a read-time diagnostic, not a donor state, and it gates
// the row's Identify control; an absent value means "not diagnosed".
ArrStatus string `json:"arr_status,omitempty"`
// ArrKind names the one instance the sentence/link is about, "" when both or
// neither apply.
ArrKind string `json:"arr_kind,omitempty"`
```

UI mapping (the row action is data-driven, never inferred from the sentence):

```
not_configured | connection_failed | unknown  -> Fix connection link, no Identify
reachable | unchecked | absent                -> Identify, no Fix connection link
```

The link target is `/settings?section=arr.sonarr` when `arr_kind == "sonarr"`,
else `/settings?section=arr.radarr` (both cards render on that page; the
legacy `arr.connections` alias resolves to Radarr).

### 4. Frontend (`frontend/src/pages/Donors.tsx`)

- `frontend/src/lib/api.ts`: extend `WatchFileCandidate` with
  `arr_status?: 'reachable' | 'unchecked' | 'not_configured' | 'connection_failed' | 'unknown'`
  and `arr_kind?: 'radarr' | 'sonarr' | ''`.
- Add `function arrCanAnswer(candidate)` returning false for the three blocked
  statuses, true otherwise (absent behaves as before: Identify stays).
- Add `function identifyAvailable(candidate)`: `canIdentify(state)` plus, for
  `not_identified` only, `arrCanAnswer(candidate)`. `not_in_library` is
  unchanged.
- Header actions (`:1144-1209`): for `state === 'not_identified'` render either
  a primary `Button` named **Identify** (askable) or a `Link` named **Fix
  connection** (blocked) beside the badge. The Identify button opens the same
  panel as the menu entry.
- Menu (`:1076-1122`): for `not_identified`, drop the "Identify / search
  library" item when askable (the primary button owns it); when blocked show
  **Match manually** (opens the panel, cache-only search remains available).
  For `not_in_library`, keep today's item.
- Panel (`:1486-1517`): render when `identifyOpen && canIdentify(state)`. Inside,
  show the `Identify with arr` button / error / result only when
  `state !== 'not_identified' || arrCanAnswer(candidate)`; always show
  `LibrarySearchBox`. This is the "no Identify prompt when arr cannot be asked"
  rule while keeping the mirror-only manual match.
- No sentence is composed in the UI: `state_reason` is rendered verbatim
  (`:1218-1226`).

The design rule "one primary action by state; secondaries behind the menu"
still holds: Identify moves from the menu to the primary slot for
`not_identified`; match-manual stays secondary.

## Files to touch (Phase 1)

- `backend/internal/queue/arr_status.go` (new) — vocabulary, reads, classifier,
  sentences.
- `backend/internal/queue/watch_files.go` — `WatchFileCandidate` fields,
  `donorView.Arr`, `projectDonor`/`donorReason`/`donorStateFor*`/
  `watchFileCandidate`/`handleWatchFiles`.
- `backend/internal/queue/identify.go` (`handleMatch` call), `automatch.go`
  (`projectDonor` call), `queue_test.go`/`upgrade_test.go` two `donorReason`
  calls.
- `backend/internal/queue/arr_status_test.go` (new), `watch_files_test.go`.
- `frontend/src/lib/api.ts`, `frontend/src/pages/Donors.tsx`,
  `frontend/src/test/donors.test.tsx`.
- `backend/web/**` — regenerate with `npm run build`; never hand-edit.

## Edge cases (Phase 1)

- `storage.paths.watch_dir` blank or unreadable: the handler returns early; no
  diagnosis read is needed and the response shape does not change.
- Settings read or `arr_instances` read fails: `arrUnknown`, listing still
  200; the sentence points at Settings and the action is Fix connection.
- A configured-but-disabled instance keeps a stale green `arr_instances` row:
  settings decides enabled, so it is `not_configured`, never `reachable`.
- A saved-but-never-synced instance: `unchecked`; Identify is offered because
  arr may answer, and the sentence says it has not been checked.
- Mixed health (one failed, one never attempted): `unchecked` wins so Identify
  is not hidden while an instance might work. Mixed (one success) →
  `reachable`.
- Both instances failed: plural sentence, no cause clause, no kind.
- Unknown stored cause: generic "connection failed" sentence, no cause.
- Stale success (last sync green, arr now down): `reachable` for this read;
  Identify then reports its own failure. Out of scope to fix that reporting.
- `not_identified` produced by a non-pending legacy status: same sentence.
- Synthesised row whose source file is gone: same candidate projection, same
  diagnosis.
- `arr_status` must not appear on non-`not_identified` rows (payload stability
  and "it is not a state").
- The diagnosis is computed once per request; do not move the read into
  `donorStateForAssigned` or `donorReason`.

## Tests (Phase 1)

API / Go:

- `TestClassifyArrAvailability` (table, `arr_status_test.go`): none configured;
  disabled only; enabled but no `arr_instances` row; enabled + `last_sync_ok=1`;
  enabled + `0` with an auth error; with a network error; two enabled one ok;
  two failed; failed + unchecked; disabled connection with a green stale row;
  determinism of `Kinds` (radarr before sonarr).
- `TestArrFailureCause` (table): the four classified causes and an unknown
  string; assert no stored text is echoed.
- `TestWatchFilesNotIdentifiedArrState` (`watch_files_test.go`): seed
  `settings.arr.connections` with `h.settings.Set` and `arr_instances` rows with
  direct SQL (`type`, `base_url`, `api_key_enc` non-empty blob, `enabled`,
  `last_sync_ok`, `last_sync_error`); insert a pending, unmatched row and read
  `GET /api/watch/files`. Subtests:
  1. no connections → `state=not_identified`, exact
     `No Radarr or Sonarr connection is set up or enabled…`, `arr_status=not_configured`.
  2. Radarr configured but `enabled=false` → same.
  3. Radarr enabled, no instance row → `arr_status=unchecked`, sentence names
     "has not been checked yet".
  4. Radarr enabled, `last_sync_ok=1` → tonight's sentence verbatim,
     `arr_status=reachable`.
  5. Radarr enabled, `last_sync_ok=0`, error
     `arr: authentication failed: GET /api/v3/movie: HTTP 401` → sentence names
     Radarr and "the API key was rejected", `arr_status=connection_failed`,
     `arr_kind=radarr`.
  6. Radarr enabled, `last_sync_ok=0`, error beginning `arr: network error:`
     → "it could not be reached".
  7. Both enabled, one `last_sync_ok=1` → `arr_status=reachable`.
  8. Both enabled, both `last_sync_ok=0` → plural sentence, `arr_kind=""`.
  Also assert a `ready` row in the same listing does **not** carry
  `arr_status`.
- `TestWatchFilesDonorStates` (`watch_files_test.go:1116`): the three
  `not_identified` cases run with the harness's default (no arr) settings, so
  update `wantReason` to the case-1 sentence and add `wantArrStatus`.
- Two `donorReason` call sites updated to pass the zero availability.

Frontend / Vitest (`frontend/src/test/donors.test.tsx`):

- `notIdentifiedFile` (line 221) becomes a reachable row:
  `arr_status: 'reachable'` (sentence unchanged). Update `openIdentify` (line
  28) to click the primary `Identify` button when present, else the menu item,
  so existing identify tests keep working.
- Rewrite the "has no primary action on a parked row; identify/search lives in
  the menu" test (around line 2656): a reachable row now has the primary
  Identify, and its menu is `['Reject']`.
- Three new tests, one per sentence:
  1. `not_configured` fixture → sentence rendered verbatim, `Fix connection`
     link to `/settings?section=arr.radarr`, no `Identify` button, no
     `Identify / search library` menu item; the menu offers `Match manually`
     and `Reject`, and manual search still renders.
  2. `connection_failed` fixture with `arr_kind: 'sonarr'` → failed sentence,
     link to `/settings?section=arr.sonarr`, no Identify control.
  3. reachable fixture → sentence, primary Identify opens the panel with
     `Identify with arr`, no Fix connection link.
- Also assert no `Identify` prompt appears anywhere in the row for 1–2 (query by
  role button name `/Identify/`).

## Acceptance criteria (Phase 1)

- All three #463 causes are visible from `GET /api/watch/files` at read time,
  with the exact server sentences above and `arr_status` matching the case.
- The row action follows `arr_status`: Identify only for reachable/unchecked;
  Fix connection for not_configured/connection_failed/unknown; no Identify
  prompt when blocked.
- One config read + one health read per listing; no arr network call; no
  migration; no new donor state.
- API tests cover the three cases and the mixed/never-attempted edges; one UI
  test per sentence.
- Full gates green; `backend/web` regenerated.

---

# Phase 2 — #468: an invalid assignment must not soft-lock the row

## Current behaviour

`frontend/src/pages/Donors.tsx`:

- `:852-854`:
  ```ts
  const untagged = tracks.filter(
    (track) => track.reason === 'untagged' && (assignments[track.stream_index] ?? '').trim() === '',
  )
  ```
- `:860-864` adds `clearedSelected`; `languageGaps = [...untagged,
  ...clearedSelected]`, and `missingLanguage = languageGaps.length > 0` disables
  Approve (`:1199-1201`).
- The picker is rendered only for gaps (`:1537-1561`), and only when
  `!detailOpen`.

Picking a language outside `donor_languages` (e.g. Albanian, `sq`) makes the
server recompute the track with `reason: 'not_in_donor_languages'`. It is no
longer `untagged`, it is not selectable (`neverSelectable`), so it is not in
`clearedSelected`; `languageGaps` empties, the picker unmounts, and nothing on
the row can change the value until a full reload. The row stays
`nothing_wanted`/`ready` with Approve shut.

Server side, the approval refusal is
`backend/internal/queue/queue.go:488`
`donor language %q is not in donor_languages`; the upgrade preview repeats it at
`:1119`. The error is shown verbatim beside the row (`approveError`).

## Design

### 1. Gap = the value cannot be archived, not "reason says untagged"

Do **not** re-derive the whole donor decision in the client. The server already
applies `expandLanguages` (`donor/tracks.go:245`) and reports per track
`untagged` (empty/unresolvable) or `not_in_donor_languages` (outside policy);
that per-track reason is the authority for why a track is not wanted. The
`languages.policy.donor_languages` list (already fetched by `useSettings` on the
page, `:1636`) is used only for (a) the combobox option filter, (b) an
immediate invalid-field hint before the debounced refetch answers, and (c) the
`org` expansion; when that list is unavailable, the server reason is the
fallback and the row must still behave.

Row-level rules in `DonorRow`:

```ts
const value = (assignments[track.stream_index] ?? track.language).trim()
const explicit = assignments[track.stream_index] !== undefined
// commentary/duplicate cannot be fixed by naming: never a language gap
const fixable = track.reason !== 'commentary' && track.reason !== 'duplicate_language'
const empty = value === ''
const invalid = fixable && explicit && value !== '' && (
  admitted ? !admitted.has(value) : track.reason === 'not_in_donor_languages'
)
const gap = fixable && (empty || invalid)
const editing = explicit || gap
```

- `gap` is what blocks Approve: an empty chosen language, or an explicit
  assignment the policy refuses. An **untouched** track whose file tag is
  outside policy (`reason: not_in_donor_languages`, no assignment) is **not** a
  gap: its fix is the policy, and it must not start blocking approval of the
  row's other tracks. (Deliberate narrowing of "unresolved"; see Decisions.)
- `editing` is what keeps the picker mounted: every explicit pick (valid or
  not) and every gap. This is what stops the soft-lock and keeps a valid pick
  changeable without reload.
- A cleared assignment deletes the stream key from the page state (not stores
  `''`), so `?? track.language` falls back to the file's own tag; an originally
  untagged track stays `empty` and the picker stays.
- Render the blocker container when `showsApprove(state) && (blockLine ||
  editing.length > 0)`; map `editing`, not `languageGaps`, to the cells.
- `missingLanguage = gaps.length > 0` keeps Approve disabled; the row block
  line stays for empty values (`Choose a language for track N before
  approval.`); an invalid value is explained by the inline field error only.

### 2. The picker offers only what can be accepted, and can be cleared

`frontend/src/components/LanguageCombobox.tsx` gains:

```ts
/** When set, the list is limited to these ISO 639-1 codes. The clear row
 *  ("Any language") is still offered when allowClear is set. The current
 *  value is always displayed even when it is outside the list. */
allowedCodes?: string[]
/** Field-level refusal: red border + aria-invalid. */
invalid?: boolean
```

- Filter `vocabulary` by `allowedCodes` before the existing search filter
  (`:138-150`); preserve vocabulary order; the `ANY_LANGUAGE` row is added
  before the filter (or exempted) so clear remains reachable.
- The closed input still renders the current value's name from the full
  vocabulary, so an invalid `sq` reads "Albanian (sq)" even though the open
  list (limited to `pl`,`en`) does not offer it.
- `DonorRow` computes the admitted set once with
  `admittedDonorLanguages(donorLanguages, candidate.original_language)`:
  lower-case/trim, skip `all`, map `org` to the candidate's
  `original_language` when non-empty, skip it otherwise (exactly the server's
  `expandLanguages`). `donorLanguages` is passed from `DonorsPage` as
  `settings.data?.settings['languages.policy']?.donor_languages`; while it is
  undefined (loading or failed read) the combobox is **not** filtered and
  `invalid` falls back to the server reason. That degrades to today's full
  list, with the inline error and retained picker still protecting the row.
- `TrackLanguageCell` (`:232-293`): pass `allowClear` (clearing is the way back
  to untagged), `allowedCodes` and `invalid` to the combobox; render the inline
  error below it:
  - `Albanian is not in Donor languages.` (name from the cached `/api/languages`
    vocabulary; fall back to the code), followed by a `Link` named
    `Settings → Donor languages` to `/settings?section=languages.policy`.
  - `role="alert"`, `data-testid="track-language-error-<index>"`,
    `aria-invalid` on the input and `aria-describedby` pointing at the error.
  - The cell is used both by the blocker (`:1550-1556`) and the detail table
    (`TrackTable`, `:342`), so both stay in sync; `DonorRow` passes
    `allowedCodes`/`donorLanguages` down to `TrackTable`.
- `assignLanguage` (`:1673-1677`) deletes the stream key when `language === ''`;
  otherwise stores it (unchanged).

### 3. `original_language` on the listing (one additive field)

To make `org` honest in the option list (a matched row can be allowed to take
the arr original), add to `WatchFileCandidate`:

```go
// OriginalLanguage is the arr-reported original language of the matched title
// (ISO 639-1); empty for an unmatched row, where `org` expands to nothing.
OriginalLanguage string `json:"original_language,omitempty"`
```

filled from the existing `row.OriginalLanguage` in `watchFileCandidate`. No new
read, no metadata client.

### 4. The 409 names the setting

Change both refusal sites to one sentence:

- `backend/internal/queue/queue.go:488` →
  `donor language %q is not in Settings → Languages policy → Donor languages`
- `backend/internal/queue/queue.go:1119` (upgrade preview) → the same string.
- Update `backend/internal/queue/upgrade_test.go:937` and add an approve-path
  test.

The UI already renders a 409 verbatim beside the row
(`approveRefusal`/`approveError`), so no UI change is needed for this half.

## Files to touch (Phase 2)

- `backend/internal/queue/watch_files.go` — `OriginalLanguage` field and fill.
- `backend/internal/queue/queue.go` — two 409 strings.
- `backend/internal/queue/queue_test.go` (new approve refusal test),
  `upgrade_test.go` (expected string).
- `frontend/src/lib/api.ts` — `WatchFileCandidate.original_language`.
- `frontend/src/components/LanguageCombobox.tsx` — `allowedCodes`, `invalid`.
- `frontend/src/pages/Donors.tsx` — gap/editing rules, admitted set, inline
  error + link, clear semantics, pass-through props.
- `frontend/src/test/donors.test.tsx`,
  `frontend/src/test/language-combobox.test.tsx`.
- `backend/web/**` — regenerate with `npm run build`.

## Edge cases (Phase 2)

- Empty value on an untagged track: gap, picker visible, Approve disabled
  (unchanged behaviour).
- Explicit pick outside policy: gap, picker visible with the picked value,
  inline error, Approve disabled; picking a valid option clears the error and
  re-enables; picking again issues a new `?assign` read.
- Valid pick on a file-tagged track: picker stays because the assignment is
  explicit; clearing deletes it and returns to the file tag (read-only cell in
  the detail table if the tag is usable).
- Clear on an originally untagged track: assignment deleted, `?assign` for that
  stream omitted, server answers `untagged`, picker stays empty.
- A track with `reason: commentary` / `duplicate_language`: never a language
  gap, never an inline language error, no picker.
- Settings not loaded / settings read failed: no filtering, `invalid` falls
  back to the server reason; the retained picker prevents a soft-lock. If the
  server response has not arrived yet, the pick is retained by `explicit`.
- `donor_languages` empty: no concrete options (clear only); the inline error
  and settings link are the way out; Approve stays disabled.
- `org` with an empty `original_language` (unmatched row): contributes nothing,
  matching `expandLanguages`; `org` with a known original offers that code.
- An unresolvable spelling cannot come from the combobox; a stale value from an
  old payload yields server `untagged` and keeps the picker.
- Debounce window: the assignment map updates immediately, the server verdict
  after 250 ms + refetch; the picker must never flicker out because it is keyed
  to `editing` (explicit), not only to the server reason.
- Detail panel open: the blocker picker hides, the table cell renders the same
  control/error (one control per track).
- Row not approvable (`target_missing`, `donor_unreadable`, `approved`): no
  language controls, as today.

## Tests (Phase 2)

Backend:

- `TestApproveRefusesADonorLanguageOutsideThePolicy`
  (`backend/internal/queue/queue_test.go`): untagged donor (`undProbeJSON`),
  approve stream 1 as `sq`; assert 409 and the exact new message; row stays
  `pending_approval` and the selection stays empty.
- `upgrade_test.go:937` updated to the new message.

Frontend (`donors.test.tsx`; add `sq`/Albanian to `LANGUAGE_VOCABULARY`):

1. **Invalid pick keeps the picker.** Settings without a `languages.policy`
   section (or a dedicated fixture) so the list is unfiltered; pick Albanian;
   the mock's `assignedFiles` returns the recomputed row with
   `language: 'sq'`, `reason: 'not_in_donor_languages'`. Assert the picker is
   still present with value `Albanian (sq)`, the inline error
   `Albanian is not in Donor languages`, and Approve disabled.
2. **Valid pick clears it and keeps the picker.** `assignedFiles: [assignedFile]`
   (existing pl fixture); after picking Polish assert no error, Approve
   enabled, picker still present with `Polish (pl)`.
3. **Changing a valid pick works without reload.** From state 2, open the
   still-mounted picker, choose English; assert a new
   `/api/watch/files?assign=21:1:en` read and the picker shows English.
4. **Clearing returns to untagged.** From state 2, open the picker and choose
   `Any language`; assert the next read has no `assign=` for that stream, the
   picker remains, the label is `Choose a language`, and Approve is disabled.
5. **Options reflect `donor_languages`.** Settings
   `languages.policy.donor_languages = ['pl','en']`; open the picker; assert
   Polish and English options and no German/French/Spanish/Albanian. Add an
   `org` case: `['pl','org']` with `original_language: 'de'` offers Polish and
   German, not English.

`language-combobox.test.tsx`:

- `allowedCodes` limits the list, keeps the selected label when outside it, and
  still offers the clear row with `allowClear`.
- `invalid` sets `aria-invalid`, and the forwarded `aria-describedby` points at
  the error id.

## Acceptance criteria (Phase 2)

- An invalid assignment leaves the picker mounted with its current value, shows
  the inline field error, and keeps Approve disabled — no reload.
- A valid pick clears the error and leaves the picker editable; changing it
  triggers a new `?assign` read; clearing returns the row to the track's own
  value (untagged for an untagged file).
- The option list is limited to `donor_languages` (with `org` expanded where a
  title is known) and always offers the clear row.
- `POST /api/queue/{id}/approve` (and the upgrade preview) refuse an outside
  donor language with a 409 naming `Settings → Languages policy → Donor
  languages`.
- Full gates green; `backend/web` regenerated.

---

# Verification

Run from `/root/dubarr`:

```sh
cd backend && go build ./cmd/dubarr
cd backend && go test ./...
cd backend && go vet ./...

cd frontend && npm test
cd frontend && npm run lint
cd frontend && npm run build   # writes the SPA to backend/web
git diff --stat                # backend/web is the only generated diff

# targeted while iterating
cd backend && go test ./internal/queue -run 'TestClassifyArrAvailability|TestArrFailureCause|TestWatchFilesNotIdentifiedArrState|TestWatchFilesDonorStates|TestApproveRefusesADonorLanguageOutsideThePolicy'
cd frontend && npx vitest run src/test/donors.test.tsx src/test/language-combobox.test.tsx
```

Evidence to report per unit: the diff (`git diff --stat` first), the failing
test before the fix where practical, then the commands above with their real
output. Never hand-edit `backend/web`.

# Out of scope

- #467 audio preview in the donor card.
- Changing Identify's own failure reporting/copy (including its
  "Settings → Connections" line) or the identify route's 409 classes.
- Auto-accept / #454 rules, `watch.options.process_mode`, and the approval
  lifecycle.
- `not_in_library` wording/actions; changing the mirror or talking to TMDB/TVDB.
- Any live arr ping, version probe, or connection test from the donor listing;
  persisting the diagnosis; a DB migration; a new donor state.
- Replacing the arr a row is linked to, or repairing a missing API secret.

# Decisions taken (owner may override)

1. **"Settings → Languages"** — the rendered card is **Languages policy**
   (group "Vault & languages", `/settings?section=languages.policy`). The
   plan uses `Settings → Languages policy → Donor languages` in the 409 and
   the inline link. If the issue's literal "Settings → Languages → Donor
   languages" is required, change only the two strings and the link label.
2. **Short cause** is derived from the stored, already-scrubbed
   `last_sync_error` by fixed substrings. This is cheap and testable; if it is
   considered too coupled to error text, drop the cause clause and keep the
   generic failed sentence (the status and action are unaffected).
3. **`unchecked`** (enabled, never attempted) is a distinct state with its own
   sentence and an Identify action. Folding it into "connection failed" would
   hide a working path on a fresh install; folding it into "reachable" would
   over-claim.
4. **Gap narrowness** — only an empty value or an explicit invalid assignment
   blocks Approve. An untouched file-tagged track outside `donor_languages`
   stays a policy fact, not a language gap; the alternative (literal "value not
   in donor_languages") would newly block Approve on rows whose other tracks
   are fine.
5. **Manual match stays reachable** for a blocked `not_identified` row
   ("Match manually", cache-only) because the mirror is independent of arr;
   only the Identify call is hidden.

# Commit plan

Two commits on a branch, conventional messages, never straight to `main`:

1. `fix(queue): name the arr blocker on a not-identified donor (#463)` —
   backend diagnosis + projection + API tests, Donors actions/sentences, tests,
   regenerated `backend/web`.
2. `fix(queue): keep the language picker on an invalid assignment (#468)` —
   combobox filtering/clear/invalid, row gap rules, `original_language`, 409
   strings + tests, regenerated `backend/web`.

No protected files (`AGENTS.md`, `PLAN.md`, `GLOSSARY.md`, `docs/adr/**`,
`LICENSE`, applied migrations) are touched. If the orchestrator wants an
"Arr Readiness" glossary entry for the new diagnostic, that is an
orchestrator-only edit; it is not required by this plan.
