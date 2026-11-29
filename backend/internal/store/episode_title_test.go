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

// TestVaultTrackCacheIDsFallsThroughToTheJobWhenTheQueueRowLostItsMatch covers
// the chain rather than an either/or (#192.2): the track names a queue row, and
// arr prunes the cache row that row was matched to, so ON DELETE SET NULL blanks
// matched_library_cache_id. A direct-only answer is NULL there and hands the
// track to the survivor; the live job still names a row and must win.
func TestVaultTrackCacheIDsFallsThroughToTheJobWhenTheQueueRowLostItsMatch(t *testing.T) {
	f := seedEpisodeTitleFixture(t)
	ctx := context.Background()

	if _, err := f.store.DB.ExecContext(ctx,
		`UPDATE audio_tracks SET import_queue_id = ? WHERE id = ?`,
		f.queueID, f.trackID); err != nil {
		t.Fatalf("record the queue row on the track: %v", err)
	}
	// arr prunes the linked cache row; the FK blanks the queue row's match.
	if _, err := f.store.DB.ExecContext(ctx,
		`DELETE FROM arr_library_cache WHERE id = ?`, f.linked); err != nil {
		t.Fatalf("prune the linked cache row: %v", err)
	}
	var match sql.NullInt64
	if err := f.store.DB.QueryRowContext(ctx,
		`SELECT matched_library_cache_id FROM import_queue WHERE id = ?`,
		f.queueID).Scan(&match); err != nil {
		t.Fatalf("read the queue row's match: %v", err)
	}
	if match.Valid {
		t.Fatalf("queue row still matched to %d; ON DELETE SET NULL did not blank it", match.Int64)
	}

	// The re-approval's job names a third live row. The job's origin queue row
	// lost its match too, so the job's own target is the only answer left.
	res, err := f.store.DB.ExecContext(ctx,
		`INSERT INTO arr_library_cache
		 (arr_instance_id, media_type, external_item_id, series_id, tvdb_id, title,
		  year, season_number, episode_number, episode_title, media_folder_path,
		  target_file_path, eligibility_status)
		 VALUES ((SELECT arr_instance_id FROM arr_library_cache WHERE id = ?),
		         'episode', 902, 42, 42, 'The Office', 2005, 2, 4, 'Booze Cruise',
		         '/tv/The Office (2005)', '/tv/The Office (2005)/Season 02/S02E04.mkv',
		         'eligible')`, f.survivor)
	if err != nil {
		t.Fatalf("insert the job's cache row: %v", err)
	}
	jobRow, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("job cache row id: %v", err)
	}
	if _, err := f.store.DB.ExecContext(ctx,
		`INSERT INTO sync_mux_jobs
		 (target_track_id, target_library_cache_id, origin_queue_id, target_video_path, target_lang_iso2, status)
		 VALUES (?, ?, ?, '/tv/The Office (2005)/Season 02/S02E04.mkv', 'pl', 'queued')`,
		f.trackID, jobRow, f.queueID); err != nil {
		t.Fatalf("insert the live job: %v", err)
	}

	links, err := f.store.VaultTrackCacheIDs(ctx, []int64{f.trackID})
	if err != nil {
		t.Fatalf("VaultTrackCacheIDs: %v", err)
	}
	if links[f.trackID] != jobRow {
		t.Fatalf("link = %d, want the job's cache row %d", links[f.trackID], jobRow)
	}
	planTitle, listTitle := pairedTitles(t, f.store, f.trackID)
	if planTitle != "Booze Cruise" || listTitle != "Booze Cruise" {
		t.Fatalf("titles = plan %q, listing %q; want the job's Booze Cruise", planTitle, listTitle)
	}
}

// TestVaultTrackCacheIDsRanksACancelledJobLast covers a rejected job: it stays
// in the table as cancelled, so it is ranked last and loses to a live job.
// Cancelled is a rank, not a filter: a track whose only jobs were cancelled
// keeps the provenance of its earliest job instead of drifting to the survivor.
func TestVaultTrackCacheIDsRanksACancelledJobLast(t *testing.T) {
	t.Run("a live job beats a cancelled one", func(t *testing.T) {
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

		// The cancelled job has the lower id and still names the survivor row;
		// a resolver that reads it would answer "Office Olympics".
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
	})

	t.Run("all cancelled keeps the earliest job's provenance", func(t *testing.T) {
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
		// The earliest job is the one that names the linked row; the later one
		// names the survivor, so a reader that filtered every cancelled job out
		// would still answer "Office Olympics" by the survivor rule.
		f.birthJob(t, f.queueID)
		f.birthJob(t, rejectedQueue)
		if _, err := f.store.DB.ExecContext(ctx,
			`UPDATE sync_mux_jobs SET status = 'cancelled' WHERE target_track_id = ?`,
			f.trackID); err != nil {
			t.Fatalf("cancel both jobs: %v", err)
		}

		links, err := f.store.VaultTrackCacheIDs(ctx, []int64{f.trackID})
		if err != nil {
			t.Fatalf("VaultTrackCacheIDs: %v", err)
		}
		if links[f.trackID] != f.linked {
			t.Fatalf("link = %d, want the earliest cancelled job's %d", links[f.trackID], f.linked)
		}
		planTitle, listTitle := pairedTitles(t, f.store, f.trackID)
		if planTitle != "Nights Out" || listTitle != "Nights Out" {
			t.Fatalf("titles = plan %q, listing %q; want the earliest job's Nights Out in both", planTitle, listTitle)
		}
	})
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

// TestEpisodeTitleBlankLinkKeepsTheSurvivorTitle covers the precedence's last
// rule: only a non-empty linked title overwrites. A blank in the linked row is
// a blank, not an erasure of a name the survivor knows, and a blank in both
// answers "". Both readers stay equal because the fall-through lives in the
// shared resolver, not in either caller.
func TestEpisodeTitleBlankLinkKeepsTheSurvivorTitle(t *testing.T) {
	f := seedEpisodeTitleFixture(t)
	ctx := context.Background()

	if _, err := f.store.DB.ExecContext(ctx,
		`UPDATE audio_tracks SET import_queue_id = ? WHERE id = ?`,
		f.queueID, f.trackID); err != nil {
		t.Fatalf("record the queue row on the track: %v", err)
	}
	if _, err := f.store.DB.ExecContext(ctx,
		`UPDATE arr_library_cache SET episode_title = '' WHERE id = ?`, f.linked); err != nil {
		t.Fatalf("blank the linked row's title: %v", err)
	}

	t.Run("the survivor title is kept", func(t *testing.T) {
		planTitle, listTitle := pairedTitles(t, f.store, f.trackID)
		if planTitle != "Office Olympics" || listTitle != "Office Olympics" {
			t.Fatalf("titles = plan %q, listing %q; want the survivor's Office Olympics, not a blank link", planTitle, listTitle)
		}
	})

	t.Run("both blank answers empty", func(t *testing.T) {
		if _, err := f.store.DB.ExecContext(ctx,
			`UPDATE arr_library_cache SET episode_title = '' WHERE id = ?`, f.survivor); err != nil {
			t.Fatalf("blank the survivor row's title: %v", err)
		}
		planTitle, listTitle := pairedTitles(t, f.store, f.trackID)
		if planTitle != "" || listTitle != "" {
			t.Fatalf("titles = plan %q, listing %q; want empty in both", planTitle, listTitle)
		}
	})
}
