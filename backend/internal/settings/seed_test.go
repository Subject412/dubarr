package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/Subject412/dubarr/backend/internal/secrets"
	"github.com/Subject412/dubarr/backend/internal/store"
)

// The legacy-seed matrix. arr.options is retired: it is neither served nor
// writable, but a row left by a pre-0.9 install is the read-time seed for a
// per-product key that has no row of its own. A new key that exists always wins,
// and no read may write anything.

const legacyArrOptionsJSON = `{"poll_interval_sec":60,"manual_sync":false}`

// insertLegacyArrOptions stores the retired arr.options row the way a pre-0.9
// install left it.
func insertLegacyArrOptions(t *testing.T, s *Store) {
	t.Helper()
	if _, err := s.db.ExecContext(context.Background(),
		`INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`,
		keyArrOptionsLegacy, legacyArrOptionsJSON); err != nil {
		t.Fatalf("insert legacy arr.options: %v", err)
	}
}

// mustStored returns the exact bytes stored for a row.
func mustStored(t *testing.T, s *Store, ctx context.Context, key string) string {
	t.Helper()
	var value string
	if err := s.db.QueryRowContext(ctx,
		`SELECT value FROM settings WHERE key = ?`, key).Scan(&value); err != nil {
		t.Fatalf("read stored %s: %v", key, err)
	}
	return value
}

func hasSettingsRow(t *testing.T, s *Store, ctx context.Context, key string) bool {
	t.Helper()
	var n int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM settings WHERE key = ?`, key).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", key, err)
	}
	return n > 0
}

// TestLegacyArrOptionsSeedsBothProducts is the upgrade contract: an install
// that chose 60 s reads 60 s on both cards, with the toggle defaulted on, and
// the read writes neither a per-product row nor the legacy one.
func TestLegacyArrOptionsSeedsBothProducts(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	insertLegacyArrOptions(t, s)

	// Boot seeds every known key, but must not create a row that would shadow
	// the legacy interval: the seed would then never be reached.
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}

	radarr := decode[ArrRadarrOptions](t, mustGet(t, s, ctx, KeyArrRadarrOptions))
	if radarr.PollIntervalSec != 60 || !radarr.HideUnmonitoredMovies {
		t.Errorf("Get arr.radarr.options = %+v, want 60/true", radarr)
	}
	sonarr := decode[ArrSonarrOptions](t, mustGet(t, s, ctx, KeyArrSonarrOptions))
	if sonarr.PollIntervalSec != 60 || !sonarr.HideUnmonitoredEpisodes {
		t.Errorf("Get arr.sonarr.options = %+v, want 60/true", sonarr)
	}

	all, err := s.All(ctx)
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	if got := decode[ArrRadarrOptions](t, all[KeyArrRadarrOptions]); got.PollIntervalSec != 60 || !got.HideUnmonitoredMovies {
		t.Errorf("All arr.radarr.options = %+v, want 60/true", got)
	}
	if got := decode[ArrSonarrOptions](t, all[KeyArrSonarrOptions]); got.PollIntervalSec != 60 || !got.HideUnmonitoredEpisodes {
		t.Errorf("All arr.sonarr.options = %+v, want 60/true", got)
	}

	// The read wrote nothing: no per-product rows, legacy bytes unchanged.
	for _, key := range []string{KeyArrRadarrOptions, KeyArrSonarrOptions} {
		if hasSettingsRow(t, s, ctx, key) {
			t.Errorf("reading created a %s row; the seed must stay read-only", key)
		}
	}
	if got := mustStored(t, s, ctx, keyArrOptionsLegacy); got != legacyArrOptionsJSON {
		t.Errorf("legacy row = %s, want it byte-unchanged (%s)", got, legacyArrOptionsJSON)
	}
	if _, ok := all[keyArrOptionsLegacy]; ok {
		t.Errorf("All serves the retired %q key", keyArrOptionsLegacy)
	}
}

// TestLegacyArrOptionsSeedsOnlyAMissingKey pins the precedence rule: a new key
// that exists wins even when it disagrees with the legacy row, and the legacy
// row only fills the product that has no row of its own.
func TestLegacyArrOptionsSeedsOnlyAMissingKey(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	insertLegacyArrOptions(t, s)
	saved := json.RawMessage(`{"poll_interval_sec":900,"hide_unmonitored_episodes":false}`)
	if err := s.Set(ctx, KeyArrSonarrOptions, saved); err != nil {
		t.Fatalf("Set arr.sonarr.options: %v", err)
	}

	sonarr := decode[ArrSonarrOptions](t, mustGet(t, s, ctx, KeyArrSonarrOptions))
	if sonarr.PollIntervalSec != 900 || sonarr.HideUnmonitoredEpisodes {
		t.Errorf("Get arr.sonarr.options = %+v, want the stored 900/false", sonarr)
	}
	radarr := decode[ArrRadarrOptions](t, mustGet(t, s, ctx, KeyArrRadarrOptions))
	if radarr.PollIntervalSec != 60 || !radarr.HideUnmonitoredMovies {
		t.Errorf("Get arr.radarr.options = %+v, want the seeded 60/true", radarr)
	}

	all, err := s.All(ctx)
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	if got := decode[ArrSonarrOptions](t, all[KeyArrSonarrOptions]); got.PollIntervalSec != 900 || got.HideUnmonitoredEpisodes {
		t.Errorf("All arr.sonarr.options = %+v, want the stored 900/false", got)
	}
	if got := decode[ArrRadarrOptions](t, all[KeyArrRadarrOptions]); got.PollIntervalSec != 60 || !got.HideUnmonitoredMovies {
		t.Errorf("All arr.radarr.options = %+v, want the seeded 60/true", got)
	}

	// The stored Sonarr row is the source, not a copy of the legacy interval.
	if stored := mustStored(t, s, ctx, KeyArrSonarrOptions); !bytes.Contains([]byte(stored), []byte("900")) {
		t.Errorf("stored arr.sonarr.options = %s, want the operator's 900", stored)
	}
}

// TestArrOptionsWriteIsRefused pins the retirement: arr.options left the
// writable set, so Set and Apply answer ErrUnknownKey while the row itself is
// still read as the seed and stays out of Export.
func TestArrOptionsWriteIsRefused(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	insertLegacyArrOptions(t, s)

	for _, body := range []json.RawMessage{
		json.RawMessage(`{"poll_interval_sec":60}`),
		json.RawMessage(`{}`),
	} {
		if err := s.Set(ctx, keyArrOptionsLegacy, body); !errors.Is(err, ErrUnknownKey) {
			t.Errorf("Set(arr.options, %s) = %v, want ErrUnknownKey", body, err)
		}
	}
	if err := s.Apply(ctx, map[string]json.RawMessage{
		keyArrOptionsLegacy: json.RawMessage(`{"poll_interval_sec":60}`),
	}); !errors.Is(err, ErrUnknownKey) {
		t.Errorf("Apply(arr.options) = %v, want ErrUnknownKey", err)
	}

	// The refused writes created nothing and the row still reads.
	if got := mustStored(t, s, ctx, keyArrOptionsLegacy); got != legacyArrOptionsJSON {
		t.Errorf("legacy row = %s, want it byte-unchanged (%s)", got, legacyArrOptionsJSON)
	}
	radarr := decode[ArrRadarrOptions](t, mustGet(t, s, ctx, KeyArrRadarrOptions))
	if radarr.PollIntervalSec != 60 || !radarr.HideUnmonitoredMovies {
		t.Errorf("arr.radarr.options = %+v, want the seeded 60/true", radarr)
	}

	// It is a seed, not a setting: Export does not carry it.
	exp, err := s.Export(ctx)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if _, ok := exp.Settings[keyArrOptionsLegacy]; ok {
		t.Errorf("Export carries the retired %q row", keyArrOptionsLegacy)
	}
	// And it is not a readable section either: only the per-product keys are.
	if _, _, err := s.Get(ctx, keyArrOptionsLegacy); !errors.Is(err, ErrUnknownKey) {
		t.Errorf("Get(arr.options) = %v, want ErrUnknownKey", err)
	}
}

// The first-run / upgrade split for watch.options.process_mode. A database
// Dubarr has never carried operator data in starts Automatic; anything with
// durable user data is an upgrade and starts Manual, so auto-accept never
// switches itself on for an existing install (ADR-0026).

// seedKeySource reproduces the fresh-boot order: secrets.Open writes its
// key-source marker before settings.Seed runs, so the marker alone must not
// read as an upgrade.
func seedKeySource(t *testing.T, s *Store) {
	t.Helper()
	if _, err := s.db.ExecContext(context.Background(),
		`INSERT OR REPLACE INTO secrets (key, value_enc) VALUES (?, x'00')`,
		secrets.KeySourceSetting); err != nil {
		t.Fatalf("insert %s: %v", secrets.KeySourceSetting, err)
	}
}

// seedWatchMode runs Seed and returns the stored process_mode.
func seedWatchMode(t *testing.T, s *Store) string {
	t.Helper()
	ctx := context.Background()
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	return decode[WatchOptions](t, mustGet(t, s, ctx, KeyWatchOptions)).ProcessMode
}

func execRow(t *testing.T, s *Store, query string, args ...any) {
	t.Helper()
	if _, err := s.db.ExecContext(context.Background(), query, args...); err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}
}

// TestSeedFreshInstallDefaultsWatchAutomatic is the first-run contract: a
// migrated database whose only row is the key-source marker seeds Automatic.
func TestSeedFreshInstallDefaultsWatchAutomatic(t *testing.T) {
	s := openStore(t)
	seedKeySource(t, s)
	if got := seedWatchMode(t, s); got != WatchProcessAutomatic {
		t.Errorf("fresh install process_mode = %q, want %q", got, WatchProcessAutomatic)
	}
}

// TestSeedExistingUserKeepsWatchManual: a prior install owns a user row, so it
// is an upgrade and must not start approving donors.
func TestSeedExistingUserKeepsWatchManual(t *testing.T) {
	s := openStore(t)
	execRow(t, s, `INSERT INTO users (username, password_hash) VALUES ('operator', 'x')`)
	if got := seedWatchMode(t, s); got != WatchProcessManual {
		t.Errorf("existing user process_mode = %q, want %q", got, WatchProcessManual)
	}
}

// TestSeedExistingVaultTrackKeepsWatchManual: a populated vault is durable user
// data even when the settings table is empty.
func TestSeedExistingVaultTrackKeepsWatchManual(t *testing.T) {
	s := openStore(t)
	execRow(t, s,
		`INSERT INTO vault_media (media_type, title, year, vault_folder_path)
		 VALUES ('movie', 'Shrek', 2001, '/vault/Shrek (2001)')`)
	execRow(t, s,
		`INSERT INTO audio_tracks
		   (vault_media_id, group_uuid, lang_iso2, file_path, sha256, codec, channels, channel_count)
		 VALUES (1, 'group', 'pl', '/vault/Shrek (2001)/Shrek (2001).pl.mka',
		         'deadbeef', 'ac3', '5.1', 6)`)
	if got := seedWatchMode(t, s); got != WatchProcessManual {
		t.Errorf("existing vault track process_mode = %q, want %q", got, WatchProcessManual)
	}
}

// TestSeedExistingQueueRowKeepsWatchManual: a queue row is a prior install too.
func TestSeedExistingQueueRowKeepsWatchManual(t *testing.T) {
	s := openStore(t)
	execRow(t, s,
		`INSERT INTO import_queue (source_file_path, filename, file_size, status)
		 VALUES ('/watch/Shrek.mkv', 'Shrek.mkv', 1024, 'pending_approval')`)
	if got := seedWatchMode(t, s); got != WatchProcessManual {
		t.Errorf("existing queue row process_mode = %q, want %q", got, WatchProcessManual)
	}
}

// TestSeedKnownSettingsRowKeepsWatchManual: any known section already written
// means the operator configured this install.
func TestSeedKnownSettingsRowKeepsWatchManual(t *testing.T) {
	s := openStore(t)
	execRow(t, s, `INSERT INTO settings (key, value) VALUES (?, ?)`,
		KeyStoragePaths, `{"work_dir":""}`)
	if got := seedWatchMode(t, s); got != WatchProcessManual {
		t.Errorf("existing settings row process_mode = %q, want %q", got, WatchProcessManual)
	}
}

// TestSeedLegacyArrOptionsOnlyIsAnUpgrade: a pre-0.9 install may carry only the
// retired arr.options row, which is still an upgrade.
func TestSeedLegacyArrOptionsOnlyIsAnUpgrade(t *testing.T) {
	s := openStore(t)
	insertLegacyArrOptions(t, s)
	if got := seedWatchMode(t, s); got != WatchProcessManual {
		t.Errorf("legacy arr.options only process_mode = %q, want %q", got, WatchProcessManual)
	}
}

// TestSchemaMigrationsIsNotAFreshInstallSignal: store.Open applies every
// embedded migration before Seed, so a genuinely fresh database already has a
// full schema_migrations table and the seed must still call it fresh.
func TestSchemaMigrationsIsNotAFreshInstallSignal(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	s := New(st.DB)

	entries, err := os.ReadDir("../store/migrations")
	if err != nil {
		t.Fatalf("read migrations dir: %v", err)
	}
	want := 0
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".sql") {
			want++
		}
	}
	var recorded int
	if err := st.DB.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&recorded); err != nil {
		t.Fatalf("count schema_migrations: %v", err)
	}
	if want == 0 || recorded != want {
		t.Fatalf("schema_migrations rows before Seed = %d, want %d (one per embedded migration)", recorded, want)
	}

	seedKeySource(t, s)
	if err := s.Seed(context.Background(), dir); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	got := decode[WatchOptions](t, mustGet(t, s, context.Background(), KeyWatchOptions)).ProcessMode
	if got != WatchProcessAutomatic {
		t.Errorf("process_mode after Seed with a full schema_migrations = %q, want %q", got, WatchProcessAutomatic)
	}
}

// TestSeedKeepsStoredAutomaticWatchMode: Seed never rewrites a stored row, so an
// existing install that already chose Automatic stays Automatic.
func TestSeedKeepsStoredAutomaticWatchMode(t *testing.T) {
	s := openStore(t)
	execRow(t, s, `INSERT INTO users (username, password_hash) VALUES ('operator', 'x')`)
	execRow(t, s, `INSERT INTO settings (key, value) VALUES (?, ?)`,
		KeyWatchOptions, `{"scan_interval_sec":60,"stability_check_interval_sec":4,"process_mode":"automatic"}`)
	if got := seedWatchMode(t, s); got != WatchProcessAutomatic {
		t.Errorf("stored automatic process_mode = %q, want it preserved", got)
	}
}
