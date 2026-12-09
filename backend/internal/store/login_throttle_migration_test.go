package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

// TestMigration0023AddsLoginThrottle applies 0023 to a COPY of a database built
// with every earlier revision, so the pre-0023 fixture stays untouched. It pins
// that the upgrade is additive, that the CHECK constraint is live, that a
// pre-existing row survives, and that re-running is a no-op.
func TestMigration0023AddsLoginThrottle(t *testing.T) {
	db := openPreMigrationsDB(t, 23) // every revision below 0023
	if tableExists(t, db, "login_throttle") {
		t.Fatal("baseline already has login_throttle; it was not built pre-0023")
	}
	if _, err := db.Exec(
		`INSERT INTO users (username, password_hash, is_admin) VALUES ('admin', 'x', 1)`,
	); err != nil {
		t.Fatalf("seed pre-0023 user: %v", err)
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

	version, err := migrate(copied, embeddedMigrations)
	if err != nil {
		t.Fatalf("migrate copy: %v", err)
	}
	if want := latestMigrationVersion(t); version != want {
		t.Fatalf("migrated copy version = %d, want %d", version, want)
	}
	if !tableExists(t, copied, "login_throttle") {
		t.Fatal("login_throttle missing after 0023")
	}

	var indexes int
	if err := copied.QueryRow(
		`SELECT count(*) FROM sqlite_master
		  WHERE type = 'index' AND name = 'login_throttle_last_failure'`,
	).Scan(&indexes); err != nil {
		t.Fatalf("look for login_throttle_last_failure: %v", err)
	}
	if indexes != 1 {
		t.Error("login_throttle_last_failure index missing after 0023")
	}

	// The scope CHECK is part of the table, not just a comment.
	if _, err := copied.Exec(
		`INSERT INTO login_throttle (scope, key, failures, last_failure_at)
		 VALUES ('ip', '1.2.3.4', 1, CURRENT_TIMESTAMP)`,
	); err == nil {
		t.Error("login_throttle accepted an unknown scope; the CHECK is missing")
	}
	if _, err := copied.Exec(
		`INSERT INTO login_throttle (scope, key, failures, locked_until, last_failure_at)
		 VALUES ('account', 'admin', 5, NULL, CURRENT_TIMESTAMP)`,
	); err != nil {
		t.Errorf("valid throttle row rejected: %v", err)
	}

	var users int
	if err := copied.QueryRow(`SELECT count(*) FROM users WHERE username = 'admin'`).Scan(&users); err != nil {
		t.Fatalf("count migrated user: %v", err)
	}
	if users != 1 {
		t.Error("the pre-0023 user did not survive the upgrade")
	}

	if _, err := migrate(copied, embeddedMigrations); err != nil {
		t.Fatalf("re-running migrations: %v", err)
	}
}
