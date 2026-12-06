package store

import (
	"database/sql"
	"testing"
)

// audioTrackColumnInfo reads one audio_tracks column from PRAGMA table_info:
// whether it is NOT NULL and the DEFAULT SQLite records for it.
func audioTrackColumnInfo(t *testing.T, db *sql.DB, column string) (notNull int, defaultVal sql.NullString, found bool) {
	t.Helper()
	rows, err := db.Query(`PRAGMA table_info(audio_tracks)`)
	if err != nil {
		t.Fatalf("pragma table_info(audio_tracks): %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			cid       int
			name, typ string
			nn        int
			dflt      sql.NullString
			pk        int
		)
		if err := rows.Scan(&cid, &name, &typ, &nn, &dflt, &pk); err != nil {
			t.Fatalf("scan table_info(audio_tracks): %v", err)
		}
		if name == column {
			return nn, dflt, true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate table_info(audio_tracks): %v", err)
	}
	return 0, sql.NullString{}, false
}

// applyReferenceRoleMigration applies the embedded 0019 by name, the same way a
// reader proves a single revision rather than running every pending one.
func applyReferenceRoleMigration(t *testing.T, db *sql.DB) {
	t.Helper()
	all, err := loadMigrations(embeddedMigrations)
	if err != nil {
		t.Fatalf("load migrations: %v", err)
	}
	var target migration
	found := false
	for _, m := range all {
		if m.Version == 19 {
			target, found = m, true
		}
	}
	if !found {
		t.Fatal("migration 0019 is not embedded; the file must be migrations/0019_reference_track_role.sql")
	}
	if target.Name != "reference_track_role" {
		t.Errorf("migration 19 name = %q, want %q", target.Name, "reference_track_role")
	}
	if err := applyMigration(db, target); err != nil {
		t.Fatalf("apply 0019: %v", err)
	}
}

// TestMigration0019AddsReferenceRoleColumns is the non-rewriting half of #261:
// an existing row becomes archival through the column default with NULL source
// provenance, the CHECK admits exactly the two roles, and the default is stored
// on the column itself. Nothing is compressed retroactively.
func TestMigration0019AddsReferenceRoleColumns(t *testing.T) {
	db := openPreMigrationsDB(t, 19) // every revision below 0019, recorded
	if columnExists(t, db, "audio_tracks", "track_role") {
		t.Fatal("baseline already has track_role; it was not built pre-0019")
	}

	res, err := db.Exec(
		`INSERT INTO vault_media (media_type, title, vault_folder_path)
		 VALUES ('movie', 'Legacy', '/vault/Legacy')`)
	if err != nil {
		t.Fatalf("insert vault_media: %v", err)
	}
	mediaID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("vault_media id: %v", err)
	}
	// The pre-0019 column list: an existing vault row the migration must not
	// rewrite.
	res, err = db.Exec(`
		INSERT INTO audio_tracks
		    (vault_media_id, group_uuid, lang_iso2, variant, file_path, sha256,
		     codec, channels, channel_count)
		VALUES (?, 'legacy-group', 'pl', 'dubbing', '/vault/legacy.pl.mka',
		        'sha-legacy', 'eac3', '2.0', 2)`, mediaID)
	if err != nil {
		t.Fatalf("insert pre-0019 audio_tracks row: %v", err)
	}
	legacyID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("pre-0019 track id: %v", err)
	}

	applyReferenceRoleMigration(t, db)

	for _, column := range []string{"track_role", "source_codec", "source_channel_count"} {
		if !columnExists(t, db, "audio_tracks", column) {
			t.Fatalf("audio_tracks is missing %s after 0019", column)
		}
	}

	var (
		role      string
		sourceCdc sql.NullString
		sourceCh  sql.NullInt64
	)
	if err := db.QueryRow(
		`SELECT track_role, source_codec, source_channel_count FROM audio_tracks WHERE id = ?`,
		legacyID).Scan(&role, &sourceCdc, &sourceCh); err != nil {
		t.Fatalf("read the migrated legacy row: %v", err)
	}
	if role != "archival" {
		t.Errorf("legacy track_role = %q, want archival", role)
	}
	if sourceCdc.Valid || sourceCh.Valid {
		t.Errorf("legacy source provenance = %v/%v, want SQL NULL", sourceCdc, sourceCh)
	}

	notNull, defaultVal, found := audioTrackColumnInfo(t, db, "track_role")
	if !found {
		t.Fatal("track_role missing from PRAGMA table_info")
	}
	if notNull != 1 {
		t.Errorf("track_role notnull = %d, want 1", notNull)
	}
	if !defaultVal.Valid || defaultVal.String != "'archival'" {
		t.Errorf("track_role default = %v, want 'archival'", defaultVal)
	}

	// A new row that omits the role is archival.
	res, err = db.Exec(`
		INSERT INTO audio_tracks
		    (vault_media_id, group_uuid, lang_iso2, variant, file_path, sha256,
		     codec, channels, channel_count)
		VALUES (?, 'new-group', 'pl', 'dubbing', '/vault/new.pl.mka',
		        'sha-new', 'eac3', '2.0', 2)`, mediaID)
	if err != nil {
		t.Fatalf("insert a post-0019 row without track_role: %v", err)
	}
	newID, _ := res.LastInsertId()
	if err := db.QueryRow(`SELECT track_role FROM audio_tracks WHERE id = ?`, newID).Scan(&role); err != nil {
		t.Fatalf("read the defaulted row: %v", err)
	}
	if role != "archival" {
		t.Errorf("omitted track_role = %q, want archival", role)
	}

	// 'reference' is accepted; 'bogus' fails the CHECK.
	if _, err := db.Exec(`
		INSERT INTO audio_tracks
		    (vault_media_id, group_uuid, lang_iso2, variant, file_path, sha256,
		     codec, channels, channel_count, track_role)
		VALUES (?, 'ref-group', 'en', 'original', '/vault/ref.en.mka',
		        'sha-ref', 'opus', '2.0', 2, 'reference')`, mediaID); err != nil {
		t.Fatalf("0019 CHECK rejected reference: %v", err)
	}
	if _, err := db.Exec(`
		INSERT INTO audio_tracks
		    (vault_media_id, group_uuid, lang_iso2, variant, file_path, sha256,
		     codec, channels, channel_count, track_role)
		VALUES (?, 'bad-group', 'en', 'original', '/vault/bad.en.mka',
		        'sha-bad', 'opus', '2.0', 2, 'bogus')`, mediaID); err == nil {
		t.Error("0019 CHECK accepted an unknown role")
	}
}
