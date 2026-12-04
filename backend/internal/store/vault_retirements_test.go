package store

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

// seedRetirementMember creates a media row, a set and one member, returning the
// ids and digest a retirement needs.
func seedRetirementMember(t *testing.T, st *Store, lang, variant string) (mediaID, setID, trackID int64, sha string) {
	t.Helper()
	ctx := context.Background()
	mediaID = newVaultMedia(t, st.DB, "Retire "+lang, "/vault/Retire "+lang)
	set := mustCreateVaultSet(t, st, VaultSetCreate{
		GroupUUID:    "retire-" + lang + "-" + variant,
		VaultMediaID: mediaID,
	})
	sha = "sha-" + lang + "-" + variant
	trackID, err := st.RecordVaultTrack(ctx, VaultTrackRecord{
		VaultMediaID: mediaID,
		GroupUUID:    set.GroupUUID,
		LangISO2:     lang,
		LangISO3:     lang,
		Variant:      variant,
		FilePath:     "Retire." + lang + ".mka",
		SHA256:       sha,
		Codec:        "eac3",
		Channels:     "2.0",
		ChannelCount: 2,
		SetID:        set.ID,
	})
	if err != nil {
		t.Fatalf("RecordVaultTrack: %v", err)
	}
	return mediaID, set.ID, trackID, sha
}

// TestRetireVaultTrackWritesAuditAndDeletesMember covers the happy path: one
// audit row is complete, the member row is gone, and the audit's track_id is
// NULL because the foreign key nulls it in the same transaction (the identity
// fields and both paths carry the history after that).
func TestRetireVaultTrackWritesAuditAndDeletesMember(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()

	mediaID, setID, trackID, sha := seedRetirementMember(t, st, "pl", "standard")
	rec := VaultRetirementRecord{
		SetID:        setID,
		TrackID:      trackID,
		VaultMediaID: mediaID,
		LangISO2:     "pl",
		Variant:      "standard",
		FilePath:     "Retire.pl.mka",
		TrashPath:    ".trash/20261204T120000Z-1-deadbeef-Retire.pl.mka",
		SHA256:       sha,
		Reason:       "the replacement set does not supply Polish",
		Actor:        "alice",
	}
	if err := st.RetireVaultTrack(ctx, rec); err != nil {
		t.Fatalf("RetireVaultTrack: %v", err)
	}

	var (
		gotSetID, gotMediaID int64
		gotTrackID           sql.NullInt64
		gotLang, gotVariant  string
		gotFile, gotTrash    string
		gotSHA, gotReason    string
		gotActor, gotRetired string
	)
	err = st.DB.QueryRow(`
		SELECT COALESCE(set_id, 0), track_id, vault_media_id, lang_iso2, variant,
		       file_path, trash_path, sha256, reason, COALESCE(actor, ''),
		       CAST(retired_at AS TEXT)
		  FROM vault_retirements`).
		Scan(&gotSetID, &gotTrackID, &gotMediaID, &gotLang, &gotVariant,
			&gotFile, &gotTrash, &gotSHA, &gotReason, &gotActor, &gotRetired)
	if err != nil {
		t.Fatalf("read vault_retirements: %v", err)
	}
	if gotSetID != setID || gotMediaID != mediaID || gotLang != "pl" ||
		gotVariant != "standard" || gotFile != rec.FilePath || gotTrash != rec.TrashPath ||
		gotSHA != sha || gotReason != rec.Reason || gotActor != "alice" || gotRetired == "" {
		t.Errorf("retirement row = (%d, %d, %q, %q, %q, %q, %q, %q, %q, %q)",
			gotSetID, gotMediaID, gotLang, gotVariant, gotFile, gotTrash, gotSHA, gotReason, gotActor, gotRetired)
	}
	if gotTrackID.Valid {
		t.Errorf("retirement track_id = %d, want NULL after the member row was deleted", gotTrackID.Int64)
	}

	var tracks int
	if err := st.DB.QueryRow(`SELECT count(*) FROM audio_tracks WHERE id = ?`, trackID).Scan(&tracks); err != nil {
		t.Fatalf("count retired track: %v", err)
	}
	if tracks != 0 {
		t.Errorf("audio_tracks rows for the retired id = %d, want 0", tracks)
	}
}

// TestRetireVaultTrackRefusesBlankReason proves the reason is required and that
// a refusal writes no audit row and keeps the member.
func TestRetireVaultTrackRefusesBlankReason(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()

	mediaID, setID, trackID, sha := seedRetirementMember(t, st, "pl", "standard")
	err = st.RetireVaultTrack(ctx, VaultRetirementRecord{
		SetID: setID, TrackID: trackID, VaultMediaID: mediaID,
		LangISO2: "pl", Variant: "standard",
		FilePath: "Retire.pl.mka", TrashPath: ".trash/20261204T120000Z-1-deadbeef-Retire.pl.mka",
		SHA256: sha, Reason: "   ",
	})
	if !errors.Is(err, ErrVaultRetirementReasonRequired) {
		t.Fatalf("RetireVaultTrack(blank reason) = %v, want ErrVaultRetirementReasonRequired", err)
	}
	assertRetirementRefused(t, st, trackID)
}

// TestRetireVaultTrackGuardsTheDigest proves the insert and delete are atomic:
// an audit row prepared against a different digest is rolled back with the
// member left in place.
func TestRetireVaultTrackGuardsTheDigest(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()

	mediaID, setID, trackID, _ := seedRetirementMember(t, st, "pl", "standard")
	err = st.RetireVaultTrack(ctx, VaultRetirementRecord{
		SetID: setID, TrackID: trackID, VaultMediaID: mediaID,
		LangISO2: "pl", Variant: "standard",
		FilePath: "Retire.pl.mka", TrashPath: ".trash/20261204T120000Z-1-deadbeef-Retire.pl.mka",
		SHA256: "a-different-digest", Reason: "operator removed the set",
	})
	if !errors.Is(err, ErrVaultRetirementTrackChanged) {
		t.Fatalf("RetireVaultTrack(stale digest) = %v, want ErrVaultRetirementTrackChanged", err)
	}
	assertRetirementRefused(t, st, trackID)
}

// TestRetireVaultTrackRefusesAMemberMovedToAnotherSet proves the delete is
// guarded by the set the audit was prepared against: moving set_id without
// changing the digest must not let a stale retirement delete the member from
// its new set while recording the old one.
func TestRetireVaultTrackRefusesAMemberMovedToAnotherSet(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()

	mediaID, setID, trackID, sha := seedRetirementMember(t, st, "pl", "standard")
	moved := mustCreateVaultSet(t, st, VaultSetCreate{
		GroupUUID:    "moved-pl-standard",
		VaultMediaID: mediaID,
	})
	if _, err := st.DB.Exec(
		`UPDATE audio_tracks SET set_id = ? WHERE id = ?`, moved.ID, trackID); err != nil {
		t.Fatalf("move member to another set: %v", err)
	}

	err = st.RetireVaultTrack(ctx, VaultRetirementRecord{
		SetID: setID, TrackID: trackID, VaultMediaID: mediaID,
		LangISO2: "pl", Variant: "standard",
		FilePath: "Retire.pl.mka", TrashPath: ".trash/20261204T120000Z-1-deadbeef-Retire.pl.mka",
		SHA256: sha, Reason: "operator removed the set",
	})
	if !errors.Is(err, ErrVaultRetirementTrackChanged) {
		t.Fatalf("RetireVaultTrack(moved set) = %v, want ErrVaultRetirementTrackChanged", err)
	}
	assertRetirementRefused(t, st, trackID)
	var gotSet sql.NullInt64
	if err := st.DB.QueryRow(`SELECT set_id FROM audio_tracks WHERE id = ?`, trackID).Scan(&gotSet); err != nil {
		t.Fatalf("read moved member set: %v", err)
	}
	if !gotSet.Valid || gotSet.Int64 != moved.ID {
		t.Errorf("member set_id = %+v, want the new set %d", gotSet, moved.ID)
	}
}

// TestRetirementExistsByTrashPath proves the lookup that settles an ambiguous
// commit is keyed by the trash path the writer created under its lock for one
// attempt. The name itself is only second-granular, so uniqueness is that
// check-and-link, not the timestamp.
func TestRetirementExistsByTrashPath(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()

	mediaID, setID, trackID, sha := seedRetirementMember(t, st, "pl", "standard")
	const trash = ".trash/20261204T120000Z-1-deadbeef-Retire.pl.mka"

	exists, err := st.RetirementExistsByTrashPath(ctx, trash)
	if err != nil {
		t.Fatalf("RetirementExistsByTrashPath(before): %v", err)
	}
	if exists {
		t.Fatal("RetirementExistsByTrashPath(before) = true, want false")
	}

	if err := st.RetireVaultTrack(ctx, VaultRetirementRecord{
		SetID: setID, TrackID: trackID, VaultMediaID: mediaID,
		LangISO2: "pl", Variant: "standard",
		FilePath: "Retire.pl.mka", TrashPath: trash,
		SHA256: sha, Reason: "operator removed the set",
	}); err != nil {
		t.Fatalf("RetireVaultTrack: %v", err)
	}

	exists, err = st.RetirementExistsByTrashPath(ctx, trash)
	if err != nil || !exists {
		t.Fatalf("RetirementExistsByTrashPath(after) = (%v, %v), want (true, nil)", exists, err)
	}
	exists, err = st.RetirementExistsByTrashPath(ctx, ".trash/another-attempt.mka")
	if err != nil || exists {
		t.Fatalf("RetirementExistsByTrashPath(other) = (%v, %v), want (false, nil)", exists, err)
	}
}

func assertRetirementRefused(t *testing.T, st *Store, trackID int64) {
	t.Helper()
	var audits, tracks int
	if err := st.DB.QueryRow(`SELECT count(*) FROM vault_retirements`).Scan(&audits); err != nil {
		t.Fatalf("count retirements: %v", err)
	}
	if err := st.DB.QueryRow(`SELECT count(*) FROM audio_tracks WHERE id = ?`, trackID).Scan(&tracks); err != nil {
		t.Fatalf("count track: %v", err)
	}
	if audits != 0 || tracks != 1 {
		t.Errorf("after a refused retirement: %d audit row(s), %d track row(s), want 0/1", audits, tracks)
	}
}
