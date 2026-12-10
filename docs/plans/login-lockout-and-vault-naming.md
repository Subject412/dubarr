# Login lockout and vault naming path guard

Issues: [#533](https://github.com/Subject412/dubarr/issues/533) — "Login lockout lets an unauthenticated attacker lock the sole admin out indefinitely"; [#534](https://github.com/Subject412/dubarr/issues/534) — "vault.naming accepts path separators and .. and only fails at archive time".

Status: plan only. Two independent issues, three phases: P1 fixes the direct-login
DoS (#533), P2 the naming path guard (#534), and P3 completes #533 behind a
trusted reverse proxy. No implementation in this document.

Authority read for this plan: `VISION.md` (single operator, automated posture),
`AGENTS.md` (state/transition rules, frozen migrations, TDD, route ownership),
`GLOSSARY.md` (Audio Vault, Vault Set, Processing Gate), `docs/adr/0014` (metadata
delegation), `docs/adr/0015`/`0022`/`0028` (vault writes and organise), and the
prior throttle design in `docs/plans/http-hardening.md` D5 (whose per-account
lockout decision #533 supersedes). P3 needs a new ADR and a deployment note;
both are orchestrator writes (the hand-off list is in P3), not coder edits.

---

## P1 — #533: remove the account-wide lock, keep the per-client gate

### Goal

An unauthenticated attacker who knows the username `admin` must not be able to
stop the legitimate operator from signing in. The only remaining lock is the
per-client bucket that throttles brute force from one source address. A correct
password from a client that is not itself locked always verifies.

### Decision and rationale

**Chosen policy: delete the account bucket. The client bucket is the only
throttle key.**

The issue's preferred option 1 allows "drop the account bucket". It is chosen
over a capped account lock because any pre-verification gate keyed on a name the
attacker knows can be renewed forever: five failures, wait for the lock to
expire, five more. A fixed "short" account lock is therefore not a bounded delay,
it is a permanent off switch. The only way to make the operator's login always
possible is to stop keying a lock on the account.

The two hazards from the brief are answered as follows.

1. **Throttle-before-verify oracle.** There is no account-wide lock to "pass a
   correct password through" while wrong ones are verified. The client lock is
   checked before the password lookup and before `VerifyPassword`; a locked
   client receives 429 without any password verification, and the failure is not
   recorded (so a locked client cannot extend its own lock). Every verification
   that happens was preceded by the client gate, which is the brute-force budget.
   A correct password from a different, unlocked client verifies normally; that
   is the intended behaviour, not an oracle, because the attacker's own client
   remains throttled.
2. **Reverse proxy.** P1 deliberately keeps the client key on the TCP peer and
   ignores proxy headers, so it fixes direct-connection deployments only. P3 adds
   the explicit trust anchor (`security.options.trusted_proxies`) and the
   rightmost-untrusted-hop rule: only a request whose TCP peer is inside a trusted
   prefix may derive its client key from `X-Forwarded-For`. Behind a trusted
   proxy the real caller then gets its own bucket, so one caller can no longer
   lock another out. P1's `clientThrottleKey` stays the pure TCP-peer function;
   P3 extends its signature and its comment says "trusted proxies are P3". #533
   is fully fixed only after P3.

Why dropping the account bucket is acceptable for brute force: the issue's
acceptance criterion says per-client throttling is retained; that is the gate
(5 failures -> 30 s, doubling to 15 min). Distributed guessing from many source
addresses is no longer account-limited; the issue explicitly preferred this
trade-off over an attacker-controlled denial of service.

**Documented window for the account:** none. The policy comment in
`login_throttle.go` is the documentation: there is no account-wide lock, so
failures against a username never deny a different client. The per-client lock
remains 30 s on the fifth failure, doubling per further failure, capped at
15 min, with a 1 h failure window and 24 h retention. Those constants and
`loginLockDuration` stay unchanged.

### Files and contracts

Implementation files (one package):

- `backend/internal/auth/login_throttle.go`
  - Delete `throttleScopeAccount` and `accountThrottleKey`.
  - Keep `throttleScopeClient`, `clientThrottleKey`, `throttleKey`,
    `truncateUTF8`.
  - Simplify `loginLocked`, `recordLoginFailure`, `clearLoginFailures` to a
    single `throttleKey` argument (the one-bucket policy becomes structural).
    Keep the transaction in `recordLoginFailure`: it is what preserves the
    read-modify-write atomicity described in `recordThrottleFailure`.
  - Keep `pruneThrottle` and its 24 h `last_failure_at` rule.
  - Update comments: `loginFailureWindow` still explains post-expiry escalation;
    `loginThrottleKeyMax` bounds the client key and logged usernames, not "both
    buckets"; the proxy comment says forwarded headers are ignored until P3's
    trusted-proxy list exists.
  - Add the policy comment: no account bucket, client bucket is the gate, a
    locked client is refused before verification and does not extend its lock.
- `backend/internal/auth/handlers.go::handleLogin`
  - `key := clientThrottleKey(r)` instead of the two-key slice.
  - `loginLocked(ctx, key)`, `recordLoginFailure(ctx, key)`,
    `clearLoginFailures(ctx, key)`.
  - The 429 path stays before the user lookup and still logs the truncated
    username and the client key; 401/500 bodies and `Retry-After` are unchanged.
  - Unknown usernames still take the dummy-hash timing path and the same 401;
    their client bucket behaves exactly like a known username's.

Tests:

- `backend/internal/auth/login_throttle_test.go` (listed below).

No other package, route registration, migration, or `schema.sql` change.
`backend/internal/store/migrations/0023_login_throttle.sql` and
`backend/internal/store/login_throttle_migration_test.go` stay byte-identical:
the frozen `CHECK (scope IN ('client','account'))` remains legal, but auth no
longer writes `account` rows. Legacy `account` rows are unread and are removed by
the existing 24 h prune; no cleanup migration is needed.

HTTP/DB contracts:

- `POST /api/auth/login`: 401 for a bad password, 429 for a client that has
  reached the threshold (with `Retry-After`), 500 if the throttle table cannot be
  read. No route changes.
- `login_throttle`: read one `(client, host)` row per login; write one on failure;
  delete one on success. No schema change.

### Edge cases

- Locked client sends the correct password: still 429, no verification. Do not
  add a "correct password during lock" bypass; that is hazard 1.
- Success from an unlocked client deletes only that client's row. Another
  client's lock (for example the attacker's) remains until its own expiry/prune.
- Failure at the exact threshold: the fifth failure is still 401 and arms the
  lock; the sixth request is 429. Existing semantics.
- A failure after the lock expires but inside the 1 h failure window escalates
  (30 s -> 60 s -> ...); a failure after the 1 h window starts over. Existing
  semantics, now only on the client row.
- Two concurrent failures serialise through the single-connection pool and the
  transaction; the count still adds up.
- A cancelled request context still records/clears the client row via
  `throttleWriteContext`.
- A dropped/unreadable table still fails closed with a generic 500 and a
  `login_throttle_error` log.
- IPv6 peers still split host from port; a missing port still yields the raw
  peer string, then the 64-byte UTF-8-safe truncation.
- Setup remains outside the throttle; locked clients still get the normal setup
  409.
- Logs: no passwords, hashes, cookies, or session material; the attempted
  username is truncated exactly as today. No new username appears in the 429
  path beyond the existing truncated field.

### Test changes

New tests:

- `TestLoginThrottlePolicy` — table test pinning the chosen policy:
  - after five failures, the sixth request is 429 and the stored
    `locked_until`/`failures` do not change (failures during an active lock do
    not extend it);
  - after the lock expires, a correct password is 200 and deletes the client
    row (all zero rows);
  - a failure immediately after expiry escalates (the existing schedule);
  - after five HTTP failures no `scope='account'` row exists, and exactly one
    `scope='client'` row exists.
- `TestLoginThrottleOneClientCannotLockAnother` — two `httptest` servers over
  one store, wrapped so each sets a distinct `RemoteAddr` (test-only middleware,
  e.g. `newThrottleServerAtPeer`). The attacker peer produces six failures and
  gets 429; the operator peer signs in with the correct password and gets 200
  immediately. The attacker's client row remains; the operator's success deletes
  its own row. This is the #533 acceptance path.
- `TestClientThrottleKeyTruncated` — replaces the account-key truncation test:
  a synthetic long `RemoteAddr` yields a 64-byte `client` key.

Changed tests (old policy encoded; new expectation named):

| Test | Change |
|---|---|
| `TestLoginThrottleLockEscalates` | read the `client`/`127.0.0.1` row, not `account`/`admin`; the 30 s·2^(n-5) schedule and 15 min cap assertions stay. |
| `TestLoginThrottleCaseVariantsShareAccount` | delete; replace with `TestLoginThrottleUsernameIsNotAKey`: five failures alternating `admin`/`Admin`/`ADMIN`/`ghost`, then a 429; assert one client row, zero account rows. Case variants are now irrelevant because no username is a key. |
| `TestLoginThrottleRetryAfterRoundsUp` | read the client row for the lock time; rounding assertions unchanged. |
| `TestLoginThrottleConcurrentFailures` | read the client row; threshold and 429 assertions unchanged. |
| `TestClearLoginFailuresSurvivesCancelledContext` | use a client key, not an account key; the cleared-row assertion unchanged. |
| `TestLoginThrottleHoldsWhenClientDisconnects` | record five failures for the client key that the test HTTP request will produce (`clientThrottleKey` of `127.0.0.1`), not `accountThrottleKey("admin")`; 429/`Retry-After` assertions unchanged. |
| `TestLoginThrottleUsernameTruncated` | delete; superseded by `TestClientThrottleKeyTruncated`. |

Unchanged and expected to pass without edits:
`TestLoginThrottleLocksAfterFiveFailures`, `TestLoginThrottlePersistsAcrossRestart`,
`TestLoginThrottleExpiresAndClears` (comment only may be updated),
`TestLoginThrottleUnknownUserSameBody`, `TestLoginThrottlePruneKeepsActiveRows`,
`TestRecordLoginFailureCountsAfterClientDisconnect`,
`TestLoginThrottleLogsEventsWithoutSecrets`, `TestLoginThrottleDoesNotThrottleSetup`,
`TestLoginThrottleReadErrorFailsClosed`, and the store migration test.

### Acceptance criteria (copied from #533)

- A loop of failing logins against `admin` never prevents a correct-password
  login for longer than a fixed, documented, short window, or not at all.
  Under the chosen policy: **not at all** for username-keyed failures; a
  different client is unaffected. (Behind one shared proxy: P3 makes the client
  key the real forwarded caller once the proxy is listed in
  `security.options.trusted_proxies`.)
- Brute force from one client is still throttled (per-client lock retained).
- Unknown usernames keep the same error shape and timing as known ones.
- The login throttle table test covers the chosen policy, including "failures
  during an active lock do not extend it".
- No secrets or usernames beyond the existing truncation appear in logs.

Additional repo criteria: the existing auth tests pass unchanged except the
tests named above; no schema or route change; `go test ./... && go vet ./...`
green.

### TDD order

1. Add the two new tests (policy table, cross-peer) and watch them fail against
   the account bucket (the cross-peer operator login is 429; the policy table
   sees an account row).
2. Remove the account key from `handlers.go` and `login_throttle.go`; simplify
   the signatures.
3. Update the named tests; run `go test ./internal/auth/...`.
4. Run the full backend gate.

---

## P2 — #534: reject path shapes in naming templates at save time

### Goal

`PUT /api/settings` refuses a `vault.naming` template that contains `/` or `\`,
or whose whole trimmed text is `.` or `..`, with a 400 whose message names
`movie_template` or `episode_template` and says the pattern is a file name, not
a path. Valid templates and legacy stored rows keep working.

Q3 is settled here: with separators banned, a `..` **path component** cannot
exist. The substring rule is therefore dropped; the only residual traversal
shape is a template that is exactly `..` (or `.`), which gets the path message
instead of the generic empty-stem error. This deliberately allows legitimate
literal punctuation such as `{Title}...` (ellipsis), `Movie..Extended`, and
`{Title}..{Year}`; it still refuses `../{Title}` and `{Title}/..` through the
separator ban.

### Decision and rationale

The rule belongs in `naming.Validate`, the "one gate a naming pattern must pass"
already called by `settings.validateVaultNaming`. Putting it there means:

- the write path (`settings.Apply` -> `validateVaultNaming` -> `naming.Validate`)
  gets it with the existing `settings.ErrInvalidValue` wrapping, so the HTTP layer
  already maps it to 400 (`backend/internal/api/settings.go`);
- the error is wrapped as
  `settings: invalid value: vault.naming: movie_template: <message>`, naming the
  key and the field;
- `naming.Parse` stays permissive. It is the read/render-side parser used by
  `vaultpath`, the vault listing and the organiser. Changing `Parse` would make a
  legacy stored template fail at read/render time, which the issue forbids.

The rule is on the **template text**, before token substitution. A `{Title}`
whose value contains `/` is still cleaned by `CleanTitle` (backend) /
`cleanVaultTitle` (frontend) and must keep producing a legal stem.

Proposed validation:

```go
// in naming.Validate, after the blank check and before Parse
if strings.ContainsAny(raw, `/\`) {
    return errors.New(`the pattern must be a file name, not a path: "/" and "\" are folder separators`)
}
if trimmed := strings.TrimSpace(raw); trimmed == "." || trimmed == ".." {
    return errors.New(`the pattern must be a file name, not a path: "." and ".." are not file names`)
}
```

The separator rule subsumes absolute paths: POSIX `/…`, UNC `\\server\…`, and
Windows drive paths `C:\…` all contain a separator. A separate
`filepath.IsAbs` check would add nothing on Linux; the test plan still pins the
absolute shapes explicitly. The whole-template dot check is the narrow substitute
for the dropped `..` substring rule.

Frontend mirror (`frontend/src/lib/vault-naming.ts`): the same two checks at the
top of `parsePattern`, before the token scan, with the same "file name, not a
path" sentence. Because `validateMovieTemplate`, `validateEpisodeTemplate`,
`preview*` and the in-card example all go through `parsePattern`, the card
refuses the same shapes as the server and hides the preview. `VAULT_TOKEN_LIST`
and the 11-token set are untouched.

### Files and contracts

- `backend/internal/naming/naming.go`
  - Add the text check in `Validate`; update its doc comment ("file name, not a
    path; separators and a whole-template `.`/`..` are refused").
  - No change to `Parse`, `checkStatic`, `Render`, `CleanTitle`, `TokenList`,
    `VaultPath`, or the sample track.
- `backend/internal/naming/naming_test.go`
  - New `TestValidateRejectsPathTemplates` (table over `/`, `\`, absolute
    POSIX/UNC/drive shapes, and whole-template `.`/`..` for both movie- and
    episode-style patterns).
  - Extend `TestValidateRejectsBlankAndAcceptsDefaults` (or add a sibling) to
    keep the shipped defaults and token-only variants accepted, plus the now-legal
    literal punctuation `{Title}...`, `Movie..Extended`, and `{Title}..{Year}`.
  - New `TestParseStillAcceptsLegacyPathTemplate`: `Parse("{Title}/../../etc/x")`
    succeeds and `Render` produces a cleaned, non-path stem; this pins
    validation-on-write only and protects the read/render paths.
  - Existing `TestCleanTitleStripsForbiddenCharacters` already proves a slash in
    a **token value** is cleaned; keep it.
- `backend/internal/settings/settings_test.go` (tests only; no `settings.go`
  source change is expected)
  - New `TestVaultNamingRejectsPathTemplate`: for each bad shape and for each of
    `movie_template`/`episode_template`, `s.Set` returns an error satisfying
    `errors.Is(err, settings.ErrInvalidValue)`, containing `KeyVaultNaming`, the
    field name, and "file name, not a path"; the stored section is byte-for-byte
    unchanged (same pattern as `TestVaultNamingRejectsLanguageTemplate`). It also
    asserts the narrowed rule: `{Title}..{Year}` and `{Title}...` are accepted,
    while whole-template `..` is refused.
  - New `TestVaultNamingServesLegacyPathTemplate`: write a template containing
    `/` directly with `UPDATE settings` (bypassing `Set`), then assert `Get`,
    `All` and `Export` still succeed and return the stored value; a subsequent
    valid write to a different key does not fail because of the legacy row.
    This is the issue's "GET must not fail" criterion.
  - Existing `TestVaultNamingDefaultsRenderTheDocumentedPaths`,
    `TestVaultNamingRoundTrip`, `TestVaultNamingRetiredSeasonFolder*` stay
    unchanged.
- `frontend/src/lib/vault-naming.ts` — `parsePattern` text guard.
- `frontend/src/test/vault-naming-settings.test.tsx`
  - New `TestPathTemplateRefused`: type `{Title}/../../etc/x` in the movie
    field, assert the field alert contains "file name, not a path" and the movie
    preview shows the fallback; repeat for a backslash and a whole-template `..`
    on the episode field; restore a valid pattern and assert the alert clears.
- `frontend/src/test/vault-naming-lib.test.ts` (new; pure module test)
  - Table: rejects `/`, `\`, absolute POSIX/UNC/drive shapes, and whole-template
    `.`/`..` for both validators.
  - Accepts the two shipped defaults and token-only variants
    (`{Title} ({Year})`, `{Title} - S{Season:00}E{Episode:00}`), plus
    `{Title}...`, `Movie..Extended`, and `{Title}..{Year}`.
  - `renderVaultStem('{Title}', { ...MOVIE_SAMPLE, title: 'A/B' })` returns
    `{ stem: 'A B' }`: a slash in a token **value** is still cleaned.
- Generated artifact: `backend/web/**` after `npm run build`. This is mechanical
  build output, required by CI's "Committed bundle matches build" check, not a
  source edit. No hand edits.

Contracts:

- `PUT /api/settings` with `settings["vault.naming"].movie_template` or
  `.episode_template` containing a forbidden shape: 400,
  `settings.ErrInvalidValue` path, message names the field and says "file name,
  not a path". Nothing is stored.
- `GET /api/settings`, `All`, `Export`: validation is not run on read; legacy
  bad templates are served untouched.
- `naming.TokenList` and `frontend/src/lib/vault-naming.ts` `VAULT_TOKEN_LIST`
  keep the same 11 tokens; no token/modifier/default changes.
- No route, DB, or migration change. `schema.sql` and `internal/store/migrations/**`
  are untouched.

### Edge cases

- `{Title}/../../etc/x`, `../../../{Title}`, `{Title}\x`, `/absolute/{Title}`,
  `\\server\share\{Title}`, `C:\{Title}`: all refused at save time by the
  separator rule; the test table names each.
- The template being only `/`, `.`, or `..`: refused before `Parse` produces an
  empty/odd stem. `{Title}..{Year}`, `{Title}...`, and `Movie..Extended` are
  legal literal punctuation and save; `../{Title}` is still refused by the
  separator rule.
- A template with `{Title}` whose sample value has a slash: accepted; the value
  is cleaned at render as today.
- A legacy stored bad template: `Parse`/`Render` still work (the rendered stem
  is cleaned), `GET`/`All`/`Export` still serve it, and it is not migrated or
  deleted. A later save of a valid section is unaffected. Organise preview keeps
  its current `Parse` behaviour; it is not the save gate.
- Empty/whitespace-only template: still the existing "must not be empty" error,
  checked before the path rule.
- Unknown token / bad modifier / `{Language}` / trailing `.mka` / overlong
  pattern: unchanged errors; the path check runs first only when the text has a
  forbidden shape, so existing messages remain stable for valid grammar.
- Frontend/server parity: both check the raw template text, not rendered values;
  both reject the same shapes (separators anywhere; `.`/`..` as the whole
  template). Token list stays identical.
- Deep-link/persisted settings: the card shows the server's field error via
  `serverFieldError`; the client guard is a pre-save mirror, not a second schema.

### Acceptance criteria (copied from #534, with the Q3 narrowing made explicit)

- Saving a template containing `/` or `\`, or whose whole trimmed text is `..`
  (or `.`), returns 400 with a message naming `movie_template` or
  `episode_template`. This is the narrowed wording agreed in Q3: the original
  "containing `..`" is not applied as a substring rule because separators are
  already banned and legitimate literals such as `{Title}...` must survive.
- Valid templates (the shipped defaults, token-only variants, and literal
  `..` punctuation such as `{Title}..{Year}`) still save.
- Existing stored templates are untouched — this is validation on write, not a
  migration; a legacy bad template must not make GET fail.
- Unit test in `settings_test.go` pins each rejected shape and the accepted
  defaults.

Additional repo criteria: `naming.TokenList` and the TS `VAULT_TOKEN_LIST` do not
diverge; the frontend validators reject the same shapes as the server; the
naming/settings tests pass except where this plan names a change; `backend/web`
is regenerated, not hand-edited.

### TDD order

1. Add `TestValidateRejectsPathTemplates` and the settings write/read tests;
   watch them fail (write currently succeeds).
2. Add the check in `naming.Validate`; run the naming and settings packages.
3. Add the frontend lib/component tests; add the `parsePattern` guard; run vitest,
   lint, and build.
4. Commit the regenerated `backend/web` bundle together with the TS change.

### Phase sizing note

P2 is one coder session: the only backend implementation change is in
`internal/naming`; `internal/settings` gains tests only (its wrapping already
names the field and maps to 400), and the TS mirror must ship in the same change
or the UI would accept a template the server refuses. If a strict one-Go-package
split is required, split at the settings-test boundary (P2a naming implementation
+ tests; P2b settings tests + frontend), with no change to the implementation.

---

## P3 — #533 behind a trusted reverse proxy

Owner decision: trusted-proxy support is in scope now. P1 fixes direct
connections; P3 makes the per-client throttle follow the real caller when
dubarr sits behind a proxy the operator has named. Empty configuration must
behave exactly like today.

P3 is split into three coder sessions because it spans a settings section,
auth's key derivation and its composition root, and the settings card. Each
sub-phase is one package's implementation and tests (P3b also carries the
one-field wiring in `cmd/dubarr`, because that is where the dependency is
injected).

### Setting shape

`security.options` gains one field. No new section, no new key, no migration:

```go
type SecurityOptions struct {
	AllowForceTagOverride bool `json:"allow_force_tag_override"`
	// TrustedProxies are the CIDRs whose TCP peer may set X-Forwarded-For.
	// Empty (the default) means no proxy is trusted and the header is ignored.
	TrustedProxies []string `json:"trusted_proxies"`
}
```

- Shipped default is `[]string{}` so the seeded/served JSON is
  `"trusted_proxies":[]` rather than `null`. A legacy row without the field is
  normalised to `[]` on read (`serveable`) and on write (`normalize`).
- Bare IPv4 and IPv6 addresses are accepted and normalised to `/32` and `/128`
  respectively. IPv4 and IPv6 CIDRs are accepted. Every entry is stored in
  canonical network form (`net.IPNet.String()`) and exact duplicates are
  removed while order is preserved.
- Malformed entries (`"foo"`, `192.0.2.0/33`, `2001:db8::/129`, empty strings,
  host:port) are refused with
  `settings: invalid value: security.options: trusted_proxies: "<value>" is not an IP address or CIDR`.
  The message names the field and the offending value; nothing is stored.
- `null`/absent on write is treated as the empty list and normalised to `[]`.
- `0.0.0.0/0` and `::/0` are syntactically valid CIDRs. The implementation
  accepts them, but the ADR/deployment hand-off below says never to use them:
  they make every client a trusted proxy and therefore make the header
  spoofable. Rejecting them is not part of this phase.
- Export/import needs no code: `Store.Export` iterates known keys and
  `serveable` re-marshals this section; import is a normal `Apply`, which runs
  the same `normalize`/validation. P3a pins that with a round-trip test.

### Key derivation rule

Only two inputs decide the bucket: the TCP peer and, when that peer is trusted,
`X-Forwarded-For`.

```go
// pure helper in auth; P3 changes the P1 single-argument form to take trusted nets
func clientKeyHost(remoteAddr string, xff []string, trusted []*net.IPNet) string {
	peer := peerHost(remoteAddr)              // SplitHostPort, else raw; bracket-safe
	if !ipInAny(peer, trusted) {
		return peer                         // untrusted peer: ignore XFF entirely
	}
	hops := splitXFF(xff)                   // join multiple headers with ",", split on ","
	for i := len(hops) - 1; i >= 0; i-- {   // rightmost untrusted hop wins
		ip, ok := parseHop(hops[i])         // bare IP; accept an optional port/brackets
		if !ok {
			return peer                     // malformed chain: today's behaviour
		}
		if ipInAny(ip, trusted) {
			continue                        // a trusted proxy: keep walking left
		}
		return ip.String()
	}
	return peer                             // absent, empty, or every hop trusted
}
```

- The returned host still passes `truncateUTF8(host, loginThrottleKeyMax)` and
  the row's `scope` stays `client` (P1 removed `account`).
- The header is read only with `r.Header.Values("X-Forwarded-For")` joined on
  `,`. `X-Real-IP`, `Forwarded`, and `CF-Connecting-IP` are never read.
- An untrusted peer with a spoofed header gets the peer bucket, so it cannot
  dodge the lock. A trusted peer with an absent, empty, malformed, or
  all-trusted chain also falls back to the peer bucket.
- IPv6: peers and hops are compared as parsed `net.IP` against the same
  `*net.IPNet` list; brackets and optional ports are stripped. IPv4-mapped
  addresses follow Go's `net.IP`/`IPNet.Contains` semantics.
- This is the rightmost-untrusted-hop rule, not "first XFF value": a client can
  prepend junk, so only the rightmost hop that is not itself a trusted proxy is
  the caller. The deployment note must still require the proxy to append or
  overwrite `X-Forwarded-For` and strip inbound client-supplied values; a proxy
  that forwards arbitrary client input defeats any rule.

### Settings read path and cache expectation

`handleLogin` needs the trusted list before it can compute the throttle key.
The concrete path:

- `auth.Dependencies` gains an optional
  `Settings SettingsReader` where
  `SettingsReader` is the small auth-local interface
  `Get(ctx, key) (json.RawMessage, bool, error)`. `cmd/dubarr` passes the
  existing `settingsStore`; auth does not open the settings table itself and
  does not add a cache. Auth imports the `settings` package for
  `KeySecurityOptions`, `SecurityOptions`, and the parser; `settings` does not
  import auth, so there is no cycle. The interface keeps auth tests able to pass
  a fake reader.
- On each login attempt (including a request that will receive 429, because the
  key is needed to check the lock), auth reads
  `settings.KeySecurityOptions` once, unmarshals `settings.SecurityOptions`, and
  uses a lenient `settings.TrustedProxyNets` parser that skips malformed entries
  (a legacy or hand-edited row must not break sign-in). A read or decode error
  is logged as `trusted_proxy_config_error` and treated as the empty list, so
  the key falls back to the TCP peer.
- **Cost: exactly one extra indexed `SELECT` from the `settings` table per
  login attempt, plus parsing a handful of CIDRs. No cache is added in P3.**
  Login already does a throttle `SELECT`, a user `SELECT`, and Argon2; this read
  is negligible by comparison. If profiling later says otherwise, the existing
  `settings.Store.OnWrite` hook is the refresh mechanism, but composing it with
  the supervisor's current single hook is a separate change.

### Files and contracts

P3a — `backend/internal/settings` (one session):

- `backend/internal/settings/settings.go`
  - Add `TrustedProxies []string` to `SecurityOptions`.
  - `Defaults`: `TrustedProxies: []string{}`.
  - `serveable` for `KeySecurityOptions`: absent/nil -> `[]`, re-marshal.
  - `normalize` for `KeySecurityOptions`: `validateSecurityOptions(&p)`.
  - Add strict `ParseTrustedProxies([]string) ([]*net.IPNet, error)` used by
    validation (normalises bare IPs, canonicalises CIDRs, dedupes) and lenient
    `TrustedProxyNets([]string) []*net.IPNet` used by auth on read (skips
    invalid entries).
  - Update the package-layout comment `security.options tag override` to mention
    trusted proxies.
- `backend/internal/settings/settings_test.go`
  - `TestSecurityOptionsTrustedProxiesDefaultsAndNormalisation`
  - `TestSecurityOptionsTrustedProxiesValidationTable`
  - `TestSecurityOptionsTrustedProxiesRoundTripAndExport`
  - `TestSecurityOptionsLegacyRowServesEmptyTrustedProxies`
- `backend/internal/api/settings_test.go`: optional but desirable smoke test
  that `PUT /api/settings` with a malformed entry is 400 and names
  `trusted_proxies`; the existing `settings.ErrInvalidValue` mapping already
  supplies the status. Keep this in P3a if added.

P3b — `backend/internal/auth` plus composition root (one session):

- `backend/internal/auth/service.go`: `Dependencies.Settings SettingsReader`,
  `Service.settings`, `New` stores it.
- `backend/internal/auth/login_throttle.go`: `peerHost`, `splitXFF`,
  `parseHop`, `ipInAny`, `clientKeyHost`; `clientThrottleKey` takes the trusted
  nets; `trustedProxies(ctx)` read path; update comments.
- `backend/internal/auth/handlers.go::handleLogin`: read the trusted list, derive
  the client key, then the unchanged throttle/verify flow.
- `backend/internal/auth/login_throttle_test.go` (or a new
  `client_key_test.go`): unit table and login-level tests named below.
- `backend/cmd/dubarr/main.go`: pass `Settings: settingsStore` in
  `auth.Dependencies` (one field, the only composition-root change).
- No route change, no migration, no `schema.sql` change.

P3c — frontend (one session):

- `frontend/src/lib/api.ts`: `SecurityOptions` gains optional
  `trusted_proxies?: string[]` (optional so existing fixtures need no churn).
- `frontend/src/lib/defaults.ts`: `trusted_proxies: []`.
- `frontend/src/lib/settings-help.ts`: help text.
- `frontend/src/lib/settings-sections.ts`: card description mentions the proxy
  trust list.
- `frontend/src/lib/settings-diff.ts`: label `trusted_proxies: 'Trusted proxies'`.
- `frontend/src/pages/Settings.tsx`: the `security.options` card is the
  `case 'security.options'` block (~line 1142), currently only the
  `allow_force_tag_override` `Toggle`. In that same card, after the toggle, add
  the list idiom already used for donor/target/reference languages (~line 807)
  and required tags (~line 1032): `StringListEditor` from
  `frontend/src/components/ui.tsx`.
  - `label="Trusted proxies"`, `inputLabel="Add trusted proxy"`,
    `values={draft.trusted_proxies ?? []}`,
    `onChange={(trusted_proxies) => update({ trusted_proxies })}`,
    `placeholder="192.0.2.0/24 or 2001:db8::1"`,
    `emptyText="No trusted proxies — X-Forwarded-For is ignored."`,
    `help={settingsHelp('security.options', 'trusted_proxies')}`.
- `frontend/src/test/settings.test.tsx`: extend the existing security card
  describe block (named tests below). The one exact body assertion at
  `settings.test.tsx:790` changes from `{allow_force_tag_override:true}` to
  `{allow_force_tag_override:true, trusted_proxies:[]}`.
- Generated `backend/web/**` from `npm run build`, committed mechanically; no
  hand edits.
- No frontend CIDR parser is added: the server is the write gate, and its
  `security.options: trusted_proxies: …` message renders in the card through the
  existing `Section` error path, as list-validation errors already do.

HTTP/JSON contracts: `PUT /api/settings` stores the normalized array or returns
400 naming `security.options` and the offending `trusted_proxies` value;
`GET /api/settings`, `All`, and `Export` serve `trusted_proxies` as an array
(`[]` when unset). `POST /api/auth/login` keeps 401/429/500 shapes; only the
client-key derivation changes.

### Edge cases

- Empty trusted list: byte-for-byte today's key derivation; the header is never
  read. Existing P1 tests pass unchanged.
- Untrusted peer + spoofed `X-Forwarded-For`: header ignored; all attempts count
  against the peer, so the sixth is 429. This is the anti-dodge test.
- Trusted peer + `X-Forwarded-For: client, proxy1`: rightmost untrusted is
  `proxy1` if not trusted, otherwise `client`.
- Trusted peer + all hops trusted: fall back to the peer (all requests through
  the proxy chain share the peer bucket, not an empty key).
- Trusted peer + absent/empty/whitespace/comma-only/malformed header: fall back
  to the peer.
- Multiple `X-Forwarded-For` header lines: joined on `,` before the walk.
- IPv6 trusted peer, IPv6 hop, bracketed hop with port, and IPv4-mapped address.
- `RemoteAddr` without a port, or a zone suffix: `SplitHostPort` failure keeps
  the raw host; malformed peers are untrusted and still produce a legal key.
- A legacy `security.options` row without the field serves `[]`; a hand-edited
  malformed entry is skipped on read (never trusted), while a PUT of the same
  value is 400.
- Settings read/decode failure: log and fall back to the peer bucket; never
  trust a header because the configuration could not be read.
- No migration: `security.options` is an existing row; `security.options`
  export/import picks the field up through the generic path.

### Tests (named)

P3a:
- `TestSecurityOptionsTrustedProxiesDefaultsAndNormalisation`: seed default is
  `[]`; bare IPv4 -> `/32`, bare IPv6 -> `/128`, IPv6 CIDR kept, canonical
  network form, dedupe, order preserved.
- `TestSecurityOptionsTrustedProxiesValidationTable`: table of malformed values
  (`foo`, bad prefixes, empty, host:port) -> `ErrInvalidValue`, names
  `security.options`, `trusted_proxies`, and the value; stored row unchanged;
  empty list accepted.
- `TestSecurityOptionsTrustedProxiesRoundTripAndExport`: Set -> Get -> Export
  includes the normalized array; import-shaped Apply accepts it.
- `TestSecurityOptionsLegacyRowServesEmptyTrustedProxies`: direct row without
  the field -> Get serves `trusted_proxies: []`.

P3b:
- `TestClientKeyHost` — table:
  untrusted peer ignores XFF; trusted peer uses XFF; chained XFF picks the
  rightmost untrusted hop; all-trusted XFF falls back to peer; malformed XFF
  falls back; IPv6 peer/hop; empty trusted list = peer; multiple header lines;
  bracket/port hop.
- `TestLoginThrottleTrustedProxyDistinguishesClients`: two distinct XFF values
  behind one trusted peer -> distinct client buckets; attacker's six failures
  lock only its bucket, operator's correct login is 200.
- `TestLoginThrottleUntrustedPeerIgnoresForwardedFor`: untrusted peer with six
  different spoofed XFF values -> sixth is 429, one row keyed by the peer, no
  rows keyed by the spoofed values.
- `TestLoginThrottleTrustedProxyFallsBackWhenForwardedForMissing`: trusted peer,
  no header -> peer bucket, sixth 429.
- `TestLoginThrottleTrustedProxySettingsErrorFallsBackToPeer`: fake
  `SettingsReader` returns an error -> peer key, login still functions.

P3c:
- `TestSecurityOptionsRendersTrustedProxies`: the security card shows the
  "Trusted proxies" editor, the empty text, and the add control; help mentions
  `X-Forwarded-For` and that an empty list ignores it.
- `TestSecurityOptionsSavesTrustedProxies`: add `10.0.0.0/8` and
  `2001:db8::/32`, save, assert the PUT body carries both and the untouched
  `allow_force_tag_override`; the existing exact-body expectation is updated as
  above.
- `TestSecurityOptionsTrustedProxyServerError`: a mocked 400 naming
  `trusted_proxies` renders in the card (same pattern as the languages card).

### Acceptance criteria

- Behind a trusted proxy, failures from one caller cannot lock a different
  caller out: distinct `X-Forwarded-For` values produce distinct client
  buckets, and the operator's correct password is 200 while the attacker is 429.
- An untrusted peer cannot dodge its bucket by spoofing `X-Forwarded-For`.
- With `trusted_proxies` empty (the default), behaviour is exactly P1's TCP-peer
  behaviour and no header is read.
- Malformed entries are refused at save time with a 400 naming
  `trusted_proxies` and the offending value; nothing is stored.
- IPv4, IPv6, bare IPs, and IPv6 CIDRs work; stored values are canonical.
- No new migration; `security.options` export/import includes the field; the
  per-login read cost and the no-cache choice are documented in the PR.

### TDD order

1. P3a: add the settings tests (default `[]`, normalization, malformed table,
   legacy read, export); watch them fail; implement the field, defaults,
   `serveable`, validation/parsers; run `go test ./internal/settings`.
2. P3b: add `TestClientKeyHost` and the login-level tests with a fake
   `SettingsReader`; watch the untrusted-dodge and trusted-distinction tests
   fail; implement the helpers, the settings read, and the `main.go` field; run
   `go test ./internal/auth`.
3. P3c: add the card tests; implement the type/default/help/section/diff/editor;
   run vitest, lint, build; commit the regenerated `backend/web`.

### Sizing note

P3 does not fit one coder session under the one-package rule: P3a changes
`internal/settings`, P3b changes `internal/auth` plus the `cmd/dubarr` wiring,
and P3c is a separate frontend/toolchain session. P3a must land before P3b (auth
uses the exported parser); P3c can land after P3a because it only needs the JSON
field, but ship all three in one PR so the UI and server never disagree.

### ADR and deployment hand-off (orchestrator writes, not the coder)

The ADR must record:

- **Trust anchor:** `security.options.trusted_proxies` is the only source of
  trust. It is a list of CIDRs; only a TCP peer inside one of them may set the
  client key from `X-Forwarded-For`. Empty list = no trust = header ignored.
- **Rightmost-untrusted rule:** join multiple `X-Forwarded-For` headers on `,`,
  walk right to left, skip hops that are themselves trusted, take the first
  untrusted address; absent/empty/malformed/all-trusted falls back to the TCP
  peer. Never read `X-Real-IP`, `Forwarded`, or `CF-Connecting-IP`.
- **Spoofing boundary:** a client that can open a connection from a trusted
  prefix can forge the header. The list must contain only the proxy's own
  source network, never client networks, and never `0.0.0.0/0`/`::/0`. The
  proxy must append the immediate peer (or overwrite the header) and strip any
  inbound client-supplied `X-Forwarded-For`; a proxy that forwards client input
  unchanged defeats the rule.
- **Scope:** the throttle row stays `client`; there is no account bucket
  (P1). The per-client lock and its 30 s→15 min schedule are unchanged.
- **Failure modes:** malformed settings entries are refused on write; a legacy
  or hand-edited row is ignored on read and falls back to the peer; an unreadable
  settings row is logged and also falls back to the peer. Never trust a header
  because configuration could not be read.
- **No migration:** `security.options` gains a JSON field; `Export`/import and
  the wrong-shape 400 path are unchanged.

The deployment note (README Docker/proxy section, or a short dedicated section
the orchestrator chooses) must say:

- Set `security.options.trusted_proxies` to the proxy's source CIDR(s), e.g.
  the proxy container's address as `/32`, or `127.0.0.1/32` for a same-host
  proxy. Prefer the narrowest entry: trusting a whole Docker bridge CIDR also
  trusts every other container on that bridge. Empty is the safe default:
  direct connections keep working, forwarded headers are ignored.
- Configure the proxy to append the client address to `X-Forwarded-For` (or
  overwrite it) and to strip an inbound header from untrusted clients.
- Do not list client networks; do not use `0.0.0.0/0` or `::/0`.
- The change takes effect on the next login (read per request); no restart.
  IPv6 proxies and clients are supported.

---

## Test plan (exact commands)

P1:

```bash
cd backend && go test ./internal/auth -run 'TestLoginThrottle|TestRecordLoginFailure|TestClearLoginFailures' -v
cd backend && go test ./internal/auth/...
cd backend && go test ./...
cd backend && go vet ./...
```

P2 backend:

```bash
cd backend && go test ./internal/naming -run 'TestValidate|TestParseStillAccepts|TestRender|TestTokenList' -v
cd backend && go test ./internal/settings -run 'TestVaultNaming' -v
cd backend && go test ./...
cd backend && go vet ./...
```

P2 frontend and bundle:

```bash
cd frontend && npm test -- src/test/vault-naming
cd frontend && npm run lint
cd frontend && npm run build
cd /root/dubarr && git status --porcelain -- backend/web
```

P3 backend:

```bash
cd backend && go test ./internal/settings -run 'TestSecurityOptionsTrustedProxies|TestSecurityOptionsLegacyRow' -v
cd backend && go test ./internal/auth -run 'TestClientKeyHost|TestLoginThrottleTrustedProxy|TestLoginThrottleUntrustedPeer' -v
cd backend && go test ./...
cd backend && go vet ./...
```

P3 frontend and bundle:

```bash
cd frontend && npm test -- src/test/settings
cd frontend && npm run lint
cd frontend && npm run build
cd /root/dubarr && git status --porcelain -- backend/web
```

The last command must show only the expected regenerated asset changes; commit
them. CI also runs `npm ci`, `npm run lint`, `npm test`, the bundle match, and
`go test ./... -timeout 30m`; the local commands above mirror the relevant parts.

---

## Out of scope

- Any residual from the re-test other than the two issues and P3's trust anchor:
  cookie `Secure` flag, `Permissions-Policy: bluetooth`, duplicate token names,
  `location_state` / `missing` inconsistency.
- A migration or cleanup of legacy throttle rows; the `account` scope stays in
  the frozen CHECK but is no longer written.
- A migration, rewrite, or warning UI for legacy bad naming templates. Write-time
  validation only, per the issue.
- Rejecting `0.0.0.0/0` / `::/0` in validation. They are valid CIDRs; the ADR and
  deployment note forbid them because they make the header spoofable.
- Reading `X-Real-IP`, `Forwarded`, or `CF-Connecting-IP`; only
  `X-Forwarded-For` is supported.
- Release, tags, version bumps.
- Refactors beyond what each fix needs; no new route or settings section. The
  trusted-proxy ADR and deployment note are orchestrator hand-off, not coder
  writes.
- Frontend bundle hand-editing (build output only).

---

## Questions and resolutions

No open questions remain. The three from the first draft are settled as follows.

1. **Q1 — `trusted_proxies` (was blocking the full #533 guarantee behind TLS).**
   **Resolved by P3.** The owner chose to add it now, not defer it. P3 adds
   `security.options.trusted_proxies`, the rightmost-untrusted-hop rule, the
   auth settings read, and the settings-card editor. Empty remains today's
   TCP-peer behaviour. P1 is therefore the direct-connection fix; P3 completes
   #533 behind a proxy.
2. **Q2 — proxy deployment expectation.** **Resolved:** dubarr implements the
   trust anchor rather than requiring proxy-level rate limiting. The proxy must
   still append/overwrite `X-Forwarded-For` and strip client-supplied values;
   that is a deployment note, not a code substitute.
3. **Q3 — `..` in literal text.** **Resolved: drop the substring rule.** With
   separators banned, only a whole-template `..` (or `.`) can be a path
   component, so `naming.Validate` refuses exactly those and leaves `..`
   punctuation inside a longer name alone. This allows `{Title}...`,
   `Movie..Extended`, and `{Title}..{Year}`; `../{Title}` and `{Title}/..`
   remain refused by the separator rule. The #534 acceptance wording above is
   narrowed to match.

## Verification note (found during planning)

At `main` @ `6d8a6e4`, `naming.Render` cleans the rendered stem with
`CleanTitle`, which replaces `/` and `\` with spaces, and vault folders come from
`vaultpath.Folder` (arr paths), not from the template. So the issue's reported
late `archive folder … outside <vault>` error is not reproducible from the
template text at this revision; the save-time acceptance gap is. The plan treats
the issue's acceptance criteria as authoritative and does not write a test
asserting the late archive failure. If implementation finds a path that still
passes the raw template as a folder, stop and report before widening the change.
