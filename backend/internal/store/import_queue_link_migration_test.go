package store

import (
	"database/sql"
	"testing"
)

// TestMigration0012AddsTheImportQueueLink applies 0012 to a database seeded at
// the 0001-0011 baseline. It pins what the migration promises (#192.2): the
// nullable column exists afterwards, a track written before it existed reads
// NULL (there is deliberately no backfill), and the link disappears with its
// queue row (ON DELETE SET NULL) rather than dangling at a dead id.
func TestMigration0012AddsTheImportQueueLink(t *testing.T) {
	db := openPreMigrationsDB(t, 12) // every revision below 0012

	if columnExists(t, db, "audio_tracks", "import_queue_id") {
		t.Fatal("baseline already has audio_tracks.import_queue_id; it was not built pre-0012")
	}

	res, err := db.Exec(
		`INSERT INTO vault_media (media_type, title, vault_folder_path)
		 VALUES ('movie', 'Donor', '/vault/Donor')`)
	if err != nil {
		t.Fatalf("insert vault media: %v", err)
	}
	mediaID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("vault media id: %v", err)
	}
	// Written WITHOUT the column, exactly as a track from the previous release
	// would be: the migration must leave it NULL, not invent a link.
	res, err = db.Exec(
		`INSERT INTO audio_tracks
		 (vault_media_id, group_uuid, lang_iso2, file_path, sha256, codec, channels, channel_count)
		 VALUES (?, 'g1', 'pl', '/vault/Donor/Donor.pl.mka', 'sha', 'eac3', '2.0', 2)`,
		mediaID)
	if err != nil {
		t.Fatalf("insert the pre-0012 track: %v", err)
	}
	trackID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("track id: %v", err)
	}
	res, err = db.Exec(
		`INSERT INTO import_queue
		 (source_file_path, filename, file_size, status, matched_library_cache_id)
		 VALUES ('/watch/donor.mkv', 'donor.mkv', 1024, 'pending_approval', NULL)`)
	if err != nil {
		t.Fatalf("insert the queue row: %v", err)
	}
	queueID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("queue id: %v", err)
	}

	all, err := loadMigrations(embeddedMigrations)
	if err != nil {
		t.Fatalf("load migrations: %v", err)
	}
	var target migration
	found := false
	for _, m := range all {
		if m.Version == 12 {
			target, found = m, true
		}
	}
	if !found {
		t.Fatal("migration 0012 is not embedded; the file must be migrations/0012_<name>.sql")
	}
	if target.Name != "audio_track_import_queue" {
		t.Errorf("migration 12 name = %q, want %q", target.Name, "audio_track_import_queue")
	}

	if err := applyMigration(db, target); err != nil {
		t.Fatalf("apply 0012: %v", err)
	}

	if !columnExists(t, db, "audio_tracks", "import_queue_id") {
		t.Fatal("audio_tracks.import_queue_id missing after 0012")
	}

	readLink := func() sql.NullInt64 {
		t.Helper()
		var link sql.NullInt64
		if err := db.QueryRow(
			`SELECT import_queue_id FROM audio_tracks WHERE id = ?`, trackID,
		).Scan(&link); err != nil {
			t.Fatalf("read the track's queue link: %v", err)
		}
		return link
	}

	// The pre-0012 row keeps no link: the derivation and survivor fallbacks are
	// what a migrated track relies on.
	if link := readLink(); link.Valid {
		t.Errorf("pre-0012 track link = %d, want NULL (no backfill)", link.Int64)
	}

	// A new archive records its queue row, and the value reads back.
	if _, err := db.Exec(
		`UPDATE audio_tracks SET import_queue_id = ? WHERE id = ?`, queueID, trackID); err != nil {
		t.Fatalf("record the queue link: %v", err)
	}
	if link := readLink(); !link.Valid || link.Int64 != queueID {
		t.Fatalf("link after UPDATE = %v, want %d", link, queueID)
	}

	// Deleting the queue row must null the link, not leave a dead id behind.
	if _, err := db.Exec(`DELETE FROM import_queue WHERE id = ?`, queueID); err != nil {
		t.Fatalf("delete the queue row: %v", err)
	}
	if link := readLink(); link.Valid {
		t.Errorf("link after deleting the queue row = %d, want NULL (ON DELETE SET NULL)", link.Int64)
	}
}
