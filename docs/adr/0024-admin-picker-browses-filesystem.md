# The admin directory picker browses the whole filesystem

Dubarr's storage paths are chosen with a server-side directory picker
(`GET /api/system/browse`). It was confined to the already-configured roots, with
one exception: while no root existed, any absolute directory could be browsed so
the first-run wizard could choose a first root.

The exception never fired on a fresh install. `settings.Defaults` seeds
`storage.paths.work_dir` to `<DATA_DIR>/temp`, and boot creates that folder, so a
brand-new appliance already had one configured root: the temp folder. The wizard
opened the picker, and every path outside `/config/temp` — including `/media` —
answered "path is outside the configured storage roots". The operator could type
a path by hand, but the picker, which exists to save exactly that, refused to
move.

The confinement was also self-defeating after setup: a picker limited to the
roots already in use cannot choose a replacement root on a new disk, which is the
main reason to open it.

## The decision

`GET /api/system/browse` is an **admin-only root picker**. It may list any
absolute, existing directory. Configured storage paths no longer bound it; they
are used only to choose the starting folder when the request names none.

What stays: authentication (admin session), absolute paths only,
`filepath.Clean` + `filepath.EvalSymlinks`, NUL rejection, "must exist" and "must
be a directory", and error bodies that never echo a server path. What goes: the
roots comparison and the symlink pruning that hid entries pointing outside a
root.

The handler reads `storage.paths` only when the request omits `path`, because
that is the only time it needs a default. An explicit `path` therefore keeps
working while the settings row is corrupt; that failure belongs to the default
start, which answers 500 with a generic body rather than a path.

Processing stays confined. Every job path — watch, vault, temp, mux destination —
is still canonicalized, symlink-resolved and checked against the configured
roots before anything is read or written. This ADR changes what the picker may
*list*, not what the pipeline may *touch*.

## Why not keep the confinement

- **It cannot do its job.** A roots-confined picker cannot pick a root that is
  not already a root.
- **It is not a boundary.** The same admin can type any absolute path into the
  settings fields and save it. The picker was a convenience UI restricted more
  tightly than the API behind it.
- **The exception was already the rule.** On a fresh appliance the intended
  behaviour was unrestricted browsing. The seed made the exception unreachable;
  the honest fix is to state the intended rule instead of special-casing the
  seed.

## Consequences

- The wizard's Browse button works on a fresh install and after setup.
- The browse tests that asserted 403 for a parent directory, `..` traversal and
  a symlink escape now assert 200; the relative-path, missing, non-directory,
  NUL and permission-denied cases keep their statuses.
- A compromised admin session can enumerate the filesystem. It could already
  rewrite every storage path; the picker adds no capability the session did not
  already have.
- `AGENTS.md` says paths are confined to configured roots. Read it as the
  processing invariant it is; the picker is documented here as the exception.

Status: accepted.
