package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

// testFS builds an in-memory migrations tree rooted at "migrations/" so
// loadMigrations/migrate can be exercised without touching the go:embed copy.
func testFS(files map[string]string) fstest.MapFS {
	fsys := make(fstest.MapFS, len(files))
	for name, body := range files {
		fsys["migrations/"+name] = &fstest.MapFile{Data: []byte(body)}
	}
	return fsys
}

// testDB opens a throwaway SQLite database for migration-runner tests.
func testDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", dsn(filepath.Join(t.TempDir(), "test.db")))
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db
}

func tableExists(t *testing.T, db *sql.DB, name string) bool {
	t.Helper()
	var n int
	if err := db.QueryRow(
		`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name,
	).Scan(&n); err != nil {
		t.Fatalf("query sqlite_master for %q: %v", name, err)
	}
	return n == 1
}

// columnExists reports whether table has a column named column (PRAGMA
// table_info is the only portable way SQLite exposes a column list).
func columnExists(t *testing.T, db *sql.DB, table, column string) bool {
	t.Helper()
	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		t.Fatalf("pragma table_info(%s): %v", table, err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			cid        int
			name, typ  string
			notNull    int
			defaultVal sql.NullString
			pk         int
		)
		if err := rows.Scan(&cid, &name, &typ, &notNull, &defaultVal, &pk); err != nil {
			t.Fatalf("scan table_info(%s): %v", table, err)
		}
		if name == column {
			return true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate table_info(%s): %v", table, err)
	}
	return false
}

// TestMigration0005Additive applies 0005 to a COPY of an existing database, so
// the pre-migration fixture stays untouched, and pins that the revision is
// purely additive (four new columns) and that re-running it is a no-op. Later
// revisions (0006) ride along on the same copy, so the expected end version is
// the highest embedded one.
func TestMigration0005Additive(t *testing.T) {
	dir := t.TempDir()
	livePath := filepath.Join(dir, "live.db")

	all, err := loadMigrations(embeddedMigrations)
	if err != nil {
		t.Fatalf("load migrations: %v", err)
	}

	// Build the pre-0005 database: every revision below 5, none of 5+.
	live, err := sql.Open("sqlite", dsn(livePath))
	if err != nil {
		t.Fatalf("open live db: %v", err)
	}
	live.SetMaxOpenConns(1)
	if _, err := live.Exec(schemaMigrationsDDL); err != nil {
		_ = live.Close()
		t.Fatalf("create schema_migrations: %v", err)
	}
	for _, m := range all {
		if m.Version >= 5 {
			continue
		}
		if err := applyMigration(live, m); err != nil {
			t.Fatalf("apply migration %d (%s): %v", m.Version, m.Name, err)
		}
	}
	if columnExists(t, live, "arr_instances", "last_sync_ok") {
		t.Fatal("live fixture already has last_sync_ok; it was not built pre-0005")
	}

	// Copy the database and migrate the copy — never the source.
	copyPath := filepath.Join(dir, "copy.db")
	if _, err := live.Exec(`VACUUM INTO ?`, copyPath); err != nil {
		_ = live.Close()
		t.Fatalf("copy database: %v", err)
	}
	if err := live.Close(); err != nil {
		t.Fatalf("close live db: %v", err)
	}

	copied, err := sql.Open("sqlite", dsn(copyPath))
	if err != nil {
		t.Fatalf("open copied db: %v", err)
	}
	defer copied.Close()
	copied.SetMaxOpenConns(1)

	// Converting the pre-0005 baseline applies 0005 and every later revision on
	// top of it, so the expected result is the highest embedded version.
	wantLatest := 0
	for _, m := range all {
		if m.Version > wantLatest {
			wantLatest = m.Version
		}
	}
	latest, err := migrate(copied, embeddedMigrations)
	if err != nil {
		t.Fatalf("migrate copy: %v", err)
	}
	if latest != wantLatest {
		t.Fatalf("migrated copy version = %d, want %d", latest, wantLatest)
	}

	for _, tc := range []struct{ table, column string }{
		{"arr_instances", "last_sync_ok"},
		{"arr_instances", "last_sync_error"},
		{"arr_instances", "last_attempt_at"},
		{"arr_library_cache", "last_seen_at"},
	} {
		if !columnExists(t, copied, tc.table, tc.column) {
			t.Errorf("%s.%s missing after 0005", tc.table, tc.column)
		}
	}

	// Idempotent: a second pass records nothing and adds no duplicate column.
	again, err := migrate(copied, embeddedMigrations)
	if err != nil {
		t.Fatalf("migrate copy (second pass): %v", err)
	}
	if again != latest {
		t.Errorf("second pass version = %d, want %d", again, latest)
	}
	var recorded int
	if err := copied.QueryRow(`SELECT count(*) FROM schema_migrations`).Scan(&recorded); err != nil {
		t.Fatalf("count migrations: %v", err)
	}
	if recorded != len(all) {
		t.Errorf("schema_migrations rows = %d, want %d", recorded, len(all))
	}

	// The source database never saw 0005.
	untouched, err := sql.Open("sqlite", dsn(livePath))
	if err != nil {
		t.Fatalf("reopen live db: %v", err)
	}
	defer untouched.Close()
	untouched.SetMaxOpenConns(1)
	if columnExists(t, untouched, "arr_library_cache", "last_seen_at") {
		t.Error("live database was migrated; migrations must run on a copy")
	}
}

// TestMigrateRollsBackFailedMigration pins the atomicity guarantee: a migration
// that fails halfway must leave neither its bookkeeping row nor any table it
// created before the failing statement.
func TestMigrateRollsBackFailedMigration(t *testing.T) {
	fsys := testFS(map[string]string{
		"0001_ok.sql":  "CREATE TABLE alpha (id INTEGER PRIMARY KEY);",
		"0002_bad.sql": "CREATE TABLE beta (id INTEGER PRIMARY KEY);\nINSERT INTO missing_table (x) VALUES (1);",
	})
	db := testDB(t)

	if _, err := migrate(db, fsys); err == nil {
		t.Fatal("migrate succeeded, want error from failing migration 0002")
	} else if !strings.Contains(err.Error(), "migration 2") {
		t.Errorf("error = %v, want mention of migration 2", err)
	}

	var rows, maxVersion int
	if err := db.QueryRow(`SELECT count(*), max(version) FROM schema_migrations`).Scan(&rows, &maxVersion); err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	if rows != 1 || maxVersion != 1 {
		t.Errorf("schema_migrations rows=%d max=%d, want rows=1 max=1", rows, maxVersion)
	}
	if !tableExists(t, db, "alpha") {
		t.Error("alpha table from successful migration 0001 is missing")
	}
	if tableExists(t, db, "beta") {
		t.Error("beta table from failed migration 0002 survived: transaction was not rolled back")
	}
}

// TestLoadMigrationsDuplicateVersion covers the duplicate-version guard.
func TestLoadMigrationsDuplicateVersion(t *testing.T) {
	fsys := testFS(map[string]string{
		"0001_a.sql": "SELECT 1;",
		"0001_b.sql": "SELECT 1;",
	})
	_, err := loadMigrations(fsys)
	if err == nil {
		t.Fatal("loadMigrations accepted two migrations with version 1")
	}
	if !strings.Contains(err.Error(), "duplicate migration version 1") {
		t.Errorf("error = %v, want duplicate version message", err)
	}
}

// TestLoadMigrationsInvalidNames covers the filename/version guards.
func TestLoadMigrationsInvalidNames(t *testing.T) {
	tests := []struct {
		name    string
		files   map[string]string
		wantErr string // substring; empty means the file must be skipped
	}{
		{name: "no separator", files: map[string]string{"0001.sql": "SELECT 1;"}, wantErr: "expected <version>_<name>.sql"},
		{name: "non numeric version", files: map[string]string{"abc_x.sql": "SELECT 1;"}, wantErr: "invalid version prefix"},
		{name: "zero version", files: map[string]string{"0000_zero.sql": "SELECT 1;"}, wantErr: "invalid version prefix"},
		{name: "negative version", files: map[string]string{"-5_neg.sql": "SELECT 1;"}, wantErr: "invalid version prefix"},
		{name: "non sql ignored", files: map[string]string{"README.md": "not a migration"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := loadMigrations(testFS(tc.files))
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("loadMigrations: %v", err)
				}
				if len(got) != 0 {
					t.Fatalf("loadMigrations returned %d migrations, want 0", len(got))
				}
				return
			}
			if err == nil {
				t.Fatalf("loadMigrations accepted %v", tc.files)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}

// TestMigration0013AddsQueueDismissalMarkers applies 0013 to a COPY of a
// database seeded at the 0001-0012 baseline. It pins that the upgrade is
// additive and lossless: the three nullable markers exist afterwards, rows
// written before them keep their status and error, and every marker reads NULL
// so the upgrade itself hides nothing from a queue.
func TestMigration0013AddsQueueDismissalMarkers(t *testing.T) {
	db := openPreMigrationsDB(t, 13) // every revision below 0013

	if columnExists(t, db, "import_queue", "dismissed_at") {
		t.Fatal("baseline already has import_queue.dismissed_at; it was not built pre-0013")
	}

	// Seed the rows the previous release would have persisted: a failed donor
	// row and a failed mux job, both with their error recorded.
	res, err := db.Exec(
		`INSERT INTO import_queue (source_file_path, filename, file_size, status, error_message)
		 VALUES ('/watch/Donor.mkv', 'Donor.mkv', 2048, ?, 'mkvextract: boom')`,
		string(ImportFailed))
	if err != nil {
		t.Fatalf("insert the pre-0013 queue row: %v", err)
	}
	queueID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("queue id: %v", err)
	}

	res, err = db.Exec(
		`INSERT INTO vault_media (media_type, title, vault_folder_path)
		 VALUES ('movie', 'Donor', '/vault/Donor')`)
	if err != nil {
		t.Fatalf("insert vault media: %v", err)
	}
	mediaID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("vault media id: %v", err)
	}
	res, err = db.Exec(
		`INSERT INTO audio_tracks
		 (vault_media_id, group_uuid, lang_iso2, file_path, sha256, codec, channels, channel_count)
		 VALUES (?, 'g1', 'pl', '/vault/Donor/Donor.pl.mka', 'sha', 'eac3', '2.0', 2)`,
		mediaID)
	if err != nil {
		t.Fatalf("insert the pre-0013 track: %v", err)
	}
	trackID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("track id: %v", err)
	}
	res, err = db.Exec(
		`INSERT INTO sync_mux_jobs
		 (target_track_id, target_video_path, target_lang_iso2, status, error_message)
		 VALUES (?, '/media/Donor/Donor.mkv', 'pl', ?, 'mkvmerge: boom')`,
		trackID, SyncJobFailed)
	if err != nil {
		t.Fatalf("insert the pre-0013 job: %v", err)
	}
	jobID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("job id: %v", err)
	}

	// Migrate a copy, never the seeded source.
	copyPath := filepath.Join(t.TempDir(), "copy.db")
	if _, err := db.Exec(`VACUUM INTO ?`, copyPath); err != nil {
		t.Fatalf("copy database: %v", err)
	}
	copied, err := sql.Open("sqlite", dsn(copyPath))
	if err != nil {
		t.Fatalf("open copied db: %v", err)
	}
	defer copied.Close()
	copied.SetMaxOpenConns(1)

	all, err := loadMigrations(embeddedMigrations)
	if err != nil {
		t.Fatalf("load migrations: %v", err)
	}
	var target migration
	found := false
	for _, m := range all {
		if m.Version == 13 {
			target, found = m, true
		}
	}
	if !found {
		t.Fatal("migration 0013 is not embedded; the file must be migrations/0013_<name>.sql")
	}
	if target.Name != "queue_dismissal" {
		t.Errorf("migration 13 name = %q, want %q", target.Name, "queue_dismissal")
	}

	latest, err := migrate(copied, embeddedMigrations)
	if err != nil {
		t.Fatalf("migrate copy: %v", err)
	}
	if want := latestMigrationVersion(t); latest != want {
		t.Fatalf("migrated copy version = %d, want %d", latest, want)
	}

	for _, tc := range []struct{ table, column string }{
		{"import_queue", "dismissed_at"},
		{"sync_mux_jobs", "dismissed_at"},
		{"sync_mux_jobs", "mux_requested_at"},
	} {
		if !columnExists(t, copied, tc.table, tc.column) {
			t.Errorf("%s.%s missing after 0013", tc.table, tc.column)
		}
	}

	// The pre-0013 rows survive the upgrade; both markers stay NULL, so nothing
	// is dismissed and no mux is requested by the migration.
	var (
		status, message string
		dismissed       sql.NullString
	)
	if err := copied.QueryRow(
		`SELECT status, COALESCE(error_message, ''), dismissed_at FROM import_queue WHERE id = ?`,
		queueID,
	).Scan(&status, &message, &dismissed); err != nil {
		t.Fatalf("read the migrated queue row: %v", err)
	}
	if status != string(ImportFailed) || message != "mkvextract: boom" {
		t.Errorf("queue row = %q/%q, want failed with the stored error", status, message)
	}
	if dismissed.Valid {
		t.Errorf("queue row dismissed_at = %q, want NULL", dismissed.String)
	}

	var (
		jobStatus                  SyncJobStatus
		jobMessage                 string
		jobDismissed, jobRequested sql.NullString
	)
	if err := copied.QueryRow(
		`SELECT status, COALESCE(error_message, ''), dismissed_at, mux_requested_at
		 FROM sync_mux_jobs WHERE id = ?`, jobID,
	).Scan(&jobStatus, &jobMessage, &jobDismissed, &jobRequested); err != nil {
		t.Fatalf("read the migrated job: %v", err)
	}
	if jobStatus != SyncJobFailed || jobMessage != "mkvmerge: boom" {
		t.Errorf("job = %q/%q, want failed with the stored error", jobStatus, jobMessage)
	}
	if jobDismissed.Valid || jobRequested.Valid {
		t.Errorf("job markers = (%v, %v), want both NULL", jobDismissed, jobRequested)
	}
}

// TestMigration0022AddsStudioOverrideAndPublishRequest applies 0022 to a COPY
// of a database seeded at the 0001-0021 baseline. It pins that the upgrade is
// additive and lossless: a job written before the migration keeps its status
// and error, and both Studio columns read NULL so the row behaves as before.
func TestMigration0022AddsStudioOverrideAndPublishRequest(t *testing.T) {
	db := openPreMigrationsDB(t, 22) // every revision below 0022

	for _, column := range []string{"config_override_json", "publish_requested_at"} {
		if columnExists(t, db, "sync_mux_jobs", column) {
			t.Fatalf("baseline already has sync_mux_jobs.%s; it was not built pre-0022", column)
		}
	}

	// Seed the rows the previous release would have persisted: a vault track
	// and a failed mux job for it, with the error recorded.
	res, err := db.Exec(
		`INSERT INTO vault_media (media_type, title, vault_folder_path)
		 VALUES ('movie', 'Studio', '/vault/Studio')`)
	if err != nil {
		t.Fatalf("insert vault media: %v", err)
	}
	mediaID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("vault media id: %v", err)
	}
	res, err = db.Exec(
		`INSERT INTO audio_tracks
		 (vault_media_id, group_uuid, lang_iso2, file_path, sha256, codec, channels, channel_count)
		 VALUES (?, 'g1', 'pl', '/vault/Studio/Studio.pl.mka', 'sha', 'eac3', '2.0', 2)`,
		mediaID)
	if err != nil {
		t.Fatalf("insert the pre-0022 track: %v", err)
	}
	trackID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("track id: %v", err)
	}
	res, err = db.Exec(
		`INSERT INTO sync_mux_jobs
		 (target_track_id, target_video_path, target_lang_iso2, status, error_message)
		 VALUES (?, '/media/Studio/Studio.mkv', 'pl', ?, 'mkvmerge: boom')`,
		trackID, SyncJobFailed)
	if err != nil {
		t.Fatalf("insert the pre-0022 job: %v", err)
	}
	jobID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("job id: %v", err)
	}

	// Migrate a copy, never the seeded source.
	copyPath := filepath.Join(t.TempDir(), "copy.db")
	if _, err := db.Exec(`VACUUM INTO ?`, copyPath); err != nil {
		t.Fatalf("copy database: %v", err)
	}
	copied, err := sql.Open("sqlite", dsn(copyPath))
	if err != nil {
		t.Fatalf("open copied db: %v", err)
	}
	defer copied.Close()
	copied.SetMaxOpenConns(1)

	all, err := loadMigrations(embeddedMigrations)
	if err != nil {
		t.Fatalf("load migrations: %v", err)
	}
	var target migration
	found := false
	for _, m := range all {
		if m.Version == 22 {
			target, found = m, true
		}
	}
	if !found {
		t.Fatal("migration 0022 is not embedded; the file must be migrations/0022_<name>.sql")
	}
	if target.Name != "sync_studio" {
		t.Errorf("migration 22 name = %q, want %q", target.Name, "sync_studio")
	}

	latest, err := migrate(copied, embeddedMigrations)
	if err != nil {
		t.Fatalf("migrate copy: %v", err)
	}
	if want := latestMigrationVersion(t); latest != want {
		t.Fatalf("migrated copy version = %d, want %d", latest, want)
	}

	if !columnExists(t, copied, "sync_mux_jobs", "config_override_json") {
		t.Error("sync_mux_jobs.config_override_json missing after 0022")
	}
	if !columnExists(t, copied, "sync_mux_jobs", "publish_requested_at") {
		t.Error("sync_mux_jobs.publish_requested_at missing after 0022")
	}

	// The pre-0022 job survives the upgrade; both Studio columns stay NULL, so
	// no override is invented and no publish is requested by the migration.
	var (
		jobStatus   SyncJobStatus
		jobMessage  string
		overrideRaw sql.NullString
		publishRaw  sql.NullString
	)
	if err := copied.QueryRow(
		`SELECT status, COALESCE(error_message, ''), config_override_json, publish_requested_at
		 FROM sync_mux_jobs WHERE id = ?`, jobID,
	).Scan(&jobStatus, &jobMessage, &overrideRaw, &publishRaw); err != nil {
		t.Fatalf("read the migrated job: %v", err)
	}
	if jobStatus != SyncJobFailed || jobMessage != "mkvmerge: boom" {
		t.Errorf("job = %q/%q, want failed with the stored error", jobStatus, jobMessage)
	}
	if overrideRaw.Valid || publishRaw.Valid {
		t.Errorf("studio columns = (%v, %v), want both NULL", overrideRaw, publishRaw)
	}
}

// TestMigrateRejectsGapFill covers forward-only semantics: an unapplied
// migration below the highest recorded version must be rejected rather than
// silently applied out of order.
func TestMigrateRejectsGapFill(t *testing.T) {
	db := testDB(t)
	if _, err := db.Exec(schemaMigrationsDDL); err != nil {
		t.Fatalf("create schema_migrations: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO schema_migrations (version, name) VALUES (2, 'two')`); err != nil {
		t.Fatalf("record version 2: %v", err)
	}

	fsys := testFS(map[string]string{
		"0001_one.sql": "CREATE TABLE one_t (id INTEGER PRIMARY KEY);",
		"0002_two.sql": "CREATE TABLE two_t (id INTEGER PRIMARY KEY);",
	})
	if _, err := migrate(db, fsys); err == nil {
		t.Fatal("migrate gap-filled version 1 below recorded version 2, want error")
	}

	if tableExists(t, db, "one_t") {
		t.Error("gap-fill migration 0001 was applied despite the guard")
	}
	var rows int
	if err := db.QueryRow(`SELECT count(*) FROM schema_migrations`).Scan(&rows); err != nil {
		t.Fatalf("count migrations: %v", err)
	}
	if rows != 1 {
		t.Errorf("schema_migrations rows = %d, want 1", rows)
	}
}

// TestOpenCorrectsLoosePermissions pre-creates a world-readable data dir and
// database file, then requires Open to tighten both.
func TestOpenCorrectsLoosePermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	dbPath := filepath.Join(dir, DBFile)
	if err := os.WriteFile(dbPath, nil, 0o644); err != nil {
		t.Fatalf("create db file: %v", err)
	}
	if err := os.Chmod(dbPath, 0o644); err != nil { // defeat umask
		t.Fatalf("chmod db file: %v", err)
	}
	if err := os.Chmod(dir, 0o755); err != nil { // defeat umask
		t.Fatalf("chmod dir: %v", err)
	}

	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()

	di, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat data dir: %v", err)
	}
	if got := di.Mode().Perm(); got != dirPerm {
		t.Errorf("data dir perms = %o, want %o", got, dirPerm)
	}
	fi, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("stat db: %v", err)
	}
	if got := fi.Mode().Perm(); got != filePerm {
		t.Errorf("db perms = %o, want %o", got, filePerm)
	}
}

// TestOpenHardensDatabaseFileBeforeMigrating pins the perms-window fix: a
// pre-existing loose db file must be tightened right after pre-creation, before
// open/ping/migration can fail. A corrupt file forces Open to fail after that
// point, so only an early Chmod can leave the file at 0600.
func TestOpenHardensDatabaseFileBeforeMigrating(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	dbPath := filepath.Join(dir, DBFile)
	if err := os.WriteFile(dbPath, []byte("this is not a sqlite database"), 0o644); err != nil {
		t.Fatalf("create corrupt db file: %v", err)
	}
	if err := os.Chmod(dbPath, 0o644); err != nil {
		t.Fatalf("chmod db file: %v", err)
	}

	if s, err := Open(dir); err == nil {
		s.Close()
		t.Fatal("Open succeeded on a corrupt database file, want error")
	}

	fi, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("stat db: %v", err)
	}
	if got := fi.Mode().Perm(); got != filePerm {
		t.Errorf("db perms after failed Open = %o, want %o (loose file must be tightened before open/migrate)", got, filePerm)
	}
}
