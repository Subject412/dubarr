// Package donor is the pure model of a donor: the file the operator dropped in
// the Watch Folder.
//
// Two things live here and nothing else does:
//
//   - [State], the one named set of resting states a donor row can be in, with
//     the lifecycle's legality ([CanTransition]) and what the operator may do
//     from a projected state ([State.CanApprove], [State.CanReject]).
//   - [Decide], the set difference over the donor's probed tracks that says
//     which tracks may be taken, which one is muxed and which vault track can be
//     reused. The language policy and the arr mirror are inputs; no filename
//     content is ever consulted.
//
// The package performs no I/O: it imports settings, probe and langtoken only,
// and never the store, queue, watch or extract packages. The caller does the
// reads and writes; these functions return what should happen.
//
// The persisted import_queue status vocabulary is not re-declared here. It is
// frozen in the database and stays owned by internal/store; [Derive] projects
// it (plus the mirror and the vault) into a donor state, and the guarded store
// transitions remain the only writers in this slice.
package donor
