package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
)

// syncFixture seeds one arr instance and returns its id.
func syncFixture(t *testing.T, s *Store, ctx context.Context) int64 {
	t.Helper()
	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4)
		 VALUES ('main', 'radarr', 'http://radarr.invalid', x'00', '0000')`)
	if err != nil {
		t.Fatalf("insert arr instance: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("instance id: %v", err)
	}
	return id
}

func movieItem(externalID int64, title string) LibraryCacheItem {
	return LibraryCacheItem{
		MediaType:            "movie",
		ExternalItemID:       externalID,
		TMDBID:               100 + externalID,
		Title:                title,
		OriginalLanguageISO2: "en",
		Year:                 2001,
		MediaFolderPath:      "/media/movies/" + title,
		TargetFilePath:       "/media/movies/" + title + "/" + title + " [ArcA310].mkv",
		MatchesTargetTags:    true,
		EligibilityStatus:    "eligible",
	}
}

func episodeItem(externalID, seriesID int64, season, episode int) LibraryCacheItem {
	return LibraryCacheItem{
		MediaType:            "episode",
		ExternalItemID:       externalID,
		SeriesID:             seriesID,
		TVDBID:               200 + seriesID,
		Title:                "Show",
		OriginalLanguageISO2: "en",
		Year:                 2015,
		SeasonNumber:         &season,
		EpisodeNumber:        &episode,
		EpisodeTitle:         "Pilot",
		MediaFolderPath:      "/media/tv/Show",
		TargetFilePath:       "/media/tv/Show/S01E01.mkv",
		MatchesTargetTags:    false,
		EligibilityStatus:    "waiting_for_tags",
		SeriesMonitored:      boolPtr(true),
	}
}

// boolPtr is the *bool spelling of a monitored level, so a test item can say
// "the series is monitored" without a local variable.
func boolPtr(v bool) *bool { return &v }

// TestSyncLibraryCacheDiffUpsert pins the M6-1 diff semantics: new rows are
// inserted, changed rows are updated in place (ids preserved), unchanged rows
// are left alone and vanished rows are deleted.
func TestSyncLibraryCacheDiffUpsert(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	instanceID := syncFixture(t, s, ctx)

	first := []LibraryCacheItem{
		movieItem(1, "Shrek"),
		movieItem(2, "Minions"),
		episodeItem(10, 3, 1, 1),
	}
	stats, err := s.SyncLibraryCache(ctx, instanceID, first)
	if err != nil {
		t.Fatalf("SyncLibraryCache (insert): %v", err)
	}
	if stats.Inserted != 3 || stats.Updated != 0 || stats.Unchanged != 0 || stats.Deleted != 0 {
		t.Fatalf("first pass stats = %+v, want 3 inserted", stats)
	}

	ids := map[string]int64{}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, media_type, external_item_id FROM arr_library_cache ORDER BY id`)
	if err != nil {
		t.Fatalf("select rows: %v", err)
	}
	for rows.Next() {
		var (
			id         int64
			mediaType  string
			externalID int64
		)
		if err := rows.Scan(&id, &mediaType, &externalID); err != nil {
			t.Fatalf("scan row: %v", err)
		}
		ids[keyOf(mediaType, externalID)] = id
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate rows: %v", err)
	}
	_ = rows.Close()

	// Second pass: one unchanged, one changed (title/language/tags), one new,
	// one vanished (the episode disappears from the snapshot).
	shrek := movieItem(1, "Shrek")
	changed := movieItem(2, "Minions")
	changed.OriginalLanguageISO2 = "ja"
	changed.Year = 2015
	changed.TargetFilePath = "/media/movies/Minions/Minions.mkv"
	changed.MatchesTargetTags = false
	changed.EligibilityStatus = "waiting_for_tags"
	second := []LibraryCacheItem{shrek, changed, movieItem(4, "Arrival")}

	stats, err = s.SyncLibraryCache(ctx, instanceID, second)
	if err != nil {
		t.Fatalf("SyncLibraryCache (diff): %v", err)
	}
	if stats.Inserted != 1 || stats.Updated != 1 || stats.Unchanged != 1 || stats.Deleted != 1 {
		t.Fatalf("second pass stats = %+v, want 1 inserted / 1 updated / 1 unchanged / 1 deleted", stats)
	}

	var (
		movieID     int64
		title       string
		lang        string
		year        int
		target      string
		matches     bool
		eligibility string
	)
	if err := s.DB.QueryRowContext(ctx,
		`SELECT id, title, original_language_iso2, year, target_file_path,
		        matches_target_tags, eligibility_status
		 FROM arr_library_cache WHERE media_type = 'movie' AND external_item_id = 2`).
		Scan(&movieID, &title, &lang, &year, &target, &matches, &eligibility); err != nil {
		t.Fatalf("select changed row: %v", err)
	}
	if title != "Minions" || lang != "ja" || year != 2015 ||
		target != "/media/movies/Minions/Minions.mkv" || matches || eligibility != "waiting_for_tags" {
		t.Fatalf("changed row = %q/%q/%d/%q/%v/%q", title, lang, year, target, matches, eligibility)
	}

	var shrekID int64
	if err := s.DB.QueryRowContext(ctx,
		`SELECT id FROM arr_library_cache WHERE media_type = 'movie' AND external_item_id = 1`).
		Scan(&shrekID); err != nil {
		t.Fatalf("select unchanged row: %v", err)
	}
	if shrekID != ids[keyOf("movie", 1)] {
		t.Errorf("unchanged row id = %d, want %d (ids must be preserved)", shrekID, ids[keyOf("movie", 1)])
	}

	var episodeCount int
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM arr_library_cache WHERE media_type = 'episode'`).Scan(&episodeCount); err != nil {
		t.Fatalf("count episodes: %v", err)
	}
	if episodeCount != 0 {
		t.Errorf("vanished episode rows = %d, want 0", episodeCount)
	}
}

// TestSyncLibraryCacheDeletedRowUnlinksManualMatch documents the deletion
// choice: vanishing arr items are deleted, and the FK (ON DELETE SET NULL) only
// unlinks the manual match instead of forbidding it.
func TestSyncLibraryCacheDeletedRowUnlinksManualMatch(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	instanceID := syncFixture(t, s, ctx)

	if _, err := s.SyncLibraryCache(ctx, instanceID, []LibraryCacheItem{movieItem(1, "Shrek")}); err != nil {
		t.Fatalf("SyncLibraryCache: %v", err)
	}
	var cacheID int64
	if err := s.DB.QueryRowContext(ctx, `SELECT id FROM arr_library_cache`).Scan(&cacheID); err != nil {
		t.Fatalf("select cache id: %v", err)
	}
	if _, err := s.RecordImportCandidate(ctx, "/watch/donor.mkv", "donor.mkv", 1); err != nil {
		t.Fatalf("record candidate: %v", err)
	}
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE import_queue SET matched_arr_instance_id = ?, matched_library_cache_id = ?
		 WHERE source_file_path = '/watch/donor.mkv'`, instanceID, cacheID); err != nil {
		t.Fatalf("link candidate: %v", err)
	}

	if _, err := s.SyncLibraryCache(ctx, instanceID, nil); err != nil {
		t.Fatalf("SyncLibraryCache (empty snapshot): %v", err)
	}

	var stillLinked bool
	if err := s.DB.QueryRowContext(ctx,
		`SELECT matched_library_cache_id IS NOT NULL FROM import_queue
		 WHERE source_file_path = '/watch/donor.mkv'`).Scan(&stillLinked); err != nil {
		t.Fatalf("read candidate link: %v", err)
	}
	if stillLinked {
		t.Error("candidate still links a deleted library row; ON DELETE SET NULL must unlink it")
	}
}

// TestSyncLibraryCacheScopedToInstance proves one instance's sync never touches
// rows cached for another instance.
func TestSyncLibraryCacheScopedToInstance(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	first := syncFixture(t, s, ctx)
	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4)
		 VALUES ('tv', 'sonarr', 'http://sonarr.invalid', x'00', '0000')`)
	if err != nil {
		t.Fatalf("insert second instance: %v", err)
	}
	second, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("second id: %v", err)
	}

	if _, err := s.SyncLibraryCache(ctx, first, []LibraryCacheItem{movieItem(1, "Shrek")}); err != nil {
		t.Fatalf("sync first: %v", err)
	}
	if _, err := s.SyncLibraryCache(ctx, second, []LibraryCacheItem{episodeItem(5, 3, 1, 1)}); err != nil {
		t.Fatalf("sync second: %v", err)
	}
	// Resyncing the first instance with an empty snapshot must not delete the
	// second instance's episode.
	if _, err := s.SyncLibraryCache(ctx, first, nil); err != nil {
		t.Fatalf("sync first (empty): %v", err)
	}
	var count int
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM arr_library_cache WHERE arr_instance_id = ?`, second).Scan(&count); err != nil {
		t.Fatalf("count second rows: %v", err)
	}
	if count != 1 {
		t.Errorf("second instance rows = %d, want 1", count)
	}
}

func TestArrInstanceByKindAndSave(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()

	if _, ok, err := s.ArrInstanceByKind(ctx, "radarr"); err != nil || ok {
		t.Fatalf("ArrInstanceByKind(absent) = ok %v, err %v", ok, err)
	}

	id, err := s.SaveArrInstance(ctx, ArrInstanceSyncRow{
		Name:        "Radarr",
		Kind:        "radarr",
		BaseURL:     "http://radarr:7878",
		APIKeyEnc:   []byte{1, 2, 3},
		APIKeyLast4: "1234",
		Enabled:     true,
	})
	if err != nil {
		t.Fatalf("SaveArrInstance (insert): %v", err)
	}

	row, ok, err := s.ArrInstanceByKind(ctx, "radarr")
	if err != nil || !ok {
		t.Fatalf("ArrInstanceByKind = ok %v, err %v", ok, err)
	}
	if row.ID != id || row.BaseURL != "http://radarr:7878" || !row.Enabled || row.APIKeyLast4 != "1234" {
		t.Fatalf("row = %+v", row)
	}

	row.BaseURL = "http://radarr.local:7878"
	row.Enabled = false
	updatedID, err := s.SaveArrInstance(ctx, row)
	if err != nil {
		t.Fatalf("SaveArrInstance (update): %v", err)
	}
	if updatedID != id {
		t.Errorf("update id = %d, want %d", updatedID, id)
	}
	var name, baseURL string
	var enabled bool
	if err := s.DB.QueryRowContext(ctx,
		`SELECT name, base_url, enabled FROM arr_instances WHERE id = ?`, id).
		Scan(&name, &baseURL, &enabled); err != nil {
		t.Fatalf("read updated row: %v", err)
	}
	if baseURL != "http://radarr.local:7878" || enabled {
		t.Errorf("updated row = %q/%v", baseURL, enabled)
	}
	if name != "Radarr" {
		t.Errorf("name = %q, want Radarr", name)
	}

	if err := s.TouchArrInstanceSync(ctx, id); err != nil {
		t.Fatalf("TouchArrInstanceSync: %v", err)
	}
	var lastSync *string
	if err := s.DB.QueryRowContext(ctx,
		`SELECT last_sync_at FROM arr_instances WHERE id = ?`, id).Scan(&lastSync); err != nil {
		t.Fatalf("read last_sync_at: %v", err)
	}
	if lastSync == nil || *lastSync == "" {
		t.Error("last_sync_at not recorded")
	}
}

// TestDisableArrInstanceAndUnconfigured pins the two maintenance writes: one
// disables a single kind idempotently, the other disables every kind absent
// from the configured set (and everything when that set is empty). Rows are
// kept, never deleted.
func TestDisableArrInstanceAndUnconfigured(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	for _, kind := range []string{"radarr", "sonarr"} {
		if _, err := s.DB.ExecContext(ctx,
			`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4)
			 VALUES (?, ?, 'http://x.invalid', x'00', '0000')`, kind, kind); err != nil {
			t.Fatalf("insert %s: %v", kind, err)
		}
	}
	enabled := func(kind string) bool {
		var on bool
		if err := s.DB.QueryRowContext(ctx,
			`SELECT enabled FROM arr_instances WHERE type = ?`, kind).Scan(&on); err != nil {
			t.Fatalf("read %s enabled: %v", kind, err)
		}
		return on
	}

	if err := s.DisableArrInstance(ctx, "radarr"); err != nil {
		t.Fatalf("DisableArrInstance: %v", err)
	}
	if err := s.DisableArrInstance(ctx, "radarr"); err != nil {
		t.Fatalf("DisableArrInstance (idempotent): %v", err)
	}
	if enabled("radarr") {
		t.Error("radarr stayed enabled")
	}
	if !enabled("sonarr") {
		t.Error("sonarr was disabled by a single-kind write")
	}

	// Only sonarr is configured: radarr stays disabled, sonarr is left alone.
	if err := s.DisableUnconfiguredArrInstances(ctx, []string{"sonarr"}); err != nil {
		t.Fatalf("DisableUnconfiguredArrInstances: %v", err)
	}
	if enabled("radarr") || !enabled("sonarr") {
		t.Fatalf("after sonarr-only reconcile = radarr %v / sonarr %v, want false/true",
			enabled("radarr"), enabled("sonarr"))
	}

	// An empty configured set disables every row.
	if err := s.DisableUnconfiguredArrInstances(ctx, nil); err != nil {
		t.Fatalf("DisableUnconfiguredArrInstances (empty): %v", err)
	}
	if enabled("radarr") || enabled("sonarr") {
		t.Error("an empty configured set must disable every instance row")
	}
	var rows int
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM arr_instances`).Scan(&rows); err != nil {
		t.Fatalf("count instances: %v", err)
	}
	if rows != 2 {
		t.Errorf("arr_instances rows = %d, want 2 (disabled, never deleted)", rows)
	}
}

func TestSyncLibraryCacheRejectsUnknownMediaType(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	instanceID := syncFixture(t, s, ctx)

	bad := movieItem(1, "Shrek")
	bad.MediaType = "series"
	if _, err := s.SyncLibraryCache(ctx, instanceID, []LibraryCacheItem{bad}); err == nil {
		t.Fatal("SyncLibraryCache accepted media_type series")
	} else if !errors.Is(err, ErrInvalidLibraryItem) {
		t.Fatalf("error = %v, want ErrInvalidLibraryItem", err)
	}
}

// TestSyncRecordsLastSeenAt pins the observation semantics of migration 0005:
// a second pass over unchanged rows keeps their id and updated_at (content did
// not change) while last_seen_at moves.
func TestSyncRecordsLastSeenAt(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	instanceID := syncFixture(t, s, ctx)

	items := []LibraryCacheItem{movieItem(1, "Shrek"), movieItem(2, "Minions")}
	if _, err := s.SyncLibraryCache(ctx, instanceID, items); err != nil {
		t.Fatalf("SyncLibraryCache (first pass): %v", err)
	}

	ids := map[int64]int64{}
	updated := map[int64]string{}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, external_item_id, COALESCE(updated_at, ''), COALESCE(last_seen_at, '')
		 FROM arr_library_cache ORDER BY id`)
	if err != nil {
		t.Fatalf("select rows: %v", err)
	}
	for rows.Next() {
		var id, external int64
		var upd, seen string
		if err := rows.Scan(&id, &external, &upd, &seen); err != nil {
			t.Fatalf("scan row: %v", err)
		}
		ids[external] = id
		updated[external] = upd
		if seen == "" {
			t.Errorf("first pass did not stamp last_seen_at for external id %d", external)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate rows: %v", err)
	}
	_ = rows.Close()

	// Age the observation stamps so the second pass is distinguishable even
	// within the same second (timestamps are stored with 1 s resolution).
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE arr_library_cache SET last_seen_at = '2020-01-01 00:00:00'`); err != nil {
		t.Fatalf("age last_seen_at: %v", err)
	}

	stats, err := s.SyncLibraryCache(ctx, instanceID, items)
	if err != nil {
		t.Fatalf("SyncLibraryCache (second pass): %v", err)
	}
	if stats.Unchanged != 2 || stats.Inserted != 0 || stats.Updated != 0 || stats.Deleted != 0 {
		t.Fatalf("second pass stats = %+v, want 2 unchanged", stats)
	}

	for _, external := range []int64{1, 2} {
		var (
			id       int64
			upd      string
			lastSeen sql.NullString
		)
		if err := s.DB.QueryRowContext(ctx,
			`SELECT id, COALESCE(updated_at, ''), last_seen_at
			 FROM arr_library_cache WHERE external_item_id = ?`, external).
			Scan(&id, &upd, &lastSeen); err != nil {
			t.Fatalf("select row %d: %v", external, err)
		}
		if id != ids[external] {
			t.Errorf("row %d id = %d, want %d (must stay stable)", external, id, ids[external])
		}
		if upd != updated[external] {
			t.Errorf("row %d updated_at = %q, want %q (content did not change)",
				external, upd, updated[external])
		}
		if !lastSeen.Valid || lastSeen.String == "" || lastSeen.String == "2020-01-01 00:00:00" {
			t.Errorf("row %d last_seen_at = %v, want a fresh stamp", external, lastSeen)
		}
	}
}

// syncHealth is the arr_instances health projection the Library screen reads.
type syncHealth struct {
	syncOK    sql.NullInt64
	syncError sql.NullString
	attemptAt sql.NullString
	lastSync  sql.NullString
}

func readSyncHealth(t *testing.T, s *Store, ctx context.Context, id int64) syncHealth {
	t.Helper()
	var h syncHealth
	if err := s.DB.QueryRowContext(ctx,
		`SELECT last_sync_ok, last_sync_error, last_attempt_at, last_sync_at
		 FROM arr_instances WHERE id = ?`, id).
		Scan(&h.syncOK, &h.syncError, &h.attemptAt, &h.lastSync); err != nil {
		t.Fatalf("read sync health: %v", err)
	}
	return h
}

// TestFailedPassRecordsHealthAndKeepsSnapshot pins the failure contract: the
// last ATTEMPT is recorded (ok=0, cause, attempt stamp) while the last SUCCESS
// and every cached row stay exactly as they were.
func TestFailedPassRecordsHealthAndKeepsSnapshot(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	instanceID := syncFixture(t, s, ctx)

	if _, err := s.SyncLibraryCache(ctx, instanceID, []LibraryCacheItem{movieItem(1, "Shrek")}); err != nil {
		t.Fatalf("SyncLibraryCache: %v", err)
	}
	if err := s.TouchArrInstanceSync(ctx, instanceID); err != nil {
		t.Fatalf("TouchArrInstanceSync: %v", err)
	}
	before := readSyncHealth(t, s, ctx, instanceID)
	if !before.syncOK.Valid || before.syncOK.Int64 != 1 || !before.lastSync.Valid || before.lastSync.String == "" {
		t.Fatalf("pre-failure health = %+v, want ok=1 with last_sync_at", before)
	}
	var cacheID int64
	var cacheUpdated string
	if err := s.DB.QueryRowContext(ctx,
		`SELECT id, COALESCE(updated_at, '') FROM arr_library_cache`).Scan(&cacheID, &cacheUpdated); err != nil {
		t.Fatalf("read cache row: %v", err)
	}

	cause := "arr: list radarr movies: dial tcp 10.0.0.5:7878: connection refused"
	if err := s.RecordArrInstanceSyncFailure(ctx, instanceID, cause); err != nil {
		t.Fatalf("RecordArrInstanceSyncFailure: %v", err)
	}

	after := readSyncHealth(t, s, ctx, instanceID)
	if !after.syncOK.Valid || after.syncOK.Int64 != 0 {
		t.Errorf("last_sync_ok = %v, want 0", after.syncOK)
	}
	if !after.syncError.Valid || after.syncError.String != cause {
		t.Errorf("last_sync_error = %v, want %q", after.syncError, cause)
	}
	if !after.attemptAt.Valid || after.attemptAt.String == "" {
		t.Error("last_attempt_at not stamped on a failed pass")
	}
	if after.lastSync != before.lastSync {
		t.Errorf("last_sync_at = %v, want %v (a failure must not rewrite the last success)",
			after.lastSync, before.lastSync)
	}

	var gotID int64
	var gotUpdated string
	if err := s.DB.QueryRowContext(ctx,
		`SELECT id, COALESCE(updated_at, '') FROM arr_library_cache`).Scan(&gotID, &gotUpdated); err != nil {
		t.Fatalf("re-read cache row: %v", err)
	}
	if gotID != cacheID || gotUpdated != cacheUpdated {
		t.Errorf("cache row = %d/%q, want %d/%q (snapshot must survive a failed pass)",
			gotID, gotUpdated, cacheID, cacheUpdated)
	}

	// A pathological cause is capped, and credentials are redacted even if a
	// caller forgot to scrub them.
	if err := s.RecordArrInstanceSyncFailure(ctx, instanceID,
		"boom api_key=super-secret-value "+strings.Repeat("x", 900)); err != nil {
		t.Fatalf("RecordArrInstanceSyncFailure (long cause): %v", err)
	}
	capped := readSyncHealth(t, s, ctx, instanceID)
	if len(capped.syncError.String) != SyncHealthCauseLimit {
		t.Errorf("stored cause length = %d, want %d", len(capped.syncError.String), SyncHealthCauseLimit)
	}
	if strings.Contains(capped.syncError.String, "super-secret-value") {
		t.Errorf("stored cause leaked an API key: %q", capped.syncError.String)
	}
}

// TestSyncSuccessClearsPreviousError pins the recovery path: the next good pass
// sets ok=1 and clears the stored error.
func TestSyncSuccessClearsPreviousError(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	instanceID := syncFixture(t, s, ctx)

	if err := s.RecordArrInstanceSyncFailure(ctx, instanceID, "arr: GET /movie: HTTP 500"); err != nil {
		t.Fatalf("RecordArrInstanceSyncFailure: %v", err)
	}
	if h := readSyncHealth(t, s, ctx, instanceID); !h.syncError.Valid || h.syncOK.Int64 != 0 {
		t.Fatalf("health after failure = %+v, want a stored error", h)
	}

	if _, err := s.SyncLibraryCache(ctx, instanceID, []LibraryCacheItem{movieItem(1, "Shrek")}); err != nil {
		t.Fatalf("SyncLibraryCache: %v", err)
	}
	if err := s.TouchArrInstanceSync(ctx, instanceID); err != nil {
		t.Fatalf("TouchArrInstanceSync: %v", err)
	}

	h := readSyncHealth(t, s, ctx, instanceID)
	if !h.syncOK.Valid || h.syncOK.Int64 != 1 {
		t.Errorf("last_sync_ok = %v, want 1", h.syncOK)
	}
	if h.syncError.Valid {
		t.Errorf("last_sync_error = %q, want NULL after a successful pass", h.syncError.String)
	}
	if !h.lastSync.Valid || h.lastSync.String == "" || !h.attemptAt.Valid {
		t.Errorf("health = %+v, want last_sync_at and last_attempt_at stamped", h)
	}
}

// keyOf builds the identity key the sync matches on.
func keyOf(mediaType string, externalID int64) string {
	return mediaType + "|" + itoa(externalID)
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	neg := v < 0
	if neg {
		v = -v
	}
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// TestLibrarySyncWritesBothMonitoredLevels pins that the two levels survive the
// write independently: an unmonitored special under a monitored series stores
// 0 / 1, and a monitored episode under an unmonitored series stores 1 / 0.
func TestLibrarySyncWritesBothMonitoredLevels(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	instanceID := syncFixture(t, s, ctx)

	unmonitoredSpecial := episodeItem(10, 3, 1, 1)
	unmonitoredSpecial.Monitored = false
	unmonitoredSpecial.SeriesMonitored = boolPtr(true)

	monitoredInUnmonitoredSeries := episodeItem(11, 3, 1, 2)
	monitoredInUnmonitoredSeries.Monitored = true
	monitoredInUnmonitoredSeries.SeriesMonitored = boolPtr(false)

	if _, err := s.SyncLibraryCache(ctx, instanceID,
		[]LibraryCacheItem{unmonitoredSpecial, monitoredInUnmonitoredSeries}); err != nil {
		t.Fatalf("SyncLibraryCache: %v", err)
	}

	for externalID, want := range map[int64][2]bool{
		10: {false, true}, // 0 / 1
		11: {true, false}, // 1 / 0
	} {
		var monitored, seriesMonitored sql.NullBool
		if err := s.DB.QueryRowContext(ctx,
			`SELECT monitored, series_monitored FROM arr_library_cache
			 WHERE media_type = 'episode' AND external_item_id = ?`, externalID).
			Scan(&monitored, &seriesMonitored); err != nil {
			t.Fatalf("read episode %d monitored levels: %v", externalID, err)
		}
		if !monitored.Valid || monitored.Bool != want[0] {
			t.Errorf("episode %d monitored = %+v, want %v", externalID, monitored, want[0])
		}
		if !seriesMonitored.Valid || seriesMonitored.Bool != want[1] {
			t.Errorf("episode %d series_monitored = %+v, want %v", externalID, seriesMonitored, want[1])
		}
	}
}

// TestLibrarySyncMovieWritesNullSeriesMonitored pins the shape the migration
// left movies in: nil is the only correct value there, while an episode item
// with no series flag is refused before any write.
func TestLibrarySyncMovieWritesNullSeriesMonitored(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	instanceID := syncFixture(t, s, ctx)

	movie := movieItem(1, "Shrek") // SeriesMonitored stays nil
	if movie.SeriesMonitored != nil {
		t.Fatal("movieItem carries a series flag; a movie has no series level")
	}
	if _, err := s.SyncLibraryCache(ctx, instanceID, []LibraryCacheItem{movie}); err != nil {
		t.Fatalf("SyncLibraryCache (movie): %v", err)
	}
	var seriesMonitored sql.NullBool
	if err := s.DB.QueryRowContext(ctx,
		`SELECT series_monitored FROM arr_library_cache
		 WHERE media_type = 'movie' AND external_item_id = 1`).Scan(&seriesMonitored); err != nil {
		t.Fatalf("read movie series_monitored: %v", err)
	}
	if seriesMonitored.Valid {
		t.Errorf("movie series_monitored = %v, want NULL", seriesMonitored.Bool)
	}

	// An episode whose series level is unknown would read as an unmonitored
	// series, so the store refuses the item instead of writing NULL.
	orphan := episodeItem(10, 3, 1, 1)
	orphan.SeriesMonitored = nil
	if _, err := s.SyncLibraryCache(ctx, instanceID, []LibraryCacheItem{orphan}); !errors.Is(err, ErrInvalidLibraryItem) {
		t.Fatalf("SyncLibraryCache (episode with nil series flag) err = %v, want ErrInvalidLibraryItem", err)
	}
	var episodes int
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM arr_library_cache WHERE media_type = 'episode'`).Scan(&episodes); err != nil {
		t.Fatalf("count episodes: %v", err)
	}
	if episodes != 0 {
		t.Errorf("episode rows after the rejected snapshot = %d, want 0 (nothing half-applied)", episodes)
	}
}

// TestLibraryItemEqualSeesSeriesFlagOnly proves an arr-side series toggle lands
// on the next pass: no other field changes, yet the row is updated.
func TestLibraryItemEqualSeesSeriesFlagOnly(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	instanceID := syncFixture(t, s, ctx)

	item := episodeItem(10, 3, 1, 1)
	item.SeriesMonitored = boolPtr(true)
	if _, err := s.SyncLibraryCache(ctx, instanceID, []LibraryCacheItem{item}); err != nil {
		t.Fatalf("SyncLibraryCache (insert): %v", err)
	}
	stats, err := s.SyncLibraryCache(ctx, instanceID, []LibraryCacheItem{item})
	if err != nil {
		t.Fatalf("SyncLibraryCache (unchanged): %v", err)
	}
	if stats.Updated != 0 || stats.Unchanged != 1 {
		t.Fatalf("identical pass stats = %+v, want 1 unchanged", stats)
	}

	flipped := item
	flipped.SeriesMonitored = boolPtr(false)
	stats, err = s.SyncLibraryCache(ctx, instanceID, []LibraryCacheItem{flipped})
	if err != nil {
		t.Fatalf("SyncLibraryCache (series flag flipped): %v", err)
	}
	if stats.Updated != 1 || stats.Unchanged != 0 {
		t.Fatalf("series-flag pass stats = %+v, want 1 updated", stats)
	}
	var seriesMonitored sql.NullBool
	if err := s.DB.QueryRowContext(ctx,
		`SELECT series_monitored FROM arr_library_cache WHERE media_type = 'episode' AND external_item_id = 10`).
		Scan(&seriesMonitored); err != nil {
		t.Fatalf("read series_monitored: %v", err)
	}
	if !seriesMonitored.Valid || seriesMonitored.Bool {
		t.Errorf("series_monitored after the flip = %+v, want 0", seriesMonitored)
	}
}
