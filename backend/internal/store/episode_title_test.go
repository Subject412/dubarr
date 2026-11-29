package store

import (
	"context"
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
