# Donor auto-accept is gated on an exact match and a missing language

## Context

ADR-0021 made approval the record of operator intent, and the Watch Folder has
carried a stored `watch.options.process_mode` that no path read. Issue #130 asks
for the automation the operator actually described: a dropped dub whose identity
is certain and whose audio is wanted should be taken without a click, while
everything uncertain waits.

The risk is asymmetric. Extracting a dub the target already carries wastes work
and fills the vault with a track nobody uses; silently replacing audio the
operator already has destroys a decision. Auto-accept therefore fills gaps only.

## Decision

A donor row is approved automatically **only** when the match transition has
just written an exact automatic match and every one of these holds:

- `watch.options.process_mode` is `automatic`;
- the row is `pending_approval` and matched, with `parse_confidence = exact`;
- the identity outcome is `exact` and the match records its evidence
  (`tmdb`, `imdb`, `tvdb`, or `title_year` — a match with no evidence is a
  legacy row, not a licence to approve);
- the media type is a movie and the parse is not multi-episode;
- the matched target path is a regular file;
- the target's audio languages are known, and do not include the donated
  language;
- the vault holds no track for that title and language;
- the donor has exactly one wanted track, and its decision is
  `wanted_target_and_vault`.

`title_year` evidence requires a parsed year; an identifier — returned by arr or
read from a `{tmdb-…}` / `[tmdb-…]` style token in the filename — does not
require one (ADR-0014: an identifier is the identity). A token that names no
mirrored title is `not_in_library`, never a title match.

Unknown target audio is a refusal, not "the target lacks everything": the gate
cannot prove the gap it is filling. Multi-episode donors stay parked, and a
series donor is never the gate's decision (see the amendment below).

The match is written before the approval, so the gate re-reads the persisted row
rather than trusting its own decision. The gate runs once, on the match
transition, and is never retried: a refused row is the operator's, and a manual
match, pick, reject or approve always wins a race.

## Defaults

- A fresh install seeds `automatic`.
- An existing install seeds (or keeps) `manual`. "Existing" means any durable
  user data — a user, token, session, arr instance, mirror row, queue row, vault
  row or mux job, a known settings row, or the pre-0.9 `arr.options` — not
  merely a settings table. An install old enough to predate a settings key must
  not start extracting on upgrade.
- A stored row with no `process_mode` reads `manual`; it was written before the
  field existed, which is an upgrade.
- A settings read failure is treated as `manual`.

## Evidence

The evidence is persisted on the row with the identity, not re-derived:
`matched_by` is `tmdb`, `imdb`, `tvdb` or `title_year` on an exact automatic
match, empty on a manual pick. The donor card shows it, so two rows that look
identical can be told apart. A legacy exact row without evidence renders `—`.

## What this deliberately does not do

- By default it never replaces vault audio, and it never upgrades. Replacing a
  track with better audio is ADR-0015's operator-initiated action: previewed,
  confirmed, audited, and always manual. The opt-in whole-set exception is the
  amendment below (ADR-0028).
- It never adds a `movie/lookup` or `series/lookup` call. The arr parse and the
  local filename token are the identity sources; the mirror is the authority.
- It never approves a second target-needed track from one donor; one approval
  carries one mux slot, so a donor with more than one wanted track queues.

## Consequences

- The common case — one release, one exact title, one missing dub — costs one
  arr parse and no operator input.
- Every case the gate refuses is still queueable and approvable by hand; the
  automation has no private path.
- A vault that already holds the language is not a dead end: the card offers the
  ADR-0015 replacement instead of a silent overwrite.
- An existing install stays gated until the operator flips the switch, which is
  the only safe default for a program that writes into a media library.

## Amendment — series donors are processed by hand

This decision's gate is unchanged and stays movie-only. What the original text
recorded as "series and multi-episode donors stay parked" described the pipeline
of the time, not a rule about series: there was no episode path to drive.

A single-episode series donor is now matched, approved, extracted and muxed by
the operator exactly as a movie donor is, against the episode coordinate it
names. The gate above is scoped to movies — it refuses anything whose media
type is not `movie` — so an exact episode match still waits for a click. That
clause is the reason, not a claim that the media type is unsupported. Extending
auto-accept to a season coordinate would need its own decision, and none is
taken here.

A multi-episode donor remains parked: it cannot be muxed into one target, so it
is refused before any I/O whether or not an operator matched it.

Status: accepted, as amended below. Amends nothing; ADR-0015 governs the
replacement action this gate refuses to perform by default. Issue #130.

## Amendment — opt-in whole-set replacement (issue #262)

ADR-0028 defines the Vault Set and the whole-set replacement. The gate's "never
replaces vault audio" remains the default: with
`vault.options.replace_partial_set` false (the shipped default), a partial set
stays pending and the operator decides. With it true, the gate may perform the
same whole-set replacement as the manual path — a complete set, or a partial set
with the missing members retired to the Vault Trash — never a single track
outside the set.

Two of the gates above are replaced on that path, and only on it:

- "the vault holds no track for that title and language" becomes "every wanted
  track belongs to the donor's own active set";
- "the donor has exactly one wanted track" becomes "every wanted track belongs
  to that one set".

The other gates — `automatic` mode, an exact match with recorded evidence, a
regular target file, known target languages that lack the donated one — are
unchanged. With the setting off, all gates above stand as written.
