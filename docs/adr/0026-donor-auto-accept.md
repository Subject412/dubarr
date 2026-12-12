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

- It never replaces vault audio, and it never upgrades. Replacing a track with
  better audio is ADR-0015's operator-initiated action: previewed, confirmed,
  audited, and always manual.
- It never adds a `movie/lookup` or `series/lookup` call. The arr parse and the
  local filename token are the identity sources; the mirror is the authority.
  (Superseded for the match path by the amendment below; the auto-accept gate
  still makes no lookup call.)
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
replacement action this gate refuses to perform. Issue #130.

## Amendment — the replacement unit is a Vault Set (issue #262)

ADR-0028 defines the Vault Set and makes replacement a whole-set operation.
This does not widen the gate: auto-accept still never replaces vault audio, and
every replacement — one track or a whole set — stays operator-initiated,
previewed, confirmed and audited (ADR-0015). The gates above are unchanged, and
a partial donor waits for the operator's decision.

## Amendment — one lookup may establish an exact match (issue #305)

The no-lookup rule above was written when the arr parse and the local filename
token were the only identity sources. A donor whose filename carries a localised
title can parse to a title the arr knows only under another language: Sonarr
returns `series: null` for the Polish title of `The New Adventures of Winnie the
Pooh`, yet its own `/series/lookup` resolves that title to the series. Every
ladder rung misses while the arr can answer, so the donor waits for a human even
though the identity is not actually ambiguous.

The **match path** may therefore make one `series/lookup` or `movie/lookup` call
after the existing exact ladder misses. It accepts only when exactly one
returned result carries a non-null arr id that exists in the mirror and the
parsed coordinates exist; it records `matched_by = lookup` and
`parse_confidence = exact`. Zero results, several mirrored results, an id absent
from the mirror, a multi-episode donor, or a lookup failure leave the row
unmatched — never a tie, never a title guess.

The auto-accept gate above is unchanged and makes no lookup call of its own: it
still re-reads the persisted exact row and its existing clauses. A lookup that
matches a series still waits for manual approval; a lookup that matches a movie
passes through the same gate as any other exact match. No fuzzy ranking,
`movie/lookup` or `series/lookup` result ever becomes a title match.

The sentence under **What this deliberately does not do** that forbids a lookup
call is superseded for this match path only; the gate's no-lookup property
stands.

## Amendment — a post-switch retry may offer the gate (issue #497)

The sentence "The gate runs once, on the match transition, and is never
retried" described the ingest-only path. A row recorded in automatic mode can
lose the ingest-time match to a concurrent arr refresh and be matched later by
the retry pass; leaving it pending would make automatic mode silently decline a
donor it should have taken. The retry pass therefore offers the same gate, with
the gate's clauses unchanged, but only for a row created at or after the moment
the current `automatic` setting was written (`watch.options` `updated_at`). A
row queued before the switch stays matched-only: the backlog is still the
operator's. A missing or unreadable setting timestamp is treated as backlog
(fail-safe). A same-second row is treated as post-switch so a one-off race
cannot strand it permanently; the one-second ambiguity is the accepted cost. A
skip is logged with both timestamps.

## Amendment — lookup evidence needs a shared title token (issue #542)

The #305 amendment accepted a lookup when exactly one returned result carried a
mirrored arr id at the parsed coordinate. That rule proves only that a result
exists at the coordinate, not that it is this release: Sonarr's lookup for
`Gumisie 1986` returns twenty same-year titles, none of them the parsed title,
while a result accepted at the parsed coordinate was `Dragon Ball`.

The match path now keeps only lookup results whose title shares a **title
token** with the parsed title: case-folded alphanumeric words of at least two
characters, excluding pure numbers and the stopwords `the`, `of`, `and`, `a`,
`an`. A year, a group tag, or a stopword is never evidence. The rest of #305's
acceptance is unchanged: exactly one admissible, mirrored result at the parsed
coordinate, recorded as `matched_by = lookup` and `parse_confidence = exact`.

Outcomes:

- results returned but none admissible → `ambiguous`, never `not_in_library`:
  the arr knows titles, Dubarr cannot map this one, so the card must not advise
  adding a title that may already exist;
- admissible results but none mirrored at the coordinate → `not_in_library`,
  with the nearest-title sentence;
- exactly one admissible, mirrored result → the match.

A trailing bare year in an episode series title (`Gumisie 1986`) is stripped
from the parsed title before the lookup; it is not stored as the episode year.

Consequence, accepted: a localised title whose mirror title shares no token
(`Gumisie` against `Adventures of the Gummi Bears`) is a manual pick by design.
That includes #305's motivating case where the arr and the mirror spell the
title in different languages. An operator pick is preferred over an automatic
match with no textual evidence; no alias table or fuzzy ranking is introduced.

The auto-accept gate is unchanged and still makes no lookup call of its own.

Status: accepted. Issue #542.
