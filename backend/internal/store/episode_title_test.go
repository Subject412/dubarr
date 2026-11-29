package store

import (
	"context"
	"database/sql"
	"testing"
)

// TestVaultTrackCacheIDsResolvesTheJobsOwnTargetCacheRow covers the second arm
// of the link's COALESCE (#192.2): a job born without an approving queue row
// still names its cache row, so the track resolves through it.
func TestVaultTrackCacheIDsResolvesTheJobsOwnTargetCacheRow(t *testing.T) {
	f := seedEpisodeTitleFixture(t)
	ctx := context.Background()

	if _, err := f.store.DB.ExecContext(ctx,
		`INSERT INTO sync_mux_jobs
		 (target_track_id, target_library_cache_id, origin_queue_id, target_video_path, target_lang_iso2, status)
		 VALUES (?, ?, NULL, '/tv/The Office (2005)/Season 02/S02E03.mkv', 'pl', 'queued')`,
		f.trackID, f.linked); err != nil {
		t.Fatalf("insert a job with only its own cache id: %v", err)
	}

	links, err := f.store.VaultTrackCacheIDs(ctx, []int64{f.trackID})
	if err != nil {
		t.Fatalf("VaultTrackCacheIDs: %v", err)
	}
	if links[f.trackID] != f.linked {
		t.Fatalf("link = %d, want the job's own target cache id %d", links[f.trackID], f.linked)
	}
}

// TestVaultTrackCacheIDsCrossesTheChunkBoundary proves the 300-id clamp: the
// resolving id lands in the second chunk, so a dropped chunk would lose it.
func TestVaultTrackCacheIDsCrossesTheChunkBoundary(t *testing.T) {
	f := seedEpisodeTitleFixture(t)
	ctx := context.Background()

	if _, err := f.store.DB.ExecContext(ctx,
		`INSERT INTO sync_mux_jobs
		 (target_track_id, target_library_cache_id, origin_queue_id, target_video_path, target_lang_iso2, status)
		 VALUES (?, ?, NULL, '/tv/The Office (2005)/Season 02/S02E03.mkv', 'pl', 'queued')`,
		f.trackID, f.linked); err != nil {
		t.Fatalf("insert the linked job: %v", err)
	}

	// 300 unknown ids fill the first chunk; the track that resolves is the 301st.
	ids := make([]int64, 0, 301)
	for i := int64(1); i <= 300; i++ {
		ids = append(ids, 900000+i)
	}
	ids = append(ids, f.trackID)

	links, err := f.store.VaultTrackCacheIDs(ctx, ids)
	if err != nil {
		t.Fatalf("VaultTrackCacheIDs: %v", err)
	}
	if len(links) != 1 || links[f.trackID] != f.linked {
		t.Fatalf("links = %v, want only the 301st id linked to %d", links, f.linked)
	}
}

// TestVaultTrackCacheIDsPreferTheQueueRowTheTrackRecorded covers the direct
// link: a track carries the import_queue row that produced it, and no sync job
// exists for an archive-only approval. The queue row's own matched cache row is
// the answer, in preference to the survivor the readers would otherwise pick.
func TestVaultTrackCacheIDsPreferTheQueueRowTheTrackRecorded(t *testing.T) {
	f := seedEpisodeTitleFixture(t)
	ctx := context.Background()

	if _, err := f.store.DB.ExecContext(ctx,
		`UPDATE audio_tracks SET import_queue_id = ? WHERE id = ?`,
		f.queueID, f.trackID); err != nil {
		t.Fatalf("record the queue row on the track: %v", err)
	}

	links, err := f.store.VaultTrackCacheIDs(ctx, []int64{f.trackID})
	if err != nil {
		t.Fatalf("VaultTrackCacheIDs: %v", err)
	}
	if links[f.trackID] != f.linked {
		t.Fatalf("link = %d, want the queue row's matched cache id %d", links[f.trackID], f.linked)
	}

	planTitle, listTitle := pairedTitles(t, f.store, f.trackID)
	if planTitle != "Nights Out" || listTitle != "Nights Out" {
		t.Fatalf("titles = plan %q, listing %q; want the queue row's Nights Out in both", planTitle, listTitle)
	}
}

// TestVaultTrackCacheIDsIgnoresACancelledJob covers a rejected job: it stays in
// the table as cancelled, so the fallback link must skip it. The same episode
// is re-approved from the second instance, whose queue row names the other
// cache row; the resolver answers that row's title.
func TestVaultTrackCacheIDsIgnoresACancelledJob(t *testing.T) {
	f := seedEpisodeTitleFixture(t)
	ctx := context.Background()

	res, err := f.store.DB.ExecContext(ctx,
		`INSERT INTO import_queue
		 (source_file_path, filename, file_size, status, matched_library_cache_id)
		 VALUES ('/w/first.mkv', 'first.mkv', 1024, 'ignored', ?)`, f.survivor)
	if err != nil {
		t.Fatalf("insert the rejected queue row: %v", err)
	}
	rejectedQueue, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("rejected queue id: %v", err)
	}
	f.birthJob(t, rejectedQueue)
	// The re-approval is the fixture's queue row, matched to the second
	// instance's cache row.
	f.birthJob(t, f.queueID)

	if _, err := f.store.DB.ExecContext(ctx,
		`UPDATE sync_mux_jobs SET status = 'cancelled' WHERE origin_queue_id = ?`,
		rejectedQueue); err != nil {
		t.Fatalf("cancel the rejected job: %v", err)
	}

	// The cancelled job has the lower id and still names the survivor row; a
	// resolver that reads it would answer "Office Olympics".
	links, err := f.store.VaultTrackCacheIDs(ctx, []int64{f.trackID})
	if err != nil {
		t.Fatalf("VaultTrackCacheIDs: %v", err)
	}
	if links[f.trackID] != f.linked {
		t.Fatalf("link = %d, want the live job's %d", links[f.trackID], f.linked)
	}
	planTitle, listTitle := pairedTitles(t, f.store, f.trackID)
	if planTitle != "Nights Out" || listTitle != "Nights Out" {
		t.Fatalf("titles = plan %q, listing %q; want the re-approved Nights Out in both", planTitle, listTitle)
	}
}

// TestEpisodeTitleLegacyRowWithoutTheDirectLink covers the pre-migration shape:
// import_queue_id is NULL, so the job link still answers, and a NULL column with
// no job at all falls back to the survivor title. Both readers agree at each
// step.
func TestEpisodeTitleLegacyRowWithoutTheDirectLink(t *testing.T) {
	f := seedEpisodeTitleFixture(t)
	ctx := context.Background()

	var queueID sql.NullInt64
	if err := f.store.DB.QueryRowContext(ctx,
		`SELECT import_queue_id FROM audio_tracks WHERE id = ?`, f.trackID).Scan(&queueID); err != nil {
		t.Fatalf("read the track's queue link: %v", err)
	}
	if queueID.Valid {
		t.Fatalf("fixture track already links queue row %d; it must start legacy", queueID.Int64)
	}

	// No job: the survivor rule answers in both readers.
	planTitle, listTitle := pairedTitles(t, f.store, f.trackID)
	if planTitle != "Office Olympics" || listTitle != "Office Olympics" {
		t.Fatalf("titles without a link = plan %q, listing %q; want the survivor's Office Olympics", planTitle, listTitle)
	}

	// A job still resolves the row the approval named, without the column.
	f.birthJob(t, f.queueID)
	planTitle, listTitle = pairedTitles(t, f.store, f.trackID)
	if planTitle != "Nights Out" || listTitle != "Nights Out" {
		t.Fatalf("titles through the job = plan %q, listing %q; want the job's Nights Out", planTitle, listTitle)
	}

	// The job leaving (a resync deletes it) returns both readers to the
	// survivor, never to a half-remembered title.
	if _, err := f.store.DB.ExecContext(ctx,
		`DELETE FROM sync_mux_jobs WHERE target_track_id = ?`, f.trackID); err != nil {
		t.Fatalf("delete the job: %v", err)
	}
	planTitle, listTitle = pairedTitles(t, f.store, f.trackID)
	if planTitle != "Office Olympics" || listTitle != "Office Olympics" {
		t.Fatalf("titles after the job left = plan %q, listing %q; want the survivor's Office Olympics", planTitle, listTitle)
	}
}
