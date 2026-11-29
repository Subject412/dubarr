# Library roots are the arr's; Dubarr keeps no second copy

Dubarr used to ask the operator to type the library roots again, in
`storage.paths.media_roots`. That list fed two things: the folder a vault track
was projected under, and the shape of the Library page. It was a second copy of
a fact Radarr and Sonarr already own, and the two copies could disagree — a root
renamed in the arr left the vault projecting into a folder the arr no longer
uses, and the operator had to notice and retype it.

The arrs already answer the question directly. Every product exposes
`/rootfolder` (Radarr `/api/v3/rootfolder`, Sonarr `/api/v5/rootfolder`), and
every mirrored item already carries the root it lives under as
`arr_library_cache.root_folder_path`, stamped by the sync pass's longest-prefix
match.

## The decision

- Dubarr reads each arr's root folders read-only and never writes them.
  Metadata stays the arr's job (ADR-0014), and a root folder is metadata.
- The **Library tabs** are one tab per root folder of that product. A root the
  arr no longer reports but the mirror still holds titles under is shown as
  stale, so no item is ever in no tab.
- The **vault projection** derives its roots from the roots recorded on the
  mirrored items, not from a network call. Archiving runs inside a job and must
  not wait on an arr being up; the recorded root is the same fact as of the last
  sync, and when no root can be derived the track is archived at the vault root.
- The Dubarr container must mount the arr's paths at the same absolute paths.
  A root that does not exist inside Dubarr is flagged as not visible and its tab
  still renders what the mirror holds — because a flagged tab is honest, while a
  hidden one looks like an empty library.
- `storage.paths.media_roots` is retired. A stored value is ignored on read,
  dropped when the section is rewritten, and a write that still sends it is
  refused by the strict decode. Nothing migrates it, because nothing needs it.

## Why not a probe or a copy

A third source — a hand-typed list, a probe, a cached capability — is another
thing that can drift from the arr, and drift is what this change removes. The
mirror is already synchronised, already carries the roots, and already tolerates
an unreachable arr; reusing it keeps the job path off the network.

## Consequences

- Renaming a root in the arr changes the tabs after the next sync. Between the
  rename and the sync, the old root is stale with its titles and the new root
  appears empty; the operator sees both, and nothing disappears.
- Nested roots (`/media/movies`, `/media/movies/4k`) are resolved by longest
  prefix in the sync pass, so each item belongs to exactly one tab.
- A series whose episodes moved across roots mid-sync appears under both roots
  with that root's counts. That is the honest projection of what the mirror
  holds, not a bug to paper over with a new column.
- A fresh install with one Radarr root shows one tab and needs no root entry in
  the wizard.
