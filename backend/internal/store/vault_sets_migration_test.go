package store

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
)

// TestMigration0017BackfillsVaultSets pins the 0017 backfill on a database
// seeded at the 0001-0016 baseline: one set per group_uuid, the highest id wins
// each member key, a set that loses every member becomes a retired legacy set,
// a group spanning two donor jobs is reported as mixed, and no row's file_path
// or sha256 is touched (#262, ADR-0028).
func TestMigration0017BackfillsVaultSets(t *testing.T) {
	db := openPreMigrationsDB(t, 17) // every revision below 0017

	if tableExists(t, db, "vault_sets") {
		t.Fatal("baseline already has vault_sets; it was not built pre-0017")
	}
	if columnExists(t, db, "audio_tracks", "set_id") {
		t.Fatal("baseline already has audio_tracks.set_id; it was not built pre-0017")
	}

	_, _, q2, tracks := seedVaultSetFixture(t, db)

	// Capture identity before the migration so the "no bytes moved" promise is
	// checked against the actual values, not a claim.
	before := make(map[int64][2]string, len(tracks))
	for _, tr := range tracks {
		before[tr.id] = [2]string{tr.filePath, tr.sha256}
	}

	applyVaultSetMigration(t, db)

	for _, table := range []string{"vault_sets", "vault_set_conflicts", "vault_retirements"} {
		if !tableExists(t, db, table) {
			t.Errorf("%s missing after 0017", table)
		}
	}
	for _, col := range []struct {
		table, column string
	}{
		{"audio_tracks", "set_id"},
		{"import_queue", "replace_set_id"},
		{"import_queue", "retire_unsupplied"},
	} {
		if !columnExists(t, db, col.table, col.column) {
			t.Errorf("%s.%s missing after 0017", col.table, col.column)
		}
	}

	var setCount int
	if err := db.QueryRow(`SELECT count(*) FROM vault_sets`).Scan(&setCount); err != nil {
		t.Fatalf("count vault sets: %v", err)
	}
	if setCount != 4 {
		t.Fatalf("vault_sets rows = %d, want 4 (one per group_uuid)", setCount)
	}

	// grp-a lost both of its member keys to newer rows: it is terminal, with a
	// retirement timestamp, and is no longer active.
	grpA := vaultSetForGroup(t, db, "grp-a")
	if grpA.state != "superseded" {
		t.Errorf("grp-a state = %q, want superseded", grpA.state)
	}
	if !grpA.retiredAt.Valid {
		t.Error("grp-a retired_at is NULL, want a timestamp for a superseded set")
	}

	// grp-b spans q1/q2, so it reports mixed but stays active. Its earliest row
	// (q2) supplies the queue provenance.
	grpB := vaultSetForGroup(t, db, "grp-b")
	if grpB.state != "active" {
		t.Errorf("grp-b state = %q, want active", grpB.state)
	}
	if grpB.retiredAt.Valid {
		t.Errorf("grp-b retired_at = %v, want NULL for an active set", grpB.retiredAt.String)
	}
	if !grpB.importQueueID.Valid || grpB.importQueueID.Int64 != q2 {
		t.Errorf("grp-b import_queue_id = %v, want %d (its earliest row)", grpB.importQueueID, q2)
	}

	grpC := vaultSetForGroup(t, db, "grp-c")
	if grpC.state != "active" {
		t.Errorf("grp-c state = %q, want active", grpC.state)
	}
	grpD := vaultSetForGroup(t, db, "grp-d")
	if grpD.state != "active" {
		t.Errorf("grp-d state = %q, want active", grpD.state)
	}

	// Highest id wins each member key. grp-a's rows lost pl/dubbing and
	// en/standard, so they keep set_id NULL; grp-b's two rows share its set;
	// grp-c and grp-d each own theirs.
	placements := []struct {
		index int
		want  sql.NullInt64
		why   string
	}{
		{0, sql.NullInt64{}, "grp-a pl/dubbing lost to grp-b's newer row"},
		{1, sql.NullInt64{}, "grp-a en/standard lost to grp-c's newer row"},
		{2, sql.NullInt64{Int64: grpB.id, Valid: true}, "grp-b pl/dubbing is the newest for its key"},
		{3, sql.NullInt64{Int64: grpC.id, Valid: true}, "grp-c en/standard is the newest for its key"},
		{4, sql.NullInt64{Int64: grpD.id, Valid: true}, "grp-d pl/lektor is the only row for its key"},
		{5, sql.NullInt64{Int64: grpB.id, Valid: true}, "grp-b ko/standard belongs to grp-b"},
	}
	for _, p := range placements {
		if got := trackSetID(t, db, tracks[p.index].id); got != p.want {
			t.Errorf("track %s/%s set_id = %v, want %v (%s)",
				tracks[p.index].group, tracks[p.index].lang, got, p.want, p.why)
		}
	}

	for kind, want := range map[string]int{
		"duplicate_member": 2,
		"legacy_set":       1,
		"mixed_group":      1,
	} {
		if got := vaultSetConflictCount(t, db, kind); got != want {
			t.Errorf("vault_set_conflicts %s = %d, want %d", kind, got, want)
		}
	}

	// No file path or digest changed: the migration is metadata only.
	rows, err := db.Query(`SELECT id, file_path, sha256 FROM audio_tracks ORDER BY id`)
	if err != nil {
		t.Fatalf("read tracks after 0017: %v", err)
	}
	defer rows.Close()
	seen := 0
	for rows.Next() {
		var (
			id     int64
			path   string
			digest string
		)
		if err := rows.Scan(&id, &path, &digest); err != nil {
			t.Fatalf("scan track after 0017: %v", err)
		}
		want, ok := before[id]
		if !ok {
			t.Errorf("unexpected track id %d after 0017", id)
			continue
		}
		if path != want[0] || digest != want[1] {
			t.Errorf("track %d identity = (%q, %q), want (%q, %q)",
				id, path, digest, want[0], want[1])
		}
		delete(before, id)
		seen++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate tracks after 0017: %v", err)
	}
	if seen != len(tracks) {
		t.Errorf("audio_tracks rows = %d, want %d", seen, len(tracks))
	}
	if len(before) != 0 {
		t.Errorf("tracks lost by the migration: %v", before)
	}
}

// TestMigration0017VaultSetMemberIndex pins the partial unique index: one
// member per media+language+variant across every set, while set_id NULL legacy
// rows stay outside it.
func TestMigration0017VaultSetMemberIndex(t *testing.T) {
	db := openPreMigrationsDB(t, 17)
	mediaID, _, _, _ := seedVaultSetFixture(t, db)

	applyVaultSetMigration(t, db)

	grpB := vaultSetForGroup(t, db, "grp-b")
	grpC := vaultSetForGroup(t, db, "grp-c")

	insertMember := func(name, lang, variant string, setID any) error {
		t.Helper()
		_, err := db.Exec(
			`INSERT INTO audio_tracks
			 (vault_media_id, group_uuid, lang_iso2, variant, file_path, sha256,
			  codec, channels, channel_count, set_id)
			 VALUES (?, 'grp-b', ?, ?, ?, ?, 'eac3', '2.0', 2, ?)`,
			mediaID, lang, variant, "/vault/Donor/"+name+".mka", "sha-"+name, setID)
		return err
	}
	wantUnique := func(t *testing.T, err error, what string) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: insert succeeded, want a UNIQUE constraint failure", what)
		}
		if !strings.Contains(err.Error(), "UNIQUE constraint failed") {
			t.Fatalf("%s: error = %v, want a UNIQUE constraint failure", what, err)
		}
	}

	// A second pl/dubbing member conflicts with grp-b's existing one, whether it
	// is attached to the same set or to a different one: the index is global.
	wantUnique(t, insertMember("conflict-same-set", "pl", "dubbing", grpB.id),
		"duplicate key in the same set")
	wantUnique(t, insertMember("conflict-other-set", "pl", "dubbing", grpC.id),
		"duplicate key in another set")

	// A new key is fine, and a legacy set_id NULL row is deliberately outside
	// the index even when it repeats an existing key.
	if err := insertMember("distinct-ja", "ja", "standard", grpB.id); err != nil {
		t.Fatalf("distinct member key ja/standard into grp-b's set: %v", err)
	}
	if err := insertMember("legacy-null-row", "pl", "dubbing", nil); err != nil {
		t.Fatalf("legacy set_id NULL row repeating an active key: %v", err)
	}
}

// seededVaultTrack is one pre-0017 audio_tracks row, remembered by the test so
// placements and identities can be checked after the migration.
type seededVaultTrack struct {
	id       int64
	group    string
	lang     string
	variant  string
	filePath string
	sha256   string
}

// seedVaultSetFixture writes the movie, the two completed import_queue rows and
// the six legacy tracks the backfill has to classify. Insertion order is the
// point: grp-b's pl/dubbing (id 3) and grp-c's en/standard (id 4) must be newer
// than grp-a's rows for "highest id wins" to be observable.
func seedVaultSetFixture(t *testing.T, db *sql.DB) (mediaID, q1, q2 int64, tracks []seededVaultTrack) {
	t.Helper()

	res, err := db.Exec(
		`INSERT INTO vault_media (media_type, title, vault_folder_path)
		 VALUES ('movie', 'Donor', '/vault/Donor')`)
	if err != nil {
		t.Fatalf("insert vault media: %v", err)
	}
	mediaID, err = res.LastInsertId()
	if err != nil {
		t.Fatalf("vault media id: %v", err)
	}

	q1 = newVaultSetQueueRow(t, db, "/watch/q1.mkv", "q1.mkv")
	q2 = newVaultSetQueueRow(t, db, "/watch/q2.mkv", "q2.mkv")

	tracks = []seededVaultTrack{
		newVaultTrackRow(t, db, mediaID, q1, "grp-a", "Donor A", "pl", "dubbing"),
		newVaultTrackRow(t, db, mediaID, q1, "grp-a", "Donor A", "en", "standard"),
		newVaultTrackRow(t, db, mediaID, q2, "grp-b", "Donor B", "pl", "dubbing"),
		newVaultTrackRow(t, db, mediaID, q1, "grp-c", "Donor A", "en", "standard"),
		newVaultTrackRow(t, db, mediaID, q1, "grp-d", "Donor A", "pl", "lektor"),
		newVaultTrackRow(t, db, mediaID, q1, "grp-b", "Donor A", "ko", "standard"),
	}
	return mediaID, q1, q2, tracks
}

func newVaultSetQueueRow(t *testing.T, db *sql.DB, sourcePath, filename string) int64 {
	t.Helper()
	res, err := db.Exec(
		`INSERT INTO import_queue
		 (source_file_path, filename, file_size, status, matched_library_cache_id)
		 VALUES (?, ?, 1024, 'completed', NULL)`,
		sourcePath, filename)
	if err != nil {
		t.Fatalf("insert import_queue %q: %v", filename, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("import_queue id for %q: %v", filename, err)
	}
	return id
}

func newVaultTrackRow(t *testing.T, db *sql.DB, mediaID, queueID int64, group, release, lang, variant string) seededVaultTrack {
	t.Helper()
	filePath := fmt.Sprintf("/vault/Donor/%s.%s.%s.mka", group, variant, lang)
	digest := fmt.Sprintf("sha-%s-%s-%s", group, variant, lang)
	res, err := db.Exec(
		`INSERT INTO audio_tracks
		 (vault_media_id, group_uuid, lang_iso2, variant, file_path, sha256,
		  codec, channels, channel_count, source_release_name, import_queue_id)
		 VALUES (?, ?, ?, ?, ?, ?, 'eac3', '2.0', 2, ?, ?)`,
		mediaID, group, lang, variant, filePath, digest, release, queueID)
	if err != nil {
		t.Fatalf("insert track %s/%s/%s: %v", group, lang, variant, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("track id for %s/%s/%s: %v", group, lang, variant, err)
	}
	return seededVaultTrack{
		id: id, group: group, lang: lang, variant: variant,
		filePath: filePath, sha256: digest,
	}
}

func applyVaultSetMigration(t *testing.T, db *sql.DB) {
	t.Helper()
	all, err := loadMigrations(embeddedMigrations)
	if err != nil {
		t.Fatalf("load migrations: %v", err)
	}
	var target migration
	found := false
	for _, m := range all {
		if m.Version == 17 {
			target, found = m, true
		}
	}
	if !found {
		t.Fatal("migration 0017 is not embedded; the file must be migrations/0017_vault_sets.sql")
	}
	if target.Name != "vault_sets" {
		t.Errorf("migration 17 name = %q, want %q", target.Name, "vault_sets")
	}
	if err := applyMigration(db, target); err != nil {
		t.Fatalf("apply 0017: %v", err)
	}
}

type vaultSetRow struct {
	id            int64
	state         string
	retiredAt     sql.NullString
	importQueueID sql.NullInt64
}

func vaultSetForGroup(t *testing.T, db *sql.DB, group string) vaultSetRow {
	t.Helper()
	var row vaultSetRow
	if err := db.QueryRow(
		`SELECT id, state, retired_at, import_queue_id
		   FROM vault_sets WHERE group_uuid = ?`, group,
	).Scan(&row.id, &row.state, &row.retiredAt, &row.importQueueID); err != nil {
		t.Fatalf("read vault set %q: %v", group, err)
	}
	return row
}

func trackSetID(t *testing.T, db *sql.DB, trackID int64) sql.NullInt64 {
	t.Helper()
	var setID sql.NullInt64
	if err := db.QueryRow(
		`SELECT set_id FROM audio_tracks WHERE id = ?`, trackID,
	).Scan(&setID); err != nil {
		t.Fatalf("read set_id of track %d: %v", trackID, err)
	}
	return setID
}

func vaultSetConflictCount(t *testing.T, db *sql.DB, kind string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(
		`SELECT count(*) FROM vault_set_conflicts WHERE kind = ?`, kind,
	).Scan(&n); err != nil {
		t.Fatalf("count %s conflicts: %v", kind, err)
	}
	return n
}
