# HTTP hardening: headers, cache, state-changing GETs, health probe, login throttle

Issues: #491 (security headers), #490 (cacheable authenticated JSON), #489 (cross-site
state-changing GETs), #488 (`/api/health` subprocess amplification), #499 (login
throttling). Status: **planned, not implemented**.

> **Path note.** The assigned worktree `/root/dubarr/.wt/http-hardening` was deleted
> while this plan was being written. The plan therefore lives at
> `/root/dubarr/docs/plans/http-hardening.md`; every fact below was read from
> `/root/dubarr` at `main@157236a`, the same commit the branch was cut from. The
> orchestrator should copy this file into the worktree when recreating it.

## Context (verified, not assumed)

- The server is one bare `http.ServeMux` (`backend/cmd/dubarr/main.go:340`), passed
  directly to `http.Server{Handler: mux}` (`:553-558`) and exposed by
  `server.Handler()` (`:1791`). There is **no** global middleware; auth is per-route
  via `RequireAuth`/`RequireAdmin` (`backend/internal/auth/middleware.go:23,40`) and
  per-package `admin(...)` closures. The SPA is mounted last as `mux.Handle("/", spa)`
  (`main.go:426`).
- The SPA is same-origin and root-relative: `request()` uses `fetch(path)` with
  `credentials: 'include'` (`frontend/src/lib/api.ts:2134`), `BrowserRouter` has no
  basename (`frontend/src/main.tsx:22`), and all four `fetch` sites are relative.
- The committed bundle (`backend/web/index.html`) contains exactly one inline
  `<script>` (the theme bootstrap, lines 12–33) and one same-origin module script
  plus one same-origin stylesheet. There is no `eval`, `new Function`, worker,
  `WebSocket`, `EventSource`, external font/CDN, or app `dangerouslySetInnerHTML`.
  React `style={{…}}` props are applied through CSSOM, which CSP `style-src` does not
  block; there are no inline `<style>` blocks or `style=` attributes in the HTML.
- `/api/health` probes three tools with up to two subprocesses each per request and
  has **no cache** (`backend/internal/health/health.go:146-195`). It is public by
  design (`health.go:1-8,119-121`); its JSON shape is consumed by
  `frontend/src/lib/api.ts:55-63,2229` and `useHealth` (`hooks.ts:236-241`).
- Auth has **no logger at all**; `auth.Dependencies` (`auth/service.go:24-36`) has no
  logging seam. The central `logs.Logger` ring/file is the audit stream
  (`backend/internal/logs/logs.go:127,145`), wired in `main.go:250-259`.
- The session cookie is `SameSite=Lax` (`auth/service.go:248-258`), and the comment
  at `:247` assumes "absence of state-changing GETs" — which is false for the two
  endpoints in #489.
- `/api/auth/tokens` (auth `writeJSON`, `handlers.go:45-49`), `/api/logs` (logs
  `writeJSON`, `api.go:132-136`) and `/api/sync/jobs` + `/api/history/*` (syncjob
  `writeJSON`, `http.go:8-12`) set no `Cache-Control`. Siblings in `api`, `library`,
  `queue`, `vaultapi` already set `no-store`.

## Goal

One hardening slice that a single instance can ship without changing the SPA's
behaviour: security headers from one middleware, `no-store` on authenticated JSON,
an explicit same-origin gate on the two state-changing GETs plus `SameSite=Strict`,
a cached/single-flighted health tool probe, and per-client + per-account login
throttling with durable state and log records.

## Non-goals

See "Out of scope" at the end. In particular: no CSRF-token framework, no trusted
proxy/XFF support, no frontend bundle edits, no CORS, no HSTS, no new dependency.

## Decisions (and the compatibility consequence)

### D1 — #491: hash the one inline script, do not use `script-src 'unsafe-inline'`

The theme bootstrap is the only inline script. The CSP carries
`script-src 'self' 'sha256-Y0nlXlZdBlTHs38Gvfe43i578AxwXWTLpsN9jtIkawo='`
(SHA-256 of the exact script text in the committed `backend/web/index.html`; verified
by two independent extractors). A test recomputes it from `web.FS`, so a future
`frontend/index.html` change fails CI instead of silently breaking dark/light boot.
`style-src 'self'` stays strict because the bundle's styles are CSSOM writes; if the
Playwright smoke in Phase 1 shows a style violation, the **only** permitted
relaxation is `style-src 'self' 'unsafe-inline'` with a comment naming the exact
element. `'unsafe-inline'` must never be added to `script-src`.

Rejected: `'unsafe-inline'` (defeats the point), nonce rewriting of the embedded
`index.html` (needs a per-request template), externalising the theme script (touches
the frontend build for no additional safety over a tested hash).

### D2 — #489: same-origin gate, not POST

`GET /api/queue/{id}/tracks/{stream}/audio` is an `<audio>`/`<video>` `src`
(`DonorPreview.tsx:220`, `SyncBench.tsx`); it cannot become POST. Converting only
`GET /api/sync/jobs/{id}/preview` to POST would split the pair and force a SPA change
for no benefit. So both routes get an explicit check: reject when
`Sec-Fetch-Site` is present and neither `same-origin` nor `none`, or when an
`Origin` header is present and its host differs from `r.Host`.
- Browser requests with cookies: blocked when cross-site; allowed same-origin.
- Bearer requests (`Authorization` present): exempt, because a browser cannot attach
  that header cross-origin and CSRF does not apply to a non-cookie credential.
- Requests without either header (curl, older browsers): allowed, because
  `SameSite=Strict` is the primary defence and blocks the Lax top-level-GET vector.
  Compatibility consequence: no CLI/API client breaks; only the named endpoints can
  now answer `403 {"error":"cross-origin request blocked"}` to a cross-site caller.
`Referrer-Policy: no-referrer` removes `Referer` as a fallback signal, which is why
the check uses `Sec-Fetch-Site`/`Origin` only.

### D3 — #489: `SameSite=Strict` on `dubarr_session`

Verified same-origin SPA. Consequence: a top-level navigation from another site
arrives without the cookie, but the document is static and the SPA authenticates
with same-origin API fetches after load, so the session is still recognised (no
visible logout). This also removes the Lax top-level GET vector outright. Set
Strict on both `setSessionCookie` and `clearSessionCookie`; update the misleading
comment and the test at `auth_test.go:295`.

### D4 — #488: 45 s TTL, in-process mutex single-flight

`Service` gains `toolsTTL`, `cachedTools`, `cachedAt`, and one `sync.Mutex`. A stale
or absent cache is refreshed while holding the mutex (that is the single-flight);
`context.WithoutCancel` plus the existing per-tool timeout keeps one client
disconnect from poisoning the cache. The DB ping stays per-request so an outage is
reported immediately. Trade-off: a tool installed/removed at runtime is
misreported for up to 45 s; the first request after expiry still pays the probe
cost, and one wedged binary can hold the mutex for up to 15 s (3 × 5 s).

### D5 — #499: durable SQLite throttle, not a process-local map

A single-instance appliance can use memory, but "persist lockout state" is the
explicit requirement, and a DB row survives a restart/crash and is inspected by
tests. Cost: one forward migration and up to two UPSERTs per failed attempt (SQLite
WAL; negligible next to Argon2id). Trade-offs stated: the table stores attempted
usernames (including attack strings) and is pruned after 24 h; no multi-instance
sharing; per-client key is `RemoteAddr`, so clients behind one reverse proxy share
a bucket (trusting `X-Forwarded-For` without a trusted-proxy setting would be
spoofable — out of scope). Per-account lockout also lets an attacker deny the named
account for at most 15 min; the 15 min cap and per-client bucket bound it.

## Contracts

### Headers (all responses: SPA, static assets, `/api/*`) — one middleware

```
Content-Security-Policy: default-src 'self'; script-src 'self' 'sha256-Y0nlXlZdBlTHs38Gvfe43i578AxwXWTLpsN9jtIkawo='; style-src 'self'; img-src 'self' data: blob:; media-src 'self' blob:; connect-src 'self'; frame-ancestors 'self'; frame-src 'none'; object-src 'none'; base-uri 'none'; form-action 'self'
X-Content-Type-Options: nosniff
X-Frame-Options: DENY
Referrer-Policy: no-referrer
Permissions-Policy: camera=(), microphone=(), geolocation=(), payment=(), usb=(), serial=(), hid=(), bluetooth=()
```

No `upgrade-insecure-requests` (plain-HTTP LAN installs), no HSTS. `X-Frame-Options:
DENY` is deliberately stricter than `frame-ancestors 'self'`, as the issue asks.

### Routes / status changes

| Route | Before | After |
| --- | --- | --- |
| all `/` and `/api/*` | no security headers | headers above (one wrapper) |
| `GET /api/sync/jobs/{id}/preview` | any caller with a session | + `403` for cross-site, before auth/side effects |
| `GET /api/queue/{id}/tracks/{stream}/audio` (and HEAD) | any caller with a session | + `403` for cross-site |
| `POST /api/auth/login` | 401 always on bad creds | unchanged 401 under threshold; `429` + `Retry-After: <seconds>` while locked |
| `GET /api/auth/tokens` | no `Cache-Control` | `Cache-Control: no-store` |
| `GET /api/logs`, `/api/logs/level` | no `Cache-Control` | `Cache-Control: no-store` |
| `GET /api/sync/jobs…`, `/api/history/*` | no `Cache-Control` | `Cache-Control: no-store` |
| `GET /api/health` | shape stable | shape unchanged; probe cached 45 s |

429 body is `{"error":"too many sign-in attempts"}`; it never varies with account
existence. 401 body stays `{"error":"invalid credentials"}`. 403 body is
`{"error":"cross-origin request blocked"}`.

### Cookie

`dubarr_session; Path=/; HttpOnly; SameSite=Strict; Expires=…; Secure` when
`r.TLS != nil` (unchanged Secure behaviour).

### Database

New forward migration `backend/internal/store/migrations/0023_login_throttle.sql`:

```sql
CREATE TABLE IF NOT EXISTS login_throttle (
    scope TEXT NOT NULL CHECK (scope IN ('client', 'account')),
    key TEXT NOT NULL,
    failures INTEGER NOT NULL DEFAULT 0,
    locked_until DATETIME,
    last_failure_at DATETIME NOT NULL,
    PRIMARY KEY (scope, key)
);
CREATE INDEX IF NOT EXISTS login_throttle_last_failure
    ON login_throttle (last_failure_at);
```

`schema.sql` stays byte-identical to `0001_initial.sql`; the migration is additive
and forward-only. Auth reads/writes it through its existing raw `*sql.DB`
(`auth` already owns SQL; `store.Store` is not passed to auth).

### Go API surface

- `backend/internal/httpsec` (new): `func SecurityHeaders(http.Handler) http.Handler`,
  `func SameOriginOnly(http.Handler) http.Handler`.
- `auth.Dependencies` gains `Logger *slog.Logger` (optional; nil disables audit
  lines). `main.go` passes `logger.Logger()`.
- Health gains only unexported fields + `const defaultToolsTTL = 45 * time.Second`.
- No exported type changes elsewhere.

## Phases (each is one coder session; TDD order in every phase)

### Phase 1 — #491 security headers middleware

Files:
- `backend/internal/httpsec/httpsec.go` (new): header constants + `SecurityHeaders`.
- `backend/internal/httpsec/httpsec_test.go` (new): every header on a 200 handler;
  CSP hash test that reads `web.FS` (`backend/web/index.html`), extracts each
  `<script>` without `src`, SHA-256s its exact text, and asserts the header contains
  it; a test that the hash constant is non-empty and `script-src` has no
  `'unsafe-inline'`.
- `backend/cmd/dubarr/main.go`: import `httpsec`; set
  `Handler: httpsec.SecurityHeaders(mux)` in the `http.Server` literal (`:555`) and
  change `Handler()` (`:1791`) to return `s.http.Handler`, so tests exercise the
  wrapper. Do not wrap inside `newSPAHandler` and do not edit feature packages.
- `backend/cmd/dubarr/server_test.go`: extend the existing SPA/index test (or add
  `TestSecurityHeadersOnSPAAndAPI`) asserting the five headers on `/` and
  `/api/health`.

Acceptance: headers present on SPA and API; the inline theme script still runs
(theme preference survives reload and `data-theme` flips); no CSP console violation
in a Playwright pass over the bench/menus; `go test ./internal/httpsec ./cmd/dubarr`.

### Phase 2 — #490 `Cache-Control: no-store` in the shared writers

Files:
- `backend/internal/auth/handlers.go`: set `no-store` in `writeJSON` (`:45-49`).
- `backend/internal/logs/api.go`: set it in `writeJSON` (`:132-136`).
- `backend/internal/syncjob/http.go`: set it in `writeJSON` (`:8-12`).
- One writer-level test per package (new or existing test file) asserting the header
  is present on both a success and an error response.

Acceptance: `GET /api/auth/tokens`, `GET /api/logs`, `GET /api/sync/jobs`,
`GET /api/history/{extractions,muxes}` all return `no-store`; 204 routes are
untouched. Do not add a global cache middleware; the three writers cover exactly the
routes named in the issue plus their package siblings, matching `api`/`library`/
`queue`/`vaultapi`.

### Phase 3 — #489 same-origin gate + `SameSite=Strict`

Files:
- `backend/internal/httpsec/httpsec.go` + `httpsec_test.go`: `SameOriginOnly`, table
  tests (`same-origin`, `none`, absent, `same-site`, `cross-site`, bad/foreign
  `Origin`, Bearer exemption, matching `Origin`) and a 403 body/header test.
- `backend/internal/syncjob/syncjob.go:224`: wrap with
  `httpsec.SameOriginOnly(admin(svc.handlePreview))`.
- `backend/internal/queue/queue.go:159`: wrap with
  `httpsec.SameOriginOnly(admin(svc.handleDonorPreview))`.
- Route tests: a cross-site preview request returns 403 and does not reach the
  previewer; a same-origin one reaches it; same for the audio route including HEAD.
- `backend/internal/auth/service.go:245-271`: `SameSiteStrictMode` in both cookie
  helpers and rewrite the stale comment.
- `backend/internal/auth/auth_test.go:295`: expect Strict.

Acceptance: a simulated cross-site browser request is 403 on both GETs; same-origin,
absent-header, and Bearer requests behave as before; `go test ./internal/httpsec
./internal/syncjob ./internal/queue ./internal/auth`. Manual: a curl with
`-H 'Sec-Fetch-Site: cross-site'` (with a session cookie) gets 403; without the
header it succeeds.

### Phase 4 — #488 health probe cache + single-flight

Files:
- `backend/internal/health/health.go`: add `defaultToolsTTL`, cache fields, mutex;
  `probeTools` checks freshness under the lock, probes with
  `context.WithoutCancel(ctx)` under the lock on miss, stores a fresh map, and
  returns a copy. Keep `dbReachable` per request and the response shape identical.
- `backend/internal/health/health_test.go`: extend `fakeProber` with a call counter;
  add cache-hit, concurrent-single-flight, and TTL-expiry tests; keep
  `TestHealthDoesNotHangOnHungTool` green (per-tool timeout still applies).

Acceptance: 10 concurrent requests against an empty cache invoke the probe once per
tool; a request inside the TTL invokes zero; after the TTL it invokes again; the
hung-tool test still returns within budget; `/api/health` stays unauthenticated and
returns the same JSON keys.

### Phase 5 — #499 login throttling + audit log

Files:
- `backend/internal/store/migrations/0023_login_throttle.sql` (new).
- `backend/internal/auth/service.go`: `Logger *slog.Logger` dependency + field;
  throttle constants; no other behaviour change.
- `backend/internal/auth/login_throttle.go` (new): keys, check, record, clear, prune.
- `backend/internal/auth/handlers.go`: reject before user lookup when locked; record
  on both failure paths; clear on success; log events.
- `backend/cmd/dubarr/main.go:342-347`: pass `Logger: logger.Logger()`.
- `backend/internal/auth/login_throttle_test.go` (new) + updates to existing login
  tests.

Policy: threshold **5** consecutive failures; lock
`min(30s × 2^(failures−5), 15m)` (clamp the exponent to avoid shift overflow);
consecutive window **1 h** (longer than any lock, so a post-expiry failure escalates
rather than resets); retention/prune **24 h**. Both buckets are checked before the
user lookup and both incremented on failure; a success deletes both rows. `Retry-After`
is `ceil(remaining)` seconds, minimum 1. A throttle read error returns the existing
`500 "could not complete sign-in"` and logs the real error; a throttle write error
does not change the 401. No password, hash, cookie or token is ever logged; usernames
are truncated to 64 bytes. Log events: `login_failed` (reason
`invalid_credentials`), `login_throttled` (with `retry_after_s`), `login_succeeded`.

Acceptance: 5 bad attempts → 401, 6th → 429 + `Retry-After`; correct password during
lockout is 429; after lock expiry the correct password succeeds and clears the
counters; a new `RegisterRoutes` over the same DB still sees the lock (persistence);
unknown usernames are tracked identically and return the same 429 body; no test log
line contains the password; migration applies to a pre-0023 DB copy.

## Edge cases to cover

- **CSP:** hash drift (test), CSSOM inline styles, blob downloads (not a fetch
  directive), `<audio>`/`<video>` with Range/HEAD, `crossorigin` module script,
  `/api/*` JSON responses carrying CSP harmlessly, plain-HTTP LAN with no
  `upgrade-insecure-requests`, deep links served the same `index.html`.
- **Cache-Control:** headers must be set before `WriteHeader`, including error
  bodies; 204 responses keep no body/headers; the writers are package-local, so no
  endpoint outside auth/logs/syncjob changes.
- **Same-origin:** `Sec-Fetch-Site: same-site` (subdomain) is rejected; `none`
  (address bar) allowed; absent header allowed only because Strict is primary;
  `Origin: null` rejected; `r.Host` vs `Origin` port mismatch rejected; auth runs
  after the gate so a cross-site request does not touch `last_seen_at`; a 403 on the
  preview is not polled forever by the SPA (same-origin only in practice).
- **Health:** clock changes (use a monotonic `time.Since` on a stored `time.Time`),
  request cancellation, concurrent first requests, a hung tool holding the mutex,
  tools appearing/disappearing within the TTL, DB outage reported immediately.
- **Throttle:** unknown user vs known user identical; case variants
  (`Admin`/`admin`) share an account bucket (the login lookup stays case-sensitive);
  concurrency increments atomically in a transaction; lock expiry with failures
  retained; prune during an attack; reverse-proxy shared IP; restart persistence;
  setup not throttled; no enumeration through 429; `Retry-After` integer/monotonic
  against clock skew (clamp ≥ 1).
- **Migration:** frozen `schema.sql`, forward-only, applies to a pre-0023 copy,
  existing store migration tests.

## Test plan (exact commands)

```bash
cd /root/dubarr/backend
gofmt -l ./cmd ./internal                      # expect no output
go build ./cmd/dubarr
go test ./...
go vet ./...

# Per-phase focused runs
go test ./internal/httpsec -run 'TestSecurityHeaders|TestCSPHash|TestSameOrigin'
go test ./internal/auth -run 'TestJSONWritersSetNoStore|TestLoginSetsHardenedCookie|TestLoginThrottle'
go test ./internal/logs -run 'TestJSONWritersSetNoStore'
go test ./internal/syncjob -run 'TestJSONWritersSetNoStore|TestPreviewRejectsCrossSite'
go test ./internal/queue -run 'TestDonorPreviewRejectsCrossSite'
go test ./internal/health -run 'TestHealth'
go test ./internal/store -run 'TestMigration0023|TestMigrate'
go test ./cmd/dubarr -run 'TestSecurityHeadersOnSPAAndAPI|TestEmbeddedSPA'

# Manual header check (build once)
cd /root/dubarr/backend
go build -o /tmp/dubarr ./cmd/dubarr
/tmp/dubarr --data-dir "$(mktemp -d)" --listen 127.0.0.1:18080 &
for p in / /api/health; do
  echo "== $p"; curl -sI "http://127.0.0.1:18080$p" |
    grep -iE 'content-security-policy|x-frame-options|x-content-type-options|referrer-policy|permissions-policy|cache-control'
done
# CSP/SPA behaviour: Playwright -> load http://127.0.0.1:18080, log in, toggle theme,
# open Sync Studio preview and a menu; console must show zero CSP violations.
kill %1
```

No frontend build is required: this workstream changes no `frontend/src` file and
no `backend/web` asset. `git status` must not show `backend/web/**` or `frontend/**`
changes.

## Acceptance criteria (overall)

1. One middleware sets the five headers on SPA, assets and API; the inline theme
   script still executes; the hash test fails if `index.html` changes.
2. The four named authenticated JSON families send `Cache-Control: no-store`
   (verified at the writer and at the route), and no sibling route regresses.
3. Both state-changing GETs reject cross-site browser callers with 403 before doing
   work, while same-origin, no-header and Bearer callers keep working; session
   cookies are `SameSite=Strict`.
4. `/api/health` performs one probe set per TTL under concurrency, keeps its public
   status and JSON shape, and still bounds a hung tool.
5. Login returns 429 + `Retry-After` after 5 consecutive failures per client/account,
   persists across a service restart, logs failures without secrets, keeps the
   uniform 401/429 messages, and clears on success.
6. `cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...` is green;
   `gofmt -l` is empty.

## Out of scope

- CSRF tokens for non-GET methods; CORS; SameSite changes on anything but
  `dubarr_session`.
- Trusting `X-Forwarded-For`/proxy headers or adding a trusted-proxy setting.
- Rate-limiting any endpoint other than `POST /api/auth/login` (setup, status,
  password change, token endpoints).
- MFA, CAPTCHA, account lockout UI/countdown, admin-configurable thresholds.
- A durable audit table for auth events (the central log ring/file is the audit
  stream per ADR-0013; the throttle table is state, not an audit log).
- HSTS, `upgrade-insecure-requests`, COOP/COEP/CORP, SRI.
- Caching the DB ping, authenticating `/api/health`, or changing its JSON.
- Externalising the theme script or any other frontend/bundle change.
- Multi-instance/Redis rate limiting.
- Widening the same-origin gate to `GET /api/sync/jobs/{id}/preview/{scene}/{file}`
  or any other read-only GET.

## Open questions (defaults chosen; owner may reverse)

1. **Reverse-proxy deployments.** Per-client throttling keys on `RemoteAddr`; behind
   a proxy every client shares one bucket. Chosen because trusting `X-Forwarded-For`
   without a trusted-proxy configuration is spoofable. If dubarr officially supports
   a reverse proxy, a follow-up needs an explicit trusted-proxy setting.
2. **Legacy browsers without `Sec-Fetch-Site`.** The same-origin gate allows an
   absent header (curl and pre-2020 browsers) because `SameSite=Strict` is the
   primary defence. If the owner wants header-absence to be a hard 403 for
   cookie-authenticated callers, that is a one-line change in `SameOriginOnly`, but
   it breaks CLI users who authenticate with a cookie.
3. **CSP style relaxation.** The default is strict `style-src 'self'`. Only if the
   Playwright pass shows a violation on the React inline-style components
   (`LanguageCombobox`, `Menu`, `SyncBench`, `HealthStrip`) should
   `style-src 'self' 'unsafe-inline'` be adopted; the reason must be recorded in the
   commit.
