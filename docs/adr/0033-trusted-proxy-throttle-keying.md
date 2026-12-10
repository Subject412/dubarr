# Login throttling keys on the client, and trusts a proxy only when named

The login endpoint had two throttle buckets: one keyed on the request's TCP peer
and one keyed on the submitted username. The account bucket existed to bound
distributed guessing, and it did — but it also handed anyone who knew the single
`admin` username an off switch. Five wrong passwords armed a 30-second lock that
doubled on every further failure up to fifteen minutes, so an unauthenticated
attacker could keep the sole operator out of their own appliance indefinitely by
sending five failures a minute. A lock keyed on a name the attacker already knows
and can say again is not a delay; it is a denial of service with a timer.

The client bucket had the opposite weakness in the common deployment. It keyed on
`RemoteAddr` and deliberately ignored forwarded headers, which is correct when
dubarr is reached directly and wrong when it sits behind a TLS-terminating proxy:
every caller then shares the proxy's address, so five failures from anyone locked
everyone out, still rising to fifteen minutes.

## The decision

Throttling is **per client only**. The account bucket is deleted; a username is
never a throttle key. The client lock keeps its schedule — the fifth failure arms
30 seconds, doubling to fifteen minutes — and is checked before any password
verification, so a locked client is refused without the server testing a guess.

The client is the TCP peer, unless the peer is inside
`security.options.trusted_proxies` — a list of CIDRs, empty by default. When the
peer is trusted, the key comes from `X-Forwarded-For` by the **rightmost
untrusted hop**: join the header lines, split on commas, walk right to left
skipping hops that are themselves trusted, and take the first one that is not. An
absent, empty, malformed or all-trusted chain falls back to the peer. When the
peer is not trusted, the header is ignored entirely. No other header
(`X-Real-IP`, `Forwarded`, `CF-Connecting-IP`) is read.

An empty list means the previous behaviour exactly: the peer is the client, and
forwarded headers count for nothing. Trusting an address range with no proxy in
front of it lets a client choose its own bucket per request, so the list is
opt-in, validated as IPs or CIDRs (bare addresses normalised to `/32` and
`/128`), stored in canonical network form, and belongs to the operator who
configured the proxy.

## Consequences

- A correct password from a client that is not itself locked always verifies.
  Nobody who knows only the username can stop the operator signing in.
- Brute force is bounded per source, not per account. An attacker with many
  addresses is no longer account-limited; the trade is deliberate, and the
  alternative was an attacker-controlled lockout of the only account.
- A proxy deployment must list **every** proxy in the chain that appends a hop,
  not just the nearest one. The walk skips a hop only when that hop is itself
  listed, so an unlisted proxy deeper in the chain becomes the key and every
  caller behind it shares one bucket — the same lockout this ADR removes. The
  fallback is for the nearest proxy to overwrite `X-Forwarded-For` with the
  address it received the connection from, leaving one hop; anything in front of
  that proxy then collapses its callers into one bucket. The README's Docker
  section says both.
- A wrong entry is a security change, not a nuisance: trusting a range that
  reaches clients lets them forge `X-Forwarded-For` and escape the gate. The
  proxy must append the immediate peer (or overwrite the header) and strip any
  inbound client-supplied value; a proxy that forwards client input unchanged
  defeats the rule regardless of the list.
- The settings row is read once per login attempt, including one that will be
  refused with 429, because the key is needed before the lock can be checked.
  That is one indexed `SELECT` beside the throttle write, the user read and
  Argon2; no cache is added. A read or decode failure is logged and treated as
  the empty list, so configuration trouble never makes a header trusted.
- The throttle table keeps its `scope` column, which now only ever holds
  `client`. The frozen migration's `CHECK (scope IN ('client','account'))` is
  left alone; legacy `account` rows are unread and pruned on the existing
  24-hour schedule.
- No migration: `security.options` gains a JSON field, and export/import carry it
  through the existing path.

Status: accepted; implementation is in the #533 PR (`internal/auth`,
`internal/settings`, `frontend/src/pages/Settings.tsx`). Issue #533.
