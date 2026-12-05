# Vault sets: one donor, one replacement unit (#262)

Status: P0a/P0b (protected documents, migration 0017, backfill, schema/backfill
tests), P1 (store set model and transition table), P2 (set-writing ingest), P3
(retire to Vault Trash with audit), P4 (replacement, and whole-set upgrade
preview/apply), P5 (no automatic replacement), P6 (sync set guard), P7 (mixed-set
and legacy report) and P9 (acceptance) are merged on `main`. P8 (vault UI
grouped by set, whole-set operator preview) is in review on
`feat/262-vault-set-ui`.
Date: 2026-12-04
Authority: `VISION.md` (data-safety invariants: nothing overwritten without an
explicit, previewed operator decision), `AGENTS.md` (state modelling, TDD,
protected files), `GLOSSARY.md` (Vault Set, Donor Group, Vault Trash, Vault
Replacement), ADR-0015 (vault replacement/removal), ADR-0016 (Linux only),
ADR-0026 (auto-accept posture; the branch adds a set-unit note, not a wider
gate), ADR-0028 (vault sets), issue #262.

Protected files (`AGENTS.md`, `VISION.md`, `GLOSSARY.md`, `docs/adr/**`,
`LICENSE`, applied migrations, `backend/schema.sql`) are not edited by a coder.
The plan names the orchestrator-owned document and migration steps separately.

## Goal

A donor's extracted tracks are one lifecycle unit, a **Vault Set**, not a bag of
rows that happen to share `group_uuid`. An upgrade replaces the set as a unit:

- one donor per set; a supplied member is moved to the new set, an unsupplied
  member is retired to the Vault Trash with an audit row;
- at most one member per
  `(vault_media_id, season_number, episode_number, lang_iso2, variant)` across
  all set states exists, enforced by the database;
- a partial donor is refused by default with the missing member named; the
  operator can explicitly replace the set and retire the gap, or keep the
  current set;
- replacement is operator-initiated and previewed; there is no automatic or
  setting-driven whole-set path, and a partial donor always waits for the
  operator;
- sync stages references only from the target track's own active set;
- pre-existing mixed sets are reported by a read-only, previewed operator
  action, never rewritten automatically.

## Non-goals

- #261 (compress reference-only vault tracks), #254/#255 (cross-language
  fallback), #248/#249.
- Re-muxing targets already muxed from the previous set; ADR-0017 owns that.
- Dedupe policy beyond one member per media+season+episode+language+variant
  across all set states.
- Purge of the Vault Trash; `vault_retirements` only records the move.
- Any change to an applied migration or to `backend/schema.sql`.
- A full repair/apply UI for legacy mixed sets. The issue asks for a report.
- Variant inference from donors. A donor track maps to a set member only when
  `(language, variant)` matches; a variant-only member is reported missing.
- Any `vault.options` setting, any auto-accept change, or any automatic
  whole-set replacement. `VISION.md` keeps replacement operator-initiated.

## Interpretation and settled decisions

Operator decisions from the issue are taken as settled. The plan makes four
implementation choices explicit because the issue leaves them at the schema
edge:

1. **Uniqueness is member-key uniqueness (settled: no per-title cap).** The
   unique key is
   `(vault_media_id, COALESCE(season_number,-1), COALESCE(episode_number,-1),
   lang_iso2, variant)` over rows that belong to a set, across all set states. A
   title may therefore hold two active sets only when their member keys are
   disjoint (for example a dubbing set and a lektor set); there is no "one active
   set per title" rule. A new donor that supplies a key already owned by another
   set must replace/retire that set; it is never kept beside it.
2. **Set replacement is by set id, not by `group_uuid`.** `group_uuid` stays as
   the immutable ingest provenance / filename-era identifier. `audio_tracks.set_id`
   is the relational lifecycle key. The writer moves the row's `set_id` and
   `group_uuid` together, so a replaced row never claims the old donor's group.
3. **A whole-set upgrade writes a new set.** The new set is created in
   `installing`; the old set moves `active -> retiring`; supplied members move
   into the new set; unsupplied members are retired; then the old set becomes
   `superseded` and the new one `active`. A failure leaves both sets
   `needs_attention`, never silently mixed.
4. **Replacement is operator-only.** The automatic gate is unchanged: it never
   replaces vault audio, with or without a setting. A partial donor waits for
   the operator, who either replaces the whole set with `retire_missing` or
   keeps the current set. `VISION.md`'s data-safety invariants outrank any
   convenience exception.

### Open questions for the owner

These are named rather than guessed. The phases below assume the answer shown;
if the owner answers differently, phases 1 and 4 change, not the rest.

- When a proposed donor member collides with a member owned by a **different**
  active set, the plan refuses with a 409 naming the other set rather than
  merging two sets. Confirm that no automatic merge is wanted.
- Should an interrupted upgrade be auto-finished by boot reconciliation when
  the per-track replacement audits prove every write, or always require the
  operator? The plan auto-finishes provable forward replacements (existing
  `vault_replacements` machinery) and marks the set-level operation
  `needs_attention` only when it cannot prove the state.

## Document prerequisite (protected; P0a landed)

P0a landed on `feat/262-vault-sets-p0`: it records the set model with **no**
auto-accept exception. `AGENTS.md` needs no exception — its "Vault write-once
against the pipeline" and "Donor auto-approval is gated" bullets keep
auto-accept away from vault audio and call replacement operator-initiated. The
landed wording covers:

- `AGENTS.md`: the two bullets are consistent with replacement being
  operator-initiated and previewed; no opt-in path is named because there is
  none.
- `docs/adr/0015-vault-lifecycle-delete-and-replace.md`: the replacement unit
  is a Vault Set; retirement of an unsupplied member is part of replacement;
  the per-member audit and set states are defined.
- `GLOSSARY.md`: **Vault Set** is added; **Donor Group** is marked as the
  historical `group_uuid` term; a Vault Replacement stays operator-initiated.
- `docs/adr/0028-vault-sets.md`: records the set model and the operator-only
  replacement.
- `docs/adr/0026-donor-auto-accept.md`: the gate is unchanged — it still
  refuses any replacement and a partial set stays pending — while the branch
  appends a #262 note recording the set unit, not a new permission.

No coder may make these edits. `VISION.md` is untouched, and P5 records that the
gate is unchanged rather than widening it.

## Database contract (migration 0017, orchestrator-owned)

New forward migration only: `backend/internal/store/migrations/0017_vault_sets.sql`.
Do not edit 0001–0016 or `backend/schema.sql` (`TestSchemaSQLMirrorsMigration`).

### Exact schema

```sql
-- 0017: promote group_uuid to a Vault Set lifecycle unit (#262).
-- Additive forward migration. schema.sql is not edited.

CREATE TABLE IF NOT EXISTS vault_sets (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    group_uuid TEXT NOT NULL UNIQUE,
    vault_media_id INTEGER NOT NULL REFERENCES vault_media(id) ON DELETE CASCADE,
    season_number INTEGER,
    episode_number INTEGER,
    state TEXT NOT NULL CHECK (state IN
        ('active', 'installing', 'retiring', 'superseded', 'needs_attention')),
    import_queue_id INTEGER REFERENCES import_queue(id) ON DELETE SET NULL,
    donor_label TEXT,                    -- source_release_name of the donor job
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    retired_at DATETIME,
    detail TEXT
);

CREATE INDEX IF NOT EXISTS idx_vault_sets_media
    ON vault_sets(vault_media_id, COALESCE(season_number, -1),
                  COALESCE(episode_number, -1));
CREATE INDEX IF NOT EXISTS idx_vault_sets_state ON vault_sets(state);

ALTER TABLE audio_tracks ADD COLUMN set_id INTEGER
    REFERENCES vault_sets(id) ON DELETE SET NULL;
CREATE INDEX IF NOT EXISTS idx_audio_tracks_set ON audio_tracks(set_id);

CREATE TABLE IF NOT EXISTS vault_set_conflicts (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    kind TEXT NOT NULL CHECK (kind IN
        ('duplicate_member', 'mixed_group', 'legacy_set')),
    vault_media_id INTEGER NOT NULL,
    season_number INTEGER,
    episode_number INTEGER,
    lang_iso2 TEXT,
    variant TEXT,
    group_uuid TEXT,
    track_id INTEGER REFERENCES audio_tracks(id) ON DELETE SET NULL,
    detail TEXT,
    detected_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    resolved_at DATETIME
);
CREATE INDEX IF NOT EXISTS idx_vault_set_conflicts_kind
    ON vault_set_conflicts(kind, detected_at);

CREATE TABLE IF NOT EXISTS vault_retirements (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    set_id INTEGER REFERENCES vault_sets(id) ON DELETE SET NULL,
    track_id INTEGER REFERENCES audio_tracks(id) ON DELETE SET NULL,
    vault_media_id INTEGER NOT NULL,
    season_number INTEGER,
    episode_number INTEGER,
    lang_iso2 TEXT NOT NULL,
    variant TEXT NOT NULL,
    file_path TEXT NOT NULL,              -- vault-relative, old destination
    trash_path TEXT NOT NULL,             -- vault-relative, .trash/...
    sha256 TEXT NOT NULL,
    reason TEXT NOT NULL,
    actor TEXT,
    retired_at DATETIME NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_vault_retirements_set
    ON vault_retirements(set_id);
CREATE INDEX IF NOT EXISTS idx_vault_retirements_track
    ON vault_retirements(track_id);

-- Durable operator approval intent for a whole-set upgrade. Without these
-- columns the extraction worker would have to infer the set from JSON.
ALTER TABLE import_queue ADD COLUMN replace_set_id INTEGER
    REFERENCES vault_sets(id) ON DELETE SET NULL;
ALTER TABLE import_queue ADD COLUMN retire_unsupplied BOOLEAN NOT NULL DEFAULT 0;

-- Created last, after the backfill. One member per
-- media+season+episode+language+variant across all set states: the partial
-- index cannot read vault_sets.state, so a set must be member-less before it
-- becomes superseded. Rows with set_id NULL are pre-0017 legacy duplicates;
-- they are reported, never used.
CREATE UNIQUE INDEX IF NOT EXISTS idx_audio_tracks_one_active_member
    ON audio_tracks(vault_media_id, COALESCE(season_number, -1),
                    COALESCE(episode_number, -1), lang_iso2, variant)
    WHERE set_id IS NOT NULL;
```

### Backfill and duplicate policy

The migration is deterministic and never moves or rewrites audio bytes:

1. Create one `vault_sets` row per distinct `audio_tracks.group_uuid` — not per
   media/season/episode group — state `active`. The group's **earliest row**
   (`MIN(id)`) supplies `vault_media_id`, `season_number`, `episode_number`,
   `import_queue_id`, `donor_label` (`source_release_name`) and `created_at`.
2. Attach the **highest `audio_tracks.id`** row for each member key to its set.
   Every other row for that key keeps `set_id NULL` and gets a
   `duplicate_member` row in `vault_set_conflicts`. It stays on disk and in the
   vault listing, but is never a reference, reuse target, or upgrade target.
3. If a set lost every member to step 2, set its state `superseded` with a
   `legacy_set` conflict row.
4. Detect pre-existing mixed sets: one `group_uuid` with more than one distinct
   `COALESCE(import_queue_id, -1)`, `COALESCE(source_release_name, '')`, raw
   `vault_media_id`, `COALESCE(season_number, -1)` or
   `COALESCE(episode_number, -1)` gets a `mixed_group` conflict row with detail
   "pre-0017 group spans more than one donor job, release, title or episode;
   review and re-extract". Queue/release-only mixing stays `active`; a crossing
   of `vault_media_id`, season or episode also moves the set to
   `needs_attention`, so it can never supply a reference. The predicate is
   group-wide — measured over every row sharing the `group_uuid`, including
   rows detached in step 2 — so it is conservative: it can quarantine a set
   whose surviving members share a title when detached legacy rows sit
   elsewhere. A later tightening must scope to attached members and compare
   against the set's own media/season/episode. The member-less `superseded`
   rule (3a) runs first, and the crossing check is guarded on the set still
   having a member: a group that lost every row to newer duplicates stays
   `superseded` even if it crosses titles. No row and no file is moved. The
   report in P7 shows all of it.
5. Then create the unique member index. It covers only `set_id IS NOT NULL`, so
   step 2's losers cannot make the migration fail.

Reference SQL — an excerpt of the insert/attach steps only. The `legacy_set` /
`superseded` update (3a), the `mixed_group` insert and the `needs_attention`
guard (3b/3b-bis) are described in the prose above and must match the shipped
migration; this block does not restate them. `vault_sets.group_uuid` is
UNIQUE, so one set per `group_uuid` is built from the group's earliest row
rather than from a `GROUP BY` over media/season/episode — a corrupt multi-media
group would violate the reference form:

```sql
INSERT INTO vault_sets
    (group_uuid, vault_media_id, season_number, episode_number, state,
     import_queue_id, donor_label, created_at)
SELECT t.group_uuid, t.vault_media_id, t.season_number, t.episode_number,
       'active', t.import_queue_id, t.source_release_name, t.created_at
  FROM audio_tracks t
  JOIN (SELECT group_uuid, MIN(id) AS id
          FROM audio_tracks
         GROUP BY group_uuid) first
    ON first.id = t.id;

UPDATE audio_tracks
   SET set_id = (SELECT s.id FROM vault_sets s
                  WHERE s.group_uuid = audio_tracks.group_uuid)
 WHERE EXISTS (SELECT 1 FROM vault_sets s
                WHERE s.group_uuid = audio_tracks.group_uuid)
   AND NOT EXISTS (
       SELECT 1 FROM audio_tracks newer
         JOIN vault_sets ns ON ns.group_uuid = newer.group_uuid
        WHERE newer.vault_media_id = audio_tracks.vault_media_id
          AND COALESCE(newer.season_number, -1) =
              COALESCE(audio_tracks.season_number, -1)
          AND COALESCE(newer.episode_number, -1) =
              COALESCE(audio_tracks.episode_number, -1)
          AND newer.lang_iso2 = audio_tracks.lang_iso2
          AND newer.variant = audio_tracks.variant
          AND newer.id > audio_tracks.id);

INSERT INTO vault_set_conflicts
    (kind, vault_media_id, season_number, episode_number, lang_iso2, variant,
     group_uuid, track_id, detail)
SELECT 'duplicate_member', vault_media_id, season_number, episode_number,
       lang_iso2, variant, group_uuid, id,
       'pre-0017 duplicate member; kept as legacy and excluded from set reuse'
  FROM audio_tracks WHERE set_id IS NULL;
```

The migration test must seed a legacy DB with (a) two groups for one title and
the same language, (b) one mixed group with two queue ids, (c) a clean group,
and (d) one group crossing a title or episode (asserted `needs_attention` while
its `mixed_group` row is still written). It asserts the winner, the conflict
rows, the unique index, and that no file path or digest changed.

## State model (AGENTS.md)

One owner: `backend/internal/store/vault_sets.go`.

```go
type VaultSetState string

const (
    VaultSetActive         VaultSetState = "active"
    VaultSetInstalling     VaultSetState = "installing"
    VaultSetRetiring       VaultSetState = "retiring"
    VaultSetSuperseded     VaultSetState = "superseded"
    VaultSetNeedsAttention VaultSetState = "needs_attention"
)
```

Transition table (creation is not a transition: a new set is created `active`
for an ordinary archive or `installing` for an upgrade):

| From | Legal to |
|---|---|
| `active` | `retiring`, `superseded` |
| `installing` | `active`, `superseded`, `needs_attention` |
| `retiring` | `active`, `superseded`, `needs_attention` |
| `needs_attention` | `active` (via `ActivateVaultSet` only), `superseded` |
| `superseded` | — terminal |

`active -> retiring -> active` is the compensation path when an upgrade fails
before any member is moved. `installing -> superseded` is an abandoned new set.
`retiring -> superseded` is the completed old set. `needs_attention` is
terminal until an operator action supplies evidence for one of its two exits.
`needs_attention -> active` is not a bare state write and is reached only
through `ActivateVaultSet(ctx, id, evidence)`: the set's group spans more than
one title/episode (or an upgrade failure is unproven), and re-admitting it
would let `SiblingVaultTracks(state='active')` stage the cross-title sibling
again. `ActivateVaultSet` verifies every member now shares the set's
`vault_media_id`, season and episode, or that reconciliation proved the
upgrade, then calls the unexported `transitionVaultSet` inside the same
transaction. Activation requires at least one member (an empty `needs_attention`
set is refused with a typed error) and clears `detail`. Entering
`needs_attention` carries a required reason, written in the same UPDATE by
`MarkVaultSetNeedsAttention(ctx, id, reason)`; the `installing`/`retiring ->
active` compensation also clears `detail`. The exported `TransitionVaultSet`
refuses the `needs_attention -> active` edge outright, so this edge is
reachable only through `ActivateVaultSet`; the transition table stays pure.

`CanTransitionVaultSet(from, to)` is a table test: every legal move and a
sample of illegal ones (self, unknown, `superseded -> *`, `installing ->
retiring`, `active -> installing`). `vaultSetMoveClause(to)` derives the SQL
`WHERE state IN (...)` from the same table; every transition write goes through
the unexported `transitionVaultSet` (exposed as `TransitionVaultSet`), with
`ActivateVaultSet` the sole caller for `needs_attention -> active`.

## Contracts touched

| Contract | Change |
|---|---|
| DB | `vault_sets`, `audio_tracks.set_id`, unique member-per-key index across all set states, `vault_set_conflicts`, `vault_retirements`, `import_queue.replace_set_id`, `import_queue.retire_unsupplied`. New migration 0017 only. |
| `store.VaultTrackRecord` / `VaultTrackListing` | add `SetID`, and listing exposes `SetGroupUUID`, `SetState`, `SetDonorLabel`. |
| `store.SiblingVaultTracks` | becomes set-scoped: `SiblingVaultTracks(ctx, setID, excludeTrackID)`, joining `vault_sets` and requiring `state='active'`; never accepts a `group_uuid` from a caller. |
| `store.ImportApproval` | add `ReplaceSetID int64`, `RetireUnsupplied bool`; multiple `ReplaceVaultTrackID` entries are legal only when all belong to that set. |
| `store.ImportExtractionJob` | add `ReplaceSetID`, `RetireUnsupplied`. |
| `store.VaultTrackUpdate` / `VaultReplacementDetail` | add `NewSetID`, `NewGroupUUID`; completion updates `set_id` and `group_uuid` under the old-set guard and only into an `active`/`installing` target set. |
| `vault.Request` | add `ReplaceSetID`; `SetID` is required for a new track and is written to `audio_tracks.set_id`. |
| `GET /api/vault` | `items[]` add `set_id` (number or null), `set_group_uuid`, `set_state`, `set_donor`. No removal of existing fields. |
| `GET /api/vault/sets` | read-only list of sets with members, state, donor label, mixed flag. `mixed` is true when the five dimensions disagree or when an unresolved `vault_set_conflicts` `mixed_group` row names the set — carried in `mixed_group_conflict` so a detached duplicate cannot hide behind a clean-looking set; `legacy` lists the `set_id NULL` rows. |
| `GET /api/vault/sets/anomalies` | read-only report of `mixed_group` and legacy/duplicate conflicts, each carrying its file path where the row still has a track, plus the computed mixed sets. No apply route; no writes. |
| `GET /api/queue/{id}/upgrade` | add `set`: `{set_id, state, members[], proposed[], missing[], complete}`. Existing `old`/`new` keep the clicked member for compatibility. |
| `POST /api/queue/{id}/upgrade` | body adds `retire_missing` (bool), the operator's explicit choice; persisted as `import_queue.retire_unsupplied`. A partial request answers 409 naming the missing member unless `retire_missing` is true; no setting fallback. Canvas hash binds every member and the flag. |

## Phases

Each remaining phase is one coder unit: branch from `main`, TDD, one
conventional commit (or a small commit series) and a PR. P0a/P0b are
orchestrator-owned and have already landed on `feat/262-vault-sets-p0`; coders
do not edit them.

### P0a — protected vocabulary and ADR amendment (orchestrator, landed)

Branch: `feat/262-vault-sets-p0`. Files: `AGENTS.md`, `GLOSSARY.md`, ADR-0015,
ADR-0028, `docs/adr/0026-donor-auto-accept.md` (a set-unit note, not a widened
gate). Adds **Vault Set**, defines retirement as replacement, and records
replacement as operator-initiated with no auto-accept exception. ADR-0026's
`Status:` line sits between its two amendments and is left as is. No code.
Exit: owner review; the words match P0b/P5. **Landed.**

### P0b — migration 0017 (orchestrator, landed)

Branch: `feat/262-vault-sets-p0`. Files:
`backend/internal/store/migrations/0017_vault_sets.sql` plus
`backend/internal/store/vault_sets_migration_test.go` (test is not protected).
Implements the exact schema and backfill above. Exit (passed):
`cd backend && go test ./internal/store -run 'Migration|VaultSet' && go test ./internal/store`.
Also asserted `backend/schema.sql` is byte-identical to 0001.

### P1 — store set domain and transition table

Branch: `feat/262-vault-set-model`.
Files: `backend/internal/store/vault_sets.go` (new),
`backend/internal/store/vault_sets_test.go` (new),
`backend/internal/store/vault_tracks.go` (read `set_id`).

Adds the typed states, transition table, `CanTransitionVaultSet`,
`vaultSetMoveClause`, `CreateVaultSet` (only `active`/`installing`),
`VaultSetByID`, `VaultSetByGroupUUID`, `VaultSetMembers`,
`TransitionVaultSet` (guarded SQL), and set listing. `ActivateVaultSet(ctx, id,
evidence)` is the only path to `needs_attention -> active`;
`MarkVaultSetNeedsAttention(ctx, id, reason)` is the only path into
`needs_attention`. New writes still omit `set_id` in this phase; the nullable
column keeps the tree green.

The partial unique index forces two contracts here:

- `TransitionVaultSet` refuses `superseded` while the set still holds a member:
  the index cannot read the set's state, so a member left behind under a
  terminal set would lock that `(media, season, episode, language, variant)` key
  forever.
- `RecordVaultTrack`'s duplicate check (`ErrVaultSetMemberExists`) looks across
  **all** set states, not just `active`, so a raw UNIQUE error never leaks to the
  caller.

Exit: `cd backend && go test ./internal/store -run 'VaultSet|Migration' && go test ./internal/store`.

### P2 — every archive writes one set

Branch: `feat/262-vault-set-ingest`.
Files: `backend/internal/store/vault_tracks.go`,
`backend/internal/store/vault_sets.go`, `backend/internal/vault/pipeline.go`,
`backend/internal/vault/pipeline_test.go`, `backend/cmd/dubarr/main.go`,
`backend/cmd/dubarr/wiring_test.go`, test fakes in `vault/reconcile_test.go`.

- `newVaultHook` creates exactly one set per extraction job (ordinary archive:
  `active`) and passes its id and one group UUID to every `writer.Write`.
- `RecordVaultTrack` requires a member key and is lenient about `set_id 0`
  (fixtures and legacy rows); the production pipeline's `writeNew` refuses a new
  archive without a set id. A duplicate member — refused with a typed
  `ErrVaultSetMemberExists` naming the language and variant, before the file is
  copied — is detected across all set states, not just `active`.
- `ListVaultTracks` joins the set state and donor label; legacy `set_id NULL`
  rows are marked `legacy`.
- `VaultTracksForTarget` keeps only active-set members; legacy duplicates never
  become reuse/upgrade candidates.
Exit: `cd backend && go test ./internal/vault ./internal/store ./cmd/dubarr`.

### P3 — retire a member to the Vault Trash with an audit row

Branch: `feat/262-vault-retire-to-trash`.
Files: `backend/internal/store/vault_retirements.go` (new),
`backend/internal/store/vault_retirements_test.go` (new),
`backend/internal/vault/pipeline.go` (`RetireTrack`), `backend/internal/vault/pipeline_test.go`.

`RetireTrack` verifies the stored identity/digest, hard-links or moves the file
to `.trash/` using `naming.TrashPath`, inserts the `vault_retirements` row and
deletes the `audio_tracks` row in one DB transaction, then removes the original
destination. A rolled-back DB failure removes the trash link and keeps the
original; a landed-but-unproven commit keeps the link and finishes the unlink if
the original still exists. If the retired row was the set's last member,
`TransitionVaultSet` moves the set to `superseded`. Nothing is purged.
Exit: `cd backend && go test ./internal/vault ./internal/store -run 'Retire|VaultSet'`.

**Known gap (P3), follow-up work.** The order is commit → unlink → power loss:
the audit insert + row delete commit under WAL `synchronous=NORMAL`, then the
original is unlinked and its directory fsynced. A power loss after the unlink,
while the WAL commit frame is not durable, rolls the commit back. The
`audio_tracks` row returns, the file is gone from its path, and the bytes remain
only in `.trash` with no audit row. The window is narrow and the bytes are never
lost. Intended fix, not silently dropped: a boot reconciliation that matches a
missing original against a `.trash` file by the stored digest (restore it or
re-record the audit), or the prepared→committed pattern `vault_replacements`
already uses if a new migration is acceptable.

### P4a — writer and reconciliation move a row between sets

Branch: `feat/262-set-replacement-primitives`.
Files: `backend/internal/vault/pipeline.go`, `backend/internal/vault/reconcile.go`,
`backend/internal/store/vault_replacements.go`,
`backend/internal/vault/pipeline_test.go`, `backend/internal/vault/reconcile_test.go`.

- `Request.ReplaceSetID` verifies the old row belongs to that set.
- `CompleteVaultReplacement` gains `NewSetID`/`NewGroupUUID`, guarded by
  `WHERE id = ? AND sha256 = ? AND set_id = ?`; the row's `group_uuid` and
  `set_id` move in the same transaction as the digest metadata.
- The target set's state is enforced in the same UPDATE's `WHERE`, which includes
  `set_id = (SELECT id FROM vault_sets WHERE id = ? AND state IN ('active','installing'))`.
  A terminal or in-flight target (`superseded`, `retiring`, `needs_attention`)
  matches zero rows, and the writer returns a typed refusal rather than a
  strand: `superseded` is terminal and a stranded member would lock the key
  forever, since the unique index cannot read set state.
- `VaultReplacementDetail` carries the new set/group so boot reconciliation can
  finish a swap that crashed after the rename. A zero value preserves the old
  set/group for pre-0017 prepared rows.
- Multiple replacement rows are allowed, each still one track and one audit.
Exit: `cd backend && go test ./internal/vault ./internal/store -run 'Replacement|VaultSet'`.

### P4b — whole-set upgrade preview and apply

Branch: `feat/262-whole-set-upgrade`.
Files: `backend/internal/store/import_queue.go`,
`backend/internal/store/import_queue_extraction_test.go`,
`backend/internal/queue/queue.go`, `backend/internal/queue/upgrade_test.go`,
`backend/cmd/dubarr/main.go`, `backend/cmd/dubarr/wiring_test.go`.

- `upgradePreviewFor` loads the clicked member's set, all its members, and the
  donor's decisions. It returns `members`, `proposed`, `missing`, `complete`.
  A proposed member whose key is active in a *different* set is a 409 naming
  that set; no merge.
- The preview hash covers the set id, every member id/digest, every proposed
  stream index/language/variant, the missing list and donor stamp.
- `ApproveImportCandidate` records one selection per proposed track (multiple
  `ReplaceVaultTrackID` values allowed when all belong to `ReplaceSetID`), plus
  `ReplaceSetID` and `RetireUnsupplied`.
- The hook creates a new `installing` set with the new group UUID, writes every
  proposed track into it (replacement for old members; new archive for a new
  language), retires every old member the donor does not supply only when the
  operator approved `retire_missing`, then `retiring -> superseded` and
  `installing -> active`. A compensated early failure returns the old set to
  `active`; an unprovable partial failure leaves both sets `needs_attention`.
- Archive-only upgrades (target already has the language) still complete the set
  transitions before the hook returns.
Exit: `cd backend && go test ./internal/queue ./internal/vault ./internal/store ./cmd/dubarr`.

### P5 — no automatic replacement (decision recorded)

No coder unit; the phase id stays so later references remain valid.

Operator decision: the automatic whole-set replacement is dropped.
`VISION.md`'s data-safety invariants — nothing overwritten without an explicit,
previewed operator decision — outrank the convenience path, so:

- the auto-accept gate is unchanged: it never replaces vault audio, whole set
  or single track;
- no `vault.options` section and no `replace_partial_set` setting are added;
- a partial donor always waits in `pending_approval` for the operator, who
  either previews and replaces the whole set with `retire_missing=true` or
  keeps the current set;
- a complete donor set is approved exactly as today.

No settings files, no automatch change, no new badge. `VISION.md` is not
touched. Exit: no test transition; P4b/P9 already cover the operator path.

### P6 — sync never stages a cross-set reference

Branch: `fix/262-sync-cross-set-reference`.
Files: `backend/internal/store/sync_jobs.go`,
`backend/internal/store/sync_jobs_test.go`,
`backend/internal/syncjob/syncjob.go`, `backend/internal/syncjob/syncjob_test.go`,
`backend/internal/acceptance/measure_sync_test.go` (signature only).

`SiblingVaultTracks` takes the target's `set_id` (not a caller-supplied
`group_uuid`), joins `vault_sets`, and returns only `state='active'` members of
that same set. `runAnalysis` reads the target's set state first: a target in
`retiring`, `installing`, `needs_attention` or `superseded` refuses analysis
with a clear job error rather than staging a stale anchor. Table tests cover:
same-set sibling staged; cross-set row never staged; legacy `set_id NULL` never
staged; inactive target set refused.

Exit: `cd backend && go test ./internal/store ./internal/syncjob -run 'Sibling|Reference|VaultSet'`
and, if the acceptance fixture is available,
`cd backend && go test ./internal/acceptance -run 'MeasureSync'`.

### P7 — explicit mixed-set and legacy report

Branch: `feat/262-vault-set-report`.
Files: `backend/internal/store/vault_sets.go`,
`backend/internal/store/vault_sets_test.go`, `backend/internal/vaultapi/vault.go`,
`backend/internal/vaultapi/vault_test.go`.

Adds read-only routes:

- `GET /api/vault/sets`: sets with members, state, donor label, and a computed
  `mixed` flag over all five dimensions (`import_queue_id`,
  `source_release_name`, `vault_media_id`, season, episode). `state` is exposed
  so a `needs_attention` title/episode crossing is visible. The flag also folds
  in an unresolved `mixed_group` conflict that names the set (`mixed_group_conflict`
  explains a mixed set with no disagreeing dimension), so a conflict cannot hide
  behind a clean-looking set. `detail`, `retired_at` and `resolved_at` are
  always present in JSON (empty, not omitted) so a client can read a stable shape.
- `GET /api/vault/sets/anomalies`: `vault_set_conflicts` plus computed mixed
  sets, with the file path each row still holds.

No UPDATE, no apply route, no automatic rewrite. A test seeds a mixed set and a
duplicate loser, calls both routes, and asserts the DB rows are unchanged.
Exit: `cd backend && go test ./internal/vaultapi ./internal/store`.

### P8 — vault UI: group by set and whole-set operator preview

Branch: `feat/262-vault-set-ui`.
Files: `frontend/src/lib/api.ts`, `frontend/src/lib/vault.ts`,
`frontend/src/components/vault/TrackGroups.tsx`,
`frontend/src/pages/Donors.tsx`, `frontend/src/pages/Vault.tsx`,
`frontend/src/test/donors.test.tsx`, `frontend/src/test/vault-*.test.tsx`,
`backend/web/**`.

- Vault list groups rows by set within a folder, with the donor label, set
  state, member count, and a separate `Legacy / unset` group for `set_id NULL`.
- Upgrade preview lists all set members, the proposed donor track for each, and
  a named missing list. A partial donor gets two explicit choices: “Replace the
  whole set and retire the missing member” (sends `retire_missing: true`) or
  keep the current set. No mixed-set option and no settings toggle; replacement
  is only ever the operator's previewed choice.
- `backend/web/**` is regenerated by `npm run build` and committed.

**Verification limitation:** the coder builds the SPA locally, regenerates
`backend/web` with `npm run build` and commits the output (never hand-edited).
CI still builds the SPA and compares it against the committed bundle, so CI
remains the authority on whether `backend/web` is current. Do not hand-edit
`backend/web`. Host capabilities are recorded in `.opencode/TOOLBOX.md`
(probed 2026-12-05).

### P9 — acceptance and regression pins

Branch: `test/262-vault-set-acceptance`.
Files: `backend/internal/acceptance/vault_set_test.go` (new), plus the table
tests from P1/P6 if any assertion is still missing.

One store/vault-level acceptance test with temporary vault and work directories
(no media fixture required; the writer hashes bytes):

1. approve donor A with English+Polish; assert one active set, one group, two
   members;
2. preview and apply donor B with both languages; assert one new set, one new
   group, both rows moved, both old files in `.trash`, one
   `vault_replacements` audit per member, old set `superseded`;
3. seed donor C with Polish only; assert default 409 naming `English`, then
   apply with `retire_missing=true` and assert English in
   `vault_retirements` and `.trash`, Polish moved, no mixed set;
4. seed a mixed group and a duplicate member directly in SQL; assert the P7
   report lists both and no row changed;
5. run `SiblingVaultTracks` for a cross-set member and assert zero references.

Exit: `cd backend && go test ./internal/acceptance -run 'VaultSet'`.

## Edge cases

| Case | Behaviour |
|---|---|
| Donor supplies every current member | New set, old set `superseded`; every old row moves; one audit per member. |
| Donor supplies a subset | 409 naming each missing member by language/variant; explicit `retire_missing` moves them to Trash with `vault_retirements`; no silent gap. |
| Partial donor in the automatic path | Stays `pending_approval`; the gate never replaces, and there is no setting to opt in. |
| Operator keeps the current set | No set transition, no file write, no audit row; the import row is unchanged. |
| Donor supplies a language absent from the set | It is a new member of the new set; it does not trigger a missing-member refusal. |
| Proposed language is active in another set | 409 naming the other set; no merge, no automatic retirement of a set the operator did not preview. |
| Two members differ only by variant | Distinct member keys; a donor that supplies one variant does not replace the other; the other is reported missing unless the donor supplies it. |
| Archive-only upgrade (target already has the language) | Still completes set replacement/retirement before the hook returns. |
| New donor for an existing language outside the upgrade route | Refused by `ErrVaultSetMemberExists` before any file copy. |
| Upgrade fails before the first write | Old set returns `retiring -> active`; new `installing` set is abandoned/superseded. |
| Upgrade fails after some writes | Both sets `needs_attention`; sync refuses both; the report names them. Reconciliation may finish only provable forward swaps. |
| Target row belongs to a `retiring`/`needs_attention` set | Analysis refuses; no stale reference. |
| Legacy duplicate row (`set_id NULL`) | Listing shows it in the Legacy group; never reused, upgraded, or staged. |
| Media row deleted | `vault_sets` cascades; audit rows keep text paths and `track_id` becomes NULL. |
| Movie `season_number`/`episode_number` NULL | `COALESCE(...,-1)` in the index makes NULLs equal, as intended. |
| Empty/unknown set id in API | 404/400, never a write. |

## Acceptance criteria mapping

| Issue acceptance | Phase |
|---|---|
| Whole-set upgrade replaces every member: one group, one donor, preview lists all, audit rows for all | P4a, P4b, P9 |
| Partial donor waits for the operator, names the missing member, no mixed set | P4b, P5, P9 |
| Retired reference in Vault Trash with audit row keeping the path | P3, P9 |
| Sync never stages a cross-set sibling; table test proves legal/illegal moves | P1, P6 |
| Existing mixed sets reported by explicit previewed action, nothing rewritten | P7, P9 |
| One member per media+season+episode+language+variant across all set states enforced by DB | P0b, P2 |
| Vault list groups by set, upgrade preview shows the whole set | P8 |

## Test plan (exact commands)

Backend, per phase:

```sh
cd backend
go test ./internal/store -run 'VaultSet|Migration'
go test ./internal/store
go test ./internal/vault -run 'Retire|Replacement|VaultSet'
go test ./internal/vault
go test ./internal/queue -run 'Upgrade|Partial'
go test ./internal/queue
go test ./internal/syncjob -run 'Sibling|Reference'
go test ./internal/syncjob
go test ./internal/vaultapi
go test ./internal/acceptance -run 'VaultSet'
```

Full backend gate before any PR:

```sh
cd backend
go build ./cmd/dubarr
go test ./...
go vet ./...
```

Frontend (node 26/npm 12 on this host; local build allowed, and CI remains the authority on the committed bundle):

```sh
cd frontend
npm ci --no-audit --no-fund
npm run lint
npm test
npm run build          # must regenerate backend/web
```

Migration-specific check (P0b, repeat after any schema-adjacent change):

```sh
cd backend
go test ./internal/store -run 'TestSchemaSQLMirrorsMigration|Migration'
```

No `DUBARR_PARITY=1` run is needed: nothing in this change touches windowed
decode. No Docker/lab run is required; P9 is a store/vault acceptance test.

## Out of scope (explicit)

- #261 (compress reference-only tracks), #254/#255 (fallback references),
  #248/#249 (piecewise work).
- Re-muxing targets that carry audio from the superseded set; ADR-0017 owns the
  re-apply, and the preview only lists affected targets.
- A repair/apply workflow for legacy mixed sets or duplicate losers; P7 reports
  only.
- Vault Trash purge.
- Any `vault.options` setting, auto-accept change, or automatic whole-set
  replacement; P5 only records that the gate is unchanged.
- Donor variant inference, edition/orphan columns (ADR-0015’s unbuilt half).
- Any Windows path or script.
- Any coder edit to `backend/schema.sql`, 0001–0016, `VISION.md`,
  `GLOSSARY.md`, `docs/adr/**`, `LICENSE`. `AGENTS.md` and the other protected
  documents change only through P0a, under the orchestrator.

## Risks

1. **Scope creep back to automation (decision recorded).** An earlier draft
   allowed an opt-in automatic whole-set replacement. The operator dropped it:
   `VISION.md`'s data-safety invariants outrank convenience, replacement is
   operator-only, and ADR-0026's gate is unchanged (it gains only a set-unit
   note). A later `vault.options` toggle would contradict this plan and needs a
   new decision.
2. **Migration duplicate policy.** The winner-by-highest-id rule means a
   pre-existing duplicate row becomes legacy and unusable. That is deliberate
   (no silent file move), but the owner should see the count before release.
   P0b’s test must prove the unique index can be created on a dirty DB.
3. **Set-level crash recovery.** Per-track `vault_replacements` reconciliation
   already proves a single swap; a set can still end in `needs_attention`. The
   plan does not invent automatic repair beyond the provable forward case.
4. **Frontend built locally, CI still the authority.** The host runs node 26/npm
   12 (`.opencode/TOOLBOX.md`, probed 2026-12-05), so P8 builds the SPA here and
   commits the regenerated `backend/web` bundle. CI rebuilds and fails if the
   committed bundle differs, so CI remains the authority on whether it is
   current.
5. **Multiple active sets with disjoint keys (settled).** Strictly one member
   per key, no per-title cap: the plan permits a dubbing and a lektor set side by
   side. A title-level cap would change the unique index and P6/P8 grouping; it
   is not what the issue was resolved to mean.
