# Setup step 3: Continue saves the typed *arr connections

Status: implementation plan (planner output; no application code changed)
Issue: #462 — “setup: Continue and Skip for now do exactly the same thing on the
*arr connections step”
Base: `main` at `cc8e55c`
Baseline: `cd frontend && npm test -- src/test/arr-connections.test.tsx
src/test/setup-skip.test.tsx src/test/setup-validation.test.tsx` → 3 files,
60 tests passed on the base commit.

## Goal

Make the two exits of setup step 3 (`Radarr & Sonarr`) mean what they say:

- **Skip for now** — leave the step without saving anything. Unchanged.
- **Continue** — save whatever was entered: for each card whose draft contains a
  base URL or API key, run the card’s existing validate → test → PUT sequence,
  then advance to Finish. A failure keeps the operator on the step and the
  offending card names the problem; nothing is silently dropped.

The step already explains that connections are optional; that copy stays true
and gets one sentence naming the two exits.

## Settled decisions

1. **Continue saves.** The owner rejected the “Only Skip” alternative: Skip is
   the single no-save exit at step level, Continue is the saving action.
2. **Stop at the first failure; do not advance.** Cards are submitted in fixed
   product order, Radarr then Sonarr. A card saved before the failure is a real
   save and stays saved; the wizard stays on step 3. Pressing Continue again
   retries only the cards that are still dirty (the saved card’s report is
   cleared when its draft becomes clean).
3. **“Non-empty draft” means a typed credential.** A card is submitted only when
   its current diff contains a `base_url` or `api_key` row. A completely empty
   card, a whitespace-only card, and an `enabled`-toggle-only flip are skipped
   with no request and never block. Partially filled cards are *not* “empty”:
   a URL without a key follows the card’s own Save rules and fails with
   `API key is required when adding a connection.`; a key without a URL fails
   with the inline Base URL validation message.
4. **Settings is untouched.** The Settings page keeps both arr cards saving
   themselves; only the setup-only `ArrConnectionsPanel` gains the aggregate
   action.

## Non-goals

- Changing `ArrConnectionSection` or how the Settings page’s cards save.
- Removing Continue, renaming Skip, or deleting the global `Set up later`
  escape.
- Any API route, request/response type, DB column, migration, or auth change.
- Backend changes of any kind (the only non-frontend diff is the regenerated
  embedded bundle).
- Auto-saving on blur, a page-level settings save, or persisting blank fields.
- Arr API-version handling (`/api/v3`, `/api/v5`), error classification, or the
  card’s existing test/mask/`arrSaveNeedsTest` rules.

## Current behaviour and the seam

`frontend/src/pages/Setup.tsx:428-452` renders `ArrConnectionsPanel` and two
buttons that both only call `setStep(4)`. The cards own their drafts and already
expose the exact save the button needs:

- `ArrConnectionCard.performSave` (`frontend/src/components/ArrConnections.tsx:137-212`)
  validates, runs the draft ping when needed, PUTs, reconciles the server
  response, clears the key field, and **rejects** on any failure. `onSave`
  (`:214-219`) deliberately swallows that rejection because the card already
  renders the notice.
- The card reports `(dirty, { key: 'arr.<kind>', diff, save: performSave })` on
  every draft change (`:223-225`). `ArrConnectionsPanel` currently narrows that
  to a boolean and drops the report.
- `SettingsPage`’s `saveAllChanges` (`frontend/src/pages/Settings.tsx:626-655`)
  is the established pattern for “save every dirty form, stop at the first
  failure, name the card”. This change mirrors it.

No `explore` call was needed: the call chain is
`SetupPage` → `ArrConnectionsPanel` → `ArrConnectionCard.performSave`, and the
hooks (`useArrConnections`, `useSaveArrConnection`, `useTestArrConnection`) are
unchanged.

## Files to touch

### 1. `frontend/src/components/ArrConnections.tsx`

`ArrConnectionsPanel` is setup-only (`rg -n "ArrConnectionsPanel" frontend/src`
matches only `Setup.tsx`), so extending it is safe.

- Keep the existing `onDirtyChange?: (dirty: boolean) => void` prop.
- In the panel, retain each card’s latest report instead of dropping it:
  - add `const reportsRef = useRef(new Map<ArrConnectionKind, SettingsChangeReport>())`;
  - change the internal per-kind handler to
    `(dirty: boolean, report: SettingsChangeReport) => { if (dirty) reportsRef.current.set(kind, report); else reportsRef.current.delete(kind); markDirty(kind, dirty) }`
    (the card’s `onDirtyChange` type already passes the report; fewer-arg
    handlers are assignable, so this is a local widening, not a type change).
- Add the aggregate action and hand it to the parent once:

  ```ts
  export function ArrConnectionsPanel({
    onDirtyChange,
    onSaveDraftsReady,
  }: {
    onDirtyChange?: (dirty: boolean) => void
    /** Registers step 3’s Continue: save every card that holds typed credentials. */
    onSaveDraftsReady?: (saveDrafts: () => Promise<void>) => void
  })
  ```

  `saveDrafts` is a stable `useCallback` that iterates `ARR_KINDS` in order,
  reads `reportsRef.current` **at call time**, skips a kind with no report or a
  report whose `diff` has neither a `base_url` nor an `api_key` row, and awaits
  `report.save()`. It rethrows the card’s rejection unchanged; the card has
  already set its field error / notice. Do not call the card’s `onSave`, which
  swallows the failure.
- Report the function from an effect keyed on the stable callback:
  `useEffect(() => { onSaveDraftsReady?.(saveDrafts) }, [onSaveDraftsReady, saveDrafts])`.
- Do **not** change `ArrConnectionCard`’s save, mask, test, remove, dirty or
  `SettingsChangeReport` contracts. No new prop on the card, no new React
  imperative-handle pattern (`useImperativeHandle`/`forwardRef` is unused in
  this codebase).
- Comments: state that an `enabled`-only flip is not a typed credential and is
  therefore not submitted by Continue, and why a saved card cannot be saved
  twice in one Continue pass.

### 2. `frontend/src/pages/Setup.tsx`

- Add `useCallback`, `useRef` to the React import (line 1).
- Add near the step state:
  - `const arrSaveDrafts = useRef<(() => Promise<void>) | null>(null)`;
  - a stable `registerArrSave = useCallback((save) => { arrSaveDrafts.current = save }, [])`;
  - `const [arrSaving, setArrSaving] = useState(false)`.
- Replace the step-3 `Continue` handler (`:446-448`) with:

  ```ts
  const continueFromArr = async () => {
    if (arrSaving) return
    setArrSaving(true)
    try {
      // Resolves immediately when nothing was typed; a real save rejection is
      // already rendered on the offending card.
      await arrSaveDrafts.current?.()
      setStep(4)
    } catch {
      // Stay on step 3; the card names the field or the failure.
    } finally {
      setArrSaving(false)
    }
  }
  ```

  Keep Skip as `onClick={() => setStep(4)}`. Disable Continue while
  `arrSaving` and label it `Saving…`; disable **Skip for now** while
  `arrSaving` too, so the “leaves without saving” exit cannot race a save the
  operator just started. The global `Set up later` button below the card is
  unchanged.
- Render `<ArrConnectionsPanel onSaveDraftsReady={registerArrSave} />`.
- Copy on the step (`:430-435`), keeping the optional statement and naming both
  exits, e.g.:

  > Optional: enter a Radarr or Sonarr URL and API key; Continue saves and tests
  > what you entered. Skip for now leaves both connections unsaved — you can add
  > or rotate API keys later under Settings.

- No top-level error alert: the failure belongs to the card/field that owns it,
  exactly as the card’s own Save already behaves. The step heading and progress
  list (`STEPS`, five entries) do not change.

### 3. `frontend/src/test/arr-connections.test.tsx`

Extend the existing `describe('first-run wizard arr step (optional)')`; its
`mockArrFetch` already models `GET/PUT /api/settings/arr/*` and
`POST /api/settings/arr/*/test`, unlike the generic setup mocks. Add a
`reachArrStep(user)` helper (admin → storage → languages → step 3) and these
tests:

1. **Empty + Continue advances with no write.** Walk to step 3, click
   `Continue`, expect `Ready to go`; `putsTo` for both `/api/settings/arr/...`
   paths = 0, `postsTo` `/test` = 0, and no PUT `/api/settings`.
2. **Typed + Continue saves, tests, advances.** Type a Radarr base URL and API
   key, click `Continue`, expect `Ready to go`; exactly one POST to
   `/api/settings/arr/radarr/test` before exactly one PUT to
   `/api/settings/arr/radarr`; the PUT body carries the URL and key; no Sonarr
   request.
3. **A failing typed connection blocks with the field named.** Same typing with
   `testStatus: 502` and a `testBody` whose message names the API key (reuse the
   existing `authentication failed: the API key was rejected` fixture). After
   `Continue`: the `Radarr & Sonarr` heading stays, no `Ready to go`, the Radarr
   card’s alert contains the message, and no PUT to `/api/settings/arr/radarr`.
4. **A URL without a key blocks with `API key is required when adding a
   connection.`** and neither tests nor PUTs (the card’s pre-test guard).
5. **Skip with a typed draft saves nothing.** Type URL + key, click
   `Skip for now`, expect `Ready to go` and zero POST/PUT to the arr endpoints.
6. **Copy is still optional.** Assert the step’s paragraph matches
   `/optional/i` and mentions `Skip for now` (light assertion; do not pin the
   whole sentence).

Also keep/add the existing live assertions over both cards: the `Test` copy,
`API Key` label, per-card Save buttons and masked key behaviour must not change.

### 4. `frontend/src/test/setup-skip.test.tsx`

The existing test `advances from the *arr step straight to Finish`
(`:180-200`) already pins empty + Continue with no mutation. Keep the assertion
and update its comment: advancing is still a pure view change **when the step is
empty**; Continue may write when drafts are typed.

### 5. `backend/web/**` (generated)

Regenerate, do not hand-edit. See the test plan for the CI-equivalent clear.

## Contracts

- **Routes:** none added, moved or renamed. Continue uses the existing
  `POST /api/settings/arr/{kind}/test` then `PUT /api/settings/arr/{kind}`; an
  empty Continue sends neither.
- **Types:** `ArrConnectionPayload`, `ArrConnectionTestPayload`,
  `ArrConnection`, `SettingsChangeReport` and `SettingsSectionKey` are
  unchanged. The only new prop is optional and local to
  `ArrConnectionsPanel`; `ArrConnectionCard` keeps its signature.
- **Settings envelope:** step 3 never calls `PUT /api/settings`; the generic
  settings write stays with the Storage and Languages steps only.
- **Secrets:** the key is sent only in the test/PUT bodies the card already
  sends, is cleared after save, and never appears in a diff, notice or test
  assertion body beyond the fake fixture key.
- **DB/migrations:** none.

## Edge cases

- **Fully empty / whitespace-only card:** trimmed draft has no `base_url` and
  no `api_key` rows; skipped; Continue advances.
- **`enabled`-only flip with no credentials:** skipped by the submit predicate;
  does not produce a validation failure and does not block.
- **URL only:** non-empty draft; the card’s existing pre-test guard fails and
  names the API key; no POST/PUT; step stays.
- **Key only:** non-empty draft; `validateArrBaseUrl('')` fails inline under
  `Base URL`; no POST/PUT; step stays.
- **Invalid URL (`radarr.local:7878`):** inline Base URL error; no test/PUT;
  step stays.
- **Test fails after the URL/key were typed:** card alert + diagnostics; no PUT;
  step stays. Retry re-tests.
- **PUT fails after a successful test:** card alert; step stays; the draft is
  still there so Continue can retry.
- **First product saves, second fails:** Radarr’s save stands; step stays; on
  the next Continue the clean Radarr report is absent and only Sonarr retries.
- **Double click Continue:** guarded by `arrSaving`; the button is disabled.
- **Skip clicked during a save:** Skip is disabled while `arrSaving`; after a
  failure it is enabled again and still writes nothing.
- **Existing connection returned by the list while a draft is dirty:** the
  card’s adoption effect already refuses to clobber a dirty draft; the list
  query resolving after typing changes nothing.
- **Global `Set up later`:** still visible on step 3, still write-free, still
  outside this step’s Continue/Skip pair; leave it and its tests alone.
- **No card Save regression:** clicking a card’s own `Save` continues to work
  exactly as before; only the panel gains an aggregate caller.

## Acceptance criteria

- On step 3, `Skip for now` is the only step-level leave-without-saving action;
  `Continue` saves every card whose draft carries a typed base URL or key and
  then advances.
- Type a URL + key and press Continue → the connection is tested and persisted
  (POST test before PUT), then Finish shows.
- Leave every field empty and press Continue → Finish shows with zero arr
  POST/PUT requests.
- A typed card that fails validation or its test blocks the step, keeps the
  wizard on `Radarr & Sonarr`, and the offending card names the field/product;
  no PUT follows a failed test.
- A partial success (Radarr saved, Sonarr failing) is honest: the saved card
  stays saved, the step stays, and retry only submits the still-dirty card.
- The step copy still says the connections are optional and names both exits;
  the five-step progress list is unchanged.
- Settings’ arr cards and their save path are byte-for-byte behaviourally
  unchanged.

## Phases (TDD)

1. **Phase 1 — pin the behaviour (red).** Add the wizard tests in
   `arr-connections.test.tsx` and adjust the `setup-skip.test.tsx` comment. Run
   the targeted command and record the failures: typed + Continue does not PUT;
   failing test does not block; Skip-typed may currently pass (it already
   writes nothing) and is kept as a regression pin.
2. **Phase 2 — panel aggregate (green for the panel seam).** Retain card
   reports in `ArrConnectionsPanel`, add the submit predicate, expose
   `onSaveDraftsReady`.
3. **Phase 3 — Setup wiring and copy.** Add the ref/registration, the
   `continueFromArr` handler, button states, Skip guard and paragraph. All
   targeted tests green.
4. **Phase 4 — bundle and gates.** Clear `backend/web` exactly as CI does,
   rebuild, run the full frontend gates, build/vet/test the backend against the
   new embed, inspect `git status`, then commit. One branch, one conventional
   commit, e.g. `fix(setup): save typed *arr connections on Continue (#462)`,
   tests and the regenerated bundle included. The coder does not push; the
   orchestrator opens the PR.

## Test plan (exact commands)

Targeted, during Phases 1–3:

```
cd frontend && npm test -- src/test/arr-connections.test.tsx src/test/setup-skip.test.tsx src/test/setup-validation.test.tsx
```

CI-equivalent bundle clear, then the required full gates:

```
cd /root/dubarr && find backend/web -mindepth 1 ! -name doc.go -delete
cd /root/dubarr/frontend && npm test && npm run lint && npm run build
```

The Go binary embeds `backend/web`, so verify the embed still builds and the
backend is untouched:

```
cd /root/dubarr/backend && go build ./cmd/dubarr && go test ./... && go vet ./...
```

Then:

```
cd /root/dubarr && git status --short
cd /root/dubarr && git diff --stat
```

`backend/web` must show exactly the regenerated index/assets (new hashes, old
hashed files deleted); commit them with the source. Any unrelated drift is a
mistake, not something to “fix” in this slice.

## Explicit out of scope

- `frontend/src/pages/Settings.tsx`, `ArrConnectionSection`, and how the
  Settings cards save/validate/remove — untouched (owner non-goal).
- Removing Continue or collapsing the step to Skip-only (rejected option).
- The global `Set up later` escape, the wizard step list, Storage/Languages/
  Finish behaviour, and step-4 summary content.
- Any backend route, arr client, API-version, secret-storage or settings-store
  change; any migration.
- Persisting blank fields, an arr connection “delete on empty”, auto-save on
  blur, or a new page-level save.
- Weakening any existing assertion (masking, test order, 503 mapping, guards);
  tests change only where the new behaviour requires it.
