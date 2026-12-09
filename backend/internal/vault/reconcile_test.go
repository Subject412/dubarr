package vault

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/store"
)

// prepareReplacement writes a prepared audit row for an already archived track,
// as if the writer had died before the swap finished.
func (h *harness) prepareReplacement(t *testing.T, entry *Entry, trashRel, newSHA, detail string) int64 {
	t.Helper()
	mediaID, err := h.db.EnsureVaultMedia(h.ctx, movieMedia())
	if err != nil {
		t.Fatalf("EnsureVaultMedia: %v", err)
	}
	finalRel, err := filepath.Rel(h.vault, entry.Path)
	if err != nil {
		t.Fatalf("relative final path: %v", err)
	}
	id, err := h.db.CreateVaultReplacement(h.ctx, store.VaultReplacementRecord{
		TrackID:      entry.ID,
		VaultMediaID: mediaID,
		LangISO2:     "pl",
		FinalPath:    finalRel,
		TrashPath:    trashRel,
		OldSHA256:    entry.SHA256,
		NewSHA256:    newSHA,
		Status:       store.VaultReplacementPrepared,
		StartedAt:    time.Now().UTC(),
		Detail:       detail,
	})
	if err != nil {
		t.Fatalf("CreateVaultReplacement: %v", err)
	}
	return id
}

func replacementStatus(t *testing.T, h *harness, id int64) (store.VaultReplacementRecord, bool) {
	t.Helper()
	rec, found, err := h.db.VaultReplacementByID(h.ctx, id)
	if err != nil {
		t.Fatalf("VaultReplacementByID: %v", err)
	}
	return rec, found
}

func newReplacementDetail(t *testing.T, importQueueID int64) string {
	t.Helper()
	raw, err := json.Marshal(store.VaultReplacementDetail{
		Codec:              "eac3",
		Channels:           "2.0",
		ChannelCount:       2,
		BitrateBPS:         1536000,
		SampleRate:         48000,
		SourceFPS:          23.976,
		DurationMS:         11620,
		SourceReleaseName:  "Better.Release.PL.mkv",
		ImportQueueID:      importQueueID,
		TrackRole:          store.TrackRoleReference,
		SourceCodec:        "flac",
		SourceChannelCount: 8,
	})
	if err != nil {
		t.Fatalf("marshal replacement detail: %v", err)
	}
	return string(raw)
}

// newSetReplacementDetail records the move a whole-set replacement prepared:
// the old set member's digest update plus the target set/group.
func newSetReplacementDetail(t *testing.T, oldSetID int64, target store.VaultSetRecord) string {
	t.Helper()
	raw, err := json.Marshal(store.VaultReplacementDetail{
		Codec:        "eac3",
		Channels:     "2.0",
		ChannelCount: 2,
		BitrateBPS:   1536000,
		SampleRate:   48000,
		DurationMS:   11620,
		OldSetID:     oldSetID,
		NewSetID:     target.ID,
		NewGroupUUID: target.GroupUUID,
	})
	if err != nil {
		t.Fatalf("marshal replacement detail: %v", err)
	}
	return string(raw)
}

func digestOf(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

// TestReconcileReplacementsCompletedWhenFinalHoldsNewBytes is the ordinary boot
// path: the rename happened, only the transaction did not.
func TestReconcileReplacementsCompletedWhenFinalHoldsNewBytes(t *testing.T) {
	h := newHarness(t)
	old := h.archiveOldTrack(t, []byte("old bytes"))
	before, found, err := h.db.VaultTrackByID(h.ctx, old.ID)
	if err != nil || !found {
		t.Fatalf("VaultTrackByID before reconcile = (%+v, %v, %v)", before, found, err)
	}
	newContent := []byte("new bytes in place")
	if err := os.Chmod(old.Path, 0o600); err != nil {
		t.Fatalf("unlock final for the simulation: %v", err)
	}
	if err := os.WriteFile(old.Path, newContent, 0o600); err != nil {
		t.Fatalf("write new final: %v", err)
	}

	id := h.prepareReplacement(t, old, ".trash/20261130T120000Z-1-old.pl.mka", digestOf(newContent), newReplacementDetail(t, 0))
	if err := h.writer.ReconcileReplacements(h.ctx); err != nil {
		t.Fatalf("ReconcileReplacements: %v", err)
	}

	rec, found := replacementStatus(t, h, id)
	if !found || rec.Status != store.VaultReplacementCompleted || rec.FinishedAt.IsZero() {
		t.Fatalf("replacement after reconcile = %+v (found %v), want completed", rec, found)
	}
	track, _, err := h.db.VaultTrackByID(h.ctx, old.ID)
	if err != nil {
		t.Fatalf("VaultTrackByID: %v", err)
	}
	if track.SHA256 != digestOf(newContent) || track.Codec != "eac3" || track.Channels != "2.0" ||
		track.ChannelCount != 2 || track.BitrateBPS != 1536000 || track.DurationMS != 11620 ||
		track.ImportQueueID != 0 {
		t.Errorf("track after reconcile = %+v, want the recorded metadata", track)
	}
	// The prepared detail carries the new donor's role and provenance, so a
	// crash-reconciled replacement does not silently reset a reference row.
	if track.TrackRole != store.TrackRoleReference || track.SourceCodec != "flac" ||
		track.SourceChannelCount != 8 {
		t.Errorf("role after reconcile = (%q, %q, %d), want the recorded (reference, flac, 8)",
			track.TrackRole, track.SourceCodec, track.SourceChannelCount)
	}
	// A zero-value detail is the pre-0017 prepared row: it must preserve the
	// set and group rather than detaching the member.
	if track.SetID != before.SetID || track.GroupUUID != before.GroupUUID {
		t.Errorf("membership after a pre-0017 reconcile = (set %d, group %q), want (set %d, group %q)",
			track.SetID, track.GroupUUID, before.SetID, before.GroupUUID)
	}
	if info, err := os.Stat(old.Path); err != nil || info.Mode().Perm() != 0o444 {
		t.Errorf("final mode after reconcile = %v (err %v), want 0444", info, err)
	}
	// Idempotent: a second boot changes nothing.
	if err := h.writer.ReconcileReplacements(h.ctx); err != nil {
		t.Fatalf("second ReconcileReplacements: %v", err)
	}
	if second, _ := replacementStatus(t, h, id); second.Status != store.VaultReplacementCompleted {
		t.Errorf("second reconcile moved the terminal row to %q", second.Status)
	}
}

// TestReconcileReplacementsMovesTheRowToTheRecordedSet is the crash after the
// rename of a whole-set replacement: the prepared detail carries the new
// set/group, so boot reconciliation finishes both halves of the move.
func TestReconcileReplacementsMovesTheRowToTheRecordedSet(t *testing.T) {
	h := newHarness(t)
	old := h.archiveOldTrack(t, []byte("old bytes"))
	before, _, err := h.db.VaultTrackByID(h.ctx, old.ID)
	if err != nil {
		t.Fatalf("VaultTrackByID: %v", err)
	}
	target := h.newEmptySet(t)

	newContent := []byte("new bytes in place")
	if err := os.Chmod(old.Path, 0o600); err != nil {
		t.Fatalf("unlock final for the simulation: %v", err)
	}
	if err := os.WriteFile(old.Path, newContent, 0o600); err != nil {
		t.Fatalf("write new final: %v", err)
	}
	id := h.prepareReplacement(t, old, ".trash/20261130T120000Z-1-old.pl.mka",
		digestOf(newContent), newSetReplacementDetail(t, before.SetID, target))
	if err := h.writer.ReconcileReplacements(h.ctx); err != nil {
		t.Fatalf("ReconcileReplacements: %v", err)
	}

	rec, _ := replacementStatus(t, h, id)
	if rec.Status != store.VaultReplacementCompleted || rec.FinishedAt.IsZero() {
		t.Fatalf("replacement after reconcile = %+v, want completed", rec)
	}
	track, _, err := h.db.VaultTrackByID(h.ctx, old.ID)
	if err != nil {
		t.Fatalf("VaultTrackByID after reconcile: %v", err)
	}
	if track.SHA256 != digestOf(newContent) || track.SetID != target.ID || track.GroupUUID != target.GroupUUID {
		t.Errorf("track after reconcile = %+v, want new digest in set %d/%q", track, target.ID, target.GroupUUID)
	}
	members, err := h.db.VaultSetMembers(h.ctx, target.ID)
	if err != nil {
		t.Fatalf("VaultSetMembers(target): %v", err)
	}
	if len(members) != 1 || members[0].ID != old.ID {
		t.Errorf("target set members = %+v, want only track %d", members, old.ID)
	}
}

// TestReconcileReplacementRefusedByItsTargetSetNeedsAttention keeps a prepared
// row from being silently retried forever when the target set has since become
// terminal or in-flight: reconciliation records the typed refusal for the
// operator and leaves the member in its old set.
func TestReconcileReplacementRefusedByItsTargetSetNeedsAttention(t *testing.T) {
	h := newHarness(t)
	old := h.archiveOldTrack(t, []byte("old bytes"))
	before, _, err := h.db.VaultTrackByID(h.ctx, old.ID)
	if err != nil {
		t.Fatalf("VaultTrackByID: %v", err)
	}
	target := h.newEmptySet(t)
	if _, err := h.db.TransitionVaultSet(h.ctx, target.ID, store.VaultSetSuperseded); err != nil {
		t.Fatalf("supersede target set: %v", err)
	}

	newContent := []byte("new bytes in place")
	if err := os.Chmod(old.Path, 0o600); err != nil {
		t.Fatalf("unlock final for the simulation: %v", err)
	}
	if err := os.WriteFile(old.Path, newContent, 0o600); err != nil {
		t.Fatalf("write new final: %v", err)
	}
	id := h.prepareReplacement(t, old, ".trash/20261130T120000Z-1-old.pl.mka",
		digestOf(newContent), newSetReplacementDetail(t, before.SetID, target))
	if err := h.writer.ReconcileReplacements(h.ctx); err != nil {
		t.Fatalf("ReconcileReplacements: %v", err)
	}

	rec, _ := replacementStatus(t, h, id)
	if rec.Status != store.VaultReplacementNeedsAttention || rec.Detail == "" {
		t.Fatalf("replacement after reconcile = %+v, want needs_attention with detail", rec)
	}
	track, _, err := h.db.VaultTrackByID(h.ctx, old.ID)
	if err != nil {
		t.Fatalf("VaultTrackByID after reconcile: %v", err)
	}
	if track.SetID != before.SetID || track.GroupUUID != before.GroupUUID {
		t.Errorf("track was stranded in the refusing set: %+v", track)
	}
}

func TestReconcileReplacementsRollsBackWhenFinalHoldsOldBytes(t *testing.T) {
	h := newHarness(t)
	oldContent := []byte("old bytes still at the destination")
	old := h.archiveOldTrack(t, oldContent)

	trashRel := ".trash/20261130T120000Z-1-old.pl.mka"
	trashAbs := filepath.Join(h.vault, filepath.FromSlash(trashRel))
	if err := os.MkdirAll(filepath.Dir(trashAbs), 0o700); err != nil {
		t.Fatalf("create trash dir: %v", err)
	}
	if err := os.Link(old.Path, trashAbs); err != nil {
		t.Fatalf("link old bytes into the trash: %v", err)
	}

	id := h.prepareReplacement(t, old, trashRel, digestOf([]byte("never landed")), newReplacementDetail(t, 0))
	if err := h.writer.ReconcileReplacements(h.ctx); err != nil {
		t.Fatalf("ReconcileReplacements: %v", err)
	}

	rec, _ := replacementStatus(t, h, id)
	if rec.Status != store.VaultReplacementRolledBack || rec.FinishedAt.IsZero() {
		t.Fatalf("replacement after reconcile = %+v, want rolled_back", rec)
	}
	if got, err := os.ReadFile(old.Path); err != nil || !bytes.Equal(got, oldContent) {
		t.Fatalf("final bytes after rollback = %q (err %v), want the old bytes", got, err)
	}
	if _, err := os.Lstat(trashAbs); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("trash link survived the rollback: %v", err)
	}
	if track, _, err := h.db.VaultTrackByID(h.ctx, old.ID); err != nil || track.SHA256 != old.SHA256 {
		t.Errorf("track changed by a rollback: %+v (err %v)", track, err)
	}
}

func TestReconcileReplacementsRestoresMissingFinalFromTrash(t *testing.T) {
	h := newHarness(t)
	oldContent := []byte("old bytes moved aside")
	old := h.archiveOldTrack(t, oldContent)

	trashRel := ".trash/20261130T120000Z-1-old.pl.mka"
	trashAbs := filepath.Join(h.vault, filepath.FromSlash(trashRel))
	if err := os.MkdirAll(filepath.Dir(trashAbs), 0o700); err != nil {
		t.Fatalf("create trash dir: %v", err)
	}
	if err := os.Rename(old.Path, trashAbs); err != nil {
		t.Fatalf("move final aside: %v", err)
	}

	id := h.prepareReplacement(t, old, trashRel, digestOf([]byte("never landed")), newReplacementDetail(t, 0))
	if err := h.writer.ReconcileReplacements(h.ctx); err != nil {
		t.Fatalf("ReconcileReplacements: %v", err)
	}

	rec, _ := replacementStatus(t, h, id)
	if rec.Status != store.VaultReplacementRolledBack {
		t.Fatalf("replacement after reconcile = %+v, want rolled_back", rec)
	}
	if got, err := os.ReadFile(old.Path); err != nil || !bytes.Equal(got, oldContent) {
		t.Fatalf("final bytes after restore = %q (err %v), want the old bytes", got, err)
	}
	if _, err := os.Lstat(trashAbs); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("trash link survived the restore: %v", err)
	}
}

func TestReconcileReplacementsNeedsAttentionOnMissingFinal(t *testing.T) {
	h := newHarness(t)
	old := h.archiveOldTrack(t, []byte("old bytes about to vanish"))

	if err := os.Remove(old.Path); err != nil {
		t.Fatalf("remove final: %v", err)
	}
	id := h.prepareReplacement(t, old, ".trash/20261130T120000Z-1-old.pl.mka", digestOf([]byte("unprovable")), newReplacementDetail(t, 0))
	if err := h.writer.ReconcileReplacements(h.ctx); err != nil {
		t.Fatalf("ReconcileReplacements: %v", err)
	}

	rec, _ := replacementStatus(t, h, id)
	if rec.Status != store.VaultReplacementNeedsAttention {
		t.Fatalf("replacement after reconcile = %+v, want needs_attention", rec)
	}
	if rec.Detail == "" {
		t.Error("needs_attention row has no detail for the operator")
	}
	if _, err := os.Stat(old.Path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("reconciliation created a final file out of nothing: %v", err)
	}
	// Reconciliation never deletes the track row, even when the files cannot be
	// proven.
	track, found, err := h.db.VaultTrackByID(h.ctx, old.ID)
	if err != nil || !found || track.SHA256 != old.SHA256 {
		t.Errorf("track after needs_attention = %+v (found %v, err %v)", track, found, err)
	}
}

// newMissingOldReplacementDetail records a prepared restore whose old file was
// already absent: there is no trash link to restore, so a missing destination is
// a clean rollback rather than needs_attention.
func newMissingOldReplacementDetail(t *testing.T) string {
	t.Helper()
	raw, err := json.Marshal(store.VaultReplacementDetail{
		Codec:              "eac3",
		Channels:           "2.0",
		ChannelCount:       2,
		BitrateBPS:         1536000,
		SampleRate:         48000,
		DurationMS:         11620,
		SourceReleaseName:  "Better.Release.PL.mkv",
		SourceCodec:        "flac",
		SourceChannelCount: 8,
		OldFileMissing:     true,
	})
	if err != nil {
		t.Fatalf("marshal replacement detail: %v", err)
	}
	return string(raw)
}

// TestReconcileReplacementsMissingOldFileRollsBack covers the crash window of a
// restore over an absent file: neither the old bytes nor the new bytes are at
// the destination, and no trash link exists, so the row finishes rolled_back.
func TestReconcileReplacementsMissingOldFileRollsBack(t *testing.T) {
	h := newHarness(t)
	old := h.archiveOldTrack(t, []byte("old bytes removed before the restore"))
	if err := os.Remove(old.Path); err != nil {
		t.Fatalf("remove final: %v", err)
	}

	trashRel := ".trash/20261130T120000Z-1-old.pl.mka"
	id := h.prepareReplacement(t, old, trashRel, digestOf([]byte("never landed")), newMissingOldReplacementDetail(t))
	if err := h.writer.ReconcileReplacements(h.ctx); err != nil {
		t.Fatalf("ReconcileReplacements: %v", err)
	}

	rec, _ := replacementStatus(t, h, id)
	if rec.Status != store.VaultReplacementRolledBack {
		t.Fatalf("replacement after reconcile = %+v, want rolled_back", rec)
	}
	if rec.Detail == "" {
		t.Error("rolled_back row has no detail for the operator")
	}
	if _, err := os.Lstat(old.Path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("reconciliation created a destination out of nothing: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(h.vault, filepath.FromSlash(trashRel))); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("reconciliation claimed a trash entry that never existed: %v", err)
	}
	track, found, err := h.db.VaultTrackByID(h.ctx, old.ID)
	if err != nil || !found || track.SHA256 != old.SHA256 {
		t.Errorf("track after rollback = %+v (found %v, err %v), want the recorded old digest", track, found, err)
	}
}

// TestReconcileReplacementsNeedsAttentionOnIncompleteDetail pins the rule that
// only complete metadata finishes a roll-forward: valid JSON missing codec,
// channels or a positive channel count must not overwrite audio_tracks, while a
// fully populated detail completes normally.
func TestReconcileReplacementsNeedsAttentionOnIncompleteDetail(t *testing.T) {
	cases := []struct {
		name       string
		detail     string
		wantStatus store.VaultReplacementStatus
	}{
		{"empty codec", `{"codec":"","channels":"2.0","channel_count":2}`, store.VaultReplacementNeedsAttention},
		{"empty channels", `{"codec":"aac","channels":"","channel_count":2}`, store.VaultReplacementNeedsAttention},
		{"zero channel count", `{"codec":"aac","channels":"2.0","channel_count":0}`, store.VaultReplacementNeedsAttention},
		{"negative channel count", `{"codec":"aac","channels":"2.0","channel_count":-1}`, store.VaultReplacementNeedsAttention},
		{"complete detail", `{"codec":"aac","channels":"2.0","channel_count":2}`, store.VaultReplacementCompleted},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			old := h.archiveOldTrack(t, []byte("old bytes"))
			newContent := []byte("new bytes in place")
			if err := os.Chmod(old.Path, 0o600); err != nil {
				t.Fatalf("unlock final: %v", err)
			}
			if err := os.WriteFile(old.Path, newContent, 0o600); err != nil {
				t.Fatalf("write new final: %v", err)
			}

			id := h.prepareReplacement(t, old, ".trash/20261130T120000Z-1-old.pl.mka", digestOf(newContent), tc.detail)
			if err := h.writer.ReconcileReplacements(h.ctx); err != nil {
				t.Fatalf("ReconcileReplacements: %v", err)
			}

			rec, _ := replacementStatus(t, h, id)
			if rec.Status != tc.wantStatus {
				t.Fatalf("replacement after reconcile = %+v, want %q", rec, tc.wantStatus)
			}
			track, _, err := h.db.VaultTrackByID(h.ctx, old.ID)
			if err != nil {
				t.Fatalf("VaultTrackByID: %v", err)
			}
			if tc.wantStatus == store.VaultReplacementCompleted {
				if track.SHA256 != digestOf(newContent) || track.Codec != "aac" ||
					track.Channels != "2.0" || track.ChannelCount != 2 {
					t.Errorf("track was not completed from complete detail: %+v", track)
				}
				return
			}
			if track.SHA256 != old.SHA256 || track.Codec != "eac3" ||
				track.Channels != "5.1" || track.ChannelCount != 6 {
				t.Errorf("track was completed from incomplete detail: %+v", track)
			}
		})
	}
}

// TestReconcileReplacementMemberCollisionNeedsAttentionOnce pins the no-retry
// claim: a prepared row whose forward completion would collide with a member key
// the target set already owns becomes needs_attention and is not prepared again,
// so a second boot changes nothing instead of retrying the impossible move
// forever.
func TestReconcileReplacementMemberCollisionNeedsAttentionOnce(t *testing.T) {
	h := newHarness(t)
	old := h.archiveOldTrack(t, []byte("old bytes"))
	before, _, err := h.db.VaultTrackByID(h.ctx, old.ID)
	if err != nil {
		t.Fatalf("VaultTrackByID: %v", err)
	}
	// A pre-0017 legacy row sits outside the member index, so the target set can
	// already own this key without the seed failing on the partial unique index.
	if _, err := h.db.DB.Exec(`UPDATE audio_tracks SET set_id = NULL WHERE id = ?`, old.ID); err != nil {
		t.Fatalf("detach old row: %v", err)
	}
	target := h.newEmptySet(t)
	if _, err := h.db.RecordVaultTrack(h.ctx, store.VaultTrackRecord{
		VaultMediaID:  before.VaultMediaID,
		SeasonNumber:  before.SeasonNumber,
		EpisodeNumber: before.EpisodeNumber,
		GroupUUID:     target.GroupUUID,
		LangISO2:      before.LangISO2,
		Variant:       before.Variant,
		FilePath:      "Target.pl.mka",
		SHA256:        "sha-target",
		Codec:         "eac3",
		Channels:      "5.1",
		ChannelCount:  6,
		SetID:         target.ID,
	}); err != nil {
		t.Fatalf("RecordVaultTrack(target member): %v", err)
	}

	newContent := []byte("new bytes collide with the target member key")
	if err := os.Chmod(old.Path, 0o600); err != nil {
		t.Fatalf("unlock final for the simulation: %v", err)
	}
	if err := os.WriteFile(old.Path, newContent, 0o600); err != nil {
		t.Fatalf("write new final: %v", err)
	}
	id := h.prepareReplacement(t, old, ".trash/20261130T120000Z-1-old.pl.mka",
		digestOf(newContent), newSetReplacementDetail(t, 0, target))

	if err := h.writer.ReconcileReplacements(h.ctx); err != nil {
		t.Fatalf("ReconcileReplacements: %v", err)
	}
	rec, found := replacementStatus(t, h, id)
	if !found || rec.Status != store.VaultReplacementNeedsAttention {
		t.Fatalf("replacement after reconcile = %+v (found %v), want needs_attention", rec, found)
	}
	if rec.Detail == "" {
		t.Error("needs_attention row has no detail for the operator")
	}
	firstDetail, firstFinished := rec.Detail, rec.FinishedAt

	// The member did not move and the target key is still owned by its member.
	track, _, err := h.db.VaultTrackByID(h.ctx, old.ID)
	if err != nil {
		t.Fatalf("VaultTrackByID after reconcile: %v", err)
	}
	if track.SetID != 0 || track.GroupUUID != before.GroupUUID || track.SHA256 != old.SHA256 {
		t.Errorf("track changed by a refused collision completion: %+v", track)
	}
	var prepared int
	if err := h.db.DB.QueryRow(`SELECT count(*) FROM vault_replacements WHERE status = ?`,
		string(store.VaultReplacementPrepared)).Scan(&prepared); err != nil {
		t.Fatalf("count prepared replacements: %v", err)
	}
	if prepared != 0 {
		t.Fatalf("prepared rows = %d, want 0: the collision must not be retried", prepared)
	}

	// A second boot sees no prepared row, so the terminal classification stays.
	if err := h.writer.ReconcileReplacements(h.ctx); err != nil {
		t.Fatalf("second ReconcileReplacements: %v", err)
	}
	again, found := replacementStatus(t, h, id)
	if !found || again.Status != store.VaultReplacementNeedsAttention {
		t.Fatalf("replacement after second reconcile = %+v (found %v), want needs_attention", again, found)
	}
	if again.Detail != firstDetail || !again.FinishedAt.Equal(firstFinished) {
		t.Errorf("second reconcile rewrote the terminal row: detail %q->%q, finished_at %v->%v",
			firstDetail, again.Detail, firstFinished, again.FinishedAt)
	}
	var rows int
	if err := h.db.DB.QueryRow(`SELECT count(*) FROM vault_replacements`).Scan(&rows); err != nil {
		t.Fatalf("count replacements: %v", err)
	}
	if rows != 1 {
		t.Errorf("vault_replacements rows = %d, want the single classified row", rows)
	}
}
