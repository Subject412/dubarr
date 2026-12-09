# Transcode workstream — #495, #494, #496

Branch `fix/transcode`, cut from `main@157236a`. Authority: `AGENTS.md`, ADR-0010,
`VISION.md`/`GLOSSARY.md`. ADR-0010 is not edited: its rule that a matched
Transcode Rule is applied to the temp-folder copy in ONE ffmpeg pass, with
ffprobe verification, is the contract all three fixes preserve.

## Goal

Make the shipped Transcode Rule path usable and diagnosable:

1. **#495** — an Opus rule must not abort the mux on an ordinary `5.1(side)`
   AC3/PCM track.
2. **#494** — "Add rule" must not silently create an enabled catch-all that
   re-encodes every injected track; the editor must say so on the card.
3. **#496** — a failed `ffmpeg`/`mkvmerge` step must store the meaningful tail
   of the tool output in `sync_mux_jobs.error_message` and therefore in
   `GET /api/sync/queue`'s `state_reason`, not the first banner line.

## Non-goals

- No change to VAULT_DIR, no second ffmpeg pass, no changes to mkvmerge's
  remux or sync-offset path.
- No new codec/rule fields, no settings migration, no API/route/DB schema
  changes.
- No backend rejection of `when: {}`: an empty `when` matching every track is
  documented engine semantics (ADR-0010 / `rule.go`), kept for API/import users.
- No auto-downmix of >8-channel sources.

## Decisions

### D1 — #495: normalise the layout, do not fail the rule

`libopus` exposes only Opus mapping-family-1 layouts, while ffmpeg's generic
`LayoutChannels` table is wider. Reproduced on this host:

```
ffmpeg -i side51.wav -c:a libopus out.mka
  [aost#0:0/libopus] [enc:libopus] Could not open encoder before EOF
  Task finished with error: Invalid argument
  Conversion failed!                       (exit 234)

ffmpeg -i side51.wav -af aformat=channel_layouts=5.1 -c:a libopus out.mka
  exit 0; ffprobe: opus, 6 channels, 5.1
```

Accepted by libopus: `mono stereo 3.0 quad 5.0 5.1 6.1 7.1`. Rejected:
`2.1 3.0(back) 3.1 4.0 quad(side) 4.1 5.0(side) 5.1(side) 6.0 6.0(front)
hexagonal 6.1(back) 6.1(front) 7.0 7.0(front) 7.1(wide) 7.1(wide-side)
octagonal cube`.

Choose **normalisation** (same channel count, canonical layout for that count,
via the existing `aformat` filter inside the one pass):

- The issue's acceptance is "a default Opus rule must not fail on ordinary
  5.1(side) AC3". Failing would make the default "Add rule → Opus" unusable on
  the most common surround layout, so the documented default would be broken.
- `aformat=channel_layouts=5.1` preserves 6 channels, so `Verify`'s channel
  check and the mux's contract are unchanged; it is not a downmix and adds no
  generation loss.
- `5.1(side)` has no Opus mapping, so a same-count layout substitution is the
  only representable lossless-in-channel-count choice.
- Fail with a readable `ErrInvalidPlan` only when the encoder has **no**
  same-count layout (source >8 channels, e.g. 7.1.4): a silent downmix would
  change the operator's requested channel count and fail `Verify` anyway.
- Do not change the pre-flight `EncoderAvailable` check for this: it answers
  "is the encoder installed", which is a different question. Runtime
  normalisation covers the installed case; the failure case carries a message
  naming libopus, the layout and the channel count.

Only `libopus` is restricted among the supported encoders: AAC, FLAC and PCM
accepted `5.1(side)`, `6.0`, `7.0`, `7.1(wide)` and `4.0` in the same probe.
Keep the special case keyed to `libopus`, with the table documented, rather
than rejecting layouts globally.

### D2 — #496: fix the text at the tool wrapper, keep the queue derivation

`state_reason` is already `queueStateReason(job, manual)` returning
`job.ErrorMessage` for a failed job (`syncjob.go`). The loss happens earlier:

- `transcode.invoke` keeps `firstLine(out)` — for ffmpeg that is `Input #0, …`;
- `syncworker.errorSummary` keeps only the first line of `err.Error()` and
  caps at 1000 bytes, so even a multi-line tool tail is cut back to its first
  line before `FailSyncJob` stores it.

Fix the tool wrappers to produce a bounded, line-aware tail, and make
`errorSummary` keep a head+tail window (so `syncworker: job N transcode (rule
1)` survives alongside `Could not open encoder before EOF`). `state_reason`
then inherits the fix with no API change.

### D3 — #494: new rules start disabled and the card warns

Do both halves the issue asks for, short of a blocking dialog:

- `newRule()` is created `enabled: false`; the operator must enable it after
  setting conditions.
- Every card whose `when` has no effective condition shows an inline warning
  ("matches every track"), whether enabled or disabled; the enabled wording
  says it will re-encode everything.

No save-time confirmation: the card warning is visible before Save, and the
engine's catch-all semantics stay available to API/import users.

## Contracts touched (and not touched)

| Contract | Change |
| --- | --- |
| `settings["audio.options"]` JSON | none; rule shape unchanged |
| `transcode.Plan` / `transcode.Request` | none (layout is resolved internally) |
| `transcode.Result` | additive `ChannelLayout string` for logs/tests |
| `transcode.StreamInfo` | additive `ChannelLayout string` (ffprobe read) |
| `GET /api/sync/jobs`, `/api/sync/queue` | same fields; `error_message`/`state_reason` now carry more of the cause |
| `sync_mux_jobs.error_message` | unchanged column; content capped at 1000 chars, redacted |
| routes / DB migrations | none |

## Phase 1 — #495 layout normalisation (one coder session)

### Files

- `backend/internal/transcode/rule.go`
  - Add the libopus layout set and the channel→canonical-layout map (`1 mono`,
    `2 stereo`, `3 3.0`, `4 quad`, `5 5.0`, `6 5.1`, `7 6.1`, `8 7.1`).
  - `planFor`: when `then.channel_layout` is empty and `then.channels` is set,
    choose the codec's canonical layout (`quad`, not `4.0`, for Opus).
  - `validateRule`: an explicit `then.channel_layout` with `then.codec: opus`
    must be in the libopus set; otherwise `ErrInvalidRule`:
    `then.channel_layout "5.1(side)" cannot be encoded by libopus; use one of
    mono, stereo, 3.0, quad, 5.0, 5.1, 6.1, 7.1`.
    Keep `LayoutChannels` unchanged for `when.channel_layout` (source matching
    must still accept `5.1(side)`).
- `backend/internal/transcode/transcode.go`
  - `StreamInfo.ChannelLayout`; add `channel_layout` to the ffprobe
    `-show_entries` and to `probeStreamDoc` (`json:"channel_layout"`).
  - After `outChannels` is known, resolve the plan layout:
    - explicit layout: keep it (validated above; defensively return
      `ErrInvalidPlan` if libopus still rejects it);
    - no explicit layout + encoder is libopus + probed source layout is not in
      the set: substitute the canonical layout for the **probed** channel count;
    - no explicit layout + source layout is supported or unknown: keep the
      argv as today (byte-identical; do not reorder channels gratuitously);
    - unsupported source layout with no same-count Opus layout: return
      `ErrInvalidPlan` naming libopus, the layout and the channel count, and
      telling the operator to set `then.channels` (≤8) or a supported
      `then.channel_layout`; no opaque encoder error.
  - Set `buildReq.Plan = plan` so `BuildArgs`/`BuildSegmentedArgs` receive the
    resolved layout. Keep filter order `atempo → aformat → atrim`.
  - Add `Result.ChannelLayout` from the output probe.
- `backend/internal/syncworker/worker.go` (small): in `transcodeStaged`, log the
  applied layout when it differs from the stored track layout, so an operator
  can see that `5.1(side)` became `5.1`. No behaviour change.
- Tests: `rule_test.go`, `transcode_test.go`; extend `fakeTool` in
  `segments_test.go` with optional `channels` and `channelLayout` fields
  (defaults keep existing behaviour) so argv tests can model a probe without
  invoking ffprobe.

### Edge cases

- `5.1(side)`, `5.0(side)`, `6.0`, `7.0`, `7.1(wide)`, `7.1(wide-side)`, `4.0`
  → canonical same-count Opus layout, one pass, 6/6/6/7/8/8/4 channels kept.
- Source already `5.1` / `stereo` etc. → no `aformat` added; existing argv and
  tests unchanged.
- Rule explicitly sets a supported layout (`then.channel_layout: 5.1`) →
  honoured, even if it differs from the source.
- Rule sets `then.channels: 4` with Opus → `quad`; with FLAC/AAC → `4.0`.
- Probe reports no `channel_layout` → no substitution (today's behaviour); a
  >8-channel probe with no layout may still fail at the encoder, but only for
  that exotic case.
- Segmented render: the resolved layout reaches `BuildSegmentedArgs`'s
  `aformat=sample_fmts=fltp:channel_layouts=…`; still one pass.
- Reference compression passes explicit `stereo` and is unaffected.
- Tempo + layout + trim stay in one filter chain and one ffmpeg invocation.
- No vault path is opened; only the staged copy is read.

### Acceptance criteria

- A plan `{codec: opus, bitrate_bps: 128000}` (no layout, the default card) on a
  real `5.1(side)` input succeeds: 6-channel Opus, output layout `5.1`, one
  `-i`, one `-c:a`, `aformat=channel_layouts=5.1` present.
- The input file is byte-identical after the encode.
- A `5.1` source with the same plan produces no layout filter.
- Saving (or importing) an Opus rule with `then.channel_layout: "5.1(side)"`
  fails validation with the readable libopus message; the UI cannot produce
  that value.
- A 12-channel source with an Opus catch-all fails with `ErrInvalidPlan`
  naming libopus/channels, not an ffmpeg banner.
- `go test ./...` green; existing transcode/acceptance tests unaffected.

### Test plan

```
cd backend && go test ./internal/transcode/... -count=1
cd backend && go test ./internal/transcode/... -run 'Opus|Layout|Rule' -v -count=1
cd backend && go test ./internal/syncworker/... -count=1
cd backend && go test ./internal/acceptance -run Transcode -count=1
cd backend && go vet ./... && go build ./cmd/dubarr
```

Suggested commits: `fix(transcode): normalise channel layouts libopus cannot encode (#495)`.

## Phase 2 — #496 meaningful tool output (one coder session)

### Files

- **New** `backend/internal/toolout/tail.go` + `tail_test.go` (stdlib only).
  `Tail(out []byte) string`:
  - normalise CRLF, split lines, trim right, drop empty lines;
  - work on the last ~10 non-empty lines (keeps ffmpeg's cause lines that sit
    just before `Conversion failed!`);
  - start at up to one line before the first line matching
    `(?i)(error|invalid|failed|failure|not supported|unsupported|cannot|could
    not|unable|no such|unknown encoder|unknown format|conversion failed)`;
  - keep at most 8 lines and 600 bytes; when trimming to the byte cap, drop
    the partial first line; prefix `…` when anything was dropped;
  - empty/whitespace-only output → `""`.
- `backend/internal/transcode/transcode.go`: import `toolout`; replace
  `firstLine` in `invoke`, `probe` and `EncoderAvailable`; delete the local
  `firstLine`. The timeout branches keep their dedicated messages.
- `backend/internal/mux/mux.go`: replace local `tail` at `probeAudioCount`
  (line ~738), `probe` (~928) and `invoke` (~1138); delete local `tail`.
  `execRun`'s mkvmerge exit-1 warning handling is unchanged.
- `backend/internal/syncworker/worker.go`:
  - package doc bullet "marked failed with the first line of the reason" →
    bounded excerpt including the tool tail;
  - `errorSummary`: flatten whitespace, apply `logs.Redact`, keep ≤1000 bytes
    as head (≈300) + `…` + tail; truncate on UTF-8 rune boundaries. Short
    messages unchanged. This one function is the storage point for both
    `FailSyncJob` and `AbortPublish`.
- Tests: `toolout/tail_test.go`; `syncworker` unit test for `errorSummary`;
  one worker test with `fakeTranscoder.err` set to a multi-line ffmpeg-like
  error asserting the stored `ErrorMessage` contains the cause. Existing
  `syncjob` tests already prove `state_reason` equals the stored
  `ErrorMessage` (`syncjob_test.go` failed-row case), so no queue test
  duplication is needed.

Do **not** touch `backend/internal/extract/worker.go`'s own `errorSummary` or
`mkvident`/`extract` `firstLine` helpers: donor extraction is outside #496's
sync job/queue surface.

### Edge cases

- ffmpeg success: untouched.
- ffmpeg failure whose output has no keyword: last non-empty lines still
  surface, never the banner.
- mkvmerge failure: the trailing `Error: …` line is present; exit-1 warning
  success remains a success.
- ffprobe failure: one-line diagnostics still fit under the cap.
- Very long lines: cap applies; no partial leading line, valid UTF-8.
- Multi-line tool output is flattened by `errorSummary` for storage; the
  meaningful cause is inside the kept tail.
- A tool line containing `token=…`/`password=…`/a keyfile path is redacted
  before storage (`logs.Redact`); the raw text remains only in the sink-redacted
  log stream.
- The 1000-byte cap must not drop the stage prefix: head+tail, not head-only
  or tail-only.

### Acceptance criteria

- Running the reproduction from #495 before Phase 1 (or a synthetic failure)
  stores `…Could not open encoder before EOF… Invalid argument… Conversion
  failed!` in `sync_mux_jobs.error_message`; the same text is the failed row's
  `state_reason` in `GET /api/sync/queue`.
- `Input #0, matroska,webm` is not the only content stored.
- Stored text is ≤1000 bytes and redacted.
- `toolout.Tail` has table tests for ffmpeg, mkvmerge, no-keyword fallback,
  CRLF, empty and cap cases.
- `go test ./...` green.

### Test plan

```
cd backend && go test ./internal/toolout/... -count=1
cd backend && go test ./internal/transcode/... ./internal/mux/... -count=1
cd backend && go test ./internal/syncworker/... ./internal/syncjob/... -count=1
cd backend && go test ./... && go vet ./... && go build ./cmd/dubarr
```

Suggested commits: `fix(sync): surface the meaningful tail of a failed media tool (#496)`.

## Phase 3 — #494 editor guard (one coder session, after Phase 2)

### Files

- `frontend/src/components/TranscodeRulesEditor.tsx`
  - `newRule()` → `{ enabled: false, when: { source_codecs: [] }, then: { codec: 'opus' } }`.
  - `matchesEveryTrack(when)`: true when `source_codecs` empty, regex/layout/
    lang/variant blank after trim, and all numeric bounds null/undefined/NaN.
  - In each card, when `matchesEveryTrack(rule.when)`, render a warning line
    (`data-testid="rule-${n}-catch-all"`, amber text):
    enabled — "This rule has no conditions, so it matches every track and
    re-encodes all injected audio."; disabled — "This rule has no conditions
    yet; once enabled it will match every track."
  - Do not block Save; do not mutate an existing rule's enabled flag.
- `frontend/src/lib/settings-help.ts`: extend the `enabled` help with the
  catch-all consequence and the `rules` help with one sentence about the
  inline warning.
- `frontend/src/test/settings.test.tsx`:
  - update the existing "adds an ordered Opus rule" test to enable Rule 1
    explicitly (it currently assumes a new rule is already enabled), keeping
    its `enabled: true` assertion meaningful;
  - new test: Add rule → toggle off, warning shown, Save stores
    `enabled: false`;
  - new test: enabling the condition-less rule keeps the warning; adding a
    source codec hides it; clearing it brings it back;
  - new test: a mock response with a pre-existing enabled catch-all shows the
    warning on first render.
- Regenerate `backend/web` with `npm run build` and commit the bundle (CI
  fails when the committed SPA differs).

### Edge cases

- Legacy/imported rule with `when` omitted → treated as catch-all, warning
  shown; does not crash.
- Disabled catch-all: warning but neutral "once enabled" wording; no
  "matches every track now" alarm.
- Numeric field cleared → `null`, counts as empty; `NaN` from a partial entry
  counts as empty so the warning does not disappear misleadingly.
- Existing disabled rules are never auto-enabled.
- Rule ordering, delete, codec pruning, language combobox and save-all flows
  unchanged.

### Acceptance criteria

- Add rule → disabled card + warning; Save persists `enabled: false` and the
  empty `when` — no silent catch-all encoder.
- An enabled card with every condition empty shows the warning before Save; it
  disappears only when at least one condition is set.
- All existing Settings/transcode-rule tests still pass (with the updated
  "new rule is disabled" expectation).
- `npm run lint`, the focused vitest file and `npm run build` pass; the built
  SPA is committed.

### Test plan

```
cd frontend && npm ci
cd frontend && npx vitest run src/test/settings.test.tsx
cd frontend && npm run lint
cd frontend && npm run build
cd .. && git status --short backend/web
cd backend && go test ./... && go vet ./... && go build ./cmd/dubarr
```

Suggested commits: `fix(settings): create transcode rules disabled and warn on catch-all rules (#494)`.

## Consolidated gate (after all three phases)

```
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...
cd frontend && npm run lint && npx vitest run && npm run build
```

Manual smoke (lab, optional): fresh Settings → Add rule → confirm disabled and
warning; enable it, Save, confirm the queue warning; with a 5.1(side) donor,
Start sync and confirm the mux completes with Opus 5.1; force a bad encoder
setting and confirm the failed row shows the encoder error line, not the input
banner.

## Open questions for the owner

1. **>8-channel sources** (e.g. 7.1.4) with an Opus rule: this plan fails with
   a readable message rather than auto-downmixing to 7.1. Confirm that is the
   wanted trade-off; auto-downmix would be a separate, previewed action.
2. **Save-time confirmation**: #494 allows "create disabled" *or* a blocking
   confirmation. This plan does "create disabled + card warning" only. If a
   hard block is wanted for API/imported catch-alls, it is a follow-up.
3. **Error cap**: 600 bytes from the tool plus a 1000-byte stored summary is
   the proposed UI bound; adjust if the queue row is expected to stay to one
   or two lines.

## Explicitly out of scope

- Editing ADR-0010, `AGENTS.md`, `GLOSSARY.md`, `PLAN.md`, migrations.
- Any vault write, replacement, or Trash action.
- A second ffmpeg pass, per-segment encodes, or re-encoding the target video.
- mkvmerge layout handling (it passes audio through) or mux `--sync` changes.
- Donor extraction (`internal/extract`), `mkvident`, reference compression
  policy, or their error formatting.
- Backend rejection/confirmation of an empty `when`; the engine's catch-all
  semantics stay intentional.
- New codecs, per-media rules, UI redesign, i18n.
- Changing `EncoderAvailable` semantics or adding a layout pre-flight.
