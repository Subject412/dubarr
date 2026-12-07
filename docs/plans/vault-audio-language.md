# Vault audio and language — #322, #323, #324, #327

Status: proposed (planner output; no code written)
Scope owner: `probe` language policy, donor/transcode language inputs, vault file
metadata, reference compression
Base: `main` at `6091186` (lab `0.10.0-lab`)

## Goal

1. **#323** — one language parser and one acceptance policy, owned by
   `internal/probe`, used by settings, the vault writer, transcode rules, donor
   assignment and the mux. `zz`, `zzz` and `klingon` are refused; a 3-letter code
   is accepted only when the table resolves it to a canonical ISO 639-1 code.
2. **#322** — the untagged-track language field becomes a searchable combobox
   fed by the full vocabulary from the API (code + display name), not a
   `datalist` derived from the current row. No free text can be stored.
3. **#324** — both vault write paths write the stored ISO 639-2/B language code
   and the language-name track title into the archived `.mka`. Existing files
   get a previewed, operator-triggered backfill; nothing is rewritten silently.
4. **#327** — a size guard stops reference compression from enlarging a
   reference at ingest; a "Compress existing references" action in Vault
   options previews archived reference-only tracks, applies only with explicit
   confirmation, moves originals to the Vault Trash, records one audit row per
   file, and updates digest + codec metadata without touching identity.

## Non-goals

- No metadata repair of titles, years or identifiers. The arr mirror stays the
  only source; dubarr writes no arr metadata (`VISION.md`, ADR-0014).
- No re-extraction, re-download or automatic replacement of a track. A legacy
  row whose stored language is not in the vocabulary is reported, not guessed.
- No compression of archival/dub tracks, target files or donor files.
- No new job type, worker, scheduler or background queue. Both vault actions are
  synchronous operator requests with per-file continue-and-report, following the
  organise/replacement pattern. No new settings key.
- No UI upgrade of the Settings language-policy lists or Setup language lists to
  the combobox. Their server-side acceptance changes; their text inputs stay.
- No database migration. `size_bytes` is **not** added; previews stat the file
  and the audit bytes live in the existing `vault_replacements.detail` JSON
  (see Decisions). No protected file is edited by this plan.

## Verified facts this plan relies on

- Language table and parsers: `backend/internal/probe/iso639.go`
  (`iso639Table` `:20-97`, `ISO639_1` `:129-152`, `ISO639_2B` `:154-173`,
  `LanguageName` `:175-192`). `ISO639_1` currently passes an unmapped 2-letter
  code through (`:148-150`); `ISO639_2B` passes an unmapped 3-letter code through
  (`:169-171`). The table has 75 rows and is unexported.
- The five divergent policies the issue names:
  `settings.normaliseLanguage` `backend/internal/settings/settings.go:1528-1539`
  (uses `ISO639_1`), `settings.normalisePolicyGroup` `:1844-1870`,
  `vault.normalizeLanguage` `backend/internal/vault/pipeline.go:1413-1432`
  (local 3-letter fallback, only caller `Writer.Write:236`),
  `transcode.validateRule` `backend/internal/transcode/rule.go:313-316` with
  `langPattern` `:259` (shape only), donor approval
  `backend/internal/queue/queue.go:442` (uses `ISO639_1`; `zz` passes),
  and the donor UI `frontend/src/pages/Donors.tsx:172-191,204-275,300-307`.
- Donor assignment is a request, not a stored value: `?assign=` is parsed by
  `watchAssignments` (`queue/watch_files.go:298-337`) and normalised by
  `donor.DecideWithAssignment` (`donor/tracks.go:100-158`, `:130`). Approval
  stores `ImportTrackSelection.LangISO2` (`queue/queue.go:488-496`).
- Vault write paths: `extract.wrapMatroska` (`extract/process.go:388-414`,
  ffmpeg argv `:402-403`), `extract.extractWithFFmpeg` (`:423-449`, argv `:432`),
  `extract.encodeReference` (`:255-283`). Neither path passes `-metadata`.
  The staged file is published byte-for-byte by `vault.Writer.writeNew`
  (`vault/pipeline.go:267-430`); the row gets `LangISO2`/`LangISO3` at `:386-387`.
  `transcode.BuildArgs` writes `language=<req.LangISO2>` at
  `transcode/transcode.go:352-354` (and the trim/segments variants at
  `trim.go:149-153`, `segments.go:262-266`).
- Reference compression: setting `vault.options.compress_references`
  (`settings/settings.go:615-624`, seed `:768-770`, strict decode `:1681-1684`);
  read once per job `extract/process.go:121-151`; encode plan is Opus 96 kbps,
  48 kHz, stereo `:259-265`; no size comparison. `audio_tracks` has no size
  column (`schema.sql:147-169`); the vault list already stats files
  (`vaultapi/vault.go:201-204,324-337`).
- Reference role is `track_role='reference'` (`store/vault_tracks.go:25-50`,
  migration `0019_reference_track_role.sql`); a reference is never a mux source
  (`workdir/workdir.go:270-271`, `syncjob/syncjob.go:314-318`).
- The audited rewrite machinery already exists and is the model to reuse:
  `vault_replacements` with `prepared → completed / rolled_back /
  needs_attention` (`store/vault_replacements.go:20-108`), prepared row before
  the swap, hard link into `.trash`, rename, fsync, chmod 0444, guarded digest
  update (`vault/pipeline.go:555-770`), boot reconciliation by digest
  (`vault/reconcile.go:19-114`). `VaultReplacementDetail` is a JSON blob in
  `vault_replacements.detail` (`store/vault_replacements.go:151-182`) and
  `VaultTrackUpdate` is the guarded `audio_tracks` update (`:184-213`).
- Organise preview/apply is the interaction model: plan id is a sha256 over
  sorted `(track_id, source, destination, size, mtime_ns)` tuples
  (`vaultapi/organise.go:1038-1051`), apply requires `confirm`, re-plans and
  compares the hash (`:464-538`), and the UI confirmation is
  `frontend/src/pages/Vault.tsx:659-713`.
- Routes are package-owned: `vaultapi.RegisterRoutes` (`vaultapi/vault.go:55-77`),
  settings API `GET /api/settings` (`api/settings.go:54-85`). There is no
  language-vocabulary route today. `cmd/dubarr/main.go` only wires packages and
  must not be edited by a feature package except at the existing wiring points.
- P8 also edits `backend/internal/settings/settings.go` defaults, in different
  functions from this plan; see Risks.

## Decisions

These are settled and the implementer must not improvise them:

1. **One owner.** `internal/probe` owns the language vocabulary and the only
   acceptance function. A `Language` value is `{Code (ISO 639-1), ISO2B
   (639-2/B), Name}`. `ParseLanguage(raw) (Language, bool)` is table-only:
   ISO-1, /B, /T aliases, English and self-names, case/whitespace and BCP-47
   primary-subtag handling (`pt-BR` → `pt`). `und`, empty, `unknown`, `zz`,
   `zzz`, `klingon` and `tlh` return false. `ISO639_1`/`ISO639_2B` are re-based
   on the same table and lose their pass-through branches; `LanguageName`
   delegates. `Languages()` returns the sorted vocabulary for the API.
2. **Acceptance is strict at every write boundary.** Settings, vault
   `Writer.Write`, transcode rule validation, donor approval/assignment and
   upgrade selection call `ParseLanguage`; the canonical ISO-1 code is stored.
   A user-supplied `pol` or `Polish` is accepted and stored as `pl`; `zz`,
   `zzz` and `klingon` are refused with the input named. Reading an **already
   stored** legacy value is different: the mux keeps its existing `und`
   fallback (an unlabelled track in a published file beats a failed job), and
   the vault list keeps showing it. No new bad value can be stored.
3. **Vocabulary is the product boundary.** The 75 table rows are the languages
   dubarr can accept. A language absent from the table is refused rather than
   stored as a raw code. Adding one is a code change to `probe/iso639.go` plus
   its table test. This is deliberate: the UI cannot invent a code and the
   filename suffix cannot advertise one.
4. **API vocabulary.** `GET /api/languages` (admin, same wrapper as the other
   admin routes) returns `{"languages":[{"code":"pl","name":"Polish"}, …]}`
   sorted by display name. It is derived from `probe.Languages()`; it is not
   assembled from current targets/vault rows.
5. **The UI control is a real combobox.** `frontend/src/components/LanguageCombobox.tsx`
   opens on click/focus, filters on type by code or name, and supports
   ArrowUp/Down, Home/End, Enter, Escape and Tab with
   `role="combobox"`/`listbox`/`option` and `aria-activedescendant`. Typing
   only filters; the value changes only when an option is chosen. Blur reverts
   the query to the selected value. No free text reaches `lang_iso2`.
6. **Vault metadata value.** A new ingest resolves `ParseLanguage` once from the
   approval's stored language string; the same `Language` supplies the
   container's ISO 639-2/B `language` tag and its `Name` title, and the vault
   row's `lang_iso2`/`lang_iso3`. No code parses the filename. A legacy row with
   an empty `lang_iso3` is resolved from its stored `lang_iso2`; if that is not
   in the table the row is skipped, never guessed.
7. **Backfill is a previewed operator action.** `POST
   /api/vault/language-tags/preview` writes nothing and returns one row per
   archived track with current tag/title, desired tag/title and a reason for
   every skip. A plan with zero candidates has no `plan_id`. Apply requires
   `plan_id` + `confirm:true`, re-plans, re-probes and compares the plan id
   before writing. Existing files are not rewritten silently or automatically.
8. **Both operator rewrites use the replacement mechanism, not a new job.**
   Each file is rewritten through `vault_replacements`: one `prepared` row
   before the swap (old/new SHA-256, vault-relative final/trash paths, actor,
   reason, `detail.Kind`), the old file hard-linked into `.trash`, the verified
   temp renamed over the destination, fsync + chmod 0444, then the guarded
   `audio_tracks` update and audit close in one transaction. Boot reconciliation
   already resolves a prepared row from the digests. The two kinds are
   `language_metadata` and `reference_compression`; `detail` is extended with
   old/new codec, bitrate, channel count, sample rate and bytes. This is why no
   migration and no `size_bytes` column are needed.
9. **Reference compression keeps the fixed 96 kbps target.** Opus 96 kbps,
   48 kHz, stereo, as ADR-0031. 5.1 is flattened to stereo and the preview says
   `5.1 → stereo`; mono says `mono → stereo`. No per-track bitrate search.
10. **Size guard, both paths.** A track is compressed only when it is not
    already Opus and the saving is at least **both** 5% and 256 KiB. The preview
    shows the estimate *and* the actual post-encode size decides; if the encode
    is not worth it, the temp is discarded and the original stays. At ingest the
    same rule runs before the encode and after it; a skipped reference keeps its
    lossless file and its `source_codec`/`source_channel_count` stay empty (the
    auditable "kept lossless" shape).
11. **The archived-compression button lives in Vault options**, not the Library
    toolbar, and is independent of the unsaved form draft. It is enabled whether
    `compress_references` is on or off (the action is explicit); the preview
    notes that future ingests follow the setting. Its help text changes from
    "existing vault tracks are never rewritten" to "never rewritten
    automatically; use Compress existing references".
12. **Only `track_role='reference'` rows are considered.** Dub/archival rows are
    never candidates. A reference in a non-active set, in a legacy/absolute path,
    or referenced by an in-flight job is skipped with a reason.

## Contracts

### Routes

| Route | Method | Request | Response | Unit |
|---|---|---|---|---|
| `/api/languages` | GET | — | `{languages:[{code,name}]}` | U1 |
| `/api/vault/language-tags/preview` | POST | `{}` | `{rows:[…], candidates, skipped, plan_id?, expires_at?}` | U5 |
| `/api/vault/language-tags/apply` | POST | `{plan_id, confirm:true}` | `{changed:[…], failed:[…], skipped:[…]}` | U5 |
| `/api/vault/references/compress/preview` | POST | `{}` | `{rows:[…], candidates, skipped, plan_id?, expires_at?}` | U6 |
| `/api/vault/references/compress/apply` | POST | `{plan_id, confirm:true}` | `{changed:[…], failed:[…], skipped:[…]}` | U6 |

All are wrapped by `RequireAdmin`. Preview rows always carry a machine
`reason_code` and a human `reason` on skipped/failed rows.

### Types

- `probe.Language{Code, ISO2B, Name string}`; `probe.ParseLanguage(raw) (Language, bool)`;
  `probe.Languages() []Language`.
- `vault.RewriteRequest` (new, `internal/vault`): the current
  `store.VaultTrackRecord`, the verified `TempPath` beside the destination,
  `NewSHA256`, `NewCodec/Channels/ChannelCount/BitrateBPS/SampleRate/DurationMS`,
  optional `LangISO3 *string`, `Kind`, `Reason`, `Actor`, and the
  `store.VaultReplacementDetail`. `RewriteVerified(ctx, req)` returns the
  updated entry. It verifies the old digest and the new temp before linking.
- `store.VaultReplacementDetail` gains
  `Kind`, `OldCodec`, `OldChannels`, `OldChannelCount`, `OldBitrateBPS`,
  `OldSampleRate`, `OldSizeBytes`, `NewSizeBytes` (JSON, no schema change).
- `store.VaultTrackUpdate` gains optional `LangISO3 *string` (nil preserves the
  current value) so a backfill can fill an empty `lang_iso3` in the same
  transaction as the digest update.
- `transcode.CompressionEstimate{Applicable bool, ReasonCode, Reason string,
  EstimatedBytes, SavingBytes int64, SavingPct float64}` and
  `transcode.ReferenceCompressionVerdict(codec string, bitrateBPS int,
  durationMS int64, sizeBytes int64, channels int) CompressionEstimate`;
  `transcode.ReferenceSavingWorthwhile(oldBytes, newBytes int64) bool`.

### DB

- No new migration. `vault_replacements` already has all lifecycle, path,
  digest and actor columns (`0016_vault_replacements.sql:38-55`); the old/new
  codec/bitrate/channels/bytes are recorded in `detail` JSON. `audio_tracks`
  already has `lang_iso3`, `track_role`, `source_codec`,
  `source_channel_count`; no `size_bytes` column is needed.
- Applied migrations stay frozen. If an implementation finds a genuinely
  missing column, stop and report `ORCHESTRATOR-MIGRATION`; do not edit
  `schema.sql` or an applied migration.

## Units

Each unit is one branch, one conventional commit, and its own tests. Run the
full gate before opening the PR. Units are ordered; later units rebase on the
earlier ones.

### U1 — `feat(lang): one probe-owned language parser and vocabulary API` (#323)

**Files**

- `backend/internal/probe/iso639.go` — add `Language`, `ParseLanguage`,
  `Languages`; remove both pass-through branches; rebuild `LanguageName` on the
  parsed value.
- `backend/internal/probe/iso639_test.go` — alias-family table test over every
  row (`iso1`, `iso2B`, each alias, English name, case/padding, BCP-47) resolves
  to one code; `zz`, `zzz`, `klingon`, `tlh`, `und`, empty refused; vocabulary
  sorted/unique; update the `tlh` and `zz` expectations.
- `backend/internal/probe/probe.go` / `probe_test.go` — tags now resolve through
  the strict parser; a `zz` tag reads as unknown but the raw tag is preserved.
- `backend/internal/settings/settings.go` — `normaliseLanguage` and
  `normalisePolicyMember` delegate to `probe.ParseLanguage`; remove the local
  aliases/errors duplication (keep the message naming the input).
- `backend/internal/settings/settings_test.go` — `zz`, `zzz`, `klingon` refused;
  `pol`, `Polish`, `POL` stored as `pl`.
- `backend/internal/vault/pipeline.go` — delete `normalizeLanguage` and local
  `isAlpha`; `Writer.Write` uses `probe.ParseLanguage` and writes its `Code` and
  `ISO2B`.
- `backend/internal/vault/pipeline_test.go` — a 3-letter fallback is no longer
  accepted; `pol`/`Polish` archive as `pl`/`pol`.
- `backend/internal/transcode/rule.go` — delete `langPattern`; `validateRule`
  stores `ParseLanguage(...).Code` or refuses with the input named.
- `backend/internal/transcode/rule_test.go` — `pol` and `Polish` both store
  `pl`; `zz`/`zzz` refused; match semantics still compare canonical codes.
- `backend/internal/donor/tracks.go` — `DecideWithAssignment`, `expandLanguages`
  and `trackLanguage` use the strict parser.
- `backend/internal/donor/tracks_test.go` — an unresolvable assignment leaves
  the track untagged; `pol` resolves to `pl`.
- `backend/internal/queue/queue.go` — approval and upgrade selection use
  `ParseLanguage`; the refusal names the input.
- `backend/internal/queue/queue_test.go`, `upgrade_test.go` — `pol`/`Polish`
  accepted and canonicalised; `zz` refused; the existing confirmation rules
  still hold.
- `backend/internal/queue/watch_files.go` — `decodeLanguageList` and
  `reasonPhrase` use the parser; the `?assign=` raw value is still normalised in
  `donor`, not stored.
- `backend/internal/mux/mux.go` — `Job.normalize` uses `ParseLanguage` for the
  normal path, but an already-stored legacy value that the table cannot resolve
  is kept as the raw token (after rejecting empty/`und`/`unknown`) so
  `muxLanguage` maps it to `und`; this preserves the pinned
  `TestUnresolvedLanguageMuxesAsUnd` behaviour. `DefaultTrackTitle` uses the
  parsed name and keeps its `ZZ DUB` fallback. The mux is a reader here: it does
  not accept a new value into storage.
- `backend/internal/mux/mux_test.go` — `TestUnresolvedLanguageMuxesAsUnd` stays
  green (real mkvmerge, `und` language, `ZZ DUB` title, one warning naming the
  code); no `zz` reaches mkvmerge.
- `backend/internal/api/languages.go` (new) — `GET /api/languages` handler.
- `backend/internal/api/settings.go` — register the route in
  `RegisterRoutes` and document it.
- `backend/internal/api/languages_test.go` (new) — response shape, sorted,
  `pl`/`pol`/`Polish` one row, no `zz`, 503 without `RequireAdmin`, 401/403
  through the wrapper.
- Cross-package regression tests in `arr/library_test.go`,
  `arrsync/poller_languages_test.go`, `library/rescan_test.go`,
  `reflang/reflang_test.go`, `preview/preview_test.go` where the stricter
  parser changes a fixture. No behaviour code changes in those packages.

**Acceptance**

- The alias-family table test is green, and an `rg` for the alias literals
  finds them only in `probe/iso639.go`.
- No package outside `probe` maps or validates a language string (the only
  allowed exception is `langtoken` for `org`/`all`, which is a policy token, not
  a language).
- A transcode rule with `pol` and one with `Polish` both store `pl`; `zz` is
  refused.
- Settings rejects `zz`; donor approval rejects it; the vault writer refuses
  it.
- `GET /api/languages` returns the full table and the Donor page can fetch it.
- Legacy stored `zz` still muxes as `und` (pinned by a test), not a crash.

**Depends on:** none. **Blocks:** U2, U3, U4, U5, U6.

### U2 — `feat(ui): searchable language combobox fed by the vocabulary` (#322, #323)

**Files**

- `frontend/src/components/LanguageCombobox.tsx` (new) — accessible combobox;
  props `value`, `onChange`, `ariaLabel`, `placeholder`, `allowClear`,
  `disabled`.
- `frontend/src/lib/api.ts` — `LanguageOption` type and `api.languages()`.
- `frontend/src/lib/hooks.ts` — `useLanguages()` (tanstack-query, cached; one
  request per page, not per row).
- `frontend/src/pages/Donors.tsx` — delete `languageSuggestions`, the `useId`
  datalist and the `<input list>`; `TrackLanguageCell` uses the combobox;
  assignment still fires `?assign=` on selection; the "Change language"
  confirmation flow is unchanged.
- `frontend/src/components/TranscodeRulesEditor.tsx` — replace the
  `lang_iso2` TextField with the combobox; `allowClear` offers "Any language"
  (empty).
- `frontend/src/test/language-combobox.test.tsx` (new) — click opens; type
  `pol`/`Polish` filters; ArrowDown/Enter selects `pl`; Escape closes; typed
  `zz` cannot be stored; blur reverts; keyboard/ARIA assertions.
- `frontend/src/test/donors.test.tsx` — replace the datalist assertion with:
  click opens the full list, `Polish` is present, selecting it refetches
  `?assign=…:pl`, Approve body sends `lang_iso2: "pl"` and
  `language_confirmed: true`; an untagged row with no selection keeps Approve
  disabled; a vocabulary fetch failure is visible and blocks only the language
  control.
- `frontend/src/test/settings-strategy.test.tsx` or the transcode-rules test —
  selecting `Polish` stores `pl` in the draft; "Any language" clears it.
- `frontend/src/lib/settings-help.ts` — `audio.options.when_lang_iso2` says the
  value is chosen from the list and stored as ISO 639-1.
- `backend/web/**` — regenerate and commit the embedded bundle
  (`cd frontend && npm run build`).

**Acceptance**

- Clicking the untagged-track field opens a list, not a dead input; a Polish
  donor can be approved by picking `pl`.
- The list is the API vocabulary (code + display name), not the current row's
  target/vault languages; no `datalist` remains.
- No free text can become the stored value; the endpoint still canonicalises
  `pol`/`Polish` from non-UI clients.
- Keyboard-only selection and screen-reader names work; Escape/blur leave the
  previous value intact.
- `npm test`, `npm run build`, `npm run lint` pass; the committed SPA matches.

**Depends on:** U1 (`GET /api/languages`). **Blocks:** none.

### U3 — `feat(vault): tag archived audio with language and title at ingest` (#324)

**Files**

- `backend/internal/extract/process.go` — resolve `probe.ParseLanguage` once per
  selected track in `extractSelected`; pass it to `extractMatroska` /
  `extractWithFFmpeg`; add `-metadata:s:a:0 language=<ISO2B>` and
  `-metadata:s:a:0 title=<Name>` to `wrapMatroska` and `extractWithFFmpeg`; pass
  the same `Language` to `encodeReference`.
- `backend/internal/transcode/transcode.go` — add `Request.LangISO3` and use it
  for the `language=` metadata when set (`LangISO2` remains the fallback so the
  rule/mux path is unchanged); update the trim and segmented arg builders to
  share one metadata helper.
- `backend/internal/transcode/transcode_test.go` — ISO2B preferred for the
  metadata tag; title still written; existing rule-path args unchanged.
- `backend/internal/extract/reference_test.go` — a reference encode writes the
  ISO2B tag and the language-name title.
- `backend/internal/extract/metadata_test.go` (new) — with real ffmpeg/ffprobe
  (skip if unavailable), a Matroska donor and a non-Matroska donor both archive
  a file whose `stream.tags.language` is the DB `lang_iso3` and whose title is
  `Polish`; a donor whose release filename contains another language token does
  not change the archived tag (the filename is not read).
- `backend/internal/vault/pipeline_test.go` — the row's `lang_iso3` and the
  staged file's tag agree for a `pol`/`Polish` request. `VaultHook` keeps its
  current `StagedTrack.Language` string; the writer and extraction call the one
  parser, so no new field and no `main.go` change.

**Acceptance**

- A freshly archived track from a Matroska donor and one from a non-Matroska
  donor both report the expected `stream.tags.language`, equal to
  `audio_tracks.lang_iso3`, and a readable title.
- The tag is written from the parsed/stored language, never from the filename
  suffix.
- The archival byte-copy is still a copy; the only new bytes are container
  metadata.
- A reference-only track compressed at ingest keeps the same tags.

**Depends on:** U1. **Blocks:** U5 (same metadata helper is used by backfill).

### U4 — `fix(extract): size-guard reference compression at ingest` (#327 A)

**Files**

- `backend/internal/transcode/compress.go` (new) — `ReferenceBitrateBPS = 96000`,
  `MinSavingFraction = 0.05`, `MinSavingBytes = 256<<10`,
  `ReferenceCompressionVerdict` and `ReferenceSavingWorthwhile`. Pure
  functions; no IO.
- `backend/internal/transcode/compress_test.go` (new) — table tests:
  already Opus (any bitrate), AAC 64 kbps (would grow), 5.1 AC3 (worth it),
  duration 0, size 0, marginal 4.9%, 5% + 256 KiB boundary, mono→stereo.
- `backend/internal/extract/process.go` — before `encodeReference`, call
  `extractionLength` once to get the measured packet span (the same value later
  stored on the row), stat the staged file and call the verdict; skip with a
  debug log naming the reason. After the encode, stat the temp and call
  `ReferenceSavingWorthwhile`; if false, remove the temp, keep the lossless
  staged file, leave `source_codec/source_channel_count` empty, and log. Only an
  accepted encode is renamed over the staged file. The pre-computed length is
  reused for the post-encode `StagedTrack`, so the encode decision and the row
  describe the same duration.
- `backend/internal/extract/reference_test.go` — AAC 64 kbps is left alone;
  already-Opus is left alone; a fake transcode that returns a larger temp leaves
  the original and records no provenance; a worthwhile encode still compresses.
- `backend/internal/settings/settings.go` — update the `VaultOptions` doc
  comment to "new ingests; archived tracks use the explicit action". No default
  or decode change.
- `backend/internal/acceptance/reference_opus_test.go` — unchanged assertions
  still pass for a real 7.1 source; add a comment if the threshold changes the
  fixture.

**Acceptance**

- Turning `compress_references` on no longer enlarges a reference: the
  acceptance's `AAC 64 kbps` case is skipped with a logged reason.
- A reference that is not worth compressing keeps its lossless file and NULL
  source provenance.
- An encode that produces a smaller file is published exactly as today, with the
  same role and provenance.
- Table tests cover grow, marginal, already-Opus and unknown duration.

**Depends on:** U1 (language type not strictly needed, but lands after the
parser to avoid a second rebase). **Blocks:** U6 (shares the guard helper).

### U5 — `feat(vault): previewed language-tag backfill for archived audio` (#324 backfill)

**Files**

- `backend/internal/store/vault_replacements.go` — extend
  `VaultReplacementDetail` with `Kind` and the old/new codec/bitrate/channels/
  sample-rate/bytes fields (JSON only); add optional `LangISO3 *string` to
  `VaultTrackUpdate` and emit the guarded `lang_iso3 = ?` clause when set.
- `backend/internal/store/vault_replacements_test.go` — detail round-trip; the
  optional ISO3 update is guarded by the old digest; leaving it nil preserves
  the column.
- `backend/internal/store/vault_tracks.go` — add
  `ListVaultTracksForMaintenance(ctx)` returning full `VaultTrackRecord`s plus
  the joined set state (role, set id/state, path, lang fields, codec, duration,
  digest, notes, import queue id).
- `backend/internal/store/vault_tracks_test.go` — the query returns archived and
  reference rows with the set state; legacy absolute paths are identifiable.
- `backend/internal/vault/rewrite.go` (new) — `Writer.RewriteVerified`:
  resolve the stored path inside the vault, verify the old SHA-256, hash the
  temp, create the prepared `vault_replacements` row with
  `detail.Kind="language_metadata"`, hard-link the old file into `.trash`,
  rename the temp over the destination, fsync/chmod 0444, then
  `CompleteVaultReplacement` with the unchanged metadata plus the new digest
  and optional `lang_iso3`; on failure use the existing rollback/reconcile
  helpers. Refuse a source change under the lock (same as
  `writeReplacement`).
- `backend/internal/vault/rewrite_test.go` — metadata rewrite updates digest and
  ISO3, moves the old bytes to Trash, keeps codec/identity, leaves a
  `needs_attention` row when the row update cannot commit, and never touches a
  file whose digest changed.
- `backend/internal/vaultapi/language_tags.go` (new) — preview/apply handlers:
  resolve storage paths, list maintenance rows, probe each file read-only
  (`probe.Prober`), build rows, skip reasons, plan cache/hash, confirm/re-plan,
  per-file continue-and-report. The apply path writes a temp beside the
  destination with `ffmpeg -map 0:a:0 -c copy -metadata:s:a:0
  language=<ISO2B> -metadata:s:a:0 title=<Name> -f matroska` (the same binary
  ingestion already requires; no `mkvpropedit` dependency), probes it, then
  hands it to `RewriteVerified`. A legacy raw `.mka` is wrapped by the same
  command; the preview labels that row. The vault file is opened read-only and
  its SHA-256 is verified before it is read; only the temp beside the
  destination is written, and the destination changes only by the atomic
  rename. Reuse `s.applyMu` so an organise apply and a rewrite cannot overlap.
  New dependencies `Rewriter *vault.Writer` and `Prober *probe.Prober`.
- `backend/internal/vaultapi/vault.go` — add the dependencies and the two
  routes; keep `RegisterRoutes` the only wiring point.
- `backend/internal/vaultapi/language_tags_test.go` (new) — preview writes
  nothing; already-tagged rows skipped; empty `lang_iso3` derived from
  `lang_iso2`; `zz`/legacy path/job-in-flight skips; zero candidates has no
  plan id; apply requires confirm; stale plan; per-file failure continues;
  digest, `lang_iso3` and audit row updated; Trash gets the old file.
- `backend/cmd/dubarr/main.go` — pass the existing `vault.Writer` and a
  `probe.Prober` into `vaultapi.RegisterRoutes`; no route code there.
- `frontend/src/components/vault/LanguageTagBackfillDialog.tsx` (new) — preview
  table (track, current tag/title, desired tag/title, action/reason), confirm
  button and result summary; modelled on `Vault.tsx:659-713`.
- `frontend/src/pages/Settings.tsx` — add the "Write language tags" button in
  the Vault options card, outside the draft save.
- `frontend/src/lib/api.ts`, `frontend/src/lib/hooks.ts` — types + preview/apply
  calls and mutations.
- `frontend/src/test/language-tag-backfill.test.tsx` (new) — button opens the
  preview, skipped rows show reasons, Apply asks for confirmation, a zero-plan
  response disables Apply, success invalidates the vault query.
- `frontend/src/lib/settings-help.ts` — helper text for the action.
- `backend/web/**` — regenerate and commit.

**Acceptance**

- The preview lists every archived track with what it would change and a reason
  on every skip; nothing is written before Apply.
- Apply requires a plan id and `confirm:true`; a changed file/plan is refused as
  stale.
- An applied file reports the desired `stream.tags.language` and title from
  `audio_tracks.lang_iso3` (derived from `lang_iso2` when empty), its `sha256`
  is updated, `lang_iso3` is filled when empty, and the old bytes are in
  `.trash` with one audit row (`kind=language_metadata`, old/new digests,
  actor).
- Identity (media ids, language code, variant, edition, set) is untouched.
- Re-running after a successful pass previews zero candidates.

**Depends on:** U1, U3. **Blocks:** U6 (shares `RewriteVerified` and the audit
detail).

### U6 — `feat(vault): previewed compression of archived reference tracks` (#327 B/C/D)

**Files**

- `backend/internal/vaultapi/reference_compress.go` (new) — preview/apply:
  list `track_role='reference'` maintenance rows, stat files, build verdicts
  with `transcode.ReferenceCompressionVerdict`, include channel change
  (`5.1 → stereo`, `mono → stereo`), plan id, confirm/re-plan, per-file
  continue-and-report.
  Apply: verify the input digest, encode a temp beside the destination with the
  shared `transcode.Transcoder` (Opus 96 kbps, 48 kHz, stereo), verify codec/
  channels/duration, compare actual bytes with `ReferenceSavingWorthwhile`,
  discard a non-saving temp, otherwise `RewriteVerified` with
  `kind=reference_compression`, new codec/bitrate/channels/sample-rate/duration,
  the old/new bytes in `detail`, and unchanged identity.
- `backend/internal/vaultapi/reference_compress_test.go` (new) — preview reasons
  (already Opus, unknown duration, would grow, below 5%/256 KiB, missing file,
  set not active, job in flight); zero candidates has no plan id; confirm and
  stale plan; a post-encode grow is discarded and the original stays; a
  successful file updates digest/codec/bitrate/channels and audit, moves the
  old bytes to Trash; one failed file does not stop the rest; re-running skips
  the now-Opus files.
- `backend/internal/vaultapi/vault.go` — add `Transcoder` to dependencies and
  the two routes.
- `backend/internal/vault/rewrite.go` — accept the compression update shape
  (new codec/bitrate/channels/duration; preserve `source_codec` when already
  set, otherwise record the pre-compression codec/channels as the reference's
  source provenance). The same `Writer.mu`/`applyMu` serialisation as U5; no
  second rewrite path.
- `backend/internal/transcode/compress.go` — reuse U4's constants/verdict;
  no second policy.
- `backend/internal/store/vault_replacements.go` — reuse the `detail` fields;
  no new columns.
- `backend/cmd/dubarr/main.go` — pass a `transcode.Transcoder` (or nil, which
  the service defaults) into `vaultapi.RegisterRoutes`.
- `frontend/src/components/vault/ReferenceCompressionDialog.tsx` (new) —
  preview table: track, codec, bitrate, size, estimated new size, estimated
  saving/percent, channel change, action/reason; Apply opens an explicit
  confirmation; result summary.
- `frontend/src/pages/Settings.tsx` — add the "Compress existing references"
  button in the Vault options card, next to the toggle, outside the draft save.
- `frontend/src/lib/api.ts`, `frontend/src/lib/hooks.ts` — types + calls and
  mutations; invalidate the vault query after apply.
- `frontend/src/lib/settings-help.ts` — change `compress_references` to
  "new ingests only; existing references are never rewritten automatically —
  use Compress existing references"; add the action helper.
- `frontend/src/test/reference-compression-action.test.tsx` (new) — the button
  is in Vault options, opens the preview, shows skipped reasons and
  `5.1 → stereo`, Apply is disabled with zero candidates, confirmation is
  required, success summary and vault refresh.
- `frontend/src/test/reference-compression-settings.test.tsx` — existing toggle
  save test stays green; update any help-text assertion.
- `backend/web/**` — regenerate and commit.

**Acceptance**

- Turning the setting on no longer enlarges a reference (U4), and the archived
  action lists candidates and skips with numbers, not adjectives.
- Nothing is written before Apply; Apply requires `confirm:true` and a live plan
  id.
- Only reference-only rows are considered; 5.1 is flattened and the preview says
  so; the target stays 96 kbps.
- Each applied file records one audit row (`kind=reference_compression`, old/new
  SHA-256, codec, bitrate, channels, bytes before/after, actor), updates
  `sha256`, codec/channels/bitrate/sample-rate/duration, leaves identity
  untouched, and moves the original to the Vault Trash.
- A run is resumable: already-Opus and non-saving rows are skipped, not
  re-encoded.

**Depends on:** U4 (guard), U5 (`RewriteVerified`, audit detail). **Blocks:**
none.

## Edge cases

- `und`, empty, whitespace, `unknown`, `zz`, `zzz`, `klingon`, `tlh`, `1`:
  `ParseLanguage` false; settings/vault/transcode/donor refuse with the input
  named. `pt-BR`/`pt_BR` → `pt`; `POL`/`pol`/`Polish` → `pl`.
- A donor track whose own tag is unmapped shows the raw tag and is untagged for
  selection; the operator must pick a vocabulary language before Approve.
- A legacy DB row with `lang_iso2='zz'`: mux writes `und` (existing fallback),
  the list shows it, and both rewrite previews skip it with
  `unmappable_language`; the operator must replace/re-extract. It is never
  silently rewritten to a guessed language.
- A legacy DB row with empty `lang_iso3`: backfill resolves it from
  `lang_iso2`, writes the file tag and the column; if `lang_iso2` is unmapped,
  skip.
- A file already carrying the desired language/title: skip `already_tagged`; a
  file carrying a different language: preview shows current → desired and Apply
  overwrites from the DB, because the DB is authoritative.
- Missing file, non-regular file, symlink, path outside the vault, absolute
  legacy path, `needs_organise`, non-active set, job in flight: skip with a
  reason; nothing is touched. `JobsInFlight` is reused from organise.
- A crash between the trash link and the rename: the prepared audit row is
  reconciled at boot from the digests; the destination is never absent.
- Disk full or temp creation failure: fail that row, continue, no partial file;
  a failed temp is removed.
- Compression: already Opus, unknown/zero duration, unknown size, estimate
  would grow, saving below 5% or 256 KiB, actual encode not smaller, mono→stereo
  growth, 5.1→stereo — each skipped with a reason. A reference in a set that is
  not active is skipped even if the file is a candidate.
- Two concurrent applies: one mutex; the second sees a spent/stale plan.
- Vocabulary fetch failure in the UI: the combobox shows a retryable error; the
  untagged row's Approve stays disabled. Typing without choosing does not
  change the value; Escape/blur restores the selected label.
- Settings policy lists still accept `pol`/`Polish` text but the server stores
  `pl`; a `zz` is a 400 naming the value. This is intentional and out of the
  UI-scope change.

## Test plan

Run from the repo root unless a `cd` says otherwise.

Full gate for every PR:

```bash
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...
cd frontend && npm test && npm run build && npm run lint
```

Targeted commands:

```bash
# U1
cd backend && go test ./internal/probe ./internal/settings ./internal/vault \
  ./internal/transcode ./internal/donor ./internal/queue ./internal/mux \
  ./internal/api ./internal/reflang ./internal/arr ./internal/arrsync
cd backend && go test ./internal/queue -run 'Approve|Upgrade|Language' -count=1
cd backend && go test ./internal/api -run 'Languages' -count=1

# U2
cd frontend && npm test -- src/test/language-combobox.test.tsx \
  src/test/donors.test.tsx src/test/settings-strategy.test.tsx
cd frontend && npm run build && npm run lint

# U3
cd backend && go test ./internal/extract ./internal/transcode ./internal/vault \
  ./internal/acceptance
cd backend && go test ./internal/extract -run 'Metadata|Language|Reference' -count=1

# U4
cd backend && go test ./internal/transcode ./internal/extract ./internal/acceptance
cd backend && go test ./internal/extract -run 'Reference' -count=1

# U5
cd backend && go test ./internal/store ./internal/vault ./internal/vaultapi
cd backend && go test ./internal/vaultapi -run 'LanguageTags' -count=1
cd frontend && npm test -- src/test/language-tag-backfill.test.tsx
cd frontend && npm run build && npm run lint

# U6
cd backend && go test ./internal/transcode ./internal/store ./internal/vault \
  ./internal/vaultapi
cd backend && go test ./internal/vaultapi -run 'ReferenceCompress' -count=1
cd frontend && npm test -- src/test/reference-compression-action.test.tsx \
  src/test/reference-compression-settings.test.tsx
cd frontend && npm run build && npm run lint
```

Real-media tests must run on generated fixtures in scratch, never on
`testfiles/`; if `ffmpeg`/`ffprobe` are unavailable, skip with an explicit
`t.Skip` like the existing probe/extract integration tests. Before any PR,
`git status` must show no `data/`, `testfiles/`, or secret files; the committed
`backend/web` bundle must match `npm run build`.

## Out of scope

- A generic vault maintenance job/worker, progress streaming, cancellation, or
  scheduling. Both actions are synchronous per request; a future job type can
  wrap the same store/vault helpers.
- Re-encoding archival/dub tracks, target files, donor files, or lossless
  archival audio for size.
- Changing the transcode-rule engine's bitrate handling, its match order, or
  adding per-track reference bitrates.
- Per-track cleanup of the Vault Trash, automatic purge, or a Trash browser.
- Metadata repair beyond language/title (no title/year/ID edits, no TMDB/TVDB
  client).
- Replacing a legacy `zz` row, re-extracting a donor, or guessing a mapping for
  an unmapped code.
- A new `size_bytes` column or any migration; if that changes, stop and report
  `ORCHESTRATOR-MIGRATION`.
- Upgrading the Settings/Setup language-policy list editors to the combobox;
  only the Donor untagged field and the transcode rule language use it.
- ADR changes. ADR-0031 already anticipates the archived action; the
  implementation note may be amended by the orchestrator if desired, but no
  protected file is required by this plan.

## Risks and dependencies

- **P8 collision.** P8 edits `backend/internal/settings/settings.go` defaults in
  different functions; U1 edits language validation in the same file, U4 edits
  the `VaultOptions` comment, and U6 edits `frontend/src/pages/Settings.tsx` /
  `settings-help.ts`. Land P7 first or rebase P8; do not let either change the
  other's defaults.
- **Strict parser blast radius.** `ISO639_1`/`ISO639_2B` are used by arr
  reading, reflang, preview and history. U1 changes behaviour for rare/unmapped
  codes; the table-only policy is deliberate. The table test and a full
  `go test ./...` are the guard. A real library with a language outside the 75
  rows will need a table addition before that language can be used.
- **Synchronous rewrites can be long.** Backfill/compression over a large vault
  may hold an HTTP request for minutes. Each file is atomic and the run is
  re-runnable; a future job type is explicitly out of scope. Keep the plan cap
  (reuse `PlanMaxFiles`-style bound) and per-file reporting.
- **Trash disk use.** Both actions hard-link the original into `.trash`; space
  is held until the operator purges. The preview should state the count/bytes;
  purge stays a separate explicit action.
- **Audit-table reuse.** `vault_replacements` is used for two non-donor kinds;
  `detail.Kind` and `reason` make it explicit. Boot reconciliation already
  handles prepared rows by digest. A dedicated table would need a migration and
  a second lifecycle; this plan avoids both. If a future reader assumes every
  row is a donor replacement, add the `Kind` filter at that reader.
- **Estimate vs actual.** The preview estimate ignores Matroska overhead; the
  post-encode actual size is authoritative and can turn a previewed candidate
  into a skip. The UI must report that outcome, not silently drop it.
- **Threshold wording.** The issue says "skip when the saving is below 5% and
  256 KiB"; this plan reads that as "compress only when the saving is at least
  both". If the owner meant either floor alone, U4/U6 change one helper and its
  table test.

## Open questions

1. **Threshold semantics.** Confirm "at least both 5% and 256 KiB" (this plan)
   versus "at least one of the two". The former avoids churn on a 1% saving of a
   large file; the latter compresses any 300 KiB saving even if it is 0.5%.
   U4/U6 are blocked on the answer only if the owner disagrees with the chosen
   reading; the helper is isolated.
2. **Backfill scope.** This plan tags archived tracks on their own (no
  organise), including a legacy raw `.mka` by remuxing it to real Matroska.
   If the owner prefers to leave legacy raw containers alone, the preview skips
   them with `legacy_container` instead; no other unit changes.
