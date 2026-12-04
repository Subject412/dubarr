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
// every mixed group is reported while a title-crossing one is also marked
// needs_attention, and no row's file_path or sha256 is touched (#262, ADR-0028).
// A group that lost every row to newer duplicates stays superseded even when it
// crosses titles: the needs_attention rule only fires for a set with a member.
func TestMigration0017BackfillsVaultSets(t *testing.T) {
	db := openPreMigrationsDB(t, 17) // every revision below 0017

	if tableExists(t, db, "vault_sets") {
		t.Fatal("baseline already has vault_sets; it was not built pre-0017")
	}
	if columnExists(t, db, "audio_tracks", "set_id") {
		t.Fatal("baseline already has audio_tracks.set_id; it was not built pre-0017")
	}

	mediaID, q1, q2, tracks := seedVaultSetFixture(t, db)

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
	if setCount != 7 {
		t.Fatalf("vault_sets rows = %d, want 7 (one per group_uuid: grp-a..grp-g)", setCount)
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

	// grp-b spans q1/q2 — queue-only mixing — so it reports mixed but stays
	// active; only a title or episode crossing makes a set unusable. Its
	// earliest row (q2) supplies the queue provenance.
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
	// grp-e spans two titles: it keeps its earliest row's media, keeps both
	// members, and is marked unusable because neither side can supply a valid
	// timing reference. It is reported, never rewritten.
	grpE := vaultSetForGroup(t, db, "grp-e")
	if grpE.state != "needs_attention" {
		t.Errorf("grp-e state = %q, want needs_attention (it crosses two titles)", grpE.state)
	}
	if !grpE.detail.Valid || !strings.Contains(grpE.detail.String, "no member is usable as a reference") {
		t.Errorf("grp-e detail = %v, want it to say no member is usable as a reference", grpE.detail)
	}

	// grp-f also crosses two titles, but grp-g owns a newer row for each of its
	// member keys, so grp-f keeps no member at all. A member-less set is
	// terminal: it must stay superseded and never be promoted to
	// needs_attention by the title-crossing rule (which requires a member).
	grpF := vaultSetForGroup(t, db, "grp-f")
	if grpF.state != "superseded" {
		t.Errorf("grp-f state = %q, want superseded (it has no member left)", grpF.state)
	}
	if grpF.state == "needs_attention" {
		t.Error("grp-f state = needs_attention, want superseded: the title-crossing rule must not fire on a member-less set")
	}
	if !grpF.retiredAt.Valid {
		t.Error("grp-f retired_at is NULL, want a timestamp for a superseded set")
	}
	if members := setMemberCount(t, db, grpF.id); members != 0 {
		t.Errorf("grp-f members = %d, want 0 (every row lost to a newer duplicate)", members)
	}
	// The detail must be the legacy wording, not the title-crossing one: a
	// reorder that ran the crossing rule over this set would overwrite detail
	// while leaving state superseded, and only an exact check catches that.
	const grpFLegacyDetail = "every member lost to a newer duplicate key row; kept as legacy"
	if !grpF.detail.Valid || grpF.detail.String != grpFLegacyDetail {
		t.Errorf("grp-f detail = %v, want %q (the legacy wording, not the title-crossing one)",
			grpF.detail, grpFLegacyDetail)
	}

	// grp-g owns the newer duplicate on each key and, because those two keys sit
	// on different titles, it crosses titles and is unusable with both members
	// still attached.
	grpG := vaultSetForGroup(t, db, "grp-g")
	if grpG.state != "needs_attention" {
		t.Errorf("grp-g state = %q, want needs_attention (it crosses two titles)", grpG.state)
	}
	if members := setMemberCount(t, db, grpG.id); members != 2 {
		t.Errorf("grp-g members = %d, want 2", members)
	}

	// Highest id wins each member key. grp-a's rows lost pl/dubbing and
	// en/standard, so they keep set_id NULL; grp-b's two rows share its set;
	// grp-c, grp-d and grp-e each own theirs.
	placements := []struct {
		index     int
		want      sql.NullInt64
		wantGroup string
		why       string
	}{
		{0, sql.NullInt64{}, "", "grp-a pl/dubbing lost to grp-b's newer row"},
		{1, sql.NullInt64{}, "", "grp-a en/standard lost to grp-c's newer row"},
		{2, sql.NullInt64{Int64: grpB.id, Valid: true}, "grp-b", "grp-b pl/dubbing is the newest for its key"},
		{3, sql.NullInt64{Int64: grpC.id, Valid: true}, "grp-c", "grp-c en/standard is the newest for its key"},
		{4, sql.NullInt64{Int64: grpD.id, Valid: true}, "grp-d", "grp-d pl/lektor is the only row for its key"},
		{5, sql.NullInt64{Int64: grpB.id, Valid: true}, "grp-b", "grp-b ko/standard belongs to grp-b"},
		{6, sql.NullInt64{Int64: grpE.id, Valid: true}, "grp-e", "grp-e de/standard is on the first title"},
		{7, sql.NullInt64{Int64: grpE.id, Valid: true}, "grp-e", "grp-e fr/standard is on the second title"},
		{8, sql.NullInt64{}, "", "grp-f es/standard lost to grp-g's newer row"},
		{9, sql.NullInt64{}, "", "grp-f it/standard lost to grp-g's newer row"},
		{10, sql.NullInt64{Int64: grpG.id, Valid: true}, "grp-g", "grp-g es/standard is the newest for its key"},
		{11, sql.NullInt64{Int64: grpG.id, Valid: true}, "grp-g", "grp-g it/standard is the newest for its key"},
	}
	for _, p := range placements {
		tr := tracks[p.index]
		if got := trackSetID(t, db, tr.id); got != p.want {
			t.Errorf("track %s/%s set_id = %v, want %v (%s)",
				tr.group, tr.lang, got, p.want, p.why)
		}
		// The winner is attached to the set of its own group, proven by a join:
		// a set_id pointing at any other set (or a mere non-NULL value) fails.
		gotGroup := trackSetGroup(t, db, tr.id)
		if p.wantGroup == "" {
			if gotGroup.Valid {
				t.Errorf("track %s/%s attached to set group %q, want unattached",
					tr.group, tr.lang, gotGroup.String)
			}
			continue
		}
		if !gotGroup.Valid || gotGroup.String != p.wantGroup {
			t.Errorf("track %s/%s attached to set group %v, want %s",
				tr.group, tr.lang, gotGroup, p.wantGroup)
		}
	}

	// Conflict identity, not just counts: the four detached duplicates are
	// exactly grp-a's and grp-f's losers, and each group-level anomaly names its
	// group.
	conflicts := readVaultSetConflicts(t, db)
	duplicates := conflictsOfKind(conflicts, "duplicate_member")
	if len(duplicates) != 4 {
		t.Fatalf("duplicate_member conflicts = %d, want 4 (grp-a and grp-f losers)", len(duplicates))
	}
	losers := map[int64]seededVaultTrack{
		tracks[0].id: tracks[0], // grp-a pl/dubbing
		tracks[1].id: tracks[1], // grp-a en/standard
		tracks[8].id: tracks[8], // grp-f es/standard
		tracks[9].id: tracks[9], // grp-f it/standard
	}
	for _, c := range duplicates {
		if !c.trackID.Valid {
			t.Errorf("duplicate_member has NULL track_id, want a detached loser")
			continue
		}
		lost, ok := losers[c.trackID.Int64]
		if !ok {
			t.Errorf("duplicate_member names track %d, want one of the detached losers %v",
				c.trackID.Int64, loserIDs(losers))
			continue
		}
		if c.groupUUID.String != lost.group {
			t.Errorf("duplicate_member track %d group_uuid = %q, want %q",
				c.trackID.Int64, c.groupUUID.String, lost.group)
		}
		if c.lang.String != lost.lang || c.variant.String != lost.variant {
			t.Errorf("duplicate_member track %d key = %q/%q, want %q/%q",
				c.trackID.Int64, c.lang.String, c.variant.String, lost.lang, lost.variant)
		}
		if c.mediaID != lost.mediaID {
			t.Errorf("duplicate_member track %d vault_media_id = %d, want %d",
				c.trackID.Int64, c.mediaID, lost.mediaID)
		}
		delete(losers, c.trackID.Int64)
	}
	if len(losers) != 0 {
		t.Errorf("duplicate_member conflicts missing detached losers: %v", loserIDs(losers))
	}

	legacy := conflictsOfKind(conflicts, "legacy_set")
	if len(legacy) != 2 {
		t.Fatalf("legacy_set conflicts = %d, want 2 (grp-a and grp-f)", len(legacy))
	}
	legacyByGroup := make(map[string]vaultSetConflictRow, len(legacy))
	for _, c := range legacy {
		legacyByGroup[c.groupUUID.String] = c
	}
	grpALegacy, ok := legacyByGroup["grp-a"]
	if !ok {
		t.Fatalf("legacy_set does not name grp-a, got %v", legacy)
	}
	if grpALegacy.mediaID != mediaID {
		t.Errorf("legacy_set grp-a vault_media_id = %d, want %d", grpALegacy.mediaID, mediaID)
	}
	grpFLegacy, ok := legacyByGroup["grp-f"]
	if !ok {
		t.Fatalf("legacy_set does not name grp-f, got %v", legacy)
	}
	if grpFLegacy.mediaID != mediaID {
		t.Errorf("legacy_set grp-f vault_media_id = %d, want %d (its earliest row's title)",
			grpFLegacy.mediaID, mediaID)
	}

	// The two grp-e rows differ only by title: same queue, same release, same
	// (NULL) season and episode. Without that, the mixed_group below could be
	// attributed to a queue difference rather than the title crossing this
	// test pins.
	grpEFirst := readVaultMember(t, db, tracks[6].id)
	grpESecond := readVaultMember(t, db, tracks[7].id)
	if grpEFirst.mediaID == grpESecond.mediaID {
		t.Fatalf("grp-e members share vault_media_id %d, want two titles", grpEFirst.mediaID)
	}
	for i, member := range []vaultMemberRow{grpEFirst, grpESecond} {
		if !member.importQueueID.Valid || member.importQueueID.Int64 != q1 {
			t.Errorf("grp-e member %d import_queue_id = %v, want %d", i, member.importQueueID, q1)
		}
		if !member.releaseName.Valid || member.releaseName.String != "Donor E" {
			t.Errorf("grp-e member %d source_release_name = %v, want Donor E", i, member.releaseName)
		}
		if member.seasonNumber.Valid || member.episodeNumber.Valid {
			t.Errorf("grp-e member %d season/episode = %v/%v, want both NULL",
				i, member.seasonNumber, member.episodeNumber)
		}
	}

	// Group-level anomalies, identified by group rather than row order: grp-b
	// spans two queues, grp-e, grp-f and grp-g each span two titles. All are
	// reported; grp-e and grp-g are unusable and keep their members, while
	// grp-f has already lost every member to grp-g.
	mixed := conflictsOfKind(conflicts, "mixed_group")
	if len(mixed) != 4 {
		t.Fatalf("mixed_group conflicts = %d, want 4 (grp-b, grp-e, grp-f and grp-g)", len(mixed))
	}
	mixedByGroup := make(map[string]vaultSetConflictRow, len(mixed))
	for _, c := range mixed {
		mixedByGroup[c.groupUUID.String] = c
	}
	grpBMixed, ok := mixedByGroup["grp-b"]
	if !ok {
		t.Fatalf("mixed_group does not name grp-b, got %v", mixed)
	}
	if grpBMixed.mediaID != mediaID {
		t.Errorf("mixed_group grp-b vault_media_id = %d, want %d", grpBMixed.mediaID, mediaID)
	}
	grpEMixed, ok := mixedByGroup["grp-e"]
	if !ok {
		t.Fatalf("mixed_group does not name grp-e, got %v", mixed)
	}
	// The seed itself must be a real crossover: one member on the original
	// title, one on the second, and the reported media is the earliest row's.
	if tracks[6].mediaID != mediaID || tracks[7].mediaID == mediaID {
		t.Fatalf("grp-e seed does not span two titles: members on media %d and %d, want %d and a different one",
			tracks[6].mediaID, tracks[7].mediaID, mediaID)
	}
	if grpEMixed.mediaID != mediaID {
		t.Errorf("mixed_group grp-e vault_media_id = %d, want %d (its earliest row's title)",
			grpEMixed.mediaID, mediaID)
	}
	grpFMixed, ok := mixedByGroup["grp-f"]
	if !ok {
		t.Fatalf("mixed_group does not name grp-f, got %v", mixed)
	}
	if grpFMixed.mediaID != mediaID {
		t.Errorf("mixed_group grp-f vault_media_id = %d, want %d (its earliest row's title)",
			grpFMixed.mediaID, mediaID)
	}
	grpGMixed, ok := mixedByGroup["grp-g"]
	if !ok {
		t.Fatalf("mixed_group does not name grp-g, got %v", mixed)
	}
	if grpGMixed.mediaID != mediaID {
		t.Errorf("mixed_group grp-g vault_media_id = %d, want %d (its earliest row's title)",
			grpGMixed.mediaID, mediaID)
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
	grpD := vaultSetForGroup(t, db, "grp-d")

	insertMember := func(media int64, group, name, lang, variant string, setID any) error {
		t.Helper()
		_, err := db.Exec(
			`INSERT INTO audio_tracks
			 (vault_media_id, group_uuid, lang_iso2, variant, file_path, sha256,
			  codec, channels, channel_count, set_id)
			 VALUES (?, ?, ?, ?, ?, ?, 'eac3', '2.0', 2, ?)`,
			media, group, lang, variant, "/vault/Donor/"+name+".mka", "sha-"+name, setID)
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
	wantUnique(t, insertMember(mediaID, "grp-b", "conflict-same-set", "pl", "dubbing", grpB.id),
		"duplicate key in the same set")
	wantUnique(t, insertMember(mediaID, "grp-b", "conflict-other-set", "pl", "dubbing", grpC.id),
		"duplicate key in another set")

	// A new key is fine, and a legacy set_id NULL row is deliberately outside
	// the index even when it repeats an existing key.
	if err := insertMember(mediaID, "grp-b", "distinct-ja", "ja", "standard", grpB.id); err != nil {
		t.Fatalf("distinct member key ja/standard into grp-b's set: %v", err)
	}
	if err := insertMember(mediaID, "grp-b", "legacy-null-row", "pl", "dubbing", nil); err != nil {
		t.Fatalf("legacy set_id NULL row repeating an active key: %v", err)
	}

	// variant is part of the key, not decoration. On a media with no pl member
	// pl/lektor and pl/dubbing must both be accepted; a variant-dropping index
	// rejects the second. A repeated pl/lektor is still a conflict.
	otherMedia := newVaultMedia(t, db, "Other", "/vault/Other")
	if err := insertMember(otherMedia, "grp-d", "new-media-lektor", "pl", "lektor", grpD.id); err != nil {
		t.Fatalf("first member pl/lektor of a new media: %v", err)
	}
	if err := insertMember(otherMedia, "grp-d", "new-media-dubbing", "pl", "dubbing", grpD.id); err != nil {
		t.Fatalf("pl/dubbing alongside pl/lektor on a new media (variant must be in the index): %v", err)
	}
	wantUnique(t, insertMember(otherMedia, "grp-d", "new-media-lektor-dup", "pl", "lektor", grpD.id),
		"duplicate pl/lektor on a new media")
}

// seededVaultTrack is one pre-0017 audio_tracks row, remembered by the test so
// placements and identities can be checked after the migration.
type seededVaultTrack struct {
	id       int64
	mediaID  int64
	group    string
	lang     string
	variant  string
	filePath string
	sha256   string
}

// seedVaultSetFixture writes the two movies, the two completed import_queue
// rows and the twelve legacy tracks the backfill has to classify. Insertion
// order is the point: grp-b's pl/dubbing (id 3) and grp-c's en/standard (id 4)
// must be newer than grp-a's rows for "highest id wins" to be observable;
// grp-g's rows must be newer than grp-f's for the member-less superseded case.
// grp-e deliberately spans the two titles with the same queue and release, so
// only the title differs.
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
	secondMediaID := newVaultMedia(t, db, "Second Donor", "/vault/Second")

	q1 = newVaultSetQueueRow(t, db, "/watch/q1.mkv", "q1.mkv")
	q2 = newVaultSetQueueRow(t, db, "/watch/q2.mkv", "q2.mkv")

	tracks = []seededVaultTrack{
		newVaultTrackRow(t, db, mediaID, q1, "grp-a", "Donor A", "pl", "dubbing"),
		newVaultTrackRow(t, db, mediaID, q1, "grp-a", "Donor A", "en", "standard"),
		newVaultTrackRow(t, db, mediaID, q2, "grp-b", "Donor B", "pl", "dubbing"),
		newVaultTrackRow(t, db, mediaID, q1, "grp-c", "Donor A", "en", "standard"),
		newVaultTrackRow(t, db, mediaID, q1, "grp-d", "Donor A", "pl", "lektor"),
		newVaultTrackRow(t, db, mediaID, q1, "grp-b", "Donor A", "ko", "standard"),
		newVaultTrackRow(t, db, mediaID, q1, "grp-e", "Donor E", "de", "standard"),
		newVaultTrackRow(t, db, secondMediaID, q1, "grp-e", "Donor E", "fr", "standard"),
		newVaultTrackRow(t, db, mediaID, q1, "grp-f", "Donor F", "es", "standard"),
		newVaultTrackRow(t, db, secondMediaID, q1, "grp-f", "Donor F", "it", "standard"),
		newVaultTrackRow(t, db, mediaID, q1, "grp-g", "Donor G", "es", "standard"),
		newVaultTrackRow(t, db, secondMediaID, q1, "grp-g", "Donor G", "it", "standard"),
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
		id: id, mediaID: mediaID, group: group, lang: lang, variant: variant,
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
	detail        sql.NullString
}

func vaultSetForGroup(t *testing.T, db *sql.DB, group string) vaultSetRow {
	t.Helper()
	var row vaultSetRow
	if err := db.QueryRow(
		`SELECT id, state, retired_at, import_queue_id, detail
		   FROM vault_sets WHERE group_uuid = ?`, group,
	).Scan(&row.id, &row.state, &row.retiredAt, &row.importQueueID, &row.detail); err != nil {
		t.Fatalf("read vault set %q: %v", group, err)
	}
	return row
}

// setMemberCount counts the audio_tracks rows currently attached to a set. A
// set that lost every member to newer duplicates keeps zero.
func setMemberCount(t *testing.T, db *sql.DB, setID int64) int {
	t.Helper()
	var count int
	if err := db.QueryRow(
		`SELECT count(*) FROM audio_tracks WHERE set_id = ?`, setID,
	).Scan(&count); err != nil {
		t.Fatalf("count members of set %d: %v", setID, err)
	}
	return count
}

// vaultMemberRow is one audio_tracks row as the migration left it. The
// mixed-group assertions compare whole rows so a queue or release difference
// cannot masquerade as a title crossing.
type vaultMemberRow struct {
	mediaID       int64
	importQueueID sql.NullInt64
	releaseName   sql.NullString
	seasonNumber  sql.NullInt64
	episodeNumber sql.NullInt64
}

func readVaultMember(t *testing.T, db *sql.DB, trackID int64) vaultMemberRow {
	t.Helper()
	var row vaultMemberRow
	if err := db.QueryRow(
		`SELECT vault_media_id, import_queue_id, source_release_name,
		        season_number, episode_number
		   FROM audio_tracks WHERE id = ?`, trackID,
	).Scan(&row.mediaID, &row.importQueueID, &row.releaseName,
		&row.seasonNumber, &row.episodeNumber); err != nil {
		t.Fatalf("read audio_tracks member %d: %v", trackID, err)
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

func newVaultMedia(t *testing.T, db *sql.DB, title, folder string) int64 {
	t.Helper()
	res, err := db.Exec(
		`INSERT INTO vault_media (media_type, title, vault_folder_path)
		 VALUES ('movie', ?, ?)`, title, folder)
	if err != nil {
		t.Fatalf("insert vault media %q: %v", title, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("vault media id for %q: %v", title, err)
	}
	return id
}

// trackSetGroup resolves the group_uuid of the set a track is attached to,
// returning NULL when the track has no set. It is the join that proves a
// winner landed in its own group's set rather than any non-NULL set.
func trackSetGroup(t *testing.T, db *sql.DB, trackID int64) sql.NullString {
	t.Helper()
	var group sql.NullString
	err := db.QueryRow(
		`SELECT s.group_uuid
		   FROM audio_tracks t
		   JOIN vault_sets s ON s.id = t.set_id
		  WHERE t.id = ?`, trackID).Scan(&group)
	if err == sql.ErrNoRows {
		return sql.NullString{}
	}
	if err != nil {
		t.Fatalf("read set group of track %d: %v", trackID, err)
	}
	return group
}

type vaultSetConflictRow struct {
	kind      string
	groupUUID sql.NullString
	trackID   sql.NullInt64
	mediaID   int64
	lang      sql.NullString
	variant   sql.NullString
}

func readVaultSetConflicts(t *testing.T, db *sql.DB) []vaultSetConflictRow {
	t.Helper()
	rows, err := db.Query(
		`SELECT kind, group_uuid, track_id, vault_media_id, lang_iso2, variant
		   FROM vault_set_conflicts ORDER BY id`)
	if err != nil {
		t.Fatalf("read vault_set_conflicts: %v", err)
	}
	defer rows.Close()
	var out []vaultSetConflictRow
	for rows.Next() {
		var c vaultSetConflictRow
		if err := rows.Scan(&c.kind, &c.groupUUID, &c.trackID, &c.mediaID, &c.lang, &c.variant); err != nil {
			t.Fatalf("scan vault_set_conflicts: %v", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate vault_set_conflicts: %v", err)
	}
	return out
}

func conflictsOfKind(all []vaultSetConflictRow, kind string) []vaultSetConflictRow {
	var out []vaultSetConflictRow
	for _, c := range all {
		if c.kind == kind {
			out = append(out, c)
		}
	}
	return out
}

func loserIDs(losers map[int64]seededVaultTrack) []int64 {
	out := make([]int64, 0, len(losers))
	for id := range losers {
		out = append(out, id)
	}
	return out
}
