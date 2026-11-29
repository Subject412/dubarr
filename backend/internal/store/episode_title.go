package store

import (
	"context"
	"database/sql"
	"fmt"
)

// This file is the one owner of "cache row → episode title" and of
// "track → cache row" (#192.2). Two arr instances can hold the same episode
// under two titles, so every naming path — the archive hook, the Vault listing
// and the organiser projection — must ask the row the approval named, not
// whichever row a survivor rule happens to prefer.

// EpisodeTitleForCacheRow is the only place arr_library_cache.episode_title is
// read for naming. 0 or a missing row answers "".
func (s *Store) EpisodeTitleForCacheRow(ctx context.Context, cacheID int64) (string, error) {
	if cacheID <= 0 {
		return "", nil
	}
	titles, err := s.EpisodeTitlesForCacheRows(ctx, []int64{cacheID})
	if err != nil {
		return "", err
	}
	return titles[cacheID], nil
}

// EpisodeTitlesForCacheRows is the batched form used by the projections, so a
// 20k-row plan does not issue 20k reads. Absent rows (and id 0) are simply
// absent from the map.
func (s *Store) EpisodeTitlesForCacheRows(ctx context.Context, ids []int64) (map[int64]string, error) {
	out := make(map[int64]string, len(ids))
	unique := uniqueIDs(ids)
	// Chunked so a whole-vault read never approaches SQLite's variable limit.
	const chunk = 300
	for start := 0; start < len(unique); start += chunk {
		end := start + chunk
		if end > len(unique) {
			end = len(unique)
		}
		part := unique[start:end]
		args := make([]any, 0, len(part))
		for _, id := range part {
			args = append(args, id)
		}
		err := func() error {
			rows, err := s.DB.QueryContext(ctx,
				`SELECT id, COALESCE(episode_title, '') FROM arr_library_cache
				  WHERE id IN (`+placeholders(len(part))+`)`, args...)
			if err != nil {
				return fmt.Errorf("store: read episode titles: %w", err)
			}
			defer rows.Close()
			for rows.Next() {
				var (
					id    int64
					title string
				)
				if err := rows.Scan(&id, &title); err != nil {
					return fmt.Errorf("store: scan episode title: %w", err)
				}
				out[id] = title
			}
			if err := rows.Err(); err != nil {
				return fmt.Errorf("store: iterate episode titles: %w", err)
			}
			return nil
		}()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// VaultTrackCacheIDs is the link: the arr_library_cache row a track was
// archived from. It is the documented chain: the direct answer first, the
// sync_mux_jobs derivation for a NULL column *or* a queue row that lost its
// match, then nothing (the caller keeps its survivor).
//
// A track records the import_queue row that produced it
// (audio_tracks.import_queue_id), so the queue row's matched_library_cache_id
// is the direct answer and an archive-only approval — which never births a sync
// job — still names its own row. The derivation takes the per-track job with
// the lowest id, ranking cancelled last rather than filtering it out, so a live
// job wins but an all-cancelled track keeps the provenance of its earliest job;
// that job then answers its origin queue row's match, or its own
// target_library_cache_id. A track with no link at all, and a link whose cache
// row arr later deleted (ON DELETE SET NULL across the chain), are absent from
// the map, so the caller keeps its survivor join.
func (s *Store) VaultTrackCacheIDs(ctx context.Context, trackIDs []int64) (map[int64]int64, error) {
	out := make(map[int64]int64, len(trackIDs))
	unique := uniqueIDs(trackIDs)
	// Chunked so a whole-vault plan never approaches SQLite's variable limit.
	const chunk = 300
	for start := 0; start < len(unique); start += chunk {
		end := start + chunk
		if end > len(unique) {
			end = len(unique)
		}
		part := unique[start:end]
		// The cancelled status is bound, not retyped, so the ranking below can
		// never drift from the lifecycle vocabulary.
		args := make([]any, 0, len(part)+1)
		args = append(args, SyncJobCancelled)
		for _, id := range part {
			args = append(args, id)
		}
		err := func() error {
			// COALESCE, not CASE: a track whose import_queue_id is set but
			// whose queue row lost its match (arr pruned the cache row, so
			// ON DELETE SET NULL blanked matched_library_cache_id) still has
			// the job derivation to fall back on.
			rows, err := s.DB.QueryContext(ctx, `
				SELECT t.id,
				       COALESCE(
				           (SELECT iq.matched_library_cache_id
				              FROM import_queue iq
				             WHERE iq.id = t.import_queue_id),
				           (SELECT COALESCE(
				                           (SELECT iq.matched_library_cache_id
				                              FROM import_queue iq
				                             WHERE iq.id = j.origin_queue_id),
				                           j.target_library_cache_id)
				              FROM sync_mux_jobs j
				             WHERE j.id = (SELECT id
				                             FROM sync_mux_jobs
				                            WHERE target_track_id = t.id
				                            ORDER BY (status = ?), id
				                            LIMIT 1))
				       ) AS cache_id
				  FROM audio_tracks t
				 WHERE t.id IN (`+placeholders(len(part))+`)`, args...)
			if err != nil {
				return fmt.Errorf("store: read vault track cache links: %w", err)
			}
			defer rows.Close()
			for rows.Next() {
				var (
					trackID int64
					cacheID sql.NullInt64
				)
				if err := rows.Scan(&trackID, &cacheID); err != nil {
					return fmt.Errorf("store: scan vault track cache link: %w", err)
				}
				if cacheID.Valid && cacheID.Int64 > 0 {
					out[trackID] = cacheID.Int64
				}
			}
			if err := rows.Err(); err != nil {
				return fmt.Errorf("store: iterate vault track cache links: %w", err)
			}
			return nil
		}()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// linkedEpisodeTitles resolves, per track, the title of the cache row that
// track was archived from. Tracks without a link are absent, so the caller
// keeps the survivor title it already read. A link whose row carries an empty
// episode_title is absent too: a blank never erases a name the survivor knows,
// and when the survivor is blank as well the answer is "".
func (s *Store) linkedEpisodeTitles(ctx context.Context, trackIDs []int64) (map[int64]string, error) {
	links, err := s.VaultTrackCacheIDs(ctx, trackIDs)
	if err != nil {
		return nil, err
	}
	if len(links) == 0 {
		return nil, nil
	}
	cacheIDs := make([]int64, 0, len(links))
	for _, id := range links {
		cacheIDs = append(cacheIDs, id)
	}
	titles, err := s.EpisodeTitlesForCacheRows(ctx, cacheIDs)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]string, len(links))
	for trackID, cacheID := range links {
		// Only a non-empty title overwrites the survivor. Blank is handled here,
		// once, so both readers fall through to the same survivor answer.
		if title, ok := titles[cacheID]; ok && title != "" {
			out[trackID] = title
		}
	}
	return out, nil
}
