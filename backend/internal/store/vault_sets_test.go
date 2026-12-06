package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// legalVaultSetMoves is the plan's set transition table, hand-written: the test
// owns its own copy on purpose, so an edit to vaultSetTransitions that is not
// also a reviewed table change fails here instead of silently widening a guard.
func legalVaultSetMoves() [][2]VaultSetState {
	return [][2]VaultSetState{
		{VaultSetActive, VaultSetRetiring},           // begin a replacement
		{VaultSetActive, VaultSetSuperseded},         // retire a drained set
		{VaultSetInstalling, VaultSetActive},         // installation completed
		{VaultSetInstalling, VaultSetSuperseded},     // abandoned new set
		{VaultSetInstalling, VaultSetNeedsAttention}, // unprovable failure
		{VaultSetRetiring, VaultSetActive},           // compensated early failure
		{VaultSetRetiring, VaultSetSuperseded},       // upgrade completed
		{VaultSetRetiring, VaultSetNeedsAttention},   // unprovable failure
		{VaultSetNeedsAttention, VaultSetActive},     // operator re-admits
		{VaultSetNeedsAttention, VaultSetSuperseded}, // operator retires
	}
}

func allVaultSetStates() []VaultSetState {
	return []VaultSetState{
		VaultSetActive,
		VaultSetInstalling,
		VaultSetRetiring,
		VaultSetSuperseded,
		VaultSetNeedsAttention,
	}
}

func vaultSetMoveIsLegal(from, to VaultSetState) bool {
	for _, move := range legalVaultSetMoves() {
		if move[0] == from && move[1] == to {
			return true
		}
	}
	return false
}

// vaultSetTransitionAdmits is legalVaultSetMoves minus the edges only a named
// event may write: needs_attention -> active (ActivateVaultSet) and
// installing/retiring -> needs_attention (MarkVaultSetNeedsAttention).
func vaultSetTransitionAdmits(from, to VaultSetState) bool {
	if from == VaultSetNeedsAttention && to == VaultSetActive {
		return false
	}
	if to == VaultSetNeedsAttention && (from == VaultSetInstalling || from == VaultSetRetiring) {
		return false
	}
	return vaultSetMoveIsLegal(from, to)
}

// TestVaultSetTransitionTable asserts every declared move is true and every
// other pair of declared states is false, including self-moves and any move out
// of the terminal superseded state.
func TestVaultSetTransitionTable(t *testing.T) {
	for _, from := range allVaultSetStates() {
		for _, to := range allVaultSetStates() {
			want := vaultSetMoveIsLegal(from, to)
			if got := CanTransitionVaultSet(from, to); got != want {
				t.Errorf("CanTransitionVaultSet(%q, %q) = %v, want %v", from, to, got, want)
			}
		}
	}
}

// TestVaultSetTransitionTableRefusesNamedIllegalMoves pins the samples the plan
// names, plus unknown and self moves.
func TestVaultSetTransitionTableRefusesNamedIllegalMoves(t *testing.T) {
	cases := []struct {
		name string
		from VaultSetState
		to   VaultSetState
	}{
		{"self active", VaultSetActive, VaultSetActive},
		{"self installing", VaultSetInstalling, VaultSetInstalling},
		{"self retiring", VaultSetRetiring, VaultSetRetiring},
		{"self needs attention", VaultSetNeedsAttention, VaultSetNeedsAttention},
		{"self superseded", VaultSetSuperseded, VaultSetSuperseded},
		{"superseded to active", VaultSetSuperseded, VaultSetActive},
		{"superseded to retiring", VaultSetSuperseded, VaultSetRetiring},
		{"superseded to installing", VaultSetSuperseded, VaultSetInstalling},
		{"superseded to needs attention", VaultSetSuperseded, VaultSetNeedsAttention},
		{"installing to retiring", VaultSetInstalling, VaultSetRetiring},
		{"active to installing", VaultSetActive, VaultSetInstalling},
		{"active to needs attention without evidence", VaultSetActive, VaultSetNeedsAttention},
		{"unknown source", VaultSetState("bogus"), VaultSetActive},
		{"unknown target", VaultSetActive, VaultSetState("bogus")},
		{"empty source", VaultSetState(""), VaultSetActive},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if CanTransitionVaultSet(tc.from, tc.to) {
				t.Errorf("CanTransitionVaultSet(%q, %q) = true, want false", tc.from, tc.to)
			}
		})
	}
}

// TestVaultSetAcceptsMembersTruthTable pins the writable vocabulary: the helper
// is true exactly for active and installing, false for every terminal or
// in-flight state and an unknown string, and the list it derives from names only
// those two states.
func TestVaultSetAcceptsMembersTruthTable(t *testing.T) {
	cases := []struct {
		name  string
		state VaultSetState
		want  bool
	}{
		{"active", VaultSetActive, true},
		{"installing", VaultSetInstalling, true},
		{"retiring", VaultSetRetiring, false},
		{"superseded", VaultSetSuperseded, false},
		{"needs_attention", VaultSetNeedsAttention, false},
		{"unknown", VaultSetState("bogus"), false},
		{"empty", VaultSetState(""), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := VaultSetAcceptsMembers(tc.state); got != tc.want {
				t.Errorf("VaultSetAcceptsMembers(%q) = %v, want %v", tc.state, got, tc.want)
			}
		})
	}

	// The declaration and the predicate must agree: a state added to one but
	// not the other fails here rather than widening a guard silently.
	wantWritable := []VaultSetState{VaultSetActive, VaultSetInstalling}
	if got := vaultSetWritableStates(); !reflect.DeepEqual(got, wantWritable) {
		t.Fatalf("vaultSetWritableStates() = %v, want %v", got, wantWritable)
	}
	for _, state := range allVaultSetStates() {
		want := state == VaultSetActive || state == VaultSetInstalling
		if got := VaultSetAcceptsMembers(state); got != want {
			t.Errorf("VaultSetAcceptsMembers(%q) = %v, want %v", state, got, want)
		}
	}
}

// TestVaultSetGuardsDeriveFromTable asserts the guarded UPDATE predicate and its
// arguments are exactly the inverse of the table for every target, in
// declaration order. The source map is hand-written so a table edit that widens
// a guard without touching this test fails here.
func TestVaultSetGuardsDeriveFromTable(t *testing.T) {
	wantSources := map[VaultSetState][]VaultSetState{
		VaultSetActive:         {VaultSetInstalling, VaultSetRetiring, VaultSetNeedsAttention},
		VaultSetInstalling:     nil,
		VaultSetRetiring:       {VaultSetActive},
		VaultSetSuperseded:     {VaultSetActive, VaultSetInstalling, VaultSetRetiring, VaultSetNeedsAttention},
		VaultSetNeedsAttention: {VaultSetInstalling, VaultSetRetiring},
	}
	for _, to := range allVaultSetStates() {
		t.Run(string(to), func(t *testing.T) {
			want, ok := wantSources[to]
			if !ok {
				t.Fatalf("no hand-written sources for %q", to)
			}
			if got := vaultSetSources(to); !reflect.DeepEqual(got, want) {
				t.Fatalf("vaultSetSources(%q) = %v, want %v", to, got, want)
			}

			// The exported transition drops the edges a named event owns:
			// needs_attention -> active (ActivateVaultSet) and
			// installing/retiring -> needs_attention (MarkVaultSetNeedsAttention).
			// Every other target keeps the table's full source list.
			wantClauseSources := want
			switch to {
			case VaultSetActive:
				wantClauseSources = []VaultSetState{VaultSetInstalling, VaultSetRetiring}
			case VaultSetNeedsAttention:
				wantClauseSources = nil
			}
			clause, args := vaultSetMoveClause(to)
			if len(wantClauseSources) == 0 {
				if clause != "1 = 0" || len(args) != 0 {
					t.Fatalf("clause for %q = %q/%v, want \"1 = 0\"/none", to, clause, args)
				}
				return
			}
			wantClause := "state IN (" +
				strings.TrimSuffix(strings.Repeat("?, ", len(wantClauseSources)), ", ") + ")"
			if clause != wantClause {
				t.Fatalf("clause for %q = %q, want %q", to, clause, wantClause)
			}
			if len(args) != len(wantClauseSources) {
				t.Fatalf("clause for %q has %d args, want %d", to, len(args), len(wantClauseSources))
			}
			for i, source := range wantClauseSources {
				if args[i] != any(string(source)) {
					t.Fatalf("clause for %q arg %d = %v, want %q", to, i, args[i], source)
				}
			}
			for i := 0; i < 50; i++ {
				clause2, args2 := vaultSetMoveClause(to)
				if clause2 != clause || !reflect.DeepEqual(args2, args) {
					t.Fatalf("clause for %q is not deterministic: %q/%v then %q/%v",
						to, clause, args, clause2, args2)
				}
			}
		})
	}

	clause, args := vaultSetMoveClause(VaultSetState("bogus"))
	if clause != "1 = 0" || len(args) != 0 {
		t.Fatalf("clause for an unknown target = %q/%v, want \"1 = 0\"/none", clause, args)
	}
}

// TestVaultSetActivationSourcesDeriveFromTable asserts the operator-only guard
// is the table's sources for active minus the exported transition's sources,
// rather than a second hard-coded list. It also pins the one edge that
// difference leaves today: needs_attention.
func TestVaultSetActivationSourcesDeriveFromTable(t *testing.T) {
	admitted := make(map[VaultSetState]bool)
	for _, from := range vaultSetTransitionSources(VaultSetActive) {
		admitted[from] = true
	}
	var want []VaultSetState
	for _, from := range vaultSetSources(VaultSetActive) {
		if !admitted[from] {
			want = append(want, from)
		}
	}
	if got := vaultSetActivationSources(); !reflect.DeepEqual(got, want) {
		t.Fatalf("vaultSetActivationSources() = %v, want %v (table minus transition)", got, want)
	}
	if !reflect.DeepEqual(want, []VaultSetState{VaultSetNeedsAttention}) {
		t.Fatalf("operator-only sources = %v, want exactly needs_attention", want)
	}

	clause, args := vaultSetStateClause(vaultSetActivationSources())
	if clause != "state IN (?)" || len(args) != 1 || args[0] != any(string(VaultSetNeedsAttention)) {
		t.Fatalf("activation clause = %q/%v, want state IN (?)/[needs_attention]", clause, args)
	}
}

// TestVaultSetMarkAttentionSourcesDeriveFromTable asserts the reason-carrying
// guard is the table's sources for needs_attention minus the exported
// transition's sources, so only MarkVaultSetNeedsAttention can enter that state.
func TestVaultSetMarkAttentionSourcesDeriveFromTable(t *testing.T) {
	if got := vaultSetTransitionSources(VaultSetNeedsAttention); len(got) != 0 {
		t.Fatalf("exported transition still admits a path into needs_attention: %v", got)
	}
	clause, args := vaultSetMoveClause(VaultSetNeedsAttention)
	if clause != "1 = 0" || len(args) != 0 {
		t.Fatalf("exported needs_attention clause = %q/%v, want \"1 = 0\"/none", clause, args)
	}
	if got := vaultSetMarkAttentionSources(); !reflect.DeepEqual(got,
		[]VaultSetState{VaultSetInstalling, VaultSetRetiring}) {
		t.Fatalf("mark-only sources = %v, want installing then retiring", got)
	}
	clause, args = vaultSetStateClause(vaultSetMarkAttentionSources())
	if clause != "state IN (?, ?)" || len(args) != 2 ||
		args[0] != any(string(VaultSetInstalling)) || args[1] != any(string(VaultSetRetiring)) {
		t.Fatalf("mark clause = %q/%v, want state IN (?, ?)/[installing retiring]", clause, args)
	}
}

// mustCreateVaultSet creates a set or fails the test.
func mustCreateVaultSet(t *testing.T, st *Store, c VaultSetCreate) VaultSetRecord {
	t.Helper()
	rec, err := st.CreateVaultSet(context.Background(), c)
	if err != nil {
		t.Fatalf("CreateVaultSet(%q): %v", c.GroupUUID, err)
	}
	return rec
}

// forceVaultSetState rewrites a set's state directly so a transition can start
// from a state CreateVaultSet does not produce.
func forceVaultSetState(t *testing.T, st *Store, id int64, state VaultSetState) {
	t.Helper()
	if _, err := st.DB.Exec(
		`UPDATE vault_sets SET state = ? WHERE id = ?`, string(state), id); err != nil {
		t.Fatalf("force vault set %d state %q: %v", id, state, err)
	}
}

// insertVaultSetMember attaches one audio_tracks row to setID. The tests seed
// membership directly with a raw insert.
func insertVaultSetMember(t *testing.T, st *Store, setID, mediaID int64, season, episode *int, lang, variant string) int64 {
	t.Helper()
	tag := fmt.Sprintf("%d-%s-%s", setID, lang, variant)
	res, err := st.DB.Exec(`
		INSERT INTO audio_tracks
		    (vault_media_id, season_number, episode_number, group_uuid, lang_iso2,
		     variant, file_path, sha256, codec, channels, channel_count, set_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'eac3', '2.0', 2, ?)`,
		mediaID, season, episode, fmt.Sprintf("group-%s", tag), lang, variant,
		"/vault/"+tag+".mka", "sha-"+tag, setID)
	if err != nil {
		t.Fatalf("insert member %s of set %d: %v", tag, setID, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("member id of set %d: %v", setID, err)
	}
	return id
}

// TestCreateVaultSetStatesAndReads pins creation: only active and installing
// are legal, reads find the set by id and group, and the listing returns it.
func TestCreateVaultSetStatesAndReads(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()

	mediaID := newVaultMedia(t, st.DB, "Create", "/vault/Create")
	season, episode := 2, 5

	active := mustCreateVaultSet(t, st, VaultSetCreate{
		GroupUUID:     "create-active",
		VaultMediaID:  mediaID,
		SeasonNumber:  &season,
		EpisodeNumber: &episode,
		DonorLabel:    "Donor A",
	})
	if active.State != VaultSetActive {
		t.Errorf("state of an empty-state create = %q, want active", active.State)
	}
	if active.SeasonNumber == nil || *active.SeasonNumber != 2 ||
		active.EpisodeNumber == nil || *active.EpisodeNumber != 5 {
		t.Errorf("season/episode = %v/%v, want 2/5", active.SeasonNumber, active.EpisodeNumber)
	}
	if active.DonorLabel != "Donor A" || active.VaultMediaID != mediaID {
		t.Errorf("record = %+v", active)
	}

	installing := mustCreateVaultSet(t, st, VaultSetCreate{
		GroupUUID:    "create-installing",
		VaultMediaID: mediaID,
		State:        VaultSetInstalling,
	})
	if installing.State != VaultSetInstalling {
		t.Errorf("state = %q, want installing", installing.State)
	}
	if installing.SeasonNumber != nil || installing.EpisodeNumber != nil {
		t.Errorf("movie season/episode = %v/%v, want nil/nil",
			installing.SeasonNumber, installing.EpisodeNumber)
	}

	for _, bad := range []VaultSetState{
		VaultSetRetiring, VaultSetSuperseded, VaultSetNeedsAttention,
	} {
		if _, err := st.CreateVaultSet(ctx, VaultSetCreate{
			GroupUUID:    "create-" + string(bad),
			VaultMediaID: mediaID,
			State:        bad,
		}); err == nil {
			t.Errorf("CreateVaultSet in %q succeeded, want an error", bad)
		}
	}
	if _, err := st.CreateVaultSet(ctx, VaultSetCreate{
		GroupUUID: "create-active", VaultMediaID: mediaID,
	}); err == nil {
		t.Error("CreateVaultSet with a duplicate group_uuid succeeded, want an error")
	}
	if _, err := st.CreateVaultSet(ctx, VaultSetCreate{
		GroupUUID: "", VaultMediaID: mediaID,
	}); err == nil {
		t.Error("CreateVaultSet without a group_uuid succeeded, want an error")
	}
	if _, err := st.CreateVaultSet(ctx, VaultSetCreate{
		GroupUUID: "create-no-media",
	}); err == nil {
		t.Error("CreateVaultSet without a media id succeeded, want an error")
	}

	byID, ok, err := st.VaultSetByID(ctx, active.ID)
	if err != nil || !ok {
		t.Fatalf("VaultSetByID(%d) = %v/%v, want found", active.ID, ok, err)
	}
	if byID.GroupUUID != "create-active" {
		t.Errorf("VaultSetByID group = %q, want create-active", byID.GroupUUID)
	}
	if _, ok, err := st.VaultSetByID(ctx, 424242); err != nil || ok {
		t.Errorf("VaultSetByID(unknown) = %v/%v, want false/nil", ok, err)
	}

	byGroup, ok, err := st.VaultSetByGroupUUID(ctx, "create-installing")
	if err != nil || !ok {
		t.Fatalf("VaultSetByGroupUUID = %v/%v, want found", ok, err)
	}
	if byGroup.ID != installing.ID {
		t.Errorf("VaultSetByGroupUUID id = %d, want %d", byGroup.ID, installing.ID)
	}
	if _, ok, err := st.VaultSetByGroupUUID(ctx, "missing-group"); err != nil || ok {
		t.Errorf("VaultSetByGroupUUID(unknown) = %v/%v, want false/nil", ok, err)
	}

	sets, err := st.ListVaultSets(ctx)
	if err != nil {
		t.Fatalf("ListVaultSets: %v", err)
	}
	if len(sets) != 2 {
		t.Fatalf("ListVaultSets returned %d sets, want 2", len(sets))
	}
}

// TestVaultSetTransitionMatrix is the guarded write matrix: TransitionVaultSet
// moves a set only from a source the exported event admits, reports found=false
// otherwise, and leaves a refused row where it was.
func TestVaultSetTransitionMatrix(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	mediaID := newVaultMedia(t, st.DB, "Matrix", "/vault/Matrix")

	for _, from := range allVaultSetStates() {
		for _, to := range allVaultSetStates() {
			if to == VaultSetInstalling {
				// Creation is the only way into installing; the table declares
				// no incoming move, covered by the explicit error below.
				continue
			}
			t.Run(string(from)+"_to_"+string(to), func(t *testing.T) {
				rec := mustCreateVaultSet(t, st, VaultSetCreate{
					GroupUUID:    "matrix-" + string(from) + "-" + string(to),
					VaultMediaID: mediaID,
				})
				forceVaultSetState(t, st, rec.ID, from)

				if to == VaultSetNeedsAttention {
					// Only MarkVaultSetNeedsAttention enters needs_attention; the
					// exported transition has no admitted source for it.
					moved, err := st.TransitionVaultSet(ctx, rec.ID, to)
					if moved || !errors.Is(err, ErrVaultSetState) {
						t.Fatalf("TransitionVaultSet(%q -> %q) = %v/%v, want false/ErrVaultSetState",
							from, to, moved, err)
					}
					if after, _, _ := st.VaultSetByID(ctx, rec.ID); after.State != from {
						t.Fatalf("state after refused %q -> %q = %q, want %q",
							from, to, after.State, from)
					}
					return
				}

				want := vaultSetTransitionAdmits(from, to)
				moved, err := st.TransitionVaultSet(ctx, rec.ID, to)
				if err != nil {
					t.Fatalf("TransitionVaultSet(%q -> %q): %v", from, to, err)
				}
				if moved != want {
					t.Fatalf("TransitionVaultSet(%q -> %q) = %v, want %v", from, to, moved, want)
				}
				after, ok, err := st.VaultSetByID(ctx, rec.ID)
				if err != nil || !ok {
					t.Fatalf("VaultSetByID(%d) = %v/%v", rec.ID, ok, err)
				}
				wantState := from
				if want {
					wantState = to
				}
				if after.State != wantState {
					t.Errorf("state after %q -> %q = %q, want %q", from, to, after.State, wantState)
				}
				if want && to == VaultSetSuperseded && after.RetiredAt == "" {
					t.Errorf("superseded set %d has an empty retired_at", rec.ID)
				}
			})
		}
	}

	// An unknown id is a not-found, distinct from a known row whose state
	// refuses the move; undeclared targets are a state error.
	if moved, err := st.TransitionVaultSet(ctx, 424242, VaultSetRetiring); moved ||
		!errors.Is(err, ErrVaultSetNotFound) {
		t.Fatalf("TransitionVaultSet(unknown id) = %v/%v, want false/ErrVaultSetNotFound", moved, err)
	}
	rec := mustCreateVaultSet(t, st, VaultSetCreate{
		GroupUUID: "matrix-bogus-target", VaultMediaID: mediaID,
	})
	if _, err := st.TransitionVaultSet(ctx, rec.ID, VaultSetState("bogus")); !errors.Is(err, ErrVaultSetState) {
		t.Fatalf("TransitionVaultSet(bogus target) error = %v, want ErrVaultSetState", err)
	}
	if _, err := st.TransitionVaultSet(ctx, rec.ID, VaultSetInstalling); !errors.Is(err, ErrVaultSetState) {
		t.Fatalf("TransitionVaultSet(installing target) error = %v, want ErrVaultSetState", err)
	}
}

// TestTransitionVaultSetSupersededRefusesMembers pins the guard the partial
// unique member index forces: a set with a member cannot become superseded, and
// a drained one can. The typed error names the count.
func TestTransitionVaultSetSupersededRefusesMembers(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	mediaID := newVaultMedia(t, st.DB, "Supersede", "/vault/Supersede")

	rec := mustCreateVaultSet(t, st, VaultSetCreate{
		GroupUUID: "supersede-member", VaultMediaID: mediaID,
	})
	insertVaultSetMember(t, st, rec.ID, mediaID, nil, nil, "pl", "dubbing")

	moved, err := st.TransitionVaultSet(ctx, rec.ID, VaultSetSuperseded)
	if err == nil || moved {
		t.Fatalf("TransitionVaultSet(superseded with a member) = %v/%v, want false/error", moved, err)
	}
	if !errors.Is(err, ErrVaultSetNotEmpty) {
		t.Errorf("error = %v, want ErrVaultSetNotEmpty", err)
	}
	if !strings.Contains(err.Error(), "1 member") {
		t.Errorf("error = %q, want it to name 1 member", err)
	}
	after, _, err := st.VaultSetByID(ctx, rec.ID)
	if err != nil {
		t.Fatalf("VaultSetByID: %v", err)
	}
	if after.State != VaultSetActive {
		t.Errorf("state after a refused supersede = %q, want active", after.State)
	}

	// Once the set is drained the same move is legal and records retirement.
	if _, err := st.DB.Exec(`DELETE FROM audio_tracks WHERE set_id = ?`, rec.ID); err != nil {
		t.Fatalf("drain set: %v", err)
	}
	moved, err = st.TransitionVaultSet(ctx, rec.ID, VaultSetSuperseded)
	if err != nil || !moved {
		t.Fatalf("TransitionVaultSet(drained set) = %v/%v, want true/nil", moved, err)
	}
	after, _, err = st.VaultSetByID(ctx, rec.ID)
	if err != nil {
		t.Fatalf("VaultSetByID: %v", err)
	}
	if after.State != VaultSetSuperseded || after.RetiredAt == "" {
		t.Errorf("drained set = state %q retired_at %q, want superseded with a timestamp",
			after.State, after.RetiredAt)
	}
}

// TestActivateVaultSet is the operator re-admission edge: members that now share
// the set's title/episode are accepted, a crossing member is refused with the
// count, and the exported transition can never write needs_attention -> active.
func TestActivateVaultSet(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	mediaID := newVaultMedia(t, st.DB, "Activate", "/vault/Activate")
	otherMediaID := newVaultMedia(t, st.DB, "Activate Other", "/vault/ActivateOther")
	season, episode := 1, 1

	// A satisfied set: both members sit on the set's own title and episode.
	ok := mustCreateVaultSet(t, st, VaultSetCreate{
		GroupUUID: "activate-ok", VaultMediaID: mediaID,
		SeasonNumber: &season, EpisodeNumber: &episode,
	})
	forceVaultSetState(t, st, ok.ID, VaultSetNeedsAttention)
	insertVaultSetMember(t, st, ok.ID, mediaID, &season, &episode, "pl", "dubbing")
	insertVaultSetMember(t, st, ok.ID, mediaID, &season, &episode, "en", "standard")

	// The exported transition must not reach the operator edge.
	if moved, err := st.TransitionVaultSet(ctx, ok.ID, VaultSetActive); err != nil || moved {
		t.Fatalf("TransitionVaultSet(needs_attention -> active) = %v/%v, want false/nil", moved, err)
	}
	if after, _, _ := st.VaultSetByID(ctx, ok.ID); after.State != VaultSetNeedsAttention {
		t.Fatalf("state after the refused bare move = %q, want needs_attention", after.State)
	}

	// Evidence is required, and the reconciliation kind is not implemented yet.
	if _, err := st.ActivateVaultSet(ctx, ok.ID, VaultSetActivationEvidence{}); err == nil {
		t.Error("ActivateVaultSet without evidence succeeded, want an error")
	}
	if _, err := st.ActivateVaultSet(ctx, ok.ID, VaultSetActivationEvidence{Kind: VaultSetActivationUpgradeProven}); err == nil {
		t.Error("ActivateVaultSet(upgrade-proven) succeeded, want a P4a refusal")
	}

	// Detail records why the set left active; re-admission clears it in the
	// same guarded UPDATE.
	if _, err := st.DB.Exec(`UPDATE vault_sets SET detail = 'mixed group' WHERE id = ?`, ok.ID); err != nil {
		t.Fatalf("seed detail: %v", err)
	}

	moved, err := st.ActivateVaultSet(ctx, ok.ID, VaultSetActivationEvidence{Kind: VaultSetActivationMembersReconciled})
	if err != nil || !moved {
		t.Fatalf("ActivateVaultSet(satisfied) = %v/%v, want true/nil", moved, err)
	}
	if after, _, _ := st.VaultSetByID(ctx, ok.ID); after.State != VaultSetActive {
		t.Errorf("state after activation = %q, want active", after.State)
	}
	if after, _, _ := st.VaultSetByID(ctx, ok.ID); after.Detail != "" {
		t.Errorf("detail after activation = %q, want cleared", after.Detail)
	}

	// A needs_attention set with no members has nothing to reconcile: the
	// evidence check would be vacuous, so activation is refused.
	empty := mustCreateVaultSet(t, st, VaultSetCreate{
		GroupUUID: "activate-empty", VaultMediaID: mediaID,
	})
	forceVaultSetState(t, st, empty.ID, VaultSetNeedsAttention)
	if moved, err := st.ActivateVaultSet(ctx, empty.ID, VaultSetActivationEvidence{Kind: VaultSetActivationMembersReconciled}); err == nil || moved {
		t.Errorf("ActivateVaultSet(no members) = %v/%v, want false/error", moved, err)
	} else if !errors.Is(err, ErrVaultSetEmpty) {
		t.Errorf("ActivateVaultSet(no members) error = %v, want ErrVaultSetEmpty", err)
	}
	if after, _, _ := st.VaultSetByID(ctx, empty.ID); after.State != VaultSetNeedsAttention {
		t.Errorf("state after empty activation = %q, want needs_attention", after.State)
	}

	// A crossing set: one member is on another title, so evidence is refused.
	crossing := mustCreateVaultSet(t, st, VaultSetCreate{
		GroupUUID: "activate-crossing", VaultMediaID: mediaID,
		SeasonNumber: &season, EpisodeNumber: &episode,
	})
	forceVaultSetState(t, st, crossing.ID, VaultSetNeedsAttention)
	insertVaultSetMember(t, st, crossing.ID, otherMediaID, &season, &episode, "pl", "lektor")

	moved, err = st.ActivateVaultSet(ctx, crossing.ID, VaultSetActivationEvidence{Kind: VaultSetActivationMembersReconciled})
	if err == nil || moved {
		t.Fatalf("ActivateVaultSet(crossing) = %v/%v, want false/error", moved, err)
	}
	if !errors.Is(err, ErrVaultSetCrossesScope) {
		t.Errorf("error = %v, want ErrVaultSetCrossesScope", err)
	}
	if !strings.Contains(err.Error(), "1 member") {
		t.Errorf("error = %q, want it to name 1 crossing member", err)
	}
	if after, _, _ := st.VaultSetByID(ctx, crossing.ID); after.State != VaultSetNeedsAttention {
		t.Errorf("state after refused activation = %q, want needs_attention", after.State)
	}

	// Only a needs_attention row is re-admitted; an active one is found=false.
	active := mustCreateVaultSet(t, st, VaultSetCreate{
		GroupUUID: "activate-already", VaultMediaID: mediaID,
	})
	if moved, err := st.ActivateVaultSet(ctx, active.ID, VaultSetActivationEvidence{Kind: VaultSetActivationMembersReconciled}); err != nil || moved {
		t.Errorf("ActivateVaultSet(active set) = %v/%v, want false/nil", moved, err)
	}
	if moved, err := st.ActivateVaultSet(ctx, 424242, VaultSetActivationEvidence{Kind: VaultSetActivationMembersReconciled}); err != nil || moved {
		t.Errorf("ActivateVaultSet(unknown) = %v/%v, want false/nil", moved, err)
	}
}

// TestMarkVaultSetNeedsAttention pins the reason-carrying path into
// needs_attention: a blank reason is refused with ErrVaultSetReasonRequired, both
// declared sources record state and detail in one write, and a state the table
// does not admit or an unknown id is refused without a write.
func TestMarkVaultSetNeedsAttention(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	mediaID := newVaultMedia(t, st.DB, "Mark Attention", "/vault/MarkAttention")

	// A blank or whitespace-only reason proves nothing, so the row is untouched.
	for i, reason := range []string{"", "   ", "\t\n"} {
		rec := mustCreateVaultSet(t, st, VaultSetCreate{
			GroupUUID:    fmt.Sprintf("mark-blank-%d", i),
			VaultMediaID: mediaID, State: VaultSetInstalling,
		})
		if err := st.MarkVaultSetNeedsAttention(ctx, rec.ID, reason); !errors.Is(err, ErrVaultSetReasonRequired) {
			t.Errorf("MarkVaultSetNeedsAttention(reason=%q) error = %v, want ErrVaultSetReasonRequired",
				reason, err)
		}
		after, _, err := st.VaultSetByID(ctx, rec.ID)
		if err != nil {
			t.Fatalf("VaultSetByID: %v", err)
		}
		if after.State != VaultSetInstalling || after.Detail != "" {
			t.Errorf("set after a blank reason = state %q detail %q, want installing/empty",
				after.State, after.Detail)
		}
	}

	// A declared source (installing -> needs_attention) records both fields.
	rec := mustCreateVaultSet(t, st, VaultSetCreate{
		GroupUUID: "mark-reason", VaultMediaID: mediaID, State: VaultSetInstalling,
	})
	const reason = "reconciliation could not prove the interrupted upgrade"
	if err := st.MarkVaultSetNeedsAttention(ctx, rec.ID, reason); err != nil {
		t.Fatalf("MarkVaultSetNeedsAttention: %v", err)
	}
	after, ok, err := st.VaultSetByID(ctx, rec.ID)
	if err != nil || !ok {
		t.Fatalf("VaultSetByID(%d) = %v/%v", rec.ID, ok, err)
	}
	if after.State != VaultSetNeedsAttention {
		t.Errorf("state after marking = %q, want needs_attention", after.State)
	}
	if after.Detail != reason {
		t.Errorf("detail after marking = %q, want %q", after.Detail, reason)
	}

	// The other declared source (retiring -> needs_attention) is admitted too.
	retiring := mustCreateVaultSet(t, st, VaultSetCreate{
		GroupUUID: "mark-retiring", VaultMediaID: mediaID,
	})
	forceVaultSetState(t, st, retiring.ID, VaultSetRetiring)
	if err := st.MarkVaultSetNeedsAttention(ctx, retiring.ID, "upgrade failed unprovably"); err != nil {
		t.Fatalf("MarkVaultSetNeedsAttention(retiring): %v", err)
	}
	if after, _, _ := st.VaultSetByID(ctx, retiring.ID); after.State != VaultSetNeedsAttention ||
		after.Detail != "upgrade failed unprovably" {
		t.Errorf("retiring mark = state %q detail %q, want needs_attention/detail",
			after.State, after.Detail)
	}

	// The move is still table-guarded: active has no edge to needs_attention.
	active := mustCreateVaultSet(t, st, VaultSetCreate{
		GroupUUID: "mark-active", VaultMediaID: mediaID,
	})
	if err := st.MarkVaultSetNeedsAttention(ctx, active.ID, "should be refused"); !errors.Is(err, ErrVaultSetState) {
		t.Errorf("MarkVaultSetNeedsAttention(active) error = %v, want ErrVaultSetState", err)
	}
	after, _, err = st.VaultSetByID(ctx, active.ID)
	if err != nil {
		t.Fatalf("VaultSetByID: %v", err)
	}
	if after.State != VaultSetActive || after.Detail != "" {
		t.Errorf("set after a refused mark = state %q detail %q, want active/empty",
			after.State, after.Detail)
	}

	// Terminal superseded is refused too, and an unknown row is a not-found
	// distinct from a known row the table refuses.
	superseded := mustCreateVaultSet(t, st, VaultSetCreate{
		GroupUUID: "mark-superseded", VaultMediaID: mediaID,
	})
	forceVaultSetState(t, st, superseded.ID, VaultSetSuperseded)
	if err := st.MarkVaultSetNeedsAttention(ctx, superseded.ID, "should be refused"); !errors.Is(err, ErrVaultSetState) {
		t.Errorf("MarkVaultSetNeedsAttention(superseded) error = %v, want ErrVaultSetState", err)
	}
	if after, _, err := st.VaultSetByID(ctx, superseded.ID); err != nil {
		t.Fatalf("VaultSetByID: %v", err)
	} else if after.State != VaultSetSuperseded {
		t.Errorf("superseded set after a refused mark = %q, want superseded", after.State)
	}
	if err := st.MarkVaultSetNeedsAttention(ctx, 424242, "unknown"); !errors.Is(err, ErrVaultSetNotFound) {
		t.Errorf("MarkVaultSetNeedsAttention(unknown) error = %v, want ErrVaultSetNotFound", err)
	}
}

// TestTransitionVaultSetNeedsAttentionReason pins the writer itself: entering
// needs_attention with a blank reason returns ErrVaultSetReasonRequired and
// writes nothing, so a stale detail cannot survive under the new state. A
// non-blank reason always records itself, overwriting the stale detail.
func TestTransitionVaultSetNeedsAttentionReason(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	mediaID := newVaultMedia(t, st.DB, "Mark Writer", "/vault/MarkWriter")
	rec := mustCreateVaultSet(t, st, VaultSetCreate{
		GroupUUID: "mark-writer", VaultMediaID: mediaID, State: VaultSetInstalling,
	})
	if _, err := st.DB.Exec(`UPDATE vault_sets SET detail = 'stale' WHERE id = ?`, rec.ID); err != nil {
		t.Fatalf("seed detail: %v", err)
	}
	clause, guardArgs := vaultSetStateClause(vaultSetMarkAttentionSources())

	for _, reason := range []string{"", "   ", "\t\n"} {
		moved, err := st.transitionVaultSet(ctx, st.DB, rec.ID, VaultSetNeedsAttention,
			reason, clause, guardArgs)
		if moved || !errors.Is(err, ErrVaultSetReasonRequired) {
			t.Errorf("transitionVaultSet(reason=%q) = %v/%v, want false/ErrVaultSetReasonRequired",
				reason, moved, err)
		}
		after, ok, err := st.VaultSetByID(ctx, rec.ID)
		if err != nil || !ok {
			t.Fatalf("VaultSetByID(%d) = %v/%v", rec.ID, ok, err)
		}
		if after.State != VaultSetInstalling || after.Detail != "stale" {
			t.Errorf("set after blank reason = state %q detail %q, want installing/stale",
				after.State, after.Detail)
		}
	}

	moved, err := st.transitionVaultSet(ctx, st.DB, rec.ID, VaultSetNeedsAttention,
		"proven by rerun", clause, guardArgs)
	if err != nil || !moved {
		t.Fatalf("transitionVaultSet(valid reason) = %v/%v, want true/nil", moved, err)
	}
	after, _, err := st.VaultSetByID(ctx, rec.ID)
	if err != nil {
		t.Fatalf("VaultSetByID: %v", err)
	}
	if after.State != VaultSetNeedsAttention || after.Detail != "proven by rerun" {
		t.Errorf("set after valid reason = state %q detail %q, want needs_attention/proven by rerun",
			after.State, after.Detail)
	}
}

// TestVaultSetMemberOwner pins the all-state lookup P2 will call: a member key
// is found in a superseded set, a legacy set_id NULL row is not an owner, and
// the typed error names the language, variant and owning set.
func TestVaultSetMemberOwner(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	mediaID := newVaultMedia(t, st.DB, "Owner", "/vault/Owner")
	season, episode := 3, 4

	active := mustCreateVaultSet(t, st, VaultSetCreate{
		GroupUUID: "owner-active", VaultMediaID: mediaID,
	})
	insertVaultSetMember(t, st, active.ID, mediaID, &season, &episode, "pl", "dubbing")

	superseded := mustCreateVaultSet(t, st, VaultSetCreate{
		GroupUUID: "owner-superseded", VaultMediaID: mediaID,
	})
	forceVaultSetState(t, st, superseded.ID, VaultSetSuperseded)
	insertVaultSetMember(t, st, superseded.ID, mediaID, &season, &episode, "en", "standard")

	key := VaultSetMemberKey{
		VaultMediaID: mediaID, SeasonNumber: &season, EpisodeNumber: &episode,
		LangISO2: "pl", Variant: "dubbing",
	}
	owner, found, err := st.VaultSetMemberOwner(ctx, key)
	if err != nil || !found {
		t.Fatalf("VaultSetMemberOwner(active key) = %v/%v, want found", found, err)
	}
	if owner.ID != active.ID {
		t.Errorf("owner id = %d, want %d", owner.ID, active.ID)
	}

	// Superseded sets still own their keys: the index covers every set state.
	key.LangISO2, key.Variant = "en", "standard"
	owner, found, err = st.VaultSetMemberOwner(ctx, key)
	if err != nil || !found {
		t.Fatalf("VaultSetMemberOwner(superseded key) = %v/%v, want found", found, err)
	}
	if owner.ID != superseded.ID || owner.State != VaultSetSuperseded {
		t.Errorf("owner = id %d state %q, want %d/superseded", owner.ID, owner.State, superseded.ID)
	}

	// A legacy row (set_id NULL) is outside the index: it never owns a key.
	key.LangISO2, key.Variant = "ja", "standard"
	if _, err := st.DB.Exec(`
		INSERT INTO audio_tracks
		    (vault_media_id, season_number, episode_number, group_uuid, lang_iso2,
		     variant, file_path, sha256, codec, channels, channel_count)
		VALUES (?, ?, ?, 'legacy-group', 'ja', 'standard',
		        '/vault/legacy-ja.mka', 'sha-legacy-ja', 'eac3', '2.0', 2)`,
		mediaID, season, episode); err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}
	if owner, found, err := st.VaultSetMemberOwner(ctx, key); err != nil || found {
		t.Errorf("VaultSetMemberOwner(legacy row) = %+v/%v/%v, want false/nil", owner, found, err)
	}

	// A free key is found=false.
	key.LangISO2, key.Variant = "ko", "standard"
	if _, found, err := st.VaultSetMemberOwner(ctx, key); err != nil || found {
		t.Errorf("VaultSetMemberOwner(free key) = %v/%v, want false/nil", found, err)
	}

	// The common movie key is NULL/NULL: a movie member is found by a NULL key
	// and a season key must not fall through to it.
	movieMediaID := newVaultMedia(t, st.DB, "Owner Movie", "/vault/OwnerMovie")
	movie := mustCreateVaultSet(t, st, VaultSetCreate{
		GroupUUID: "owner-movie", VaultMediaID: movieMediaID,
	})
	insertVaultSetMember(t, st, movie.ID, movieMediaID, nil, nil, "pl", "dubbing")

	movieKey := VaultSetMemberKey{VaultMediaID: movieMediaID, LangISO2: "pl", Variant: "dubbing"}
	owner, found, err = st.VaultSetMemberOwner(ctx, movieKey)
	if err != nil || !found {
		t.Fatalf("VaultSetMemberOwner(NULL/NULL movie key) = %v/%v, want found", found, err)
	}
	if owner.ID != movie.ID {
		t.Errorf("movie owner id = %d, want %d", owner.ID, movie.ID)
	}
	seasonOne := 1
	movieKey.SeasonNumber = &seasonOne
	if _, found, err := st.VaultSetMemberOwner(ctx, movieKey); err != nil || found {
		t.Errorf("VaultSetMemberOwner(season=1 over a NULL member) = %v/%v, want false/nil", found, err)
	}

	err = VaultSetMemberExistsError(
		VaultSetMemberKey{LangISO2: "pl", Variant: "dubbing"}, active.ID)
	if !errors.Is(err, ErrVaultSetMemberExists) {
		t.Errorf("wrapped error = %v, want ErrVaultSetMemberExists", err)
	}
	if !strings.Contains(err.Error(), "pl/dubbing") || !strings.Contains(err.Error(), fmt.Sprint(active.ID)) {
		t.Errorf("wrapped error = %q, want it to name pl/dubbing and set %d", err, active.ID)
	}
}

// TestVaultSetMembersAndTrackSetID pins the read-only exposure of set_id: a
// recorded track starts with no set, membership is visible on VaultTrackByID,
// ListVaultTracks and VaultSetMembers once a set owns it, and the record
// scanner carries the same value.
func TestVaultSetMembersAndTrackSetID(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()

	mediaID, err := st.EnsureVaultMedia(ctx, VaultMediaRecord{
		MediaType: "movie", Title: "Set ID", FolderPath: "/vault/SetID",
	})
	if err != nil {
		t.Fatalf("EnsureVaultMedia: %v", err)
	}
	trackID, err := st.RecordVaultTrack(ctx, VaultTrackRecord{
		VaultMediaID: mediaID, GroupUUID: "setid-group", LangISO2: "pl",
		Variant: "dubbing", FilePath: "/vault/SetID.pl.mka", SHA256: "sha-setid",
		Codec: "eac3", Channels: "2.0", ChannelCount: 2,
	})
	if err != nil {
		t.Fatalf("RecordVaultTrack: %v", err)
	}

	rec, found, err := st.VaultTrackByID(ctx, trackID)
	if err != nil || !found {
		t.Fatalf("VaultTrackByID = %v/%v", found, err)
	}
	if rec.SetID != 0 {
		t.Errorf("SetID after RecordVaultTrack = %d, want 0 for a record inserted without a set", rec.SetID)
	}

	set := mustCreateVaultSet(t, st, VaultSetCreate{
		GroupUUID: "setid-group", VaultMediaID: mediaID,
	})
	if _, err := st.DB.Exec(`UPDATE audio_tracks SET set_id = ? WHERE id = ?`, set.ID, trackID); err != nil {
		t.Fatalf("attach track to set: %v", err)
	}

	rec, found, err = st.VaultTrackByID(ctx, trackID)
	if err != nil || !found {
		t.Fatalf("VaultTrackByID after attach = %v/%v", found, err)
	}
	if rec.SetID != set.ID {
		t.Errorf("VaultTrackByID SetID = %d, want %d", rec.SetID, set.ID)
	}

	members, err := st.VaultSetMembers(ctx, set.ID)
	if err != nil {
		t.Fatalf("VaultSetMembers: %v", err)
	}
	if len(members) != 1 || members[0].ID != trackID || members[0].SetID != set.ID {
		t.Errorf("VaultSetMembers = %+v, want the one attached track", members)
	}
	if none, err := st.VaultSetMembers(ctx, 424242); err != nil || len(none) != 0 {
		t.Errorf("VaultSetMembers(unknown) = %v/%v, want empty/nil", none, err)
	}

	listing, err := st.ListVaultTracks(ctx)
	if err != nil {
		t.Fatalf("ListVaultTracks: %v", err)
	}
	if len(listing) != 1 || listing[0].SetID != set.ID {
		t.Errorf("ListVaultTracks SetID = %+v, want %d", listing, set.ID)
	}
}

// TestActivateVaultSetTransactionRefusesCrossingAttach proves the evidence
// count and the state write share one transaction, deterministically. A
// package-level hook commits a crossing member between the count and the
// guarded write, on a second connection. Two separate autocommit statements
// (the old shape) would then write active over a set that now holds a crossing
// member, so `moved` would be true and the test fails. The transaction instead
// fails its stale-snapshot write: the committed member is invisible to its read
// snapshot, and SQLite refuses to upgrade it. Either an error or a
// needs_attention row is safe; active with the crossing member is not.
//
// The interleaving is reachable because the crossing member commits through a
// separate Open handle, so st's SetMaxOpenConns(1) only serializes st's own
// connection, not the concurrent writer.
func TestActivateVaultSetTransactionRefusesCrossingAttach(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	// A second handle owns a separate connection pool, so its write is a real
	// concurrent connection rather than a serialized one from st's pool.
	other, err := Open(dir)
	if err != nil {
		t.Fatalf("Open second handle: %v", err)
	}
	t.Cleanup(func() { _ = other.Close() })
	ctx := context.Background()

	mediaID := newVaultMedia(t, st.DB, "Activation TX", "/vault/ActivationTX")
	crossMediaID := newVaultMedia(t, st.DB, "Activation TX Other", "/vault/ActivationTXOther")
	season, episode := 1, 3
	set := mustCreateVaultSet(t, st, VaultSetCreate{
		GroupUUID: "activate-tx", VaultMediaID: mediaID,
		SeasonNumber: &season, EpisodeNumber: &episode,
	})
	forceVaultSetState(t, st, set.ID, VaultSetNeedsAttention)
	insertVaultSetMember(t, st, set.ID, mediaID, &season, &episode, "pl", "dubbing")

	conn, err := other.DB.Conn(ctx)
	if err != nil {
		t.Fatalf("second connection: %v", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatalf("begin immediate on second connection: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `
		INSERT INTO audio_tracks
		    (vault_media_id, season_number, episode_number, group_uuid, lang_iso2,
		     variant, file_path, sha256, codec, channels, channel_count, set_id)
		VALUES (?, ?, ?, 'activate-tx-other', 'en', 'standard',
		        '/vault/activate-tx-other.mka', 'sha-activate-tx-other',
		        'eac3', '2.0', 2, ?)`,
		crossMediaID, season, episode, set.ID); err != nil {
		t.Fatalf("uncommitted crossing member: %v", err)
	}

	// Commit the crossing attach exactly between the evidence count and the
	// guarded write, with no sleep or goroutine: the hook runs synchronously
	// inside ActivateVaultSet.
	var commitErr error
	vaultSetActivationBeforeWrite = func() {
		_, commitErr = conn.ExecContext(context.Background(), "COMMIT")
	}
	t.Cleanup(func() { vaultSetActivationBeforeWrite = nil })

	moved, activateErr := st.ActivateVaultSet(ctx, set.ID,
		VaultSetActivationEvidence{Kind: VaultSetActivationMembersReconciled})
	if commitErr != nil {
		t.Fatalf("commit crossing attach: %v", commitErr)
	}
	if moved {
		t.Fatalf("ActivateVaultSet moved to active with a crossing member attached (err=%v)", activateErr)
	}
	if activateErr == nil {
		t.Fatalf("ActivateVaultSet accepted stale evidence without an error; " +
			"the snapshot write should have failed")
	}
	after, ok, err := st.VaultSetByID(ctx, set.ID)
	if err != nil || !ok {
		t.Fatalf("VaultSetByID(%d) = %v/%v", set.ID, ok, err)
	}
	if after.State != VaultSetNeedsAttention {
		t.Errorf("state after a concurrent crossing attach = %q, want needs_attention", after.State)
	}
}

// TestVaultSetMixedDimensions pins the read-only mixed computation: a set is
// mixed exactly when its attached members disagree on one of the five donor
// dimensions, and the report names the dimensions in declaration order. Season
// and episode compare like the migration's COALESCE(..., -1) predicate, so nil
// and 0 are different values while nil matches nil.
func TestVaultSetMixedDimensions(t *testing.T) {
	intp := func(v int) *int { return &v }
	equal := func() VaultTrackRecord {
		return VaultTrackRecord{
			VaultMediaID:      7,
			SeasonNumber:      intp(1),
			EpisodeNumber:     intp(2),
			ImportQueueID:     11,
			SourceReleaseName: "donor-a",
			LangISO2:          "pl",
			Variant:           "dubbing",
		}
	}
	cases := []struct {
		name   string
		mutate func(*VaultTrackRecord)
		want   []string
	}{
		{name: "all equal", mutate: func(*VaultTrackRecord) {}, want: nil},
		{name: "language and variant do not count", mutate: func(m *VaultTrackRecord) {
			m.LangISO2, m.Variant = "en", "standard"
		}, want: nil},
		{name: "import queue", mutate: func(m *VaultTrackRecord) { m.ImportQueueID = 12 },
			want: []string{"import_queue_id"}},
		{name: "source release", mutate: func(m *VaultTrackRecord) { m.SourceReleaseName = "donor-b" },
			want: []string{"source_release_name"}},
		{name: "vault media", mutate: func(m *VaultTrackRecord) { m.VaultMediaID = 8 },
			want: []string{"vault_media_id"}},
		{name: "season", mutate: func(m *VaultTrackRecord) { m.SeasonNumber = intp(2) },
			want: []string{"season_number"}},
		{name: "episode", mutate: func(m *VaultTrackRecord) { m.EpisodeNumber = intp(3) },
			want: []string{"episode_number"}},
		{name: "nil season differs from zero", mutate: func(m *VaultTrackRecord) { m.SeasonNumber = intp(0) },
			want: []string{"season_number"}},
		{name: "declaration order", mutate: func(m *VaultTrackRecord) {
			m.VaultMediaID, m.SeasonNumber = 8, intp(2)
		}, want: []string{"vault_media_id", "season_number"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			first, second := equal(), equal()
			tc.mutate(&second)
			got := VaultSetMixedDimensions([]VaultTrackRecord{first, second})
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("VaultSetMixedDimensions = %v, want %v", got, tc.want)
			}
		})
	}

	if got := VaultSetMixedDimensions(nil); got != nil {
		t.Errorf("VaultSetMixedDimensions(nil) = %v, want nil", got)
	}
	if got := VaultSetMixedDimensions([]VaultTrackRecord{equal()}); got != nil {
		t.Errorf("VaultSetMixedDimensions(one member) = %v, want nil", got)
	}
	// Nil season/episode matches nil: two movies are not mixed just because
	// they have no season. (A nil-vs-value pair is covered by the table.)
	movies := []VaultTrackRecord{{VaultMediaID: 7}, {VaultMediaID: 7}}
	if got := VaultSetMixedDimensions(movies); got != nil {
		t.Errorf("VaultSetMixedDimensions(two movies) = %v, want nil", got)
	}
}

// TestVaultSetListingsReportMembersAndMixed pins the read-only set listing: each
// set carries its members, a mixed set names the disagreeing dimension, and an
// all-equal set is not mixed.
func TestVaultSetListingsReportMembersAndMixed(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()

	mediaID := newVaultMedia(t, st.DB, "Mixed Listing", "/vault/MixedListing")
	season, episode := 1, 2

	mixed := mustCreateVaultSet(t, st, VaultSetCreate{
		GroupUUID: "mixed-listing", VaultMediaID: mediaID,
		SeasonNumber: &season, EpisodeNumber: &episode, DonorLabel: "Donor A",
	})
	insertVaultSetMember(t, st, mixed.ID, mediaID, &season, &episode, "pl", "dubbing")
	otherSeason := 2
	insertVaultSetMember(t, st, mixed.ID, mediaID, &otherSeason, &episode, "en", "standard")

	cleanSeason, cleanEpisode := 3, 4
	clean := mustCreateVaultSet(t, st, VaultSetCreate{
		GroupUUID: "clean-listing", VaultMediaID: mediaID,
		SeasonNumber: &cleanSeason, EpisodeNumber: &cleanEpisode, DonorLabel: "Donor B",
	})
	insertVaultSetMember(t, st, clean.ID, mediaID, &cleanSeason, &cleanEpisode, "pl", "dubbing")
	insertVaultSetMember(t, st, clean.ID, mediaID, &cleanSeason, &cleanEpisode, "en", "dubbing")

	listings, err := st.ListVaultSetListings(ctx)
	if err != nil {
		t.Fatalf("ListVaultSetListings: %v", err)
	}
	byGroup := map[string]VaultSetListing{}
	for _, listing := range listings {
		byGroup[listing.Set.GroupUUID] = listing
	}
	if len(byGroup) != 2 {
		t.Fatalf("ListVaultSetListings = %d sets, want 2", len(byGroup))
	}

	mixedListing, ok := byGroup["mixed-listing"]
	if !ok {
		t.Fatalf("mixed set missing from %+v", listings)
	}
	if len(mixedListing.Members) != 2 {
		t.Errorf("mixed members = %d, want 2", len(mixedListing.Members))
	}
	if want := []string{"season_number"}; !reflect.DeepEqual(mixedListing.MixedDimensions, want) {
		t.Errorf("mixed dimensions = %v, want %v", mixedListing.MixedDimensions, want)
	}

	cleanListing, ok := byGroup["clean-listing"]
	if !ok {
		t.Fatalf("clean set missing from %+v", listings)
	}
	if len(cleanListing.Members) != 2 {
		t.Errorf("clean members = %d, want 2", len(cleanListing.Members))
	}
	if len(cleanListing.MixedDimensions) != 0 {
		t.Errorf("clean dimensions = %v, want none", cleanListing.MixedDimensions)
	}
	if cleanListing.MixedGroupConflict {
		t.Errorf("clean set reported a mixed_group conflict: %+v", cleanListing)
	}
}

// TestVaultSetListingsMovieNullCoordinates pins the LEFT JOIN against a set with
// no episode. A movie's season_number and episode_number are NULL, so the join
// must scan them as absent and the COALESCE(-1) ordering must still run. A
// numbered set on the same media must sort after it, the movie's two members
// must appear exactly once (the join must not fan them into duplicates), and the
// numbered set must be unaffected.
func TestVaultSetListingsMovieNullCoordinates(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()

	mediaID := newVaultMedia(t, st.DB, "Null Listing", "/vault/NullListing")

	movie := mustCreateVaultSet(t, st, VaultSetCreate{
		GroupUUID: "movie-listing", VaultMediaID: mediaID, DonorLabel: "Donor M",
	})
	plID := insertVaultSetMember(t, st, movie.ID, mediaID, nil, nil, "pl", "dubbing")
	enID := insertVaultSetMember(t, st, movie.ID, mediaID, nil, nil, "en", "standard")

	season, episode := 1, 2
	episodeSet := mustCreateVaultSet(t, st, VaultSetCreate{
		GroupUUID: "episode-listing", VaultMediaID: mediaID,
		SeasonNumber: &season, EpisodeNumber: &episode, DonorLabel: "Donor E",
	})
	insertVaultSetMember(t, st, episodeSet.ID, mediaID, &season, &episode, "pl", "dubbing")

	listings, err := st.ListVaultSetListings(ctx)
	if err != nil {
		t.Fatalf("ListVaultSetListings: %v", err)
	}
	if len(listings) != 2 {
		t.Fatalf("ListVaultSetListings = %d sets, want the movie and episode sets: %+v",
			len(listings), listings)
	}
	// NULL season coalesces to -1, so the movie set sorts before season 1 on the
	// same media.
	if listings[0].Set.ID != movie.ID {
		t.Errorf("first set = %d, want the movie set %d", listings[0].Set.ID, movie.ID)
	}
	if listings[1].Set.ID != episodeSet.ID {
		t.Errorf("second set = %d, want the episode set %d", listings[1].Set.ID, episodeSet.ID)
	}

	movieListing := listings[0]
	if movieListing.Set.SeasonNumber != nil || movieListing.Set.EpisodeNumber != nil {
		t.Errorf("movie set coordinates = %v/%v, want nil/nil",
			movieListing.Set.SeasonNumber, movieListing.Set.EpisodeNumber)
	}
	if len(movieListing.Members) != 2 {
		t.Errorf("movie members = %d, want 2", len(movieListing.Members))
	}
	seen := map[int64]int{}
	for _, member := range movieListing.Members {
		seen[member.ID]++
		if member.SeasonNumber != nil || member.EpisodeNumber != nil {
			t.Errorf("movie member %d coordinates = %v/%v, want nil/nil",
				member.ID, member.SeasonNumber, member.EpisodeNumber)
		}
		if member.SetID != movie.ID {
			t.Errorf("movie member %d set = %d, want %d", member.ID, member.SetID, movie.ID)
		}
	}
	if len(seen) != 2 || seen[plID] != 1 || seen[enID] != 1 {
		t.Errorf("movie members = %v, want %d and %d exactly once", seen, plID, enID)
	}
	if len(movieListing.MixedDimensions) != 0 {
		t.Errorf("movie dimensions = %v, want none", movieListing.MixedDimensions)
	}

	episodeListing := listings[1]
	if episodeListing.Set.SeasonNumber == nil || *episodeListing.Set.SeasonNumber != season {
		t.Errorf("episode set season = %v, want %d", episodeListing.Set.SeasonNumber, season)
	}
	if episodeListing.Set.EpisodeNumber == nil || *episodeListing.Set.EpisodeNumber != episode {
		t.Errorf("episode set episode = %v, want %d", episodeListing.Set.EpisodeNumber, episode)
	}
	if len(episodeListing.Members) != 1 || episodeListing.Members[0].VaultMediaID != mediaID {
		t.Errorf("episode members = %+v, want the one seeded member", episodeListing.Members)
	}
	if len(episodeListing.MixedDimensions) != 0 {
		t.Errorf("episode dimensions = %v, want none", episodeListing.MixedDimensions)
	}
}

// TestVaultSetListingsFoldUnresolvedMixedGroupConflicts pins the case attached
// members cannot show: a set whose members all agree is still mixed when an
// unresolved mixed_group conflict names its group, because the backfill counted
// a detached duplicate. A resolved conflict and a member-less set stay quiet,
// and a member-less set still appears in the listing.
func TestVaultSetListingsFoldUnresolvedMixedGroupConflicts(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()

	mediaID := newVaultMedia(t, st.DB, "Conflict Listing", "/vault/ConflictListing")
	season, episode := 1, 2

	conflicted := mustCreateVaultSet(t, st, VaultSetCreate{
		GroupUUID: "conflict-listing", VaultMediaID: mediaID,
		SeasonNumber: &season, EpisodeNumber: &episode,
	})
	insertVaultSetMember(t, st, conflicted.ID, mediaID, &season, &episode, "pl", "dubbing")
	insertVaultSetMember(t, st, conflicted.ID, mediaID, &season, &episode, "en", "dubbing")

	resolvedSeason, resolvedEpisode := 3, 4
	resolved := mustCreateVaultSet(t, st, VaultSetCreate{
		GroupUUID: "resolved-listing", VaultMediaID: mediaID,
		SeasonNumber: &resolvedSeason, EpisodeNumber: &resolvedEpisode,
	})
	insertVaultSetMember(t, st, resolved.ID, mediaID, &resolvedSeason, &resolvedEpisode, "pl", "dubbing")
	insertVaultSetMember(t, st, resolved.ID, mediaID, &resolvedSeason, &resolvedEpisode, "en", "dubbing")

	emptySeason, emptyEpisode := 5, 6
	empty := mustCreateVaultSet(t, st, VaultSetCreate{
		GroupUUID: "empty-listing", VaultMediaID: mediaID,
		SeasonNumber: &emptySeason, EpisodeNumber: &emptyEpisode,
	})

	if _, err := st.DB.Exec(`
		INSERT INTO vault_set_conflicts
		    (kind, vault_media_id, season_number, episode_number, group_uuid, detail)
		VALUES ('mixed_group', ?, ?, ?, 'conflict-listing',
		        'pre-0017 group spans more than one title or episode')`,
		mediaID, season, episode); err != nil {
		t.Fatalf("insert unresolved mixed conflict: %v", err)
	}
	if _, err := st.DB.Exec(`
		INSERT INTO vault_set_conflicts
		    (kind, vault_media_id, season_number, episode_number, group_uuid,
		     detail, resolved_at)
		VALUES ('mixed_group', ?, ?, ?, 'resolved-listing',
		        'pre-0017 group spans two releases', CURRENT_TIMESTAMP)`,
		mediaID, resolvedSeason, resolvedEpisode); err != nil {
		t.Fatalf("insert resolved mixed conflict: %v", err)
	}

	listings, err := st.ListVaultSetListings(ctx)
	if err != nil {
		t.Fatalf("ListVaultSetListings: %v", err)
	}
	byGroup := map[string]VaultSetListing{}
	for _, listing := range listings {
		byGroup[listing.Set.GroupUUID] = listing
	}
	if len(byGroup) != 3 {
		t.Fatalf("ListVaultSetListings = %d sets, want the conflicted, resolved and empty sets: %+v",
			len(byGroup), listings)
	}

	conflictListing, ok := byGroup["conflict-listing"]
	if !ok {
		t.Fatalf("conflicted set missing from %+v", listings)
	}
	if !conflictListing.MixedGroupConflict {
		t.Errorf("mixed_group conflict not folded in: %+v", conflictListing)
	}
	if len(conflictListing.MixedDimensions) != 0 {
		t.Errorf("attached members should agree, dimensions = %v", conflictListing.MixedDimensions)
	}
	if len(conflictListing.Members) != 2 {
		t.Errorf("members = %d, want the 2 attached rows", len(conflictListing.Members))
	}

	resolvedListing, ok := byGroup["resolved-listing"]
	if !ok {
		t.Fatalf("resolved set missing from %+v", listings)
	}
	if resolvedListing.MixedGroupConflict {
		t.Errorf("a resolved conflict marked the set mixed: %+v", resolvedListing)
	}

	emptyListing, ok := byGroup["empty-listing"]
	if !ok {
		t.Fatalf("member-less set missing from the join: %+v", listings)
	}
	if emptyListing.Set.ID != empty.ID || len(emptyListing.Members) != 0 {
		t.Errorf("member-less set = %+v, want the empty set with no members", emptyListing)
	}
}

// TestVaultSetConflictsAndLegacyRows pins the other half of the report: a
// detached pre-0017 row is returned as a legacy track (never as an invented
// set), and a conflict row joins the file path its track still holds.
func TestVaultSetConflictsAndLegacyRows(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()

	mediaID := newVaultMedia(t, st.DB, "Legacy Report", "/vault/LegacyReport")
	season, episode := 1, 2
	set := mustCreateVaultSet(t, st, VaultSetCreate{
		GroupUUID: "legacy-report", VaultMediaID: mediaID,
		SeasonNumber: &season, EpisodeNumber: &episode,
	})
	insertVaultSetMember(t, st, set.ID, mediaID, &season, &episode, "pl", "dubbing")

	loser, err := st.RecordVaultTrack(ctx, VaultTrackRecord{
		VaultMediaID: mediaID, SeasonNumber: &season, EpisodeNumber: &episode,
		GroupUUID: "legacy-report", LangISO2: "pl", Variant: "dubbing",
		FilePath: "/vault/LegacyReport/legacy.pl.mka", SHA256: "sha-legacy",
		Codec: "eac3", Channels: "2.0", ChannelCount: 2,
	})
	if err != nil {
		t.Fatalf("RecordVaultTrack: %v", err)
	}
	if _, err := st.DB.Exec(`
		INSERT INTO vault_set_conflicts
		    (kind, vault_media_id, season_number, episode_number, lang_iso2,
		     variant, group_uuid, track_id, detail)
		VALUES ('duplicate_member', ?, ?, ?, 'pl', 'dubbing', 'legacy-report', ?,
		        'pre-0017 duplicate member')`,
		mediaID, season, episode, loser); err != nil {
		t.Fatalf("insert duplicate conflict: %v", err)
	}
	if _, err := st.DB.Exec(`
		INSERT INTO vault_set_conflicts
		    (kind, vault_media_id, season_number, episode_number, group_uuid, detail)
		VALUES ('mixed_group', ?, ?, ?, 'legacy-report', 'pre-0017 group spans two releases')`,
		mediaID, season, episode); err != nil {
		t.Fatalf("insert mixed conflict: %v", err)
	}

	legacy, err := st.ListLegacyVaultTracks(ctx)
	if err != nil {
		t.Fatalf("ListLegacyVaultTracks: %v", err)
	}
	if len(legacy) != 1 || legacy[0].ID != loser {
		t.Errorf("legacy tracks = %+v, want the one detached row %d", legacy, loser)
	}

	conflicts, err := st.ListVaultSetConflicts(ctx)
	if err != nil {
		t.Fatalf("ListVaultSetConflicts: %v", err)
	}
	if len(conflicts) != 2 {
		t.Fatalf("conflicts = %d, want 2", len(conflicts))
	}
	var duplicate, mixed VaultSetConflictRecord
	for _, conflict := range conflicts {
		switch conflict.Kind {
		case "duplicate_member":
			duplicate = conflict
		case "mixed_group":
			mixed = conflict
		}
	}
	if duplicate.TrackID != loser || duplicate.FilePath != "/vault/LegacyReport/legacy.pl.mka" {
		t.Errorf("duplicate conflict = %+v, want track %d and its file path", duplicate, loser)
	}
	if duplicate.LangISO2 != "pl" || duplicate.Variant != "dubbing" {
		t.Errorf("duplicate member key = %q/%q", duplicate.LangISO2, duplicate.Variant)
	}
	if mixed.TrackID != 0 || mixed.FilePath != "" {
		t.Errorf("mixed_group conflict = %+v, want no track and no path", mixed)
	}
}

// TestVaultSetMembersAndSiblingsCarryRole pins both shared member readers: a
// reference member's role and provenance survive vaultMemberColumns and
// SiblingVaultTracks. A reader that omits a column leaves the field zero and
// silently defeats the mux guard.
func TestVaultSetMembersAndSiblingsCarryRole(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	mediaID := newVaultMedia(t, st.DB, "Members", "/vault/Members")

	set := mustCreateVaultSet(t, st, VaultSetCreate{
		GroupUUID: "members-group", VaultMediaID: mediaID,
	})
	insert := func(lang, role string, sourceCodec string, sourceCount int) int64 {
		t.Helper()
		res, err := st.DB.Exec(`
			INSERT INTO audio_tracks
			    (vault_media_id, group_uuid, lang_iso2, variant, file_path, sha256,
			     codec, channels, channel_count, set_id, track_role, source_codec,
			     source_channel_count)
			VALUES (?, 'members-group', ?, 'standard', ?, ?, 'opus', '2.0', 2, ?, ?, ?, ?)`,
			mediaID, lang, "/vault/members."+lang+".mka", "sha-"+lang, set.ID,
			role, nullableText(sourceCodec), nullableInt(sourceCount))
		if err != nil {
			t.Fatalf("insert %s member: %v", lang, err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			t.Fatalf("member %s id: %v", lang, err)
		}
		return id
	}
	targetID := insert("pl", "archival", "", 0)
	referenceID := insert("en", "reference", "pcm_s16le", 6)

	members, err := st.VaultSetMembers(ctx, set.ID)
	if err != nil {
		t.Fatalf("VaultSetMembers: %v", err)
	}
	if len(members) != 2 {
		t.Fatalf("members = %d, want 2", len(members))
	}
	byID := make(map[int64]VaultTrackRecord, len(members))
	for _, member := range members {
		byID[member.ID] = member
	}
	if got := byID[targetID]; got.TrackRole != TrackRoleArchival ||
		got.SourceCodec != "" || got.SourceChannelCount != 0 {
		t.Errorf("archival member = %q/%q/%d, want archival/empty",
			got.TrackRole, got.SourceCodec, got.SourceChannelCount)
	}
	if got := byID[referenceID]; got.TrackRole != TrackRoleReference ||
		got.SourceCodec != "pcm_s16le" || got.SourceChannelCount != 6 {
		t.Errorf("reference member = %q/%q/%d, want reference/pcm_s16le/6",
			got.TrackRole, got.SourceCodec, got.SourceChannelCount)
	}

	siblings, err := st.SiblingVaultTracks(ctx, set.ID, targetID)
	if err != nil {
		t.Fatalf("SiblingVaultTracks: %v", err)
	}
	if len(siblings) != 1 || siblings[0].ID != referenceID {
		t.Fatalf("siblings = %+v, want just the reference member", siblings)
	}
	if got := siblings[0]; got.TrackRole != TrackRoleReference ||
		got.SourceCodec != "pcm_s16le" || got.SourceChannelCount != 6 {
		t.Errorf("sibling reference = %q/%q/%d, want reference/pcm_s16le/6",
			got.TrackRole, got.SourceCodec, got.SourceChannelCount)
	}
}
