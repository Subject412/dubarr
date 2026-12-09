// Package donor is the pure model of a donor: the file the operator dropped in
// the Watch Folder.
//
// Two things live here and nothing else does:
//
//   - [State], the one named set of resting states a donor row can project to,
//     with what the operator may do from one ([State.CanApprove],
//     [State.CanReject], [State.Restorable]), and [Derive], the single
//     projection of an [Observation] onto it.
//   - [Decide], the set difference over the donor's probed tracks that says
//     which tracks may be taken, which one is muxed and which vault track can be
//     reused. The language policy and the arr mirror are inputs; no filename
//     content is ever consulted.
//
// The package performs no I/O: [Derive] and [NeedsProbe] are pure, and the
// caller does the reads (including the probe) and writes. It imports settings,
// probe and langtoken for the selection, and internal/store for the
// import_queue status vocabulary: the statuses are store.ImportStatus constants,
// not strings re-declared here, so the projection and the guarded writes cannot
// drift. The lifecycle's legality (which persisted moves are allowed) is store's
// transition table, not this package's: a donor State is a projection and holds
// no transition graph of its own.
package donor
