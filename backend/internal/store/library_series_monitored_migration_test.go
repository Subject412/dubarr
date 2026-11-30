package store

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

// TestMigration0015AddsSeriesMonitoredColumn applies 0015 to a database seeded
// at the 0001-0014 baseline, where every episode row's monitored value is
// really its series' flag. It pins what the migration promises: the column
// exists afterwards, every pre-existing episode row's series_monitored equals
// its old monitored, movie rows stay NULL (no series level), the revision is
// recorded exactly once so a restart cannot re-apply it, and schema.sql — the
// mirror of 0001_initial.sql — is untouched.
func TestMigration0015AddsSeriesMonitoredColumn(t *testing.T) {
	db := openPreMigrationsDB(t, 15) // every revision below 0015

	if columnExists(t, db, "arr_library_cache", "series_monitored") {
		t.Fatal("baseline already has arr_library_cache.series_monitored; it was not built pre-0015")
	}

	if _, err := db.Exec(
		`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4)
		 VALUES ('main', 'sonarr', 'http://sonarr.invalid', x'00', '0000')`); err != nil {
		t.Fatalf("insert arr instance: %v", err)
	}

	// Pre-0015 rows: an episode that was monitored, one that was not, and a
	// movie whose own monitored flag must not be copied into a series level.
	monitoredEpisode := insertEpisodeCacheRow(t, db, 1, 501, 7, 1)
	unmonitoredEpisode := insertEpisodeCacheRow(t, db, 1, 502, 7, 0)
	movieID := insertCacheRow(t, db, 1, 42, "Heat", sql.NullString{})
	if _, err := db.Exec(
		`UPDATE arr_library_cache SET monitored = 1 WHERE id = ?`, movieID); err != nil {
		t.Fatalf("set movie monitored = 1: %v", err)
	}

	all, err := loadMigrations(embeddedMigrations)
	if err != nil {
		t.Fatalf("load migrations: %v", err)
	}
	var target migration
	found := false
	for _, m := range all {
		if m.Version == 15 {
			target, found = m, true
		}
	}
	if !found {
		t.Fatal("migration 0015 is not embedded; the file must be migrations/0015_<name>.sql")
	}
	if target.Name != "library_series_monitored" {
		t.Errorf("migration 15 name = %q, want %q", target.Name, "library_series_monitored")
	}

	if err := applyMigration(db, target); err != nil {
		t.Fatalf("apply 0015: %v", err)
	}

	if !columnExists(t, db, "arr_library_cache", "series_monitored") {
		t.Fatal("arr_library_cache.series_monitored missing after 0015")
	}

	// The backfill copies the old (series-level) flag onto the episode's
	// series_monitored and leaves the episode's own monitored as it was; the
	// next sync pass rewrites that with the real per-episode flag.
	var monitored, seriesMonitored sql.NullInt64
	if err := db.QueryRow(
		`SELECT monitored, series_monitored FROM arr_library_cache WHERE id = ?`,
		monitoredEpisode,
	).Scan(&monitored, &seriesMonitored); err != nil {
		t.Fatalf("read the monitored episode: %v", err)
	}
	if !seriesMonitored.Valid || seriesMonitored.Int64 != 1 {
		t.Errorf("monitored episode series_monitored = %+v, want 1", seriesMonitored)
	}
	if !monitored.Valid || monitored.Int64 != 1 {
		t.Errorf("monitored episode monitored = %+v, want the pre-0015 1", monitored)
	}

	if err := db.QueryRow(
		`SELECT monitored, series_monitored FROM arr_library_cache WHERE id = ?`,
		unmonitoredEpisode,
	).Scan(&monitored, &seriesMonitored); err != nil {
		t.Fatalf("read the unmonitored episode: %v", err)
	}
	if !seriesMonitored.Valid || seriesMonitored.Int64 != 0 {
		t.Errorf("unmonitored episode series_monitored = %+v, want 0", seriesMonitored)
	}
	if !monitored.Valid || monitored.Int64 != 0 {
		t.Errorf("unmonitored episode monitored = %+v, want 0", monitored)
	}

	// A movie has no series level: even with monitored = 1, the new column
	// stays NULL rather than inventing a series.
	if err := db.QueryRow(
		`SELECT series_monitored FROM arr_library_cache WHERE id = ?`, movieID,
	).Scan(&seriesMonitored); err != nil {
		t.Fatalf("read the movie series_monitored: %v", err)
	}
	if seriesMonitored.Valid {
		t.Errorf("movie series_monitored = %d, want NULL", seriesMonitored.Int64)
	}

	// Restart: the runner sees 0015 recorded and applies only the revisions
	// that follow it, so the backfilled values survive.
	latest, err := migrate(db, embeddedMigrations)
	if err != nil {
		t.Fatalf("migrate after 0015 (restart): %v", err)
	}
	if want := latestMigrationVersion(t); latest != want {
		t.Errorf("migrated version = %d, want %d", latest, want)
	}
	var recorded int
	if err := db.QueryRow(
		`SELECT count(*) FROM schema_migrations WHERE version = 15`).Scan(&recorded); err != nil {
		t.Fatalf("count 0015 rows in schema_migrations: %v", err)
	}
	if recorded != 1 {
		t.Errorf("schema_migrations rows for version 15 = %d, want 1 (a restart must not re-apply it)", recorded)
	}
	var total int
	if err := db.QueryRow(`SELECT count(*) FROM schema_migrations`).Scan(&total); err != nil {
		t.Fatalf("count migrations: %v", err)
	}
	if total != len(all) {
		t.Errorf("schema_migrations rows = %d, want %d (one per embedded migration)", total, len(all))
	}
	if err := db.QueryRow(
		`SELECT series_monitored FROM arr_library_cache WHERE id = ?`, monitoredEpisode,
	).Scan(&seriesMonitored); err != nil {
		t.Fatalf("read series_monitored after the restart: %v", err)
	}
	if !seriesMonitored.Valid || seriesMonitored.Int64 != 1 {
		t.Errorf("series_monitored after the restart = %+v, want the backfilled 1", seriesMonitored)
	}

	// schema.sql mirrors 0001_initial.sql and must not grow a column that only
	// a forward migration owns.
	wantSchema, err := os.ReadFile(filepath.Join("migrations", "0001_initial.sql"))
	if err != nil {
		t.Fatalf("read 0001_initial.sql: %v", err)
	}
	gotSchema, err := os.ReadFile(filepath.Join("..", "..", "schema.sql"))
	if err != nil {
		t.Fatalf("read backend/schema.sql: %v", err)
	}
	if !bytes.Equal(gotSchema, wantSchema) {
		t.Error("backend/schema.sql drifted from internal/store/migrations/0001_initial.sql")
	}
	if bytes.Contains(gotSchema, []byte("series_monitored")) {
		t.Error("backend/schema.sql mentions series_monitored; 0015 is a forward migration only")
	}
}

// insertEpisodeCacheRow seeds one pre-0015 episode row and returns its id. The
// write names monitored explicitly, because that column is what the migration
// has to reinterpret.
func insertEpisodeCacheRow(t *testing.T, db *sql.DB, instanceID, externalID, seriesID int64, monitored int) int64 {
	t.Helper()
	res, err := db.Exec(
		`INSERT INTO arr_library_cache
		 (arr_instance_id, media_type, external_item_id, series_id, title,
		  season_number, episode_number, monitored, eligibility_status)
		 VALUES (?, 'episode', ?, ?, 'Show', 1, 1, ?, 'waiting_for_tags')`,
		instanceID, externalID, seriesID, monitored)
	if err != nil {
		t.Fatalf("insert episode cache row %d: %v", externalID, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("episode cache row id: %v", err)
	}
	return id
}
