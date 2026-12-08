# Language editors: short `org`/`all` chips and ISO 639-3 suggestions (#461)

Status: ready to implement (planner output, one branch, two commits)
Issue: #461
Base: `main` at `42ac669`
Branch: `fix/languages-iso3-chips`
Commits:
- `fix(api): expose ISO 639-3 and 639-2/B codes in the language vocabulary`
- `fix(ui): shorten language token chips and suggest ISO 639-3 codes (#461)`
Migration: **none** — no schema change, no stored-value change
API: `GET /api/languages` gains `iso3` and `iso2b` (additive; `code` unchanged)

## Goal

Two presentation changes to the language editors (setup wizard step 3 and
Settings → Languages policy), with the stored vocabulary untouched:

1. A reserved-token chip renders only its value, `org` or `all`. The
   explanation moves into a keyboard-reachable tooltip with today's exact
   wording: `original language from *arr` / `any shared language`. The preset
   button keeps its current long label and one-click behaviour.
2. Language placeholders and combobox suggestions use ISO 639-3
   (`pol`, `eng`, `deu`) instead of ISO 639-1. The combobox shows
   `Name (iso3)` and its search matches the display name, the 2-letter code,
   the ISO 639-3 code and the ISO 639-2/B code. Choosing a suggestion still
   emits the canonical 2-letter code, so no stored value, request body or
   setting changes shape.

Acceptance in one sentence: the operator sees `org`, `all`, `pol`, `eng`,
`Name (pol)`; typing `pl`, `pol`, `Polish`, `deu` or `ger` finds the same
language; the server still stores and returns `pl`/`de`.

## Non-goals

- No change to any stored language value, request body, setting JSON or DB
  column. `pl`/`de`/`en` stay the canonical stored values.
- No data migration and no backfill of stored 2-letter codes.
- No new languages in the vocabulary; `probe/iso639.go` keeps its 75 rows.
- No change to `ParseLanguage`, `ISO639_1`, `ISO639_2B` or `LanguageName`
  semantics. `ISO639_2B` remains what muxing/MKV tagging writes.
- No restructuring of the donor-queue language picker (issue #468) and no
  change to `Donors.tsx` behaviour/filtering. The shared combobox's label
  format changes there too, and its tests' strings are updated; nothing else.
- No change to Mux Queue / History `languageLabel` (`Name (pl)` from
  `language_name` + `lang_iso2`). Those are read-only display surfaces, not
  placeholders or suggestions.
- No ADR, `GLOSSARY.md`, `PLAN.md` or `CHANGELOG.md` edit (the glossary already
  says the stored value is ISO 639-1; it stays true).

## Current behaviour (inspection, read-only)

- `frontend/src/lib/language-presets.ts:9-15` holds one `label` string per
  token: `org — original language from *arr`, `all — any shared language`.
- `frontend/src/components/ui.tsx:470-476` declares `StringListPreset`
  (`value`, `label`); `:514` maps a chip through `labelFor`; `:531` and `:553`
  render that label in the chip and the preset button.
- `frontend/src/pages/Setup.tsx:353,362,373` and
  `frontend/src/pages/Settings.tsx:812,821,830` are the only language
  placeholders: `pl`, `pl`, `en`.
- `frontend/src/components/LanguageCombobox.tsx:16` defines `ANY_LANGUAGE`
  with only `code`/`name`; `:48-50` formats `Name (code)`; `:138-150` filters
  on `code` and `name` only. The selected value stays `option.code`.
- `frontend/src/lib/api.ts:18-21` types the response as `{code, name}`.
- `backend/internal/api/languages.go:9-29` maps `probe.Languages()` to
  `{code, name}`; `backend/internal/probe/iso639.go:135-139` hides the
  bibliographic `ISO2B` from JSON, and `:184-199` is the only vocabulary
  builder.
- `backend/internal/settings/settings.go:1544-1553` normalises through
  `probe.ParseLanguage`; `settings_test.go:526-540` already pins
  `pol→pl`, `polish→pl`, `Polish→pl`, `deu→de`, `ger→de`. Unchanged.
- The existing help copy (`frontend/src/lib/settings-help.ts:40`) names
  "three-letter 639-2 codes (pol)"; it must stop advertising the old default.

**Naming trap.** Existing `lang_iso3`/`language_iso3` fields in the vault and
sync payloads hold the **ISO 639-2/B** code (`ger`, `fre`, `cze`) — see
`backend/schema.sql:154` and `vault/pipeline.go:242`. The new API fields must
not be confused with them: `iso3` is the terminological ISO 639-3 code
(`deu`, `fra`, `ces`), `iso2b` is the bibliographic code (`ger`, `fre`,
`cze`), and the stored `code` is still ISO 639-1.

## Decisions taken

1. **Expose both 3-letter families.** ISO 639-3 differs from ISO 639-2/B for
   19 of the 75 rows (German is the discriminator: `deu` vs `ger`). The API
   gains `iso3` (displayed and searched) and `iso2b` (searched only, because
   `ParseLanguage` accepts it). Exposing only the old `ISO2B` would display
   `German (ger)` and typing `deu` in the picker would find nothing.
2. **The 639-3 code is derived in the owning package, not the UI.** Add an
   `iso3` override to the table entry only where it differs from `/B`; empty
   means "same as `/B`". This also keeps `gu` correct: its table alias `gud`
   is not Gujarati's 639-3 code, so display falls back to `/B` `guj`.
3. **The chip tooltip reuses `InfoTip`.** The trigger is a `?` button inside
   the chip, with the established `aria-label="About <label>"`, `role=tooltip`,
   focus/hover open, Escape/blur close. Its label is `<value> tokens` so the
   existing `info-tip.test.tsx` canary keeps excluding token helpers by its
   `!/ tokens$/` filter (`info-tip.test.tsx:120-126`).
4. **One string per token.** `language-presets.ts` builds the preset button
   label as `` `${value} — ${explanation}` `` and exposes `description` as the
   same explanation, so the button and the tooltip cannot drift.

**Open question (non-blocking, owner can veto).** The issue cites the table's
`ISO2B` as the 3-letter field to expose. This plan displays true ISO 639-3
(`deu`) and exposes `/B` (`ger`) for search. If the owner prefers the literal
existing `/B` value as the displayed code, only `optionLabel` and the
`German (…)` assertions flip; the API fields, search, and stored value stand
unchanged.

## Files to touch and contracts

### Backend

| File | Change |
|---|---|
| `backend/internal/probe/iso639.go` | `langEntry` gains `iso3` (only where it differs from `/B`); `Language` gains `ISO3` (tagged `json:"-"` like `ISO2B`, because the API DTO is the wire shape); `ParseLanguage` and `Languages` populate it via `entry.iso3Code()`; comments say `ISO3` is display-only and `ISO2B` remains the mux/MKV code. |
| `backend/internal/probe/iso639_test.go` | Expected struct includes `ISO3`; vocabulary test asserts every row has a lowercase 3-letter `ISO3` that `ParseLanguage` resolves back to its own `Code`, and pins `pl→pol`, `en→eng`, `de→deu`, with `de`'s `ISO2B` still `ger`. |
| `backend/internal/api/languages.go` | `languageOption` gains `ISO3 string \`json:"iso3"\`` and `ISO2B string \`json:"iso2b"\``; mapping and doc comment updated. |
| `backend/internal/api/languages_test.go` | Envelope decodes `iso3`/`iso2b`; asserts `pl` = `pol`/`pol`, `de` = `deu`/`ger`; every row carries a 3-letter `iso3`. |
| `backend/internal/settings/settings_test.go` | No behaviour change expected; the existing `deu/ger→de` cases are the regression proof. Add nothing unless a case is missing. |

The `/B` overrides to add in the table: `bo bod`, `cs ces`, `cy cym`,
`de deu`, `el ell`, `eu eus`, `fa fas`, `fr fra`, `hy hye`, `is isl`,
`ka kat`, `mk mkd`, `ms msa`, `my mya`, `nl nld`, `ro ron`, `sk slk`,
`sq sqi`, `zh zho`. Every other row leaves `iso3` empty and derives `/B`
(`pl→pol`, `en→eng`, `gu→/B guj`). Do **not** edit the `gud` alias.

**Wire contract** (additive; old clients ignore the new fields):

```json
{"languages":[{"code":"pl","iso3":"pol","iso2b":"pol","name":"Polish"}]}
{"languages":[{"code":"de","iso3":"deu","iso2b":"ger","name":"German"}]}
```

### Frontend

| File | Change |
|---|---|
| `frontend/src/lib/language-presets.ts` | `tokenPreset(value, explanation)` returns `{value, label: value + ' — ' + explanation, description: explanation}`; two exports keep the same names. |
| `frontend/src/components/ui.tsx` | `StringListPreset` gains optional `description`; a chip renders `value` and, for a preset, an `InfoTip` with `id=helpIdFor(label)+'-'+value`, `label=value+' tokens'`, `text=description ?? label`, `glyph="?"`. Preset buttons keep `preset.label` for text and `aria-label`. `labelFor` is removed. |
| `frontend/src/lib/api.ts` | `LanguageOption` gains required `iso3` and `iso2b`, with comments that `code` stays the stored ISO 639-1 value. |
| `frontend/src/components/LanguageCombobox.tsx` | `ANY_LANGUAGE` carries empty `iso3`/`iso2b`; `optionLabel` uses `option.iso3`; the filter tests `code`, `iso3`, `iso2b` and `name`; the doc comment states the value stays 2-letter. |
| `frontend/src/pages/Setup.tsx` | Placeholders `pol`, `pol`, `eng` at `:353,:362,:373`. |
| `frontend/src/pages/Settings.tsx` | Placeholders `pol`, `pol`, `eng` at `:812,:821,:830`. |
| `frontend/src/lib/settings-help.ts` | Donor-language help: "three-letter ISO 639-2/3 codes (pol, deu, ger)" instead of the 639-2-only sentence. |
| `backend/web/**` | Regenerated by `npm run build`; the hashed asset changed and must be committed with the source. |

### Tests to update

- `frontend/src/test/language-combobox.test.tsx` — fixture rows `:11-14` gain
  `iso3`/`iso2b`; every `Name (pl)` assertion becomes `Name (iso3)` — 15
  `Polish (pol)` sites, plus `English (eng)` at `:111,:197` and
  `French (fra)` at `:233`. Extend the existing filter test with `deu` and
  `ger`, and assert the stored output stays `de`.
- `frontend/src/test/settings.test.tsx` — chip test at `:588-589` changes from
  long labels to `org`/`all` plus a tooltip assertion (`About org tokens`,
  text `original language from *arr`; Escape closes). Preset-button queries at
  `:570-571,:2036,:2040,:2072,:2076` stay as they are, because the button
  keeps the long label. The audio-rule vocabulary fixture at `:1517-1518` and
  its `Polish (pl)` assertions at `:1619,:1621,:1640` gain `iso3`/`iso2b`. Add
  placeholder assertions for both Settings and setup.
- `frontend/src/test/donors.test.tsx` — vocabulary fixture `:694-698` gains
  `iso3`/`iso2b`; `Polish (pl)` at `:2360,:2379,:2444` and `English (en)` at
  `:2361,:2448` become the 3-letter form. No behavioural change.
- `frontend/src/test/info-tip.test.tsx` — no edit expected: the chip trigger
  label ends in `tokens`, which the canary already filters out
  (`:123-126`). Verify; if the count moves, the trigger label is wrong, not
  the test.
- `frontend/src/test/mux-queue.test.tsx`, `history.test.tsx` — unchanged
  (`Polish (pl)` there comes from server fields, not the combobox:
  `MuxQueue.tsx:85-89`, `HistoryTables.tsx:61-65`).

## Edge cases

- The same token appears in all three editors: tooltip ids are scoped by the
  editor label plus the value, so `org` chips never share an id.
- A non-preset value (a hand-typed `pl`, a legacy code) renders as plain
  `value`, with no tooltip and no behaviour change; `Remove <value>` stays.
- A token already present is still not offered as a preset button; the chip
  remains removable.
- `allowClear` "Any language" keeps its empty code, no `(…)` suffix, and its
  existing headline position; it has empty `iso3`/`iso2b`.
- Search stays case-insensitive and substring-based: `pl` and `pol` select
  Polish, `deu` and `ger` both surface German, `Polish` surfaces Polish.
  Existing name-substring behaviour (e.g. `en` also matching "French") is not
  tightened in this change.
- German is the sentinel: display `deu`, never `ger`; muxing still writes
  `ger` via `ISO639_2B`.
- A response row with a missing 3-letter field is a build-time failure in the
  typed fixtures; at runtime the embedded SPA and backend ship together.
- Focus order inside a chip: `?` tooltip then `×` remove; both are real
  buttons, neither nests in the other.

## Acceptance criteria

- [ ] A stored `org`/`all` chip reads exactly `org`/`all`.
- [ ] Hovering or keyboard-focusing the chip's `?` shows
      `original language from *arr` / `any shared language`; Escape and blur
      close it; the chip still removes the value.
- [ ] Preset buttons still read `+ org — original language from *arr` and
      `+ all — any shared language` and add the same stored tokens.
- [ ] Setup and Settings placeholders are `pol`, `pol`, `eng`.
- [ ] The combobox lists `Polish (pol)`, `German (deu)`, `English (eng)`;
      searching `pl`, `pol`, `Polish`, `deu`, `ger` finds the matching
      language; choosing it leaves the stored value `pl`/`de`/`en`.
- [ ] `GET /api/languages` returns `code`, `iso3`, `iso2b`, `name`; the
      canonical stored/returned `code` is still 2-letter.
- [ ] `ParseLanguage` behaviour is unchanged: `pol`/`polish`/`Polish→pl`,
      `deu`/`ger→de`, `pt-BR→pt`, unknown refused.
- [ ] All gates below pass, and `backend/web` is regenerated and committed.

## Phases

1. **Backend vocabulary and API (TDD).** Write the failing probe/API tests,
   add the table overrides and `Language.ISO3`, expose `iso3`/`iso2b`, run
   `go test ./internal/probe ./internal/api`.
2. **Token chips.** Write the failing Settings/setup chip tests, change
   `language-presets.ts` and `StringListEditor`, keep preset buttons byte-for-
   byte, run the two page test files.
3. **Combobox and placeholders.** Write the failing combobox search test,
   extend `LanguageOption`, update `optionLabel`/filter, change the six
   placeholders and the donor-language help sentence, update remaining
   fixtures/assertions (`donors.test.tsx`, audio-rule fixture).
4. **Embed and gates.** `npm run build` regenerates `backend/web`; run the
   exact constraint commands and the repo gate, inspect `git diff --stat`, then
   commit. No file outside this plan's tables may move.

## Test plan (exact commands)

TDD order: failing backend test → backend implementation → failing frontend
tests → frontend implementation → bundle → full gates. Run from `/root/dubarr`.

```sh
# Targeted first (fast feedback)
cd /root/dubarr/backend && go test ./internal/probe ./internal/api
cd /root/dubarr/frontend && npx vitest run src/test/language-combobox.test.tsx src/test/settings.test.tsx src/test/donors.test.tsx

# Constraint commands, exactly as scoped
cd /root/dubarr/frontend && npm test && npm run lint && npm run build
cd /root/dubarr/backend && go test ./internal/probe ./internal/api ./internal/settings

# Repo gate (AGENTS.md)
cd /root/dubarr/backend && go build ./cmd/dubarr && go vet ./...

# Evidence that the embed was regenerated, and that only intended files moved
cd /root/dubarr && git status --short && git diff --stat
```

`npm run build` writes the SPA to `backend/web` with `emptyOutDir: false`
(`frontend/vite.config.ts`); the hashed JS/CSS names change. Commit the
regenerated bundle with the frontend source, never hand-edit it.

Optional manual smoke (not a substitute for the gates): run the binary with a
scratch data dir, finish setup to step 3, hover/focus an `org` chip, and type
`deu`/`ger` in the Settings audio-rule combobox; confirm the row shows
`German (deu)` and the saved rule still carries `de`.

## Out of scope

- Stored language values, DB columns, migrations, backfills, `settings`
  payload shape, and any route other than the additive `/api/languages` fields.
- Adding or removing vocabulary rows; correcting the `gud` alias.
- The donor-queue picker's behaviour, filtering and dead-end fix (#468);
  `Donors.tsx` is not edited.
- Mux Queue / History language labels, vault language-tag backfill labels, and
  any other `Name (pl)` display that is not a placeholder or suggestion.
- MKV `--language` tags and `ISO639_2B` consumers (`vault/pipeline.go`,
  `extract/process.go`, `syncjob`), which must keep writing `/B`.
- `GLOSSARY.md`, `docs/adr/**`, `PLAN.md`, `CHANGELOG.md`, and any help copy
  beyond the donor-language sentence.
