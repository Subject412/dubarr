# Vault layout: the vault tree is a projection of the arr library

Status: proposed (planner output; not implemented)
Branch: based on `feat/donor-identity` (the current checkout), never `main`
Date: 2026-11-29
Authority: `AGENTS.md`, `VISION.md`, ADR-0002/0015 (write-once vault, operator
lifecycle), ADR-0014 (metadata is delegated), ADR-0022 (organise by template;
the plan is the gate), ADR-0024 (canonical paths). `GLOSSARY.md`, `docs/adr/**`,
`backend/schema.sql` and applied migrations are protected: wording is proposed
below, not edited.

## Goal

Make the vault look like the library it belongs to, as a **live projection**:

- The folder a track lives in comes from the arr-reported target file path,
  relative to its configured media root, prefixed by that root's own folder
  name. `/content/movies/Shrek (2001)/f.mkv` with root `/content/movies`
  becomes `movies/Shrek (2001)/`; `/content/tvseries/Show/Season 01/e.mkv`
  with root `/content/tvseries` becomes `tvseries/Show/Season 01/`.
- The file stem still comes from `vault.naming` (`movie_template`,
  `episode_template`).
- `vault.naming.season_folder` retires: the arr path already carries
  `Season 01`, and a second knob that can disagree with it is the bug pattern
  this project keeps deleting.
- A newly extracted track is archived **directly into its projected folder**
  with its template stem, so it does not need an organise run to look right.
- `audio_tracks.file_path` becomes **relative to `vault_dir`**. Existing
  absolute rows keep working and are converted by the Organise Run that moves
  them (or records them in place), so a remounted `vault_dir` no longer
  invalidates them.
- A track whose arr target is gone is **never moved and never deleted**: it
  stays where it is and the Organise preview reports "no arr target".

Nothing moves automatically. The Organise Plan is still the gate (ADR-0022):
preview writes nothing, a plan with a conflict has no id, apply is
all-or-nothing, and a failed database write after a move is `needs_attention`.

## Non-goals

- No arr write, no TMDB/TVDB client, no re-implementation of Radarr/Sonarr
  naming (ADR-0014).
- No automatic reorganise on an arr pass, a settings save, or a Vault page
  load. A projection is shown, never acted on.
- No folder rename. Only per-track renames, as today (see "Title moves").
- No removal/trash/replace work; no new vault lifecycle action.
- No change to transcoding, DSP, mux publication, sync maths, arr polling
  cadence, or the donor-identity decisions in flight on `feat/donor-identity`.
- No migration, no `backend/schema.sql` change, no backfill (see "Database").
- No deletion of `vault_media.vault_folder_path`; it is redefined, not dropped.
- No repair of a legacy absolute row whose file is genuinely gone; it is
  reported as `source_missing`, not guessed at.

## Settled decisions (owner; not re-litigated)

1. The vault tree is a **live projection of arr**: arr renames or moves a
   title, the vault shows `needs_organise`, nothing moves until the operator
   applies an Organise Run.
2. The **stem** comes from `vault.naming`; the **folder** comes from arr.
3. The folder is derived from arr's **actual file path**, never from
   Radarr/Sonarr naming settings: the media root's own folder name plus the
   path inside it.
4. `season_folder` retires with the established retire-a-setting shape.
5. `audio_tracks.file_path` is relative to `vault_dir`; both shapes are read
   until a run converts a row.
6. A track with no arr target is never moved or deleted; it is reported, not a
   conflict.

## Current shape (verified)

| Fact | Where |
|---|---|
| One flat vault root: `vault_media.vault_folder_path` is `/media/dubarr/vault` | `backend/schema.sql:141` |
| `audio_tracks.file_path` is absolute and UNIQUE | `backend/schema.sql:158` |
| `vault.naming` is the stem only (`movie_template`, `episode_template`, `season_folder`) | `backend/internal/settings/settings.go:471-490`, defaults `:594-598` |
| `naming.VaultPath(mediaFolder, seasonFolder, track, stem)` joins folder + optional season + `stem.<iso2>.mka` | `backend/internal/naming/naming.go:615-627` |
| The organiser renders `vault_folder_path` + `season_folder` + template stem | `backend/internal/vaultapi/organise.go:703-745`, config `:763-847` |
| The plan row carries `MediaFolderPath` from `vault_media` | `backend/internal/store/vault_organise.go:50-75`, query `:98-138` |
| New archive writes `<Title> (<Year>).<lang>.mka` at the **vault root** (the template is not used at write time today) | `backend/internal/vault/pipeline.go:172-175`, `:237-257`; `cmd/dubarr/main.go:992-1020` |
| Copy-on-Work opens `rec.FilePath` directly | `backend/internal/workdir/workdir.go:227-242` |
| `arr_library_cache.target_file_path` is the mapped local target; `media_folder_path` is the arr movie/show folder | `backend/schema.sql:82-83` |

Note the pre-existing gap this plan closes: `vault.naming` is applied only by
the organiser, so a freshly archived track ignores the operator's template.
Writing the projected path is therefore part of this slice, not polish.

## The projection contract

New pure package `backend/internal/vaultpath` (imports `naming` only; no
settings, store, filesystem or subprocess):

```go
package vaultpath

// Failure is the closed set of reasons a projected folder cannot be derived.
type Failure string

const (
    FailureNone          Failure = ""
    FailureNoTarget      Failure = "no_arr_target"
    FailureOutsideRoots  Failure = "outside_media_roots"
)

type Projection struct {
    // Folder is the vault-relative folder for this track, e.g.
    // "movies/Shrek (2001)" or "tvseries/Show/Season 01".
    Folder string
    // TitleFolder is the vault-relative folder a vault_media row records:
    // the movie folder, or the series folder for an episode. Diagnostic
    // only; never an input to naming.
    TitleFolder string
}

// Folder derives the projected folder from an arr target path and the
// configured storage.paths.media_roots. mediaFolderPath is the arr-reported
// movie/show folder (arr_library_cache.media_folder_path), used only for
// TitleFolder.
func Folder(targetPath, mediaFolderPath string, roots []string) (Projection, Failure)

// Expected renders the stem and joins the projected folder to it. The result
// is vault-relative and always ends in ".<iso2>.mka" via naming.VaultPath.
func Expected(tr naming.Track, mediaType string, p Projection, movie, episode naming.Template) (string, error)

// Resolve maps a stored path (relative or legacy absolute) to an absolute
// path under vaultDir. A legacy absolute path is returned unchanged.
func Resolve(vaultDir, stored string) string

// Locate is the location-state projection (see below).
func Locate(vaultDir, storedPath, expectedRelative string, f Failure) Location
```

### Derivation algorithm (exact)

1. Trim `targetPath`; empty means `FailureNoTarget`.
2. A non-absolute target path is `FailureOutsideRoots`: arr paths in
   `arr_library_cache.target_file_path` are local and absolute (path mappings
   are applied by arrsync). Never resolve it against the process CWD.
3. For each configured root: `Clean` it; skip a root whose `Base` is empty,
   `.`, `..` or `/` (a root of `/` has no usable folder name). Compute
   `rel, err := filepath.Rel(root, target)`; accept when `err == nil` and `rel`
   is neither `..` nor under `../`. The candidate folder is
   `Join(Base(root), Dir(rel))`; `Dir(rel) == "."` means the root itself.
4. Choose the **longest matching root** (most specific); ties break on the
   lexicographically smaller cleaned root so the result is stable.
5. No candidate means `FailureOutsideRoots`. This is also the answer when a
   root was removed from `storage.paths.media_roots` or a renamed mount is no
   longer configured: the data cannot distinguish the two, and guessing is
   worse than saying "check your media roots".
6. `TitleFolder`: for a movie it equals `Folder`. For an episode, run steps 3-4
   on `mediaFolderPath`; when that succeeds it is the series folder
   (`tvseries/Show`); when it fails, fall back to `Folder` (the episode folder,
   which then includes the season). The column is a hint, so this fallback is
   harmless.
7. Reject a derived folder that is empty, `.`, absolute, or contains a `..`
   component: `FailureOutsideRoots`. Derivation never produces an escape; the
   check is belt-and-braces.

Examples (default templates omitted for brevity):

| target path | media root | folder |
|---|---|---|
| `/content/movies/Shrek (2001)/f.mkv` | `/content/movies` | `movies/Shrek (2001)` |
| `/content/movies/Shrek (2001)/f.mkv` | `/content` | `content/movies/Shrek (2001)` |
| `/content/tvseries/Show/Season 01/e.mkv` | `/content/tvseries` | `tvseries/Show/Season 01` |
| `/content/animemovies/Akira (1988)/f.mkv` | `/content/animemovies` | `animemovies/Akira (1988)` |
| `/content/movies/f.mkv` | `/content/movies` | `movies` |
| `/content/movies/f.mkv` | `/media/movies` | `outside_media_roots` |
| `/content/movies/4K/f.mkv` | `/content/movies/4K`, `/content/movies` | `4K` (the longest root wins) |
| `""` | any | `no_arr_target` |

### Expected path

`stem = (mediaType == "series" ? episode : movie).Render(tr)`, then
`naming.VaultPath(p.Folder, tr, stem)`. Over-length (`naming.MaxPathBytes`) and
an invalid stem are returned as an error and become the existing
`name_invalid` refusal in a preview, naming the track. `naming.VaultPath` loses
its `seasonFolder` parameter; `naming.Track.MediaFolderPath` is removed (it is
unused once the folder is passed in).

## Location state model

One named set, one derivation function (`vaultpath.Locate`), a table test. The
state is a **projection**: nothing is stored, no status setter is added, no
column changes. It is recomputed wherever it is shown.

| State | Meaning |
|---|---|
| `in_place` | The expected path is derivable and resolves to the same file as the stored path. String shape does not matter: a legacy absolute row that is already where it belongs is `in_place`. |
| `needs_organise` | The expected path is derivable and resolves to a different file. |
| `no_arr_target` | No matching `arr_library_cache` row, or its `target_file_path` is empty. |
| `outside_media_roots` | A target path exists but lies outside every configured media root (including a removed/renamed root), or the matching root has no usable folder name. |

Not a state: "the file is missing on disk". That is a preview conflict
(`source_missing`, existing vocabulary), because the location is still known.

Transitions (the table test):

| From | Event | To |
|---|---|---|
| `in_place` | arr renames/moves the title; a template or track-metadata change; the file moves under an outside actor | `needs_organise` (or `no_arr_target` if the target vanished) |
| `needs_organise` | an Organise Run is applied for that track | `in_place` |
| any | arr drops the title or empties the target path | `no_arr_target` |
| `no_arr_target` | arrsync later reports a file for the title | `in_place` / `needs_organise` |
| any | `media_roots` changes so the target is no longer inside a root | `outside_media_roots` |
| `outside_media_roots` | roots are reconfigured to contain the target | `in_place` / `needs_organise` |

**Terminal: none.** The projection can change for as long as the arr row
exists, and a track leaves this lifecycle only by an operator removing the row
(a lifecycle action, not a transition). Saying "in_place is terminal" would
pretend an arr rename cannot happen, which is the bug this feature exists to
surface.

## Detection: when "needs reorganise" is computed

**Chosen: on demand only** -- when the Vault page is read, and when a plan is
built/rebuilt (preview and apply). Not on every arrsync pass, no stored flag.

Cost: one batched SQL join over `audio_tracks` + `vault_media` + the matched
`arr_library_cache` row, plus O(tracks) string rendering and template work in
Go. No `stat`, no `ffprobe`, no subprocess; a 20k-track vault is a single query
and a few milliseconds of string work. The Vault listing already does one
query; this widens it rather than adding a per-row read.

Why not arrsync: writing a derived flag on every pass adds a writer for a
projection that can be stale the moment arr changes, and buys nothing because
nothing acts on it automatically. The page is fresh within one arr poll
(default 300 s), which is the same freshness the rest of the mirror has.
`apply` re-plans and hashes the result, so staleness can never move the wrong
file.

## Write path: an extraction lands at its projected path

The write path is the only place besides an apply that creates a file in the
vault, and it must produce the projected location immediately, or every
extraction would be followed by an organise.

1. `store.ImportExtractionJob` gains `EpisodeTitle` and `MediaFolderPath` from
   the matched `arr_library_cache` row (`alc.episode_title`,
   `alc.media_folder_path`). The read already joins the row
   (`NextImportExtraction`, `backend/internal/store/import_queue.go:630-688`);
   this is two more columns, no schema change.
2. `newVaultHook` (or a small helper it calls) reads `storage.paths`
   (`MediaRoots`) and `vault.naming` once, then for each staged track:
   - `p, failure := vaultpath.Folder(job.TargetVideoPath, job.MediaFolderPath, roots)`;
   - `stem, err := (movie|episode template).Render(track as naming.Track)`;
   - passes `Folder: p.Folder` and `BaseName: stem` in `vault.Request`.
3. `vault.Writer.Write` gains `Request.Folder` (vault-relative, empty means
   the vault root). It:
   - normalises the language, builds `finalPath := naming.VaultPath(filepath.Join(vaultDir, folder), naming.Track{LangISO2: iso2}, stem)`;
   - creates the folder (the destination parent) **before** the temp copy, and
     puts the temp file in that folder so the rename is same-directory;
   - re-checks containment after `EvalSymlinks` (ADR-0024): the resolved
     destination must stay inside the resolved `vaultDir`, exactly like the
     organiser's preflight;
   - records `audio_tracks.file_path` as the **vault-relative** path
     (`movies/Shrek (2001)/...pl.mka`), and `vault_media.vault_folder_path` as
     the relative `TitleFolder`.
4. If derivation fails (`no_arr_target` / `outside_media_roots`), the track is
   still archived, at the **vault root**, with its template-rendered stem. It
   is then `no_arr_target` / `outside_media_roots` in the Vault and is never
   moved until arr reports a target. Archiving must not be blocked by a
   missing library file: the vault is the one library Dubarr owns.
5. Approval already requires a target file (ADR-0021), so the normal case is a
   derivable folder. The fallback exists for a target that disappears between
   approval and extraction.

`EnsureVaultMedia` keeps its identity and receives the relative `TitleFolder`;
an existing media row is not rewritten on archive (the hint is refreshed by an
apply). Acceptance tests that call `vault.Writer` keep working: `Folder` is
optional and empty means the root, so only the new hook sets it.

## Organise Plan and Run

### Rows, paths, and the hash

- Plan rows and apply keep **absolute, resolved** paths internally for every
  filesystem operation (`Lstat`, `Rename`, device check, containment). The API
  response and the database store **vault-relative** paths. This confines the
  relative-path change to two boundaries instead of rewriting every preflight
  helper.
- `planFile` gains the stored (possibly absolute) source, the relative
  destination, and a `rewrite` flag for a legacy absolute row that is already
  `in_place` but whose stored shape is not relative.
- The plan hash covers `(track_id, stored_source, relative_destination, size,
  mtime_ns)` for **every** row, including skipped rows (their destination is
  empty). A target that appears between preview and apply changes the hash and
  yields `stale_plan`, rather than silently leaving a now-movable track behind.
- Apply phase C updates `file_path` for moved tracks and for `rewrite` rows
  (no file operation), in one transaction with the existing guarded
  `WHERE id = ? AND file_path = ?`. A `rewrite` row is not a rename and does
  not write a `vault_organise_files` row (the audit stays a move log; the run
  row still records the count of moves). This is how "existing absolute rows
  are converted by the same run" is honoured even for a row already in place.
- `vault_organise_files` keeps storing whatever was current at the time; old
  rows are absolute, new rows relative. Nothing rewrites history.

### Skipped rows (decision 6)

`PlanFile` keeps `conflict: null`, `changed: false`, and a `reason` from the
closed vocabulary:

| reason | meaning |
|---|---|
| `folder_and_stem` | both the arr folder and the template stem changed |
| `folder_moved` | only the folder changed (arr rename/move) |
| `stem_changed` | only the stem changed (template edit, metadata) |
| `unchanged` | already in place |
| `path_shape` | in place; only the stored path is rewritten relative |
| `no_arr_target` | no derivable target; never moved |
| `outside_media_roots` | target outside every root; never moved |

Skipped rows never create a conflict, never enter `moves`, and never have a
destination. `PlanImpact` gains `skipped` and `rewritten_paths`. A plan with
only skipped/unchanged rows gets **no `plan_id`** (nothing to apply), matching
today's "nothing to move" behaviour.

### Title moves vs single-track moves

A title-level move is **rendered as a group, executed per file**. The response
gains:

```json
"titles": [
  {
    "media_id": 7,
    "title": "Shrek",
    "media_type": "movie",
    "from_folder": "",
    "to_folder": "movies/Shrek (2001)",
    "track_ids": [1, 2, 3],
    "state": "folder_moved"
  }
]
```

- The UI shows a folder line ("`movies/Shrek (2001)` → `movies/Shrek (2001) [4K]`")
  with the tracks beneath it, or a bare track row when only the stem changes.
- Apply **never renames a folder**. A folder rename would move every file in it,
  including a file that is only in the vault (a hand-dropped track, an
  orphaned row's file, a stray `.tmp`), which no preview showed and no audit
  recorded. `os.Rename` is called once per planned track; `os.Remove` remains
  limited to empty directories this request created, deepest first.
- A group is cosmetic: one track can move while a sibling stays (for example a
  sibling with no arr target). The run reports file counts, not title counts.

### Collisions

- **Two library entries project to the same folder** (two roots with the same
  basename, two arr instances, a movie and a series whose roots share a
  basename): sharing a folder is legal -- two editions of one film may live
  together. Exact destination collisions are caught by the existing
  `destination_duplicate` conflict and block the plan. A new **non-blocking**
  `warnings` entry (`shared_folder`, with the media ids) tells the operator
  two titles project into one folder, so the collision is explained rather than
  mysterious.
- **A track already occupies the projected path**: if it is the same track
  resolved-equal, the row is `in_place`; if it is another in-scope track's
  source, apply refuses `path_cycle` (existing); if it is an in-scope track's
  destination, `destination_duplicate`; if it is any other file (a vault-only
  file or a row outside the scope), `destination_exists` blocks. The organiser
  never overwrites and never moves a file it was not shown.
- **A file only in the vault**: because folders are never renamed, it is
  untouched; if it occupies a planned destination, the plan blocks instead of
  replacing it.

### `vault_media.vault_folder_path`: exact fate

- The column stays `NOT NULL`; no migration, no backfill.
- It becomes a **last-applied diagnostic hint**, never read to compute a
  destination. The live projection is always re-derived from the arr target
  path and the template.
- **Movie path**: written on archive as the movie folder
  (`movies/Shrek (2001)`), refreshed by an apply that includes the title.
- **Episode path**: written on archive as the **series** folder
  (`tvseries/Show`, from `arr_library_cache.media_folder_path`), refreshed by
  an apply that includes the title. The per-episode season folder lives only
  in `audio_tracks.file_path`; this column must not try to hold one folder per
  season.
- **Existing rows**: none need rewriting. Nothing reads it for naming, and any
  remaining display resolves both shapes through `vaultpath.Resolve`.
- If a future release wants to drop the column, that is a separate
  orchestrator-owned migration; this plan does not propose one.

## Database: no migration

No column is added, dropped or retyped:

- `audio_tracks.file_path` is `TEXT UNIQUE` accepting a relative value.
- `vault_media.vault_folder_path` is `TEXT NOT NULL` accepting a relative
  value (empty string means the vault root).
- The audit tables keep their vocabulary; a `path_shape` rewrite is not a file
  row.
- `backend/schema.sql` stays byte-identical to `0001_initial.sql`
  (`TestSchemaSQLMirrorsMigration`).

A migration would be required only if a column were dropped or a CHECK
constraint changed; neither is needed. If implementation discovers one is
genuinely required, it is a new `0012_*` migration owned by the orchestrator,
never a hand edit of an applied file or `schema.sql`.

## HTTP and type contracts

No new route. Shapes change:

| Route | Change |
|---|---|
| `GET /api/vault` | `items[]` gains `folder`, `path`, `expected_path`, `location_state`, `path_shape`; the response gains `needs_organise`, `no_arr_target`, `outside_media_roots` counts. Paths are vault-relative. |
| `POST /api/vault/organise/preview` | `files[].source`/`destination` are vault-relative; `files[]` gains `skip: bool` and the seven-value `reason`; `titles[]` grouping added; `warnings[]` added; `impact` gains `skipped` and `rewritten_paths`; `plan_id` is omitted when no move or rewrite is planned. Skipped rows are not conflicts. |
| `POST /api/vault/organise/apply` | Unchanged request; response unchanged (`renamed` counts file moves, not path rewrites). |
| `GET /api/vault/organise/runs` | Unchanged shape; new rows carry relative paths, old rows keep absolute paths. |
| `GET /api/settings`, `PUT /api/settings` | `vault.naming` no longer contains `season_folder` in the served payload; a save carrying it is refused with an error naming `season_folder`. Every other key is untouched. |

`VaultItem.location_state` is the four-value closed set; `path_shape` is
`relative` | `legacy_absolute`. The UI translates the codes and never parses
prose.

## `season_folder` retirement (the established shape)

Follow `track_title_in_mkv` / `imports.options` / `exclude_commentary`:

1. **Gone from the served payload**: add a `case KeyVaultNaming` to
   `settings.serveable` that drops every spelling of `season_folder` from a
   `map[string]json.RawMessage` and then re-marshals the current
   `VaultNaming` (the `KeyMuxOptions` shape, `settings.go:700-730`). It must
   drop the key *before* decoding, because the strict type below refuses it.
   The stored row is left byte-identical. (Today there is no `KeyVaultNaming`
   case, so a stored key would be served raw.)
2. **Gone from defaults and validation**: delete `DefaultSeasonFolder`, the
   struct field, the default map entry, and the season-folder branch of
   `validateVaultNaming`.
3. **Stored value accepted and ignored**: the organiser no longer reads it;
   `serveable` drops it.
4. **A save carrying it is refused with the key named**: give `VaultNaming` an
   `UnmarshalJSON` (the `MuxOptions` pattern, `settings.go:393-410`) that
   rejects `season_folder` with a message naming the key and explaining that
   vault folders now follow the arr library. `strict` still rejects every
   other unknown field.
5. **Frontend**: remove the field from `VaultNamingSettings`, `lib/vault-naming.ts`
   (including `renderSeasonFolder`/`validateSeasonFolder`), `lib/defaults.ts`,
   `lib/settings-help.ts`, `lib/api.ts`, and the tests that pin them. The
   settings preview shows the two stems and says the folder comes from arr.

`vault.naming` still parses `{Season:00}`/`{Episode:00}` inside the episode
stem; only the separate folder knob disappears.

## Edge cases

| Case | Behaviour |
|---|---|
| `target_file_path` empty | `no_arr_target`; archived-at-root track never moves; preview row skipped, not a conflict |
| target outside every media root | `outside_media_roots`; skipped, warning points at `storage.paths.media_roots` |
| media root removed from settings | same as outside: the projection cannot be derived; nothing moves |
| media root renamed and reconfigured | new folders project; tracks show `needs_organise`; apply moves them |
| media root remounted at the same path | target paths still valid; projected paths unchanged |
| `vault_dir` renamed/remounted | relative rows keep working with no DB change; legacy absolute rows show `source_missing` on preview (a blocking conflict, not a silent move) until they move and convert |
| root `/` or a root whose `Base` is unusable | `outside_media_roots` for that root; never derive `//...` |
| two roots share a basename | folders can collide; exact file collisions block, folder sharing warns |
| two arr instances mirror the same title | deterministic pick: `ORDER BY last_seen_at IS NULL, last_seen_at DESC, id DESC LIMIT 1` (the migration-0006 survivor rule) |
| a series track with null season/episode | no matching episode row -> `no_arr_target`; never guessed |
| the projected folder holds foreign files | untouched; mkdir succeeds; only planned tracks move |
| the projected destination is a file, not a folder | `destination_parent` conflict (existing) |
| two tracks of one title, one derivable and one not | the derivable one moves; the other is skipped; the title group is not atomic (and is not presented as such) |
| a legacy absolute row already in place | `in_place`, `path_shape: legacy_absolute`, `rewrite: true`; apply rewrites the row without touching the file |
| a media root inside `vault_dir` | the derivation treats it as unusable (`outside_media_roots`) rather than writing a projection into itself; no storage-settings semantics change in this slice |

## Phases (TDD: failing test first in every phase)

Each phase lands on the feature branch in one PR; P2 and P3 touch the same
setting, so do not release between them.

### P1 -- the pure projection

Tests first: `backend/internal/vaultpath/projection_test.go` (the table above,
plus trailing slashes, nested roots, `/`, `..`, relative targets, two matching
roots) and `location_test.go` (state table). Then implement the package.

Gate: `cd backend && go test ./internal/vaultpath/...`

### P2 -- retire `season_folder` (backend + frontend in one phase)

Tests first: `settings_test.go` (defaults omit it; a stored row is served
without it; a save carrying it fails naming `season_folder`; other templates
still validate), `naming_test.go` (three-argument `VaultPath`), frontend
`vault-naming-settings.test.tsx`. Then change `settings.VaultNaming`,
`serveable`, `UnmarshalJSON`, `validateVaultNaming`, `naming.VaultPath`, and
the frontend files listed above. The organiser passes `""` for the season
folder until P3 (transient, same PR).

Gate: `cd backend && go test ./internal/settings/... ./internal/naming/... ./internal/vaultapi/...`
and `cd frontend && npm run lint && npx vitest run src/test/vault-naming-settings.test.tsx`

### P3 -- the organiser derives the folder

Tests first in `backend/internal/store/vault_organise_test.go` and
`backend/internal/vaultapi/organise_*_test.go`: derivation through the plan
row; skipped rows for no target/outside roots; no plan id when nothing is
movable; hash changes when a target appears; title grouping; duplicate and
shared-folder cases; apply moves each file, never a folder, leaves a foreign
file untouched; relative DB paths; path-shape rewrite. Then:
`VaultTrackPlanRow` gains `ArrTargetPath`/`ArrMediaFolderPath` and loses the
`vault_folder_path` destination input; `buildPlan` uses `vaultpath`;
`preflight`/`resolvePath` resolve relative destinations against `cfg.vaultRoot`;
`commitPaths` writes relative paths and refreshes the media hint.

Gate: `cd backend && go test ./internal/store/... ./internal/vaultapi/...`

### P4 -- Vault page and Organise UI

Tests first: a vaultapi listing test (states, expected path, counts) and
frontend tests for the location badge, skipped rows, group rendering, and the
"no arr target" text. Then `ListVaultTracks` widens its join (deterministic
target pick), `handleList` computes the projection, and `Vault.tsx` renders
the summary, group lines, skipped/section text, and the `path_shape` note.

Gate: `cd backend && go test ./internal/vaultapi/...` and
`cd frontend && npm run build && npm run lint && npm test -- --run`

### P5 -- write path and Copy-on-Work

Tests first: `pipeline_test.go` (projected subfolder, relative DB path, escape
refusal, collision, no-target fallback at root, temp cleanup),
`workdir_test.go` (relative and legacy absolute sources), a `cmd/dubarr` hook
test (extraction lands at the projected path with the template stem), and
`import_queue` read tests for the two new fields. Then the store read, the
hook, `vault.Request.Folder`, the writer, and the `workdir` resolver (three
`New` call sites: syncjob, syncworker x2; each already has settings).

Gate: `cd backend && go test ./internal/vault/... ./internal/workdir/... ./internal/syncjob/... ./internal/syncworker/... ./internal/store/... ./cmd/dubarr/...`

### P6 -- docs and full gates

The orchestrator applies the protected-file proposals below (or the owner
edits them). Then the full gates, and a manual check against a scratch vault:
one movie, one episode, one foreign file in a title folder, one no-target row.

## Acceptance criteria

1. A new extraction of Shrek from `/content/movies/Shrek (2001)/f.mkv` lands
   at `<vault>/movies/Shrek (2001)/<template stem>.pl.mka`, and its
   `audio_tracks.file_path` is relative.
2. An episode from `/content/tvseries/Show/Season 01/e.mkv` lands under
   `tvseries/Show/Season 01/`, with no `season_folder` setting involved.
3. `GET /api/vault` reports `in_place` for (1) and (2) on first load, and
   `needs_organise` after arr renames the title, without any arrsync write.
4. A preview groups a folder move by title and a stem-only move as a single
   track; skipped no-target/outside-root rows are visible, are not conflicts,
   and do not prevent applying the rest.
5. A preview with no movable row has no `plan_id`; a plan with any conflict
   has no `plan_id`; a preview whose arr target appears afterwards is
   `stale_plan`.
6. Apply moves files one at a time: a foreign file in the title's folder is
   untouched, and no folder is renamed.
7. A track whose arr target is gone is never moved or deleted and reads
   "no arr target" in the preview.
8. An exact destination duplicate or an unmanaged file at the destination
   blocks the plan; two titles sharing a folder produce a non-blocking warning.
9. `audio_tracks.file_path` is relative after a move; a legacy absolute row
   already in place is rewritten relative by the run without its file being
   touched; every read (Vault listing, Copy-on-Work) accepts both shapes
   before that.
10. `vault.naming.season_folder` is absent from defaults and from
    `GET /api/settings`; a `PUT` carrying it fails with `season_folder` in the
    message; a stored value is left untouched; the UI has no field.
11. `vault_media.vault_folder_path` holds the movie folder / series folder as
    a relative hint, is never read to plan a destination, and no existing row
    is rewritten by a migration.
12. No migration and no `schema.sql` diff; `TestSchemaSQLMirrorsMigration` is
    green; `git diff --stat` shows no protected file.

## Test plan (exact commands)

Focused, in phase order:

```bash
cd backend && go test ./internal/vaultpath/...
cd backend && go test ./internal/settings/... ./internal/naming/...
cd backend && go test ./internal/store/... ./internal/vaultapi/...
cd backend && go test ./internal/vault/... ./internal/workdir/... ./internal/syncjob/... ./internal/syncworker/... ./cmd/dubarr/...
cd frontend && npm run lint && npx vitest run src/test/vault-naming-settings.test.tsx
```

Full gates (the definition of done):

```bash
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...
cd frontend && npm run build && npm run lint && npm test -- --run
```

Opt-in parity is not needed (no DSP/mux change), but the acceptance suite is
the place for the mixed-shape vault fixture:

```bash
cd backend && go test ./internal/acceptance/...
```

## Protected-file proposals (orchestrator applies; this plan does not)

### New ADR-0025: the vault tree is a projection of the arr library

> The folder a vault track lives in is derived from the arr-reported target
> file path, relative to the configured media root, prefixed by that root's
> folder name. The stem comes from `vault.naming`. Dubarr never reimplements
> Radarr/Sonarr naming (ADR-0014). `season_folder` is retired because the arr
> path already carries the season. `audio_tracks.file_path` is relative to
> `vault_dir`; both shapes are read until a run converts a row. Nothing moves
> until an operator applies an Organise Run (ADR-0022 unchanged); a track with
> no arr target stays where it is and is reported, never moved or deleted. The
> only vault writes are archiving, the two operator lifecycle actions
> (ADR-0015), and this projection. A rename is per file: a folder is never
> renamed, because the vault may contain files Dubarr does not own.

### GLOSSARY.md

- **Media Root**: a configured directory (`storage.paths.media_roots`) that
  maps one of the arr library's top-level folders into the vault tree; its own
  folder name is the first segment of every projected path beneath it.
  _Avoid_: library root, mount.
- **Projected Path**: the vault-relative path a track would have if the arr
  layout and the naming template were applied now -- folder from arr, stem from
  the template. It writes nothing.
  _Avoid_: expected name, desired path.
- **Vault Location State**: a track's relation to its Projected Path --
  `in_place`, `needs_organise`, `no_arr_target` or `outside_media_roots`. It is
  a projection, not a stored status.
  _Avoid_: sync state, file status.
- **Organise Plan**: a previewed list of moves inside the Audio Vault -- one row
  per track, with the source and destination path -- produced from the arr
  layout and the naming templates. Skipped rows (no arr target, outside the
  media roots) are reported but are not conflicts. It writes nothing; a plan
  with any conflict has no id.
- **Vault Reorganisation**: update "Planned (issue #47), not implemented" to
  "Applying the arr layout and the naming templates to files already
  archived -- a previewed plan of source-to-destination moves, applied only on
  approval."

## Out of scope

- The donor-identity work in flight on `feat/donor-identity` (this plan builds
  on its shape; it does not re-open its decisions).
- Transcoding, DSP, sync maths, mux publication, arr polling cadence.
- Series donor support, arr writes, metadata repair.
- Removing/replacing vault tracks, the Vault Trash, purging.
- Auto-organise, a stored "drifted" flag, or an arrsync-time recompute.
- Dropping `vault_media.vault_folder_path` or any schema change.
- Rewriting historical `vault_organise_files` rows to relative paths.
- Repairing a missing legacy file, or auto-detecting a renamed `vault_dir` for
  legacy absolute rows.
- Pagination or scope-by-drift for a large vault.

## Open questions

1. **No media roots configured yet** (fresh install, or the wizard skipped
   them): every track is `outside_media_roots` and the organise preview can
   move nothing. Is "configure media roots first" the intended answer, or
   should there be a fallback folder? The plan assumes the former; a fallback
   would invent a layout, which is what this feature replaces.
2. **Top-level folder name from the root's basename**: two roots named
   `movies` in different mounts project into one `movies/` tree. The plan
   warns and lets exact collisions block. Confirm that is preferable to
   deriving a disambiguated name (for example from the root's parent).
3. **Path-shape rewrites of in-place rows**: the plan rewrites them relative
   during the same run without moving a file, and shows `path_shape` as its own
   reason. Confirm that a database-only row in an otherwise move-only plan is
   acceptable; the alternative is "a row converts only when it actually
   moves", which leaves in-place legacy rows absolute forever.
4. **`vault_folder_path` as a relative hint**: the plan stores it relative and
   never reads it. If a future screen wants to show it, it must resolve both
   shapes. Confirm keeping the column (rather than a later drop migration) is
   preferred.

## Biggest risk

The relative `audio_tracks.file_path` conversion is the riskiest part: it
touches the write path, the organiser's guard, Copy-on-Work staging, and the
Vault listing, and one missed `Resolve` turns a vault track into a
CWD-relative path. The failure surfaces late (a job stages nothing, or a mux
fails), not at the call site. Mitigation is P1's pure `Resolve`/`Locate` table,
a mixed-shape fixture exercised by every reader in P5, and the guarded apply
that never writes a path it did not re-plan.
