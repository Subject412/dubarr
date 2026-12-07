package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
)

// vaultHistoryFixture seeds one archived movie track plus helpers that write the
// audit rows the per-track history read unions. Timestamps are explicit so the
// read's ordering and normalisation are asserted, not the clock's.
type vaultHistoryFixture struct {
	store    *Store
	mediaID  int64
	trackID  int64
	filePath string
}

func newVaultHistoryFixture(t *testing.T) *vaultHistoryFixture {
	t.Helper()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()

	mediaID, err := st.EnsureVaultMedia(ctx, VaultMediaRecord{
		MediaType: "movie", Title: "Spirited Away", Year: 2001, TMDBID: 129,
	})
	if err != nil {
		t.Fatalf("EnsureVaultMedia: %v", err)
	}
	f := &vaultHistoryFixture{
		store:    st,
		mediaID:  mediaID,
		filePath: "movies/Spirited Away (2001)/Spirited Away (2001).pl.mka",
	}
	f.trackID = f.addTrack(t, "Spirited.Away.2001.PL.mkv", "2026-12-01 09:00:00")
	return f
}

// addTrack archives one more track of the fixture's media and returns its id.
// created is written as text so the archived event's `at` is deterministic.
func (f *vaultHistoryFixture) addTrack(t *testing.T, releaseName, created string) int64 {
	t.Helper()
	ctx := context.Background()
	id, err := f.store.RecordVaultTrack(ctx, VaultTrackRecord{
		VaultMediaID:      f.mediaID,
		GroupUUID:         "group-history",
		LangISO2:          "pl",
		LangISO3:          "pol",
		Variant:           "dubbing",
		FilePath:          f.filePath + "." + releaseName,
		SHA256:            "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Codec:             "eac3",
		Channels:          "5.1",
		ChannelCount:      6,
		SourceReleaseName: releaseName,
	})
	if err != nil {
		t.Fatalf("RecordVaultTrack: %v", err)
	}
	if _, err := f.store.DB.ExecContext(ctx,
		`UPDATE audio_tracks SET created_at = ? WHERE id = ?`, created, id); err != nil {
		t.Fatalf("set created_at: %v", err)
	}
	return id
}

func (f *vaultHistoryFixture) insertQueue(t *testing.T, filename string) int64 {
	t.Helper()
	res, err := f.store.DB.Exec(
		`INSERT INTO import_queue (source_file_path, filename, file_size, status)
		 VALUES (?, ?, 1, 'completed')`, "/donor/"+filename, filename)
	if err != nil {
		t.Fatalf("insert import_queue: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("import_queue id: %v", err)
	}
	return id
}

func (f *vaultHistoryFixture) linkQueue(t *testing.T, trackID, queueID int64) {
	t.Helper()
	if _, err := f.store.DB.Exec(
		`UPDATE audio_tracks SET import_queue_id = ? WHERE id = ?`, queueID, trackID); err != nil {
		t.Fatalf("link import_queue: %v", err)
	}
}

func nullText(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (f *vaultHistoryFixture) insertRun(t *testing.T, status, started, finished, actor string) int64 {
	t.Helper()
	res, err := f.store.DB.Exec(
		`INSERT INTO vault_organise_runs
		   (started_at, finished_at, status, plan_hash, file_count, actor, detail)
		 VALUES (?, ?, ?, 'hash', 1, ?, NULL)`,
		started, nullText(finished), status, nullText(actor))
	if err != nil {
		t.Fatalf("insert organise run: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("organise run id: %v", err)
	}
	return id
}

func (f *vaultHistoryFixture) insertOrganiseFile(t *testing.T, runID int64, trackID any, result, source, destination string) int64 {
	t.Helper()
	res, err := f.store.DB.Exec(
		`INSERT INTO vault_organise_files (run_id, track_id, source_path, destination_path, result)
		 VALUES (?, ?, ?, ?, ?)`, runID, trackID, source, destination, result)
	if err != nil {
		t.Fatalf("insert organise file: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("organise file id: %v", err)
	}
	return id
}

func (f *vaultHistoryFixture) insertReplacement(t *testing.T, trackID any, status, started, finished, actor, reason string) int64 {
	t.Helper()
	res, err := f.store.DB.Exec(
		`INSERT INTO vault_replacements
		   (track_id, vault_media_id, lang_iso2, final_path, trash_path,
		    old_sha256, new_sha256, status, actor, reason, started_at, finished_at)
		 VALUES (?, ?, 'pl', ?, ?, 'old-sha', 'new-sha', ?, ?, ?, ?, ?)`,
		trackID, f.mediaID,
		f.filePath, ".trash/20261203T110000Z-1-old-sha-Spirited Away.pl.mka",
		status, nullText(actor), nullText(reason), started, nullText(finished))
	if err != nil {
		t.Fatalf("insert vault replacement: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("vault replacement id: %v", err)
	}
	return id
}

func (f *vaultHistoryFixture) insertJob(t *testing.T, trackID any, status SyncJobStatus, targetPath, created, updated, errMessage string) int64 {
	t.Helper()
	res, err := f.store.DB.Exec(
		`INSERT INTO sync_mux_jobs
		   (target_track_id, target_video_path, target_lang_iso2, status,
		    error_message, created_at, updated_at)
		 VALUES (?, ?, 'pl', ?, ?, ?, ?)`,
		trackID, targetPath, status, nullText(errMessage), created, updated)
	if err != nil {
		t.Fatalf("insert sync job: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("sync job id: %v", err)
	}
	return id
}

func (f *vaultHistoryFixture) history(t *testing.T, trackID int64, limit int) VaultTrackHistory {
	t.Helper()
	history, err := f.store.VaultTrackHistory(context.Background(), trackID, limit)
	if err != nil {
		t.Fatalf("VaultTrackHistory: %v", err)
	}
	return history
}

func TestVaultTrackHistoryEventsAndOrder(t *testing.T) {
	f := newVaultHistoryFixture(t)
	queueID := f.insertQueue(t, "donor-source.mkv")
	f.linkQueue(t, f.trackID, queueID)

	runID := f.insertRun(t, OrganiseStatusApplied, "2026-12-02 09:59:00", "2026-12-02 10:00:00", "alice")
	fileID := f.insertOrganiseFile(t, runID, f.trackID, OrganiseResultRenamed,
		"movies/old/A.mka", "movies/new/A.mka")
	replID := f.insertReplacement(t, f.trackID, string(VaultReplacementCompleted),
		"2026-12-03T11:00:00.123456789Z", "2026-12-03T11:00:05.987654321Z", "bob", "better dub")
	jobID := f.insertJob(t, f.trackID, SyncJobCompleted,
		"/media/Film (2001)/Film (2001).mkv", "2026-12-04 11:59:00", "2026-12-04 12:00:00", "")

	history := f.history(t, f.trackID, 100)
	want := []VaultTrackEvent{
		{
			Kind: vaultEventMuxed, ID: jobID, At: "2026-12-04 12:00:00",
			Status: string(SyncJobCompleted), RelatedPath: "Film (2001).mkv", RefID: jobID,
		},
		{
			Kind: vaultEventReplaced, ID: replID, At: "2026-12-03 11:00:05",
			Status: string(VaultReplacementCompleted), Path: f.filePath,
			RelatedPath: ".trash/20261203T110000Z-1-old-sha-Spirited Away.pl.mka",
			Actor:       "bob", Reason: "better dub",
			OldSHA256: "old-sha", NewSHA256: "new-sha", RefID: replID,
		},
		{
			Kind: vaultEventOrganised, ID: fileID, At: "2026-12-02 10:00:00",
			Status: OrganiseResultRenamed, Path: "movies/old/A.mka",
			RelatedPath: "movies/new/A.mka", Actor: "alice", RefID: runID,
		},
		{
			Kind: vaultEventArchived, ID: f.trackID, At: "2026-12-01 09:00:00",
			Status: string(ImportCompleted), Donor: "donor-source.mkv", RefID: queueID,
		},
	}
	if !slices.Equal(history.Items, want) {
		t.Fatalf("items =\n%+v\nwant\n%+v", history.Items, want)
	}
	if history.Truncated {
		t.Fatalf("truncated = true, want false")
	}
}

func TestVaultTrackHistoryExclusions(t *testing.T) {
	f := newVaultHistoryFixture(t)

	// A rolled-back run is not history even when its file row says renamed.
	rolledBack := f.insertRun(t, OrganiseStatusRolledBack, "2026-12-02 10:00:00", "2026-12-02 10:01:00", "alice")
	f.insertOrganiseFile(t, rolledBack, f.trackID, OrganiseResultRenamed, "a.mka", "b.mka")
	// The two non-history results are excluded on an applied run.
	applied := f.insertRun(t, OrganiseStatusApplied, "2026-12-03 10:00:00", "2026-12-03 10:01:00", "alice")
	f.insertOrganiseFile(t, applied, f.trackID, OrganiseResultRenamedBack, "b.mka", "a.mka")
	f.insertOrganiseFile(t, applied, f.trackID, OrganiseResultFailed, "c.mka", "d.mka")

	// Only completed/needs_attention replacements are events.
	f.insertReplacement(t, f.trackID, string(VaultReplacementPrepared), "2026-12-04 10:00:00", "", "bob", "staged")
	f.insertReplacement(t, f.trackID, string(VaultReplacementRolledBack), "2026-12-04 11:00:00", "2026-12-04 11:01:00", "bob", "undone")

	// Only terminal mux jobs are events; the Mux Queue owns the live ones.
	for _, status := range []SyncJobStatus{
		SyncJobQueued, SyncJobHeld, SyncJobAnalyzing, SyncJobNeedsReview,
		SyncJobReadyForReview, SyncJobMuxing,
	} {
		f.insertJob(t, f.trackID, status, "/media/Film.mkv", "2026-12-05 10:00:00", "2026-12-05 10:00:00", "")
	}

	history := f.history(t, f.trackID, 100)
	if len(history.Items) != 1 || history.Items[0].Kind != vaultEventArchived {
		t.Fatalf("items = %+v, want only the archived event", history.Items)
	}
}

func TestVaultTrackHistoryNeedsAttentionIncluded(t *testing.T) {
	f := newVaultHistoryFixture(t)

	runID := f.insertRun(t, OrganiseStatusNeedsAttention, "2026-12-02 10:00:00", "", "alice")
	fileID := f.insertOrganiseFile(t, runID, f.trackID, OrganiseResultReconciled, "old.mka", "new.mka")
	replID := f.insertReplacement(t, f.trackID, string(VaultReplacementNeedsAttention),
		"2026-12-03 10:00:00", "2026-12-03 10:01:00", "bob", "digests do not match")

	history := f.history(t, f.trackID, 100)
	want := []VaultTrackEvent{
		{
			Kind: vaultEventReplaced, ID: replID, At: "2026-12-03 10:01:00",
			Status: string(VaultReplacementNeedsAttention), Path: f.filePath,
			RelatedPath: ".trash/20261203T110000Z-1-old-sha-Spirited Away.pl.mka",
			Actor:       "bob", Reason: "digests do not match",
			OldSHA256: "old-sha", NewSHA256: "new-sha", RefID: replID,
		},
		{
			Kind: vaultEventOrganised, ID: fileID, At: "2026-12-02 10:00:00",
			Status: OrganiseResultReconciled, Path: "old.mka",
			RelatedPath: "new.mka", Actor: "alice", RefID: runID,
		},
		{
			Kind: vaultEventArchived, ID: f.trackID, At: "2026-12-01 09:00:00",
			Status: string(ImportCompleted), Donor: "Spirited.Away.2001.PL.mkv",
		},
	}
	if !slices.Equal(history.Items, want) {
		t.Fatalf("items =\n%+v\nwant\n%+v", history.Items, want)
	}
}

func TestVaultTrackHistoryTimestampNormalisation(t *testing.T) {
	f := newVaultHistoryFixture(t)

	// A run written as store text and a replacement written as RFC3339Nano:
	// both come out in the one SQL format, ordered numerically.
	runID := f.insertRun(t, OrganiseStatusApplied, "2026-12-02 10:00:00", "", "alice")
	f.insertOrganiseFile(t, runID, f.trackID, OrganiseResultRenamed, "a.mka", "b.mka")
	replID := f.insertReplacement(t, f.trackID, string(VaultReplacementCompleted),
		"2026-12-03T09:00:00.250Z", "2026-12-03T09:00:01.999Z", "bob", "")

	history := f.history(t, f.trackID, 100)
	if len(history.Items) != 3 {
		t.Fatalf("items = %+v, want 3", history.Items)
	}
	if history.Items[0].Kind != vaultEventReplaced || history.Items[0].ID != replID ||
		history.Items[0].At != "2026-12-03 09:00:01" {
		t.Fatalf("newest = %+v, want the normalised replacement", history.Items[0])
	}
	if history.Items[1].Kind != vaultEventOrganised || history.Items[1].At != "2026-12-02 10:00:00" {
		t.Fatalf("middle = %+v, want the organise run", history.Items[1])
	}
	if history.Items[2].At != "2026-12-01 09:00:00" {
		t.Fatalf("oldest = %+v, want the archived track", history.Items[2])
	}
}

func TestVaultTrackHistoryEmptyTimestampSortsLast(t *testing.T) {
	f := newVaultHistoryFixture(t)
	empty := f.addTrack(t, "Legacy.Release.mkv", "")
	f.insertJob(t, empty, SyncJobFailed, "/media/Other.mkv", "2026-12-04 10:00:00", "2026-12-04 10:00:00", "mux failed")

	history := f.history(t, empty, 100)
	if len(history.Items) != 2 {
		t.Fatalf("items = %+v, want 2", history.Items)
	}
	if history.Items[0].Kind != vaultEventMuxed {
		t.Fatalf("first = %+v, want the muxed event", history.Items[0])
	}
	last := history.Items[1]
	if last.Kind != vaultEventArchived || last.At != "" {
		t.Fatalf("last = %+v, want the archived event with an empty at", last)
	}
	if last.Donor != "Legacy.Release.mkv" || last.RefID != 0 {
		t.Fatalf("last = %+v, want the source-release donor and no ref id", last)
	}
}

func TestVaultTrackHistoryEqualTimestampOrdersByKind(t *testing.T) {
	f := newVaultHistoryFixture(t)
	f.insertJob(t, f.trackID, SyncJobCompleted, "/media/Film.mkv",
		"2026-12-01 09:00:00", "2026-12-01 09:00:00", "")

	history := f.history(t, f.trackID, 100)
	if len(history.Items) != 2 {
		t.Fatalf("items = %+v, want 2", history.Items)
	}
	if history.Items[0].Kind != vaultEventArchived || history.Items[1].Kind != vaultEventMuxed {
		t.Fatalf("order = %q, %q, want archived then muxed (kind ASC)",
			history.Items[0].Kind, history.Items[1].Kind)
	}
}

func TestVaultTrackHistoryArchivedDonor(t *testing.T) {
	f := newVaultHistoryFixture(t)
	queueID := f.insertQueue(t, "queue-wins.mkv")
	f.linkQueue(t, f.trackID, queueID)

	got := f.history(t, f.trackID, 100)
	if len(got.Items) != 1 {
		t.Fatalf("items = %+v, want 1", got.Items)
	}
	if got.Items[0].Donor != "queue-wins.mkv" || got.Items[0].RefID != queueID {
		t.Fatalf("archived = %+v, want the queue filename and id", got.Items[0])
	}

	// A legacy track with no queue row still reports its archived event.
	legacy := f.addTrack(t, "Source.Release.Name.mkv", "2026-11-01 08:00:00")
	got = f.history(t, legacy, 100)
	if len(got.Items) != 1 || got.Items[0].Donor != "Source.Release.Name.mkv" || got.Items[0].RefID != 0 {
		t.Fatalf("legacy items = %+v, want the source-release fallback", got.Items)
	}
}

func TestVaultTrackHistoryLimitAndTruncation(t *testing.T) {
	f := newVaultHistoryFixture(t)
	runID := f.insertRun(t, OrganiseStatusApplied, "2026-12-02 10:00:00", "2026-12-02 10:00:00", "alice")
	f.insertOrganiseFile(t, runID, f.trackID, OrganiseResultRenamed, "a.mka", "b.mka")
	replID := f.insertReplacement(t, f.trackID, string(VaultReplacementCompleted),
		"2026-12-03 10:00:00", "2026-12-03 10:00:00", "bob", "")

	all := f.history(t, f.trackID, 10)
	if len(all.Items) != 3 || all.Truncated {
		t.Fatalf("limit 10 = (%d items, truncated=%v), want all 3 and false", len(all.Items), all.Truncated)
	}
	// A non-positive limit takes the default rather than returning nothing.
	if got := f.history(t, f.trackID, 0); len(got.Items) != 3 || got.Truncated {
		t.Fatalf("limit 0 = (%d items, truncated=%v), want the default", len(got.Items), got.Truncated)
	}

	two := f.history(t, f.trackID, 2)
	if len(two.Items) != 2 || !two.Truncated {
		t.Fatalf("limit 2 = (%d items, truncated=%v), want 2 and true", len(two.Items), two.Truncated)
	}
	if two.Items[0].Kind != vaultEventReplaced || two.Items[0].ID != replID {
		t.Fatalf("first = %+v, want the newest event", two.Items[0])
	}
	if two.Items[1].Kind != vaultEventOrganised {
		t.Fatalf("second = %+v, want the next event", two.Items[1])
	}
}

func TestVaultTrackHistoryMaxLimitClamp(t *testing.T) {
	f := newVaultHistoryFixture(t)
	runID := f.insertRun(t, OrganiseStatusApplied, "2026-12-02 10:00:00", "2026-12-02 10:00:00", "alice")
	// 201 organise events plus the archived one: a caller asking for more than
	// the maximum must still be served exactly 200.
	for i := 0; i < 201; i++ {
		f.insertOrganiseFile(t, runID, f.trackID, OrganiseResultRenamed,
			fmt.Sprintf("old-%03d.mka", i), fmt.Sprintf("new-%03d.mka", i))
	}

	got := f.history(t, f.trackID, 500)
	if len(got.Items) != vaultHistoryMaxLimit || !got.Truncated {
		t.Fatalf("limit 500 = (%d items, truncated=%v), want (%d, true)",
			len(got.Items), got.Truncated, vaultHistoryMaxLimit)
	}
}

func TestVaultTrackHistoryUnknownTrack(t *testing.T) {
	f := newVaultHistoryFixture(t)

	if _, err := f.store.VaultTrackHistory(context.Background(), f.trackID+4242, 100); !errors.Is(err, ErrVaultTrackNotFound) {
		t.Fatalf("VaultTrackHistory(unknown) = %v, want ErrVaultTrackNotFound", err)
	}

	// A retired track's row is deleted, so its history is unknown too.
	if _, err := f.store.DB.Exec(`DELETE FROM audio_tracks WHERE id = ?`, f.trackID); err != nil {
		t.Fatalf("delete track: %v", err)
	}
	if _, err := f.store.VaultTrackHistory(context.Background(), f.trackID, 100); !errors.Is(err, ErrVaultTrackNotFound) {
		t.Fatalf("VaultTrackHistory(retired) = %v, want ErrVaultTrackNotFound", err)
	}
}
