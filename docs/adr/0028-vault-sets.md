# Vault sets: one donor, one replacement unit

## Context

An extraction writes every track from one donor file under one `group_uuid`, and
sync uses a sibling with the same media and group as a timing reference
(ADR-0015's replacement keeps the row's group). The provenance is correct at
ingest, but a replacement is per track: a better Polish track from donor B
updates the Polish row and leaves the English row from donor A sharing the old
group. The vault then claims a sibling relationship that no longer exists, and
sync can correlate against a broken bridge.

The same gap appears in the other direction: nothing prevents a second row for
the same media, season, episode, language and variant, so two donors can drift
into two half-sets.

## Decision

A donor's extracted tracks are one **Vault Set**: the unit of extraction,
replacement and reference selection.

- **One member per media, season, episode, language and variant.** The member key is
  `(vault_media_id, season_number, episode_number, lang_iso2, variant)`, with
  NULL season/episode treated as equal. The database enforces at most one
  member per key across every set, in any state; a new donor that supplies an
  existing key must replace or retire the owning set, never sit beside it. A
  dubbing set and a lektor set of the same language are different keys and may
  coexist. Because a partial index cannot read the set's state, a set must be
  member-less before it becomes `superseded`, and that is a guarded transition.
- **A set is one donor.** Every member of a set carries the set's `group_uuid`
  and `set_id`; a replacement moves the member to the new set rather than
  rewriting it under the old group.
- **Replacement is a whole-set operation.** A donor that supplies the whole set
  creates a new set in `installing`, moves the supplied members into it, retires
  every unsupplied member to the Vault Trash with an audit row, then moves the
  old set to `superseded` and the new one to `active`. A failure leaves the
  affected sets `needs_attention`, never a mixed set.
- **A partial donor waits for the operator.** The preview names every missing
  member; the operator either replaces the whole set and retires the gap, or
  keeps the current set. No set is ever replaced automatically.
- **Sync stages only the target's own active set.** A cross-set member is never
  staged as a sibling; a legacy row with no set is never staged. A target whose
  set is not active refuses analysis rather than using a stale anchor.
- **Existing mixed sets are reported, never rewritten.** A read-only report
  lists duplicate members, mixed groups and legacy rows; resolving one is an
  explicit operator action. A group that crosses a title or an episode is also
  marked `needs_attention`, so it can never supply a timing reference.

The set states are `active`, `installing`, `retiring`, `superseded` and
`needs_attention`, with one transition table and one guarded transition
function. `superseded` is terminal and member-less: the transition refuses it
while the set still holds a member. The legal moves and the illegal samples are
covered by a table test.

## Consequences

- ADR-0015's replacement is a set operation: a supplied member's row and
  identity survive, but the row moves to the new set and group. The per-member
  digest and path audit remains; an unsupplied member's row is retired to the
  Vault Trash with its own audit row.
- ADR-0026 is unchanged: auto-accept still never replaces vault audio. A
  whole-set replacement is operator-initiated, previewed, confirmed and
  audited, exactly like the per-track replacement it replaces.
- The vault list groups rows by set; the upgrade preview lists every member and
  every missing member.
- A pre-0017 duplicate row is kept on disk but is not a set member: it is
  reported and never used as a reference, reuse or upgrade target.

## What this does not do

- #261 (compressing reference-only tracks), #254/#255 (cross-language
  fallback).
- Re-muxing targets that carry audio from a superseded set; ADR-0017 owns that.
- Purging the Vault Trash or repairing legacy mixed sets automatically.
- Inferring a variant from a donor; a donor member maps only when language and
  variant match.

Status: accepted. Amends ADR-0015; ADR-0026 records that its gate is unchanged.
Issue #262.
