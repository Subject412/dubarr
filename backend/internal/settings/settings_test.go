package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/analyze"
	"github.com/Subject412/dubarr/backend/internal/naming"
	"github.com/Subject412/dubarr/backend/internal/store"
	"github.com/Subject412/dubarr/backend/internal/syncband"
)

func openStore(t *testing.T) *Store {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return New(st.DB)
}

func decode[T any](t *testing.T, raw json.RawMessage) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("unmarshal %s: %v", raw, err)
	}
	return v
}

func TestSeedDefaults(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	dir := t.TempDir()
	if err := s.Seed(ctx, dir); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	all, err := s.All(ctx)
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	for _, k := range KnownKeys() {
		if _, ok := all[k]; !ok {
			t.Fatalf("missing seeded key %q", k)
		}
	}

	tf := decode[TargetTagFilter](t, all[KeyTargetTagFilter])
	if len(tf.RequiredFilenameTags) != 0 {
		t.Errorf("required tags = %v, want empty (ADR 0012)", tf.RequiredFilenameTags)
	}
	if tf.SourceMode != "filename" || tf.TagMatchMode != "ANY" || tf.TagCaseSensitive || !tf.EnforceTagFilter {
		t.Errorf("tag filter = %+v", tf)
	}
	if tf.ExcludedFilenameTags == nil {
		t.Errorf("excluded tags should be an empty slice, not null")
	}

	lp := decode[LanguagesPolicy](t, all[KeyLanguagesPolicy])
	if !reflect.DeepEqual(lp.DonorLanguages, []string{"pl", "en", "org"}) {
		t.Errorf("donor languages = %v", lp.DonorLanguages)
	}
	if !reflect.DeepEqual(lp.TargetLanguages, []string{"pl", "org"}) {
		t.Errorf("target languages = %v", lp.TargetLanguages)
	}
	if !reflect.DeepEqual(lp.ReferenceLanguages, []string{"en", "org"}) {
		t.Errorf("reference languages = %v", lp.ReferenceLanguages)
	}
	if !lp.OriginalLanguageFromArr || !lp.PreferOriginalLanguage {
		t.Errorf("languages policy = %+v", lp)
	}

	sec := decode[SecurityOptions](t, all[KeySecurityOptions])
	if sec.AllowForceTagOverride {
		t.Errorf("security options = %+v", sec)
	}

	mux := decode[MuxOptions](t, all[KeyMuxOptions])
	if mux.OutputMode != MuxOutputReplace {
		t.Errorf("mux options = %+v", mux)
	}

	sd := decode[SyncDefaults](t, all[KeySyncDefaults])
	if sd.MaxOffsetSec != 180 || sd.CheckpointWindowSec != 150 {
		t.Errorf("sync defaults = %+v", sd)
	}
	if len(sd.CheckpointPositionsPct) != 6 || sd.CheckpointPositionsPct[0] != 10 || sd.CheckpointPositionsPct[5] != 85 {
		t.Errorf("checkpoint positions = %v", sd.CheckpointPositionsPct)
	}
	if len(sd.PreviewPositionsPct) != 5 || sd.PreviewPositionsPct[4] != 90 {
		t.Errorf("preview positions = %v", sd.PreviewPositionsPct)
	}
	if sd.LowpassFilter != syncband.Default {
		t.Errorf("seed lowpass_filter = %q, want %q", sd.LowpassFilter, syncband.Default)
	}

	sp := decode[StoragePaths](t, all[KeyStoragePaths])
	if sp.WorkDir != filepath.Join(dir, "temp") {
		t.Errorf("work dir = %q, want %q", sp.WorkDir, filepath.Join(dir, "temp"))
	}

	w := decode[WatchOptions](t, all[KeyWatchOptions])
	if w.ScanIntervalSec != 60 || w.StabilityCheckIntervalSec < 4 {
		t.Errorf("watch options = %+v", w)
	}
	a := decode[ArrRadarrOptions](t, all[KeyArrRadarrOptions])
	if a.PollIntervalSec != DefaultArrPollIntervalSec || !a.HideUnmonitoredMovies {
		t.Errorf("arr.radarr.options = %+v", a)
	}
	so := decode[ArrSonarrOptions](t, all[KeyArrSonarrOptions])
	if so.PollIntervalSec != DefaultArrPollIntervalSec || !so.HideUnmonitoredEpisodes {
		t.Errorf("arr.sonarr.options = %+v", so)
	}
	vo := decode[VaultOptions](t, all[KeyVaultOptions])
	if vo.CompressReferences {
		t.Errorf("vault.options = %+v, want compress_references false", vo)
	}
}

// TestSyncDefaultsCheckpointPositions pins the analyser's domain at the settings
// seam and asserts the two owners agree: every list validateSync accepts must
// pass analyze.ValidateCheckpointPositions, so a settings-accepted list can
// never fail a job later (#515, #510).
func TestSyncDefaultsCheckpointPositions(t *testing.T) {
	base := Defaults("/data")[KeySyncDefaults].(SyncDefaults)

	cases := []struct {
		name      string
		positions []int
		wantErr   string
	}{
		{"shipped default", base.CheckpointPositionsPct, ""},
		{"two in range", []int{1, 99}, ""},
		{"three in range", []int{15, 50, 85}, ""},
		{"empty", []int{}, "checkpoint_positions_pct"},
		{"single point", []int{50}, "checkpoint_positions_pct"},
		{"zero", []int{0, 50}, "checkpoint_positions_pct"},
		{"hundred", []int{50, 100}, "checkpoint_positions_pct"},
		{"duplicate", []int{10, 10}, "checkpoint_positions_pct"},
		{"duplicate later", []int{10, 10, 25}, "checkpoint_positions_pct"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sd := base
			sd.CheckpointPositionsPct = tc.positions
			err := validateSync(&sd)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("validateSync(%v) = %v, want nil", tc.positions, err)
				}
				// Cross-seam: settings accepted it, so the analyser must too.
				if err := analyze.ValidateCheckpointPositions(sd.CheckpointPositionsPct); err != nil {
					t.Fatalf("settings accepted %v but analyze rejects it: %v", tc.positions, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("validateSync(%v) = nil, want error naming %s", tc.positions, tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("validateSync(%v) = %q, want message naming %s", tc.positions, err, tc.wantErr)
			}
		})
	}
}

// TestSyncDefaultsMaxOffsetBounds closes 0 as a silent "use the compiled 180"
// (#515): the engine takes a positive bound, so the setting is 1..3600.
func TestSyncDefaultsMaxOffsetBounds(t *testing.T) {
	base := Defaults("/data")[KeySyncDefaults].(SyncDefaults)
	for _, sec := range []int{0, -1, 3601} {
		sd := base
		sd.MaxOffsetSec = sec
		err := validateSync(&sd)
		if err == nil {
			t.Errorf("validateSync accepted max_offset_sec=%d", sec)
			continue
		}
		if !strings.Contains(err.Error(), "max_offset_sec must be 1..3600") {
			t.Errorf("validateSync(max_offset_sec=%d) = %q, want the 1..3600 message", sec, err)
		}
	}
	for _, sec := range []int{1, 180, 3600} {
		sd := base
		sd.MaxOffsetSec = sec
		if err := validateSync(&sd); err != nil {
			t.Errorf("validateSync rejected max_offset_sec=%d: %v", sec, err)
		}
	}
}

// TestSyncDefaultsPreviewPositionsKeepTheirDomain pins that the checkpoint rule
// did not leak into the preview list: preview positions stay 0..100 and only
// need to be non-empty.
func TestSyncDefaultsPreviewPositionsKeepTheirDomain(t *testing.T) {
	base := Defaults("/data")[KeySyncDefaults].(SyncDefaults)
	for _, positions := range [][]int{{0}, {50}, {0, 100}} {
		sd := base
		sd.PreviewPositionsPct = positions
		if err := validateSync(&sd); err != nil {
			t.Errorf("validateSync rejected preview positions %v: %v", positions, err)
		}
	}
	for _, positions := range [][]int{{}, {101}} {
		sd := base
		sd.PreviewPositionsPct = positions
		if err := validateSync(&sd); err == nil {
			t.Errorf("validateSync accepted preview positions %v", positions)
		}
	}
}

// TestArrProductOptionsDefaultsHideAndPoll pins the shipped shape of the two
// per-product sections (ADR: one product, one card): each product polls every
// 300 s and hides unmonitored items by default, and the retired shared
// arr.options key is no longer in the registry.
func TestArrProductOptionsDefaultsHideAndPoll(t *testing.T) {
	radarr, ok := Defaults("")[KeyArrRadarrOptions].(ArrRadarrOptions)
	if !ok {
		t.Fatalf("Defaults()[%s] is not an ArrRadarrOptions", KeyArrRadarrOptions)
	}
	if radarr.PollIntervalSec != 300 || !radarr.HideUnmonitoredMovies {
		t.Errorf("default arr.radarr.options = %+v, want 300/true", radarr)
	}
	sonarr, ok := Defaults("")[KeyArrSonarrOptions].(ArrSonarrOptions)
	if !ok {
		t.Fatalf("Defaults()[%s] is not an ArrSonarrOptions", KeyArrSonarrOptions)
	}
	if sonarr.PollIntervalSec != 300 || !sonarr.HideUnmonitoredEpisodes {
		t.Errorf("default arr.sonarr.options = %+v, want 300/true", sonarr)
	}

	keys := KnownKeys()
	for _, want := range []string{KeyArrRadarrOptions, KeyArrSonarrOptions} {
		found := false
		for _, key := range keys {
			if key == want {
				found = true
			}
			if key == keyArrOptionsLegacy {
				t.Errorf("KnownKeys still lists the retired %q", keyArrOptionsLegacy)
			}
		}
		if !found {
			t.Errorf("KnownKeys() = %v, want it to include %q", keys, want)
		}
	}
}

// TestArrProductOptionsAbsentToggleMaterialisesTrue is the pre-0.9 contract: a
// missing toggle means hide, never "show everything". It is materialised true
// before validation and before serving, an omitted interval means 300, and an
// explicit false survives untouched.
func TestArrProductOptionsAbsentToggleMaterialisesTrue(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)

	if err := s.Set(ctx, KeyArrSonarrOptions, json.RawMessage(`{"poll_interval_sec":60}`)); err != nil {
		t.Fatalf("Set with no toggle: %v", err)
	}
	got := decode[ArrSonarrOptions](t, mustGet(t, s, ctx, KeyArrSonarrOptions))
	if got.PollIntervalSec != 60 || !got.HideUnmonitoredEpisodes {
		t.Errorf("served arr.sonarr.options = %+v, want 60/true", got)
	}
	stored := decode[map[string]json.RawMessage](t, json.RawMessage(mustStored(t, s, ctx, KeyArrSonarrOptions)))
	if string(stored["hide_unmonitored_episodes"]) != "true" {
		t.Errorf("stored row = %v, want the toggle materialised true", stored)
	}

	// An empty payload is the shipped default, not an all-zero section.
	if err := s.Set(ctx, KeyArrRadarrOptions, json.RawMessage(`{}`)); err != nil {
		t.Fatalf("Set({}): %v", err)
	}
	radarr := decode[ArrRadarrOptions](t, mustGet(t, s, ctx, KeyArrRadarrOptions))
	if radarr.PollIntervalSec != 300 || !radarr.HideUnmonitoredMovies {
		t.Errorf("served arr.radarr.options = %+v, want 300/true", radarr)
	}

	// A stored row that predates the field is served with the toggle on,
	// without the row being rewritten.
	legacy := `{"poll_interval_sec":60}`
	if _, err := s.db.ExecContext(ctx,
		`UPDATE settings SET value = ? WHERE key = ?`, legacy, KeyArrSonarrOptions); err != nil {
		t.Fatalf("write legacy row: %v", err)
	}
	served := decode[ArrSonarrOptions](t, mustGet(t, s, ctx, KeyArrSonarrOptions))
	if served.PollIntervalSec != 60 || !served.HideUnmonitoredEpisodes {
		t.Errorf("served legacy arr.sonarr.options = %+v, want 60/true", served)
	}
	if raw := mustStored(t, s, ctx, KeyArrSonarrOptions); raw != legacy {
		t.Errorf("serving rewrote the row: %s", raw)
	}
	all, err := s.All(ctx)
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	if served := decode[ArrSonarrOptions](t, all[KeyArrSonarrOptions]); served.PollIntervalSec != 60 || !served.HideUnmonitoredEpisodes {
		t.Errorf("All served legacy arr.sonarr.options = %+v, want 60/true", served)
	}

	// An explicit false is the operator's choice and must not be materialised.
	if err := s.Set(ctx, KeyArrSonarrOptions,
		json.RawMessage(`{"poll_interval_sec":60,"hide_unmonitored_episodes":false}`)); err != nil {
		t.Fatalf("Set(explicit false): %v", err)
	}
	if got := decode[ArrSonarrOptions](t, mustGet(t, s, ctx, KeyArrSonarrOptions)); got.HideUnmonitoredEpisodes {
		t.Error("explicit hide_unmonitored_episodes=false read back as true")
	}
}

// TestArrProductOptionsRejectTheOtherProductsField pins the two-struct rule:
// the other product's toggle is an unknown field (400), never a silently
// dropped setting, and the interval keeps the 30..86400 bound on both keys.
func TestArrProductOptionsRejectTheOtherProductsField(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name     string
		key      string
		body     string
		unknownF string
	}{
		{
			name: "radarr toggle under sonarr", key: KeyArrSonarrOptions,
			body:     `{"poll_interval_sec":60,"hide_unmonitored_movies":true}`,
			unknownF: "hide_unmonitored_movies",
		},
		{
			name: "sonarr toggle under radarr", key: KeyArrRadarrOptions,
			body:     `{"poll_interval_sec":60,"hide_unmonitored_episodes":true}`,
			unknownF: "hide_unmonitored_episodes",
		},
		{name: "radarr below the bound", key: KeyArrRadarrOptions, body: `{"poll_interval_sec":29}`},
		{name: "radarr above the bound", key: KeyArrRadarrOptions, body: `{"poll_interval_sec":86401}`},
		{name: "sonarr below the bound", key: KeyArrSonarrOptions, body: `{"poll_interval_sec":29}`},
		{name: "sonarr above the bound", key: KeyArrSonarrOptions, body: `{"poll_interval_sec":86401}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := openStore(t).Set(ctx, tc.key, json.RawMessage(tc.body))
			if err == nil {
				t.Fatalf("Set accepted %s", tc.body)
			}
			if !errors.Is(err, ErrInvalidValue) {
				t.Errorf("error %v is not ErrInvalidValue", err)
			}
			if tc.unknownF != "" && !strings.Contains(err.Error(), tc.unknownF) {
				t.Errorf("error %q does not name the other product's field %s", err, tc.unknownF)
			}
		})
	}

	// The bounds themselves are legal on both keys.
	for _, key := range []string{KeyArrRadarrOptions, KeyArrSonarrOptions} {
		for _, sec := range []int{30, 86400} {
			if err := openStore(t).Set(ctx, key,
				json.RawMessage(fmt.Sprintf(`{"poll_interval_sec":%d}`, sec))); err != nil {
				t.Errorf("Set(%s, %d): %v", key, sec, err)
			}
		}
	}
}

func TestDefaultScanIntervalIs60(t *testing.T) {
	w, ok := Defaults("/data")[KeyWatchOptions].(WatchOptions)
	if !ok {
		t.Fatalf("Defaults()[%s] is not a WatchOptions", KeyWatchOptions)
	}
	if w.ScanIntervalSec != 60 {
		t.Errorf("default scan_interval_sec = %d, want 60", w.ScanIntervalSec)
	}
}

// The range is not part of this change; pin it so moving the default cannot
// drift the bounds.
func TestScanIntervalBoundsUnchanged(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	body := func(sec int) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(
			`{"scan_interval_sec":%d,"stability_check_interval_sec":4}`, sec))
	}
	for _, sec := range []int{0, 3601} {
		if err := s.Set(ctx, KeyWatchOptions, body(sec)); err == nil {
			t.Errorf("Set accepted scan_interval_sec=%d", sec)
		}
	}
	for _, sec := range []int{1, 3600} {
		if err := s.Set(ctx, KeyWatchOptions, body(sec)); err != nil {
			t.Errorf("Set rejected scan_interval_sec=%d: %v", sec, err)
		}
	}
}

// A row written by a previous release keeps its stored cadence: Seed writes
// only absent keys, so the new default never rewrites an existing install.
func TestSeedKeepsStoredScanInterval(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	stored := `{"scan_interval_sec":10,"stability_check_interval_sec":4}`
	if _, err := s.db.ExecContext(ctx,
		`INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`,
		KeyWatchOptions, stored); err != nil {
		t.Fatalf("pre-seed watch.options: %v", err)
	}
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	got := decode[WatchOptions](t, mustGet(t, s, ctx, KeyWatchOptions))
	if got.ScanIntervalSec != 10 {
		t.Errorf("stored scan_interval_sec = %d after Seed, want 10", got.ScanIntervalSec)
	}
}

// TestWatchOptionsDefaultProcessModeIsAutomatic pins the shipped posture: a
// fresh install is Automatic, and Seed downgrades an existing one to Manual.
func TestWatchOptionsDefaultProcessModeIsAutomatic(t *testing.T) {
	w, ok := Defaults("/data")[KeyWatchOptions].(WatchOptions)
	if !ok {
		t.Fatalf("Defaults()[%s] is not a WatchOptions", KeyWatchOptions)
	}
	if w.ProcessMode != WatchProcessAutomatic {
		t.Errorf("default process_mode = %q, want %q", w.ProcessMode, WatchProcessAutomatic)
	}
}

// TestLegacyWatchOptionsServeManual is the upgrade contract: a row written
// before process_mode existed keeps its stored cadence, serves Manual, and is
// not rewritten by a read or by Seed.
func TestLegacyWatchOptionsServeManual(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	stored := `{"scan_interval_sec":10,"stability_check_interval_sec":4}`
	if _, err := s.db.ExecContext(ctx,
		`INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`,
		KeyWatchOptions, stored); err != nil {
		t.Fatalf("pre-seed watch.options: %v", err)
	}

	get := decode[WatchOptions](t, mustGet(t, s, ctx, KeyWatchOptions))
	if get.ProcessMode != WatchProcessManual {
		t.Errorf("Get process_mode = %q, want manual", get.ProcessMode)
	}
	if get.ScanIntervalSec != 10 {
		t.Errorf("Get scan_interval_sec = %d, want the stored 10", get.ScanIntervalSec)
	}

	all, err := s.All(ctx)
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	served := decode[WatchOptions](t, all[KeyWatchOptions])
	if served.ProcessMode != WatchProcessManual {
		t.Errorf("All process_mode = %q, want manual", served.ProcessMode)
	}

	var raw string
	if err := s.db.QueryRowContext(ctx,
		`SELECT value FROM settings WHERE key = ?`, KeyWatchOptions).Scan(&raw); err != nil {
		t.Fatalf("read stored row: %v", err)
	}
	if raw != stored {
		t.Errorf("stored row = %s, want it byte-unchanged (%s)", raw, stored)
	}

	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	afterSeed := decode[WatchOptions](t, mustGet(t, s, ctx, KeyWatchOptions))
	if afterSeed.ScanIntervalSec != 10 {
		t.Errorf("stored scan_interval_sec = %d after Seed, want 10", afterSeed.ScanIntervalSec)
	}
}

// TestWatchProcessModeValidation pins the two-value vocabulary and the
// normalisation the stored row relies on.
func TestWatchProcessModeValidation(t *testing.T) {
	ctx := context.Background()

	body := func(mode string) json.RawMessage {
		if mode == "" {
			return json.RawMessage(`{"scan_interval_sec":10,"stability_check_interval_sec":4}`)
		}
		return json.RawMessage(fmt.Sprintf(
			`{"scan_interval_sec":10,"stability_check_interval_sec":4,"process_mode":%q}`, mode))
	}
	storedMode := func(t *testing.T, s *Store) string {
		t.Helper()
		var raw string
		if err := s.db.QueryRowContext(ctx,
			`SELECT value FROM settings WHERE key = ?`, KeyWatchOptions).Scan(&raw); err != nil {
			t.Fatalf("read stored row: %v", err)
		}
		var w WatchOptions
		if err := json.Unmarshal([]byte(raw), &w); err != nil {
			t.Fatalf("decode stored row: %v", err)
		}
		return w.ProcessMode
	}

	for _, mode := range []string{WatchProcessManual, WatchProcessAutomatic} {
		s := openStore(t)
		if err := s.Set(ctx, KeyWatchOptions, body(mode)); err != nil {
			t.Errorf("Set(%q): %v", mode, err)
			continue
		}
		if got := storedMode(t, s); got != mode {
			t.Errorf("stored process_mode = %q after Set(%q)", got, mode)
		}
	}

	// An omitted field is not a value every reader must interpret: it is
	// materialised as Manual before storage.
	s := openStore(t)
	if err := s.Set(ctx, KeyWatchOptions, body("")); err != nil {
		t.Fatalf("Set(omitted process_mode): %v", err)
	}
	if got := storedMode(t, s); got != WatchProcessManual {
		t.Errorf("stored process_mode = %q for an omitted field, want manual", got)
	}

	for _, bad := range []string{"auto", "on", "true", "ATOMATIC"} {
		err := openStore(t).Set(ctx, KeyWatchOptions, body(bad))
		if err == nil {
			t.Errorf("Set(%q) was accepted", bad)
			continue
		}
		for _, want := range []string{"process_mode", WatchProcessManual, WatchProcessAutomatic} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("Set(%q) error %q does not name %q", bad, err, want)
			}
		}
	}

	// The strict decoder still rejects a key the section does not know.
	s = openStore(t)
	if err := s.Set(ctx, KeyWatchOptions,
		json.RawMessage(`{"scan_interval_sec":10,"stability_check_interval_sec":4,"process_mode":"manual","auto_approve":true}`)); err == nil {
		t.Error("Set accepted an unknown process_mode sibling key")
	}
}

func TestSeedIsIdempotentAndKeepsUserEdits(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	dir := t.TempDir()
	if err := s.Seed(ctx, dir); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	edited := `{"required_filename_tags":["[CUSTOM]"],"tag_match_mode":"ALL","tag_case_sensitive":true,"excluded_filename_tags":["[X]"],"enforce_tag_filter":false}`
	if err := s.Set(ctx, KeyTargetTagFilter, json.RawMessage(edited)); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if err := s.Seed(ctx, dir); err != nil {
		t.Fatalf("re-Seed: %v", err)
	}
	raw, ok, err := s.Get(ctx, KeyTargetTagFilter)
	if err != nil || !ok {
		t.Fatalf("Get: %v ok=%v", err, ok)
	}
	if got := decode[TargetTagFilter](t, raw); got.TagMatchMode != "ALL" || !got.TagCaseSensitive {
		t.Fatalf("seed overwrote user edit: %+v", got)
	}
}

func TestRoundtrip(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	in := `{"donor_languages":["pl","cs","en","de","org"],"target_languages":["pl","cs"],"reference_languages":["en","de"],"original_language_from_arr":false}`
	if err := s.Set(ctx, KeyLanguagesPolicy, json.RawMessage(in)); err != nil {
		t.Fatalf("Set: %v", err)
	}
	out, ok, err := s.Get(ctx, KeyLanguagesPolicy)
	if err != nil || !ok {
		t.Fatalf("Get: %v ok=%v", err, ok)
	}
	got := decode[LanguagesPolicy](t, out)
	if !reflect.DeepEqual(got.DonorLanguages, []string{"pl", "cs", "en", "de", "org"}) ||
		!reflect.DeepEqual(got.TargetLanguages, []string{"pl", "cs"}) ||
		!reflect.DeepEqual(got.ReferenceLanguages, []string{"en", "de"}) {
		t.Fatalf("roundtrip mismatch: %+v", got)
	}
}

func TestLanguagesPolicyNormalizesReferenceTokens(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	in := `{"donor_languages":["pl","en","org"],"target_languages":["pl"],"reference_languages":["ORG","all","en"],"original_language_from_arr":true,"prefer_original_language":true}`
	if err := s.Set(ctx, KeyLanguagesPolicy, json.RawMessage(in)); err != nil {
		t.Fatalf("Set with reference tokens: %v", err)
	}
	got := decode[LanguagesPolicy](t, mustGet(t, s, ctx, KeyLanguagesPolicy))
	want := []string{"org", "all", "en"}
	if !reflect.DeepEqual(got.ReferenceLanguages, want) {
		t.Fatalf("reference languages = %v, want %v (tokens canonical lowercase)", got.ReferenceLanguages, want)
	}
	if !got.PreferOriginalLanguage {
		t.Error("PreferOriginalLanguage = false, want true")
	}
}

// A configured language is validated through the ISO 639 table, not by shape:
// "pol" and "Polish" both mean pl, and a stored value must come back as the
// canonical two-letter code consumers compare against.
func TestLanguageCodesAreNormalised(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name string
		in   []string
		want []string
	}{
		{"iso639-2/B", []string{"pol"}, []string{"pl"}},
		{"lowercase name", []string{"polish"}, []string{"pl"}},
		{"capitalised name", []string{"Polish"}, []string{"pl"}},
		{"upper-case code", []string{"POL"}, []string{"pl"}},
		{"bcp-47 region", []string{"pt-BR"}, []string{"pt"}},
		{"ISO 639-2/T", []string{"deu"}, []string{"de"}},
		{"ISO 639-2/B german", []string{"ger"}, []string{"de"}},
		{"duplicate after normalisation", []string{"pl", "pol"}, []string{"pl"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := openStore(t)
			body, err := json.Marshal(LanguagesPolicy{
				DonorLanguages:     tt.in,
				TargetLanguages:    tt.in,
				ReferenceLanguages: tt.in,
			})
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if err := s.Set(ctx, KeyLanguagesPolicy, body); err != nil {
				t.Fatalf("Set(%v): %v", tt.in, err)
			}
			got := decode[LanguagesPolicy](t, mustGet(t, s, ctx, KeyLanguagesPolicy))
			if !reflect.DeepEqual(got.DonorLanguages, tt.want) {
				t.Errorf("donor languages = %v, want %v", got.DonorLanguages, tt.want)
			}
			if !reflect.DeepEqual(got.TargetLanguages, tt.want) {
				t.Errorf("target languages = %v, want %v", got.TargetLanguages, tt.want)
			}
			if !reflect.DeepEqual(got.ReferenceLanguages, tt.want) {
				t.Errorf("reference languages = %v, want %v", got.ReferenceLanguages, tt.want)
			}
		})
	}
}

// Existing rows already carry ISO 639-1 codes; a save must leave them byte-for-
// byte equivalent instead of rewriting or dropping them.
func TestExistingISO639_1LanguagesAreUntouched(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	in := LanguagesPolicy{
		DonorLanguages:     []string{"pl", "cs", "en", "org", "de"},
		TargetLanguages:    []string{"pl", "cs"},
		ReferenceLanguages: []string{"en", "org", "de"},
	}
	body, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := s.Set(ctx, KeyLanguagesPolicy, body); err != nil {
		t.Fatalf("Set: %v", err)
	}
	got := decode[LanguagesPolicy](t, mustGet(t, s, ctx, KeyLanguagesPolicy))
	if !reflect.DeepEqual(got.DonorLanguages, in.DonorLanguages) {
		t.Errorf("donor languages = %v, want %v untouched", got.DonorLanguages, in.DonorLanguages)
	}
	if !reflect.DeepEqual(got.TargetLanguages, in.TargetLanguages) {
		t.Errorf("target languages = %v, want %v untouched", got.TargetLanguages, in.TargetLanguages)
	}
	if !reflect.DeepEqual(got.ReferenceLanguages, in.ReferenceLanguages) {
		t.Errorf("reference languages = %v, want %v untouched", got.ReferenceLanguages, in.ReferenceLanguages)
	}
}

// A value that resolves to nothing must be refused with the offending value and
// the accepted forms named, because "zzz" silently matched no track before.
func TestUnknownLanguageIsRejectedWithTheForms(t *testing.T) {
	ctx := context.Background()
	for _, raw := range []string{"zzz", "zz", "klingon", "tlh", "engl", "12", ""} {
		t.Run(fmt.Sprintf("%q", raw), func(t *testing.T) {
			s := openStore(t)
			body, err := json.Marshal(LanguagesPolicy{
				DonorLanguages:     []string{raw},
				TargetLanguages:    []string{raw},
				ReferenceLanguages: []string{},
			})
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			err = s.Set(ctx, KeyLanguagesPolicy, body)
			if err == nil {
				t.Fatalf("Set accepted %q as a target import language", raw)
			}
			msg := err.Error()
			for _, want := range []string{fmt.Sprintf("%q", raw), "not recognised", "pl, pol", "Polish"} {
				if !strings.Contains(msg, want) {
					t.Errorf("error %q does not mention %q", msg, want)
				}
			}
			if !errors.Is(err, ErrInvalidValue) {
				t.Errorf("error %v is not ErrInvalidValue", err)
			}
		})
	}
}

// pl-PL is a BCP-47 tag whose primary subtag is a real language: the region is
// dropped rather than refused.
func TestRegionalTagSavesAsItsPrimarySubtag(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	body, err := json.Marshal(LanguagesPolicy{
		DonorLanguages:     []string{"pl-PL"},
		TargetLanguages:    []string{"pl-PL"},
		ReferenceLanguages: []string{},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := s.Set(ctx, KeyLanguagesPolicy, body); err != nil {
		t.Fatalf("Set: %v", err)
	}
	got := decode[LanguagesPolicy](t, mustGet(t, s, ctx, KeyLanguagesPolicy))
	if !reflect.DeepEqual(got.TargetLanguages, []string{"pl"}) {
		t.Errorf("target languages = %v, want [pl]", got.TargetLanguages)
	}
}

// Reserved tokens are not languages: they must survive normalisation untouched.
func TestReservedReferenceTokensSurvive(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	body, err := json.Marshal(LanguagesPolicy{
		DonorLanguages:     []string{"pl", "org", "en"},
		TargetLanguages:    []string{"pl"},
		ReferenceLanguages: []string{"org", "all", "pol"},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := s.Set(ctx, KeyLanguagesPolicy, body); err != nil {
		t.Fatalf("Set: %v", err)
	}
	got := decode[LanguagesPolicy](t, mustGet(t, s, ctx, KeyLanguagesPolicy))
	want := []string{"org", "all", "pl"}
	if !reflect.DeepEqual(got.ReferenceLanguages, want) {
		t.Errorf("reference languages = %v, want %v", got.ReferenceLanguages, want)
	}
}

// The three groups are one policy: `all` belongs to reference only, `org` is
// accepted everywhere, and every concrete member is canonicalised.
func TestLanguagesPolicyTokenRules(t *testing.T) {
	ctx := context.Background()

	set := func(t *testing.T, p LanguagesPolicy) (LanguagesPolicy, error) {
		t.Helper()
		s := openStore(t)
		body, err := json.Marshal(p)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if err := s.Set(ctx, KeyLanguagesPolicy, body); err != nil {
			return LanguagesPolicy{}, err
		}
		return decode[LanguagesPolicy](t, mustGet(t, s, ctx, KeyLanguagesPolicy)), nil
	}

	t.Run("org accepted in every group", func(t *testing.T) {
		got, err := set(t, LanguagesPolicy{
			DonorLanguages:     []string{"pl", "en", "org"},
			TargetLanguages:    []string{"pl", "org"},
			ReferenceLanguages: []string{"en", "org"},
		})
		if err != nil {
			t.Fatalf("Set: %v", err)
		}
		if !reflect.DeepEqual(got.TargetLanguages, []string{"pl", "org"}) || !reflect.DeepEqual(got.ReferenceLanguages, []string{"en", "org"}) {
			t.Fatalf("org not preserved: %+v", got)
		}
	})

	t.Run("all accepted in reference", func(t *testing.T) {
		got, err := set(t, LanguagesPolicy{
			DonorLanguages:     []string{"pl", "en", "org"},
			TargetLanguages:    []string{"pl"},
			ReferenceLanguages: []string{"all"},
		})
		if err != nil {
			t.Fatalf("Set: %v", err)
		}
		if !reflect.DeepEqual(got.ReferenceLanguages, []string{"all"}) {
			t.Fatalf("reference languages = %v, want [all]", got.ReferenceLanguages)
		}
	})

	for _, group := range []string{"donor", "target"} {
		t.Run("all rejected in "+group, func(t *testing.T) {
			p := LanguagesPolicy{
				DonorLanguages:     []string{"pl", "all"},
				TargetLanguages:    []string{"pl"},
				ReferenceLanguages: []string{},
			}
			if group == "target" {
				p.DonorLanguages = []string{"pl"}
				p.TargetLanguages = []string{"all"}
			}
			_, err := set(t, p)
			if err == nil {
				t.Fatalf("Set accepted all in the %s group", group)
			}
			if !strings.Contains(err.Error(), "only meaningful in Reference languages") {
				t.Errorf("error %q does not say all belongs to reference languages", err)
			}
		})
	}

	t.Run("spellings normalised", func(t *testing.T) {
		got, err := set(t, LanguagesPolicy{
			DonorLanguages:     []string{"POL", "eng"},
			TargetLanguages:    []string{"pol"},
			ReferenceLanguages: []string{"ENG"},
		})
		if err != nil {
			t.Fatalf("Set: %v", err)
		}
		if !reflect.DeepEqual(got.DonorLanguages, []string{"pl", "en"}) ||
			!reflect.DeepEqual(got.TargetLanguages, []string{"pl"}) ||
			!reflect.DeepEqual(got.ReferenceLanguages, []string{"en"}) {
			t.Fatalf("normalised policy = %+v", got)
		}
	})

	t.Run("unknown spelling still rejected", func(t *testing.T) {
		_, err := set(t, LanguagesPolicy{
			DonorLanguages:     []string{"zzz"},
			TargetLanguages:    []string{},
			ReferenceLanguages: []string{},
		})
		if err == nil {
			t.Fatal("Set accepted zzz")
		}
		if !strings.Contains(err.Error(), "not recognised") {
			t.Errorf("error %q does not name the accepted forms", err)
		}
	})
}

// TestLegacyLanguagesPolicyServesNewFieldNames is the upgrade path: a row
// written before the three groups keeps its bytes, but every reader sees the
// new names and a donor set that makes the stored target/reference saveable.
func TestLegacyLanguagesPolicyServesNewFieldNames(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	legacy := `{"target_import_languages":["pl","cs"],"extra_reference_languages":["en","de","all"],"original_language_from_arr":true,"prefer_original_language":true,"exclude_commentary":true,"export_mode":"rule_based"}`
	if _, err := s.DB().ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)`, KeyLanguagesPolicy, legacy); err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}

	served := mustGet(t, s, ctx, KeyLanguagesPolicy)
	for _, retired := range []string{"target_import_languages", "extra_reference_languages", "export_mode"} {
		if bytes.Contains(served, []byte(retired)) {
			t.Fatalf("served payload still names the retired key %s: %s", retired, served)
		}
	}
	got := decode[LanguagesPolicy](t, served)
	if !reflect.DeepEqual(got.TargetLanguages, []string{"pl", "cs"}) {
		t.Errorf("target languages = %v", got.TargetLanguages)
	}
	if !reflect.DeepEqual(got.ReferenceLanguages, []string{"en", "de", "all"}) {
		t.Errorf("reference languages = %v", got.ReferenceLanguages)
	}
	// Default donor (pl, en, org) union the mapped target and reference sets.
	if !reflect.DeepEqual(got.DonorLanguages, []string{"pl", "en", "org", "cs", "de"}) {
		t.Errorf("donor languages = %v", got.DonorLanguages)
	}

	all, err := s.All(ctx)
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	if !bytes.Contains(all[KeyLanguagesPolicy], []byte(`"donor_languages"`)) {
		t.Errorf("All served %s without donor_languages", all[KeyLanguagesPolicy])
	}

	var stored string
	if err := s.DB().QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, KeyLanguagesPolicy).Scan(&stored); err != nil {
		t.Fatalf("read stored row: %v", err)
	}
	if stored != legacy {
		t.Errorf("stored row changed:\n got %s\nwant %s", stored, legacy)
	}
}

// A stored row that already carries the new names keeps them; a row with both
// spellings serves the new one only.
func TestLegacyLanguagesPolicyPrefersNewNamesWhenBothExist(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	stored := `{"donor_languages":["pl","en"],"target_import_languages":["de"],"target_languages":["pl"],"reference_languages":["en"]}`
	if _, err := s.DB().ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)`, KeyLanguagesPolicy, stored); err != nil {
		t.Fatalf("insert row: %v", err)
	}
	served := mustGet(t, s, ctx, KeyLanguagesPolicy)
	if bytes.Contains(served, []byte("target_import_languages")) {
		t.Fatalf("served payload still names the retired key: %s", served)
	}
	got := decode[LanguagesPolicy](t, served)
	if !reflect.DeepEqual(got.DonorLanguages, []string{"pl", "en"}) || !reflect.DeepEqual(got.TargetLanguages, []string{"pl"}) {
		t.Fatalf("new names did not win: %+v", got)
	}
}

// A target or reference language outside the donor group is refused at save
// with a message naming the value and both groups.
func TestLanguagesPolicyValidationSubset(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name     string
		policy   LanguagesPolicy
		wantSubs []string
	}{
		{
			name: "target outside donor",
			policy: LanguagesPolicy{
				DonorLanguages:     []string{"pl", "en"},
				TargetLanguages:    []string{"pl", "de"},
				ReferenceLanguages: []string{"en"},
			},
			wantSubs: []string{`target language "de" is not in donor_languages`, "Donor languages", "Target languages"},
		},
		{
			name: "reference outside donor",
			policy: LanguagesPolicy{
				DonorLanguages:     []string{"pl", "en"},
				TargetLanguages:    []string{"pl"},
				ReferenceLanguages: []string{"en", "de"},
			},
			wantSubs: []string{`reference language "de" is not in donor_languages`, "Donor languages", "Reference languages"},
		},
		{
			name: "org target needs org donor",
			policy: LanguagesPolicy{
				DonorLanguages:     []string{"pl"},
				TargetLanguages:    []string{"org"},
				ReferenceLanguages: []string{},
			},
			wantSubs: []string{`target language "org" is not in donor_languages`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := openStore(t)
			body, err := json.Marshal(tt.policy)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			err = s.Set(ctx, KeyLanguagesPolicy, body)
			if err == nil {
				t.Fatal("Set accepted a subset violation")
			}
			if !errors.Is(err, ErrInvalidValue) {
				t.Errorf("error %v is not ErrInvalidValue", err)
			}
			for _, want := range tt.wantSubs {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not mention %q", err, want)
				}
			}
		})
	}
}

func TestLanguagesPolicyDefaultsThreeGroups(t *testing.T) {
	p := DefaultLanguagesPolicy()
	if !reflect.DeepEqual(p.DonorLanguages, []string{"pl", "en", "org"}) {
		t.Errorf("donor languages = %v", p.DonorLanguages)
	}
	if !reflect.DeepEqual(p.TargetLanguages, []string{"pl", "org"}) {
		t.Errorf("target languages = %v", p.TargetLanguages)
	}
	if !reflect.DeepEqual(p.ReferenceLanguages, []string{"en", "org"}) {
		t.Errorf("reference languages = %v", p.ReferenceLanguages)
	}
	if !p.OriginalLanguageFromArr || !p.PreferOriginalLanguage {
		t.Errorf("defaults = %+v", p)
	}
	seeded, ok := Defaults("")[KeyLanguagesPolicy].(LanguagesPolicy)
	if !ok || !reflect.DeepEqual(seeded, p) {
		t.Errorf("Defaults did not seed DefaultLanguagesPolicy(): %+v", Defaults("")[KeyLanguagesPolicy])
	}
}

// Export carries the three groups, never the retired names.
func TestLanguagesPolicyExportUsesNewShape(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	body, err := json.Marshal(DefaultLanguagesPolicy())
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := s.Set(ctx, KeyLanguagesPolicy, body); err != nil {
		t.Fatalf("Set: %v", err)
	}
	exp, err := s.Export(ctx)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	raw := exp.Settings[KeyLanguagesPolicy]
	for _, key := range []string{`"donor_languages"`, `"target_languages"`, `"reference_languages"`} {
		if !bytes.Contains(raw, []byte(key)) {
			t.Errorf("export %s does not carry %s", raw, key)
		}
	}
	for _, old := range []string{"target_import_languages", "extra_reference_languages"} {
		if bytes.Contains(raw, []byte(old)) {
			t.Errorf("export %s still names the retired key %s", raw, old)
		}
	}
}

// TestLanguagesPolicyRetiredExcludeCommentary pins the retired commentary
// toggle: commentary and untagged tracks are always refused, so the key left
// the payload. A row stored before it was deleted still loads, the key is
// dropped before the API serves it, the stored bytes stay untouched, and a save
// that still sends it is refused naming the field.
func TestLanguagesPolicyRetiredExcludeCommentary(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	legacy := `{"donor_languages":["pl","en","org"],"target_languages":["pl","org"],"reference_languages":["en","org"],"original_language_from_arr":true,"prefer_original_language":true,"exclude_commentary":true}`
	if _, err := s.db.ExecContext(ctx, `UPDATE settings SET value = ? WHERE key = ?`, legacy, KeyLanguagesPolicy); err != nil {
		t.Fatalf("write legacy row: %v", err)
	}

	served, ok, err := s.Get(ctx, KeyLanguagesPolicy)
	if err != nil || !ok {
		t.Fatalf("Get = %v ok=%v", err, ok)
	}
	if bytes.Contains(served, []byte(retiredPolicyKeyCommentary)) {
		t.Errorf("served languages.policy still exposes the retired key: %s", served)
	}
	if got := decode[LanguagesPolicy](t, served); !got.PreferOriginalLanguage {
		t.Errorf("served languages.policy = %+v, want the stored policy", got)
	}

	// Reading never rewrites the row.
	var stored string
	if err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, KeyLanguagesPolicy).Scan(&stored); err != nil {
		t.Fatalf("read stored row: %v", err)
	}
	if stored != legacy {
		t.Errorf("stored row changed: %s", stored)
	}

	// The served section is still a valid body to save back.
	if err := s.Set(ctx, KeyLanguagesPolicy, served); err != nil {
		t.Errorf("served languages.policy no longer validates: %v", err)
	}

	all, err := s.All(ctx)
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	if bytes.Contains(all[KeyLanguagesPolicy], []byte(retiredPolicyKeyCommentary)) {
		t.Errorf("All still exposes the retired key: %s", all[KeyLanguagesPolicy])
	}
	exp, err := s.Export(ctx)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if bytes.Contains(exp.Settings[KeyLanguagesPolicy], []byte(retiredPolicyKeyCommentary)) {
		t.Errorf("Export still exposes the retired key: %s", exp.Settings[KeyLanguagesPolicy])
	}

	if err := s.Set(ctx, KeyLanguagesPolicy, json.RawMessage(legacy)); err == nil {
		t.Fatal("Set accepted the retired exclude_commentary field")
	} else if !strings.Contains(err.Error(), retiredPolicyKeyCommentary) {
		t.Errorf("Set error %q should name %s", err, retiredPolicyKeyCommentary)
	}
}

// TestLanguagesPolicyRetiredExportMode pins the retired export mode: donor
// selection is rule-based and no consumer ever read "all", so the key left the
// payload (ADR-0005). A row stored before it was deleted still loads, the key is
// dropped before the API serves or exports it, the stored bytes stay untouched,
// the served section saves, and a write that still sends it is refused naming
// the field (#502).
func TestLanguagesPolicyRetiredExportMode(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	legacy := `{"donor_languages":["pl","en","org"],"target_languages":["pl","org"],"reference_languages":["en","org"],"original_language_from_arr":true,"prefer_original_language":true,"export_mode":"all"}`
	if _, err := s.db.ExecContext(ctx, `UPDATE settings SET value = ? WHERE key = ?`, legacy, KeyLanguagesPolicy); err != nil {
		t.Fatalf("write legacy row: %v", err)
	}

	served, ok, err := s.Get(ctx, KeyLanguagesPolicy)
	if err != nil || !ok {
		t.Fatalf("Get = %v ok=%v", err, ok)
	}
	if bytes.Contains(served, []byte(retiredPolicyKeyExportMode)) {
		t.Errorf("served languages.policy still exposes the retired key: %s", served)
	}
	// The rest of the stored policy is served unchanged: retirement removes the
	// knob, not the language groups donor selection reads.
	got := decode[LanguagesPolicy](t, served)
	if !reflect.DeepEqual(got.DonorLanguages, []string{"pl", "en", "org"}) ||
		!reflect.DeepEqual(got.TargetLanguages, []string{"pl", "org"}) ||
		!reflect.DeepEqual(got.ReferenceLanguages, []string{"en", "org"}) {
		t.Errorf("served languages.policy = %+v, want the stored groups", got)
	}

	all, err := s.All(ctx)
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	if bytes.Contains(all[KeyLanguagesPolicy], []byte(retiredPolicyKeyExportMode)) {
		t.Errorf("All still exposes the retired key: %s", all[KeyLanguagesPolicy])
	}
	exp, err := s.Export(ctx)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if bytes.Contains(exp.Settings[KeyLanguagesPolicy], []byte(retiredPolicyKeyExportMode)) {
		t.Errorf("Export still exposes the retired key: %s", exp.Settings[KeyLanguagesPolicy])
	}

	// Reading never rewrites the row.
	var stored string
	if err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, KeyLanguagesPolicy).Scan(&stored); err != nil {
		t.Fatalf("read stored row: %v", err)
	}
	if stored != legacy {
		t.Errorf("stored row changed: %s", stored)
	}

	// The served section is still a valid body to save back.
	if err := s.Set(ctx, KeyLanguagesPolicy, served); err != nil {
		t.Errorf("served languages.policy no longer validates: %v", err)
	}

	// Every spelling of the retired key is refused, and the message names it.
	for _, spelling := range []string{"export_mode", "Export_Mode"} {
		body := fmt.Sprintf(`{"donor_languages":["pl","en","org"],"target_languages":["pl","org"],"reference_languages":["en","org"],%q:"all"}`, spelling)
		if err := s.Set(ctx, KeyLanguagesPolicy, json.RawMessage(body)); err == nil {
			t.Fatalf("Set accepted the retired %s field", spelling)
		} else if !strings.Contains(err.Error(), "export_mode") {
			t.Errorf("Set error %q should name export_mode (spelling %s)", err, spelling)
		}
	}
}

// TestSyncDefaultsRetiredPreviewWindow pins the retired preview window: ADR-0030
// fixes the Preview Sample at six minutes, so the key left the payload. A row
// stored before it was deleted still loads, the key is dropped before the API
// serves it, the stored bytes stay untouched, the served section saves, and a
// write that still sends it is refused naming the field (#505).
func TestSyncDefaultsRetiredPreviewWindow(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	legacy := `{"max_offset_sec":180,"checkpoint_positions_pct":[10,25,40,55,70,85],"checkpoint_window_sec":150,"preview_positions_pct":[10,25,50,75,90],"preview_window_sec":60,"parallel_checkpoints":1,"analysis_source":"windows","lowpass_filter":"current"}`
	if _, err := s.db.ExecContext(ctx, `UPDATE settings SET value = ? WHERE key = ?`, legacy, KeySyncDefaults); err != nil {
		t.Fatalf("write legacy row: %v", err)
	}

	served, ok, err := s.Get(ctx, KeySyncDefaults)
	if err != nil || !ok {
		t.Fatalf("Get = %v ok=%v", err, ok)
	}
	if bytes.Contains(served, []byte("preview_window_sec")) {
		t.Errorf("served sync.defaults still exposes the retired key: %s", served)
	}
	if got := decode[SyncDefaults](t, served); got.CheckpointWindowSec != 150 {
		t.Errorf("served sync.defaults = %+v, want the stored section", got)
	}

	all, err := s.All(ctx)
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	if bytes.Contains(all[KeySyncDefaults], []byte("preview_window_sec")) {
		t.Errorf("All still exposes the retired key: %s", all[KeySyncDefaults])
	}
	exp, err := s.Export(ctx)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if bytes.Contains(exp.Settings[KeySyncDefaults], []byte("preview_window_sec")) {
		t.Errorf("Export still exposes the retired key: %s", exp.Settings[KeySyncDefaults])
	}

	// Reading never rewrites the row.
	var stored string
	if err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, KeySyncDefaults).Scan(&stored); err != nil {
		t.Fatalf("read stored row: %v", err)
	}
	if stored != legacy {
		t.Errorf("stored row changed: %s", stored)
	}

	// The served section is still a valid body to save back.
	if err := s.Set(ctx, KeySyncDefaults, served); err != nil {
		t.Errorf("served sync.defaults no longer validates: %v", err)
	}

	if err := s.Set(ctx, KeySyncDefaults, json.RawMessage(legacy)); err == nil {
		t.Fatal("Set accepted the retired preview_window_sec field")
	} else if !strings.Contains(err.Error(), "preview_window_sec") {
		t.Errorf("Set error %q should name preview_window_sec", err)
	}
}

func TestSetRejectsUnknownAndProtectedKeys(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	for _, key := range []string{
		"nope.unknown",
		"auth.session_key",
		"secrets.master_key",
		"arr.api_key",
		"user.password_hash",
	} {
		if err := s.Set(ctx, key, json.RawMessage(`{}`)); err == nil {
			t.Errorf("Set(%q) accepted a disallowed key", key)
		}
	}
}

func TestSetRejectsInvalidValues(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	cases := map[string]string{
		KeyTargetTagFilter: `{"tag_match_mode":"SOMETIMES"}`,
		KeyLanguagesPolicy: `{"target_languages":["de"]}`,
		KeySyncDefaults:    `{"max_offset_sec":-5}`,
		KeyWatchOptions:    `{"scan_interval_sec":0}`,
		KeySecurityOptions: `{"allow_force_tag_override":"yes"}`,
		KeyStoragePaths:    `{"watch_dir":"relative/watch"}`,
		KeyMuxOptions:      `{"output_mode":"elsewhere"}`,
	}
	for key, body := range cases {
		if err := s.Set(ctx, key, json.RawMessage(body)); err == nil {
			t.Errorf("Set(%q, %s) accepted invalid value", key, body)
		}
	}
	if err := s.Set(ctx, KeyTargetTagFilter,
		json.RawMessage(`{"required_filename_tags":["x"],"bogus":1}`)); err == nil {
		t.Error("Set accepted an unknown field inside target.tag_filter")
	}
}

func TestExportExcludesSecrets(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	for key, val := range map[string]string{
		"auth.session_key":  `"c2VjcmV0LXNlc3Npb24ta2V5"`,
		"secrets.masterkey": `"bWFzdGVyLWtleQ=="`,
		"arr.api_key":       `"abcdef1234567890"`,
		"user.password":     `"hunter2hunter2"`,
	} {
		if _, err := s.db.ExecContext(ctx,
			`INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`, key, val); err != nil {
			t.Fatalf("insert %s: %v", key, err)
		}
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT OR REPLACE INTO settings (key, value) VALUES ('plugin.config', '{"name":"x","password":"hunter2"}')`); err != nil {
		t.Fatalf("insert nested secret: %v", err)
	}

	exp, err := s.Export(ctx)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	blob, err := json.Marshal(exp)
	if err != nil {
		t.Fatalf("marshal export: %v", err)
	}
	text := string(blob)
	for _, banned := range []string{"auth.session_key", "secrets.masterkey", "arr.api_key", "user.password",
		"c2VjcmV0LXNlc3Npb24ta2V5", "bWFzdGVyLWtleQ==", "hunter2"} {
		if strings.Contains(text, banned) {
			t.Errorf("export leaked %q: %s", banned, text)
		}
	}
	if _, ok := exp.Settings[KeyTargetTagFilter]; !ok {
		t.Errorf("export dropped a normal setting")
	}
}

func mustGet(t *testing.T, s *Store, ctx context.Context, key string) json.RawMessage {
	t.Helper()
	raw, ok, err := s.Get(ctx, key)
	if err != nil || !ok {
		t.Fatalf("Get(%s): %v ok=%v", key, err, ok)
	}
	return raw
}

// A null JSON token decodes into a struct as a no-op, so without an explicit
// object check it would persist an all-zero section: mux.options would lose its
// output mode and storage.paths would lose its paths.
func TestSetRejectsNullAndNonObjectSections(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	dir := t.TempDir()
	if err := s.Seed(ctx, dir); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	for _, key := range KnownKeys() {
		for _, body := range []string{"null", " []", `"text"`, "true", "42", "null "} {
			if err := s.Set(ctx, key, json.RawMessage(body)); err == nil {
				t.Errorf("Set(%q, %s) accepted a non-object section payload", key, body)
			}
		}
	}

	sec := decode[SecurityOptions](t, mustGet(t, s, ctx, KeySecurityOptions))
	if sec.AllowForceTagOverride {
		t.Errorf("security.options changed by a rejected write: %+v", sec)
	}
	sp := decode[StoragePaths](t, mustGet(t, s, ctx, KeyStoragePaths))
	if sp.WorkDir != filepath.Join(dir, "temp") {
		t.Errorf("storage.paths changed by a rejected write: %+v", sp)
	}
}

// Keys are validated after trimming, but must be persisted exactly as the
// caller supplied them; a padded key would create an orphan row All() never
// returns.
func TestSetRejectsWhitespaceKeys(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	payload := json.RawMessage(`{"max_offset_sec":240,"checkpoint_positions_pct":[10,25],"checkpoint_window_sec":150,"preview_positions_pct":[10]}`)
	for _, key := range []string{" " + KeySyncDefaults, KeySyncDefaults + " ", "	" + KeySyncDefaults + "\n", ""} {
		if err := s.Set(ctx, key, payload); err == nil {
			t.Errorf("Set(%q) accepted a key with surrounding whitespace", key)
		}
	}
	if err := s.Apply(ctx, map[string]json.RawMessage{" " + KeySyncDefaults + " ": payload}); err == nil {
		t.Error("Apply accepted a key with surrounding whitespace")
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM settings WHERE key LIKE '%sync.defaults%'`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 1 {
		t.Fatalf("rows matching sync.defaults = %d, want only the seeded row", n)
	}
}

// Export is the last line of defence: only whitelisted section keys may leave
// the appliance, so an unknown future row cannot leak even if its name does not
// look like a credential.
func TestExportWhitelistsKnownKeys(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	for key, val := range map[string]string{
		"plugin.config":  `{"name":"x","endpoint":"http://example.invalid"}`,
		"future.setting": `{"label":"plain"}`,
	} {
		if _, err := s.db.ExecContext(ctx,
			`INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`, key, val); err != nil {
			t.Fatalf("insert %s: %v", key, err)
		}
	}
	exp, err := s.Export(ctx)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	for _, key := range []string{"plugin.config", "future.setting"} {
		if _, ok := exp.Settings[key]; ok {
			t.Errorf("export included non-section key %q", key)
		}
	}
	for _, key := range []string{KeyMuxOptions, KeyVaultOptions} {
		if _, ok := exp.Settings[key]; !ok {
			t.Errorf("export dropped whitelisted section %q", key)
		}
	}
}

// legacyLanguagesPolicyJSON is a row written before prefer_original_language
// existed. Absence must mean the agreed upgrade default (true), not Go's zero
// value: Seed uses INSERT OR IGNORE and never backfills the row.
const legacyLanguagesPolicyJSON = `{"target_import_languages":["pl"],"extra_reference_languages":["en","all"],"original_language_from_arr":true}`

func insertLegacyLanguagesPolicy(t *testing.T, s *Store) {
	t.Helper()
	ctx := context.Background()
	if _, err := s.db.ExecContext(ctx,
		`INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`,
		KeyLanguagesPolicy, legacyLanguagesPolicyJSON); err != nil {
		t.Fatalf("insert legacy languages.policy: %v", err)
	}
}

func TestLegacyLanguagesPolicyDefaultsPreferOriginalLanguage(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	insertLegacyLanguagesPolicy(t, s)
	// Seed is a no-op for an existing row; it must not be the thing that fixes
	// the value.
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}

	if got := decode[LanguagesPolicy](t, mustGet(t, s, ctx, KeyLanguagesPolicy)); !got.PreferOriginalLanguage {
		t.Error("Get: PreferOriginalLanguage = false for a legacy row, want true")
	}
	all, err := s.All(ctx)
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	if got := decode[LanguagesPolicy](t, all[KeyLanguagesPolicy]); !got.PreferOriginalLanguage {
		t.Error("All (API payload): PreferOriginalLanguage = false for a legacy row, want true")
	}
	exp, err := s.Export(ctx)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if got := decode[LanguagesPolicy](t, exp.Settings[KeyLanguagesPolicy]); !got.PreferOriginalLanguage {
		t.Error("Export: PreferOriginalLanguage = false for a legacy row, want true")
	}

	// Apply with a current-shape payload that omits the key: absence still
	// means true, and the retired names are not part of the write contract.
	current := `{"donor_languages":["pl","en","org"],"target_languages":["pl","org"],"reference_languages":["en","org"],"original_language_from_arr":true}`
	if err := s.Apply(ctx, map[string]json.RawMessage{KeyLanguagesPolicy: json.RawMessage(current)}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if got := decode[LanguagesPolicy](t, mustGet(t, s, ctx, KeyLanguagesPolicy)); !got.PreferOriginalLanguage {
		t.Error("Apply/Get: PreferOriginalLanguage = false after a keyless write, want true")
	}
}

// The retained field exists so old clients keep working: the response payload
// must carry the key even though behaviour now ignores it. Decoding into
// LanguagesPolicy cannot prove this (the struct field always round-trips), so
// assert on the raw JSON of every read path.
func TestLanguagesPolicyRetainsOriginalLanguageFromArrInResponses(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	// A row written before the three-group policy: the read path translates it,
	// and the retained compatibility key must survive that. Writes are
	// current-shape only, so the row is seeded rather than saved through Set.
	legacy := `{"target_import_languages":["pl"],"extra_reference_languages":["org"],"original_language_from_arr":false,"prefer_original_language":true}`
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO settings (key, value) VALUES (?, ?)`, KeyLanguagesPolicy, legacy); err != nil {
		t.Fatalf("insert legacy languages.policy: %v", err)
	}

	assertKey := func(label string, raw json.RawMessage) {
		t.Helper()
		var payload map[string]json.RawMessage
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("%s: decode languages payload: %v", label, err)
		}
		if _, ok := payload["original_language_from_arr"]; !ok {
			t.Errorf("%s: languages payload dropped original_language_from_arr", label)
		}
	}

	assertKey("Get", mustGet(t, s, ctx, KeyLanguagesPolicy))
	all, err := s.All(ctx)
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	assertKey("All", all[KeyLanguagesPolicy])
	exp, err := s.Export(ctx)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	assertKey("Export", exp.Settings[KeyLanguagesPolicy])
}

func TestLanguagesPolicyExplicitFalseSurvivesRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	in := `{"donor_languages":["pl","en","org"],"target_languages":["pl"],"reference_languages":["en"],"original_language_from_arr":true,"prefer_original_language":false}`
	if err := s.Set(ctx, KeyLanguagesPolicy, json.RawMessage(in)); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if got := decode[LanguagesPolicy](t, mustGet(t, s, ctx, KeyLanguagesPolicy)); got.PreferOriginalLanguage {
		t.Error("explicit prefer_original_language=false read back as true")
	}
}

// The legacy write path is gone: Set and Apply both refuse the retired
// target_import_languages / extra_reference_languages names, while a row
// already stored with them is still translated on read by serveable.
func TestLanguagesPolicyLegacyNamesRefusedOnWriteAndServedOnRead(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	legacy := json.RawMessage(`{"target_import_languages":["pl","cs"],"extra_reference_languages":["en","all"],"original_language_from_arr":true}`)

	// Set refuses the retired names, and the strict decoder names the field.
	err := s.Set(ctx, KeyLanguagesPolicy, legacy)
	if err == nil {
		t.Fatal("Set accepted the retired target_import_languages name")
	}
	if !errors.Is(err, ErrInvalidValue) {
		t.Errorf("Set error %v is not ErrInvalidValue", err)
	}
	if !strings.Contains(err.Error(), "unknown field") || !strings.Contains(err.Error(), legacyPolicyKeyTarget) {
		t.Errorf("Set error %q does not name the unknown field %s", err, legacyPolicyKeyTarget)
	}

	// The HTTP write path (Apply) holds the same contract.
	if err := s.Apply(ctx, map[string]json.RawMessage{KeyLanguagesPolicy: legacy}); err == nil {
		t.Fatal("Apply accepted the retired target_import_languages name")
	} else if !strings.Contains(err.Error(), legacyPolicyKeyTarget) {
		t.Errorf("Apply error %q does not name %s", err, legacyPolicyKeyTarget)
	}

	// Neither refusal may have written a row.
	if _, ok, err := s.Get(ctx, KeyLanguagesPolicy); err != nil || ok {
		t.Fatalf("a refused write left a languages.policy row: ok=%v err=%v", ok, err)
	}

	// A row written before the three-group policy still reads as the new shape.
	insertLegacyLanguagesPolicy(t, s)
	served := mustGet(t, s, ctx, KeyLanguagesPolicy)
	if bytes.Contains(served, []byte(legacyPolicyKeyTarget)) || bytes.Contains(served, []byte(legacyPolicyKeyReference)) {
		t.Fatalf("served payload still names the retired keys: %s", served)
	}
	got := decode[LanguagesPolicy](t, served)
	if !reflect.DeepEqual(got.TargetLanguages, []string{"pl"}) {
		t.Errorf("target languages = %v, want [pl]", got.TargetLanguages)
	}
	if !reflect.DeepEqual(got.ReferenceLanguages, []string{"en", "all"}) {
		t.Errorf("reference languages = %v, want [en all]", got.ReferenceLanguages)
	}
	if !reflect.DeepEqual(got.DonorLanguages, []string{"pl", "en", "org"}) {
		t.Errorf("donor languages = %v, want the materialised group", got.DonorLanguages)
	}
}

// TestStorageOutputDirValidation pins the settings-API side of the
// storage.paths.output_dir guard (ADR-0011): absolute only, never the vault or a
// directory inside it (ADR-0002), and never the watch tree it is scanned from
// (#513). The mux worker repeats both checks on the EvalSymlinks-resolved paths.
func TestStorageOutputDirValidation(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	cases := []struct {
		name     string
		dir      string
		wantErr  bool
		mentions []string
	}{
		{name: "sibling root", dir: "/outputs"},
		{name: "sibling of watch", dir: "/watch-output"},
		{name: "empty", dir: ""},
		{name: "relative", dir: "outputs", wantErr: true},
		{name: "vault itself", dir: "/vault", wantErr: true},
		{name: "inside vault", dir: "/vault/mux", wantErr: true},
		{name: "output_dir is the vault with a trailing slash", dir: "/vault/", wantErr: true},
		{
			name: "watch itself", dir: "/watch", wantErr: true,
			mentions: []string{"storage.paths.output_dir", "storage.paths.watch_dir"},
		},
		{
			name: "inside watch", dir: "/watch/deliver", wantErr: true,
			mentions: []string{"storage.paths.output_dir", "storage.paths.watch_dir"},
		},
		{
			name: "output_dir is the watch tree with a trailing slash", dir: "/watch/", wantErr: true,
			mentions: []string{"storage.paths.output_dir", "storage.paths.watch_dir"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(StoragePaths{
				WatchDir: "/watch", VaultDir: "/vault", WorkDir: "/work",
				OutputDir: tc.dir,
			})
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			err = s.Set(ctx, KeyStoragePaths, raw)
			if tc.wantErr && err == nil {
				t.Fatalf("Set accepted output_dir %q", tc.dir)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("Set(%q): %v", tc.dir, err)
			}
			for _, want := range tc.mentions {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not name %s", err, want)
				}
			}
		})
	}
}

// TestStorageWorkDirValidation is the sibling table for #513: the temp folder
// is refused inside the watch tree for the same reason the output folder is —
// staged copies and muxed files would be scanned back in as new sources.
func TestStorageWorkDirValidation(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	cases := []struct {
		name     string
		dir      string
		wantErr  bool
		mentions []string
	}{
		{name: "sibling root", dir: "/work"},
		{name: "sibling of watch", dir: "/watch-work"},
		{name: "empty", dir: ""},
		{name: "relative", dir: "work", wantErr: true},
		{name: "vault itself", dir: "/vault", wantErr: true},
		{
			name: "watch itself", dir: "/watch", wantErr: true,
			mentions: []string{"storage.paths.work_dir", "storage.paths.watch_dir"},
		},
		{
			name: "inside watch", dir: "/watch/tmp", wantErr: true,
			mentions: []string{"storage.paths.work_dir", "storage.paths.watch_dir"},
		},
		{
			name: "work_dir is the watch tree with a trailing slash", dir: "/watch/", wantErr: true,
			mentions: []string{"storage.paths.work_dir", "storage.paths.watch_dir"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(StoragePaths{
				WatchDir: "/watch", VaultDir: "/vault", WorkDir: tc.dir,
				OutputDir: "/outputs",
			})
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			err = s.Set(ctx, KeyStoragePaths, raw)
			if tc.wantErr && err == nil {
				t.Fatalf("Set accepted work_dir %q", tc.dir)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("Set(%q): %v", tc.dir, err)
			}
			for _, want := range tc.mentions {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not name %s", err, want)
				}
			}
		})
	}
}

// TestStoragePathsRetiredMediaRoots pins the ADR-0025 retirement of
// storage.paths.media_roots: a row stored before it was retired still loads and
// is served without the key (Get, All and Export agree), the stored row is left
// untouched, the served section still saves, and a payload that sends the
// retired key is refused rather than silently ignored.
func TestStoragePathsRetiredMediaRoots(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	legacy := `{"watch_dir":"/watch","vault_dir":"/vault","work_dir":"/work","output_dir":"/out","media_roots":["/media/movies"]}`
	if _, err := s.db.ExecContext(ctx,
		`INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`, KeyStoragePaths, legacy); err != nil {
		t.Fatalf("write legacy row: %v", err)
	}

	served := mustGet(t, s, ctx, KeyStoragePaths)
	if strings.Contains(string(served), "media_roots") {
		t.Errorf("served storage.paths still exposes media_roots: %s", served)
	}
	if got := decode[StoragePaths](t, served); got.WatchDir != "/watch" || got.OutputDir != "/out" {
		t.Errorf("served storage.paths lost a live field: %+v", got)
	}
	all, err := s.All(ctx)
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	if strings.Contains(string(all[KeyStoragePaths]), "media_roots") {
		t.Errorf("All still exposes media_roots: %s", all[KeyStoragePaths])
	}
	exp, err := s.Export(ctx)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if strings.Contains(string(exp.Settings[KeyStoragePaths]), "media_roots") {
		t.Errorf("Export still exposes media_roots: %s", exp.Settings[KeyStoragePaths])
	}

	var stored string
	if err := s.db.QueryRowContext(ctx,
		`SELECT value FROM settings WHERE key = ?`, KeyStoragePaths).Scan(&stored); err != nil {
		t.Fatalf("read stored row: %v", err)
	}
	if stored != legacy {
		t.Errorf("stored row = %s, want it untouched at %s", stored, legacy)
	}

	// Serving is not rewriting, but the served section is what the SPA sends
	// back: saving it must work and must drop the retired key.
	if err := s.Set(ctx, KeyStoragePaths, served); err != nil {
		t.Fatalf("Set(served storage.paths): %v", err)
	}
	if err := s.db.QueryRowContext(ctx,
		`SELECT value FROM settings WHERE key = ?`, KeyStoragePaths).Scan(&stored); err != nil {
		t.Fatalf("read saved row: %v", err)
	}
	if strings.Contains(stored, "media_roots") {
		t.Errorf("saved row kept media_roots: %s", stored)
	}

	if err := s.Set(ctx, KeyStoragePaths, json.RawMessage(legacy)); err == nil {
		t.Fatal("Set accepted the retired media_roots field")
	} else if !strings.Contains(err.Error(), "media_roots") {
		t.Errorf("Set error %q should name media_roots", err)
	}
}

// TestDefaultWorkDirIsTemp pins the documented temp-folder default: it is
// <DATA_DIR>/temp, so a fresh install stages under a folder the operator can
// see in Settings → Storage instead of an unset field that falls back at job
// time, and it never shares the data volume's top level with the database.
func TestDefaultWorkDirIsTemp(t *testing.T) {
	cases := []struct{ dataDir, want string }{
		{dataDir: "/config", want: "/config/temp"},
		{dataDir: "/srv/dubarr", want: "/srv/dubarr/temp"},
		{dataDir: "/srv/dubarr/", want: "/srv/dubarr/temp"},
	}
	for _, tc := range cases {
		paths, ok := Defaults(tc.dataDir)[KeyStoragePaths].(StoragePaths)
		if !ok {
			t.Fatalf("Defaults(%q) has no storage.paths section", tc.dataDir)
		}
		if paths.WorkDir != tc.want {
			t.Errorf("Defaults(%q).WorkDir = %q, want %q", tc.dataDir, paths.WorkDir, tc.want)
		}
	}
	if paths := Defaults("")[KeyStoragePaths].(StoragePaths); paths.WorkDir != "" {
		t.Errorf("Defaults(\"\").WorkDir = %q, want empty: no data dir to derive from", paths.WorkDir)
	}
}

// TestStorageWorkDirVaultContainment pins that a temp folder inside the Audio
// Vault is refused with ErrWorkDirInVault instead of being stored: the next
// vault pass reorganises anything it finds there, so a staged copy would be
// moved out from under a running job.
func TestStorageWorkDirVaultContainment(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	cases := []struct {
		name    string
		workDir string
		refused bool
	}{
		{name: "sibling of the vault", workDir: "/temp"},
		{name: "unset", workDir: ""},
		{name: "vault itself", workDir: "/vault", refused: true},
		{name: "inside the vault", workDir: "/vault/temp", refused: true},
		{name: "vault with trailing slash", workDir: "/vault/", refused: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(StoragePaths{VaultDir: "/vault", WorkDir: tc.workDir})
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			err = s.Set(ctx, KeyStoragePaths, raw)
			if !tc.refused {
				if err != nil {
					t.Fatalf("Set(work_dir=%q): %v", tc.workDir, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("Set accepted work_dir %q inside the vault", tc.workDir)
			}
			if !strings.Contains(err.Error(), "work_dir must not be") {
				t.Fatalf("Set(work_dir=%q) = %v, want the work_dir containment message", tc.workDir, err)
			}
			// The rule itself carries a sentinel, so boot can recognise it.
			if err := CheckWorkDirOutsideVault(tc.workDir, "/vault"); !errors.Is(err, ErrWorkDirInVault) {
				t.Fatalf("CheckWorkDirOutsideVault(%q) = %v, want ErrWorkDirInVault", tc.workDir, err)
			}
		})
	}
}

// TestMuxOutputMode covers the mode default and validation: legacy rows are
// served as "replace", both real modes round-trip and anything else is a 400.
func TestMuxOutputMode(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	if got := decode[MuxOptions](t, mustGet(t, s, ctx, KeyMuxOptions)); got.OutputMode != MuxOutputReplace {
		t.Fatalf("seeded output_mode = %q, want %q", got.OutputMode, MuxOutputReplace)
	}

	for _, mode := range []string{MuxOutputReplace, MuxOutputSeparate} {
		raw := json.RawMessage(`{"output_mode":"` + mode + `"}`)
		if err := s.Set(ctx, KeyMuxOptions, raw); err != nil {
			t.Fatalf("Set(%s): %v", mode, err)
		}
		if got := decode[MuxOptions](t, mustGet(t, s, ctx, KeyMuxOptions)); got.OutputMode != mode {
			t.Errorf("stored output_mode = %q, want %q", got.OutputMode, mode)
		}
	}

	bad := json.RawMessage(`{"output_mode":"elsewhere"}`)
	if err := s.Set(ctx, KeyMuxOptions, bad); err == nil {
		t.Fatal("Set accepted an unknown output_mode")
	}

	// A row written before the field existed must read back as replace, both
	// from Get and from All (both pass through serveable).
	legacy := `{"keep_bak":true}`
	if _, err := s.db.ExecContext(ctx, `UPDATE settings SET value = ? WHERE key = ?`, legacy, KeyMuxOptions); err != nil {
		t.Fatalf("write legacy row: %v", err)
	}
	if got := decode[MuxOptions](t, mustGet(t, s, ctx, KeyMuxOptions)); got.OutputMode != MuxOutputReplace {
		t.Errorf("legacy output_mode = %q, want %q", got.OutputMode, MuxOutputReplace)
	}
	all, err := s.All(ctx)
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	if got := decode[MuxOptions](t, all[KeyMuxOptions]); got.OutputMode != MuxOutputReplace {
		t.Errorf("served legacy output_mode = %q, want %q", got.OutputMode, MuxOutputReplace)
	}
}

// TestMuxProcessModeDefaultsToManual is the upgrade contract: a row written
// before process_mode existed keeps replacing the Target and parks every
// analysed job for review, exactly as it did.
func TestMuxProcessModeDefaultsToManual(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	legacy := `{"output_mode":"replace"}`
	if _, err := s.db.ExecContext(ctx,
		`INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`, KeyMuxOptions, legacy); err != nil {
		t.Fatalf("write legacy row: %v", err)
	}

	got := decode[MuxOptions](t, mustGet(t, s, ctx, KeyMuxOptions))
	if got.ProcessMode != MuxProcessManual {
		t.Errorf("legacy process_mode = %q, want %q", got.ProcessMode, MuxProcessManual)
	}
	if got.OutputMode != MuxOutputReplace {
		t.Errorf("legacy output_mode = %q, want %q", got.OutputMode, MuxOutputReplace)
	}

	all, err := s.All(ctx)
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	if served := decode[MuxOptions](t, all[KeyMuxOptions]); served.ProcessMode != MuxProcessManual {
		t.Errorf("served legacy process_mode = %q, want %q", served.ProcessMode, MuxProcessManual)
	}

	// A read never rewrites the stored row.
	var raw string
	if err := s.db.QueryRowContext(ctx,
		`SELECT value FROM settings WHERE key = ?`, KeyMuxOptions).Scan(&raw); err != nil {
		t.Fatalf("read stored row: %v", err)
	}
	if raw != legacy {
		t.Errorf("stored row = %s, want it byte-unchanged (%s)", raw, legacy)
	}
}

// TestMuxProcessModeValidation pins the two-value vocabulary, the
// case/whitespace normalisation and the refusal of anything else.
func TestMuxProcessModeValidation(t *testing.T) {
	ctx := context.Background()

	body := func(mode string) json.RawMessage {
		if mode == "" {
			return json.RawMessage(`{"output_mode":"replace"}`)
		}
		return json.RawMessage(fmt.Sprintf(`{"output_mode":"replace","process_mode":%q}`, mode))
	}
	storedMode := func(t *testing.T, s *Store) string {
		t.Helper()
		var raw string
		if err := s.db.QueryRowContext(ctx,
			`SELECT value FROM settings WHERE key = ?`, KeyMuxOptions).Scan(&raw); err != nil {
			t.Fatalf("read stored row: %v", err)
		}
		return decode[MuxOptions](t, json.RawMessage(raw)).ProcessMode
	}

	for _, mode := range []string{MuxProcessManual, MuxProcessAutomatic} {
		s := openStore(t)
		if err := s.Set(ctx, KeyMuxOptions, body(mode)); err != nil {
			t.Errorf("Set(%q): %v", mode, err)
			continue
		}
		if got := storedMode(t, s); got != mode {
			t.Errorf("stored process_mode = %q after Set(%q)", got, mode)
		}
	}

	// The stored row is the canonical lower-case value, whatever the client
	// typed, and an omitted posture is materialised as Manual.
	for _, tc := range []struct{ in, want string }{
		{"  AUTOMATIC  ", MuxProcessAutomatic},
		{"Manual", MuxProcessManual},
		{"", MuxProcessManual},
	} {
		s := openStore(t)
		if err := s.Set(ctx, KeyMuxOptions, body(tc.in)); err != nil {
			t.Errorf("Set(%q): %v", tc.in, err)
			continue
		}
		if got := storedMode(t, s); got != tc.want {
			t.Errorf("Set(%q) stored %q, want %q", tc.in, got, tc.want)
		}
	}

	for _, bad := range []string{"auto", "on", "true", "ATOMATIC", "automatic-ish"} {
		err := openStore(t).Set(ctx, KeyMuxOptions, body(bad))
		if err == nil {
			t.Errorf("Set(%q) was accepted", bad)
			continue
		}
		want := `process_mode must be "manual" or "automatic"`
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Set(%q) error %q does not contain %q", bad, err, want)
		}
	}

	// The strict decoder still rejects a key the section does not know.
	if err := openStore(t).Set(ctx, KeyMuxOptions,
		json.RawMessage(`{"output_mode":"replace","process_mode":"manual","auto_mux":true}`)); err == nil {
		t.Error("Set accepted an unknown process_mode sibling key")
	}
}

// TestMuxProcessModeDefaultsAndRoundTrip covers the shipped default, the
// served value and a save round-trip, and proves the Watch Folder's own
// process_mode is a separate, untouched, still-inert preference.
func TestMuxProcessModeDefaultsAndRoundTrip(t *testing.T) {
	ctx := context.Background()

	mux, ok := Defaults("")[KeyMuxOptions].(MuxOptions)
	if !ok {
		t.Fatalf("Defaults()[%s] is not a MuxOptions", KeyMuxOptions)
	}
	if mux.ProcessMode != MuxProcessManual {
		t.Errorf("default mux process_mode = %q, want %q", mux.ProcessMode, MuxProcessManual)
	}

	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	if got := decode[MuxOptions](t, mustGet(t, s, ctx, KeyMuxOptions)); got.ProcessMode != MuxProcessManual {
		t.Fatalf("seeded process_mode = %q, want %q", got.ProcessMode, MuxProcessManual)
	}

	// A fresh seed ships watch Automatic; this test is about sibling isolation,
	// so it states a stored Manual watch posture explicitly.
	watchManual := json.RawMessage(`{"scan_interval_sec":60,"stability_check_interval_sec":4,"process_mode":"manual"}`)
	if err := s.Set(ctx, KeyWatchOptions, watchManual); err != nil {
		t.Fatalf("Set watch.options: %v", err)
	}

	in := json.RawMessage(`{"output_mode":"separate","process_mode":"automatic"}`)
	if err := s.Set(ctx, KeyMuxOptions, in); err != nil {
		t.Fatalf("Set: %v", err)
	}
	out := decode[MuxOptions](t, mustGet(t, s, ctx, KeyMuxOptions))
	if out.ProcessMode != MuxProcessAutomatic || out.OutputMode != MuxOutputSeparate {
		t.Errorf("round-trip = %+v, want automatic/separate", out)
	}

	// The sibling preference is its own section: touching mux.options must
	// not reach into watch.options, whose Automatic stays stored and inert.
	w := decode[WatchOptions](t, mustGet(t, s, ctx, KeyWatchOptions))
	if w.ProcessMode != WatchProcessManual {
		t.Errorf("watch process_mode = %q after a mux.options save, want %q", w.ProcessMode, WatchProcessManual)
	}
	if err := s.Set(ctx, KeyWatchOptions,
		json.RawMessage(`{"scan_interval_sec":60,"stability_check_interval_sec":4,"process_mode":"automatic"}`)); err != nil {
		t.Fatalf("Set watch.options: %v", err)
	}
	if got := decode[MuxOptions](t, mustGet(t, s, ctx, KeyMuxOptions)); got.ProcessMode != MuxProcessAutomatic {
		t.Errorf("mux process_mode = %q after a watch.options save, want automatic", got.ProcessMode)
	}
	if got := decode[WatchOptions](t, mustGet(t, s, ctx, KeyWatchOptions)); got.ProcessMode != WatchProcessAutomatic {
		t.Errorf("watch process_mode = %q, want automatic stored", got.ProcessMode)
	}
}

// TestMuxOptionsRetiredKeepBak covers the stored-row half of retiring the .bak
// option: a row written before keep_bak was deleted still loads, but the key is
// dropped before the API serves it and the stored bytes stay untouched. A PUT
// that still carries the retired key is rejected naming the field.
func TestMuxOptionsRetiredKeepBak(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	legacy := `{"keep_bak":true}`
	if _, err := s.db.ExecContext(ctx, `UPDATE settings SET value = ? WHERE key = ?`, legacy, KeyMuxOptions); err != nil {
		t.Fatalf("write legacy row: %v", err)
	}

	served, ok, err := s.Get(ctx, KeyMuxOptions)
	if err != nil || !ok {
		t.Fatalf("Get = %v ok=%v", err, ok)
	}
	if strings.Contains(string(served), "keep_bak") {
		t.Errorf("served mux.options still exposes keep_bak: %s", served)
	}
	if got := decode[MuxOptions](t, served); got.OutputMode != MuxOutputReplace {
		t.Errorf("served mux.options = %+v", got)
	}

	all, err := s.All(ctx)
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	if strings.Contains(string(all[KeyMuxOptions]), "keep_bak") {
		t.Errorf("All still exposes keep_bak: %s", all[KeyMuxOptions])
	}
	exp, err := s.Export(ctx)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if strings.Contains(string(exp.Settings[KeyMuxOptions]), "keep_bak") {
		t.Errorf("Export still exposes keep_bak: %s", exp.Settings[KeyMuxOptions])
	}

	var stored string
	if err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, KeyMuxOptions).Scan(&stored); err != nil {
		t.Fatalf("read stored row: %v", err)
	}
	if stored != legacy {
		t.Errorf("stored row = %s, want it untouched at %s", stored, legacy)
	}

	if err := s.Set(ctx, KeyMuxOptions, json.RawMessage(legacy)); err == nil {
		t.Fatal("Set accepted the retired keep_bak field")
	} else if !strings.Contains(err.Error(), "keep_bak") {
		t.Errorf("Set error %q should name keep_bak", err)
	}
}

// TestMuxOptionsRetiredKeepBakCaseInsensitive pins the encoding/json trap
// behind the strip: object keys match struct fields case-insensitively, so a
// row spelling the retired key as Keep_Bak would slip past an exact lookup,
// fail the strict decode and be served raw. No letter case may survive.
func TestMuxOptionsRetiredKeepBakCaseInsensitive(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	for _, variant := range []string{"Keep_Bak", "KEEP_BAK", "keep_Bak"} {
		legacy := `{"` + variant + `":true}`
		if _, err := s.db.ExecContext(ctx, `UPDATE settings SET value = ? WHERE key = ?`, legacy, KeyMuxOptions); err != nil {
			t.Fatalf("write legacy row: %v", err)
		}

		served, ok, err := s.Get(ctx, KeyMuxOptions)
		if err != nil || !ok {
			t.Fatalf("Get = %v ok=%v", err, ok)
		}
		if strings.Contains(strings.ToLower(string(served)), "keep_bak") {
			t.Errorf("%s: served mux.options still exposes the retired key: %s", variant, served)
		}
		if got := decode[MuxOptions](t, served); got.OutputMode != MuxOutputReplace {
			t.Errorf("%s: served mux.options = %+v", variant, got)
		}

		all, err := s.All(ctx)
		if err != nil {
			t.Fatalf("All: %v", err)
		}
		if strings.Contains(strings.ToLower(string(all[KeyMuxOptions])), "keep_bak") {
			t.Errorf("%s: All still exposes the retired key: %s", variant, all[KeyMuxOptions])
		}

		exp, err := s.Export(ctx)
		if err != nil {
			t.Fatalf("Export: %v", err)
		}
		if strings.Contains(strings.ToLower(string(exp.Settings[KeyMuxOptions])), "keep_bak") {
			t.Errorf("%s: Export still exposes the retired key: %s", variant, exp.Settings[KeyMuxOptions])
		}
	}
}

// TestStoredTrackTitleIsRetired is U10: the operator's free-text Matroska track
// title is gone, so a row stored before 0.6.0 still loads and serves, but the
// retired key is dropped before the API hands it out and the stored bytes stay
// untouched. A PUT that still carries it is rejected naming the field.
func TestStoredTrackTitleIsRetired(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	legacy := `{"track_title_in_mkv":"Polski Dubbing","output_mode":"replace"}`
	if _, err := s.db.ExecContext(ctx, `UPDATE settings SET value = ? WHERE key = ?`, legacy, KeyMuxOptions); err != nil {
		t.Fatalf("write legacy row: %v", err)
	}

	served, ok, err := s.Get(ctx, KeyMuxOptions)
	if err != nil || !ok {
		t.Fatalf("Get = %v ok=%v", err, ok)
	}
	if strings.Contains(string(served), "track_title_in_mkv") {
		t.Errorf("served mux.options still exposes the retired key: %s", served)
	}
	if got := decode[MuxOptions](t, served); got.OutputMode != MuxOutputReplace {
		t.Errorf("served mux.options = %+v", got)
	}

	// The stored bytes are left alone; only what the API serves is cleaned.
	var stored string
	if err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, KeyMuxOptions).Scan(&stored); err != nil {
		t.Fatalf("read stored row: %v", err)
	}
	if stored != legacy {
		t.Errorf("stored row changed: %s", stored)
	}
	// The served section is still a valid body to save back.
	if err := s.Set(ctx, KeyMuxOptions, served); err != nil {
		t.Errorf("served mux.options no longer validates: %v", err)
	}

	all, err := s.All(ctx)
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	if strings.Contains(string(all[KeyMuxOptions]), "track_title_in_mkv") {
		t.Errorf("All still exposes the retired key: %s", all[KeyMuxOptions])
	}
	exp, err := s.Export(ctx)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if strings.Contains(string(exp.Settings[KeyMuxOptions]), "track_title_in_mkv") {
		t.Errorf("Export still exposes the retired key: %s", exp.Settings[KeyMuxOptions])
	}

	if err := s.Set(ctx, KeyMuxOptions, json.RawMessage(legacy)); err == nil {
		t.Fatal("Set accepted the retired track_title_in_mkv field")
	} else if !strings.Contains(err.Error(), "track_title_in_mkv") {
		t.Errorf("Set error %q should name track_title_in_mkv", err)
	}
}

// TestImportsOptionsIsNotAKnownKey is U11: the donor markers are a fixed part of
// how the queue pairs siblings, so `imports.options` is no longer a settings
// section at all. A row written before 0.6.0 must not break a settings read: All
// skips unknown keys, so the row becomes invisible without deleting it.
func TestImportsOptionsIsNotAKnownKey(t *testing.T) {
	ctx := context.Background()

	if isKnownKey(KeyImportsOptions) {
		t.Errorf("IsKnownKey(%q) = true, want false: the section is retired", KeyImportsOptions)
	}
	for _, key := range KnownKeys() {
		if key == KeyImportsOptions {
			t.Errorf("KnownKeys still lists %q", KeyImportsOptions)
		}
	}
	if _, ok := Defaults("")[KeyImportsOptions]; ok {
		t.Errorf("Defaults still carries %q", KeyImportsOptions)
	}

	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	legacy := `{"donor_patterns":["CUSTOM"]}`
	if _, err := s.db.ExecContext(ctx,
		`INSERT OR REPLACE INTO settings (key, value, updated_at) VALUES (?, ?, '2026-01-01 00:00:00')`,
		KeyImportsOptions, legacy); err != nil {
		t.Fatalf("write legacy row: %v", err)
	}

	// A legacy row must not make the settings read fail or leak into the
	// envelope the SPA renders.
	all, err := s.All(ctx)
	if err != nil {
		t.Fatalf("All with a retired row: %v", err)
	}
	if _, ok := all[KeyImportsOptions]; ok {
		t.Errorf("All served the retired %q section: %s", KeyImportsOptions, all[KeyImportsOptions])
	}
	if _, ok, err := s.Get(ctx, KeyImportsOptions); !errors.Is(err, ErrUnknownKey) || ok {
		t.Errorf("Get(%q) = ok=%v err=%v, want ErrUnknownKey", KeyImportsOptions, ok, err)
	}
	exp, err := s.Export(ctx)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if _, ok := exp.Settings[KeyImportsOptions]; ok {
		t.Errorf("Export served the retired %q section", KeyImportsOptions)
	}
	if err := s.Set(ctx, KeyImportsOptions, json.RawMessage(legacy)); !errors.Is(err, ErrUnknownKey) {
		t.Errorf("Set(%q) = %v, want ErrUnknownKey", KeyImportsOptions, err)
	} else if !strings.Contains(err.Error(), KeyImportsOptions) {
		t.Errorf("Set error %q should name %s", err, KeyImportsOptions)
	}

	// The stored bytes are left alone: no migration, no rewrite.
	var stored string
	if err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, KeyImportsOptions).Scan(&stored); err != nil {
		t.Fatalf("read stored row: %v", err)
	}
	if stored != legacy {
		t.Errorf("stored row changed: %s", stored)
	}
}

// TestDefaultsHaveNoTrackTitle: a fresh install ships no track title at all —
// the muxer names the track after its language.
func TestDefaultsHaveNoTrackTitle(t *testing.T) {
	mux, ok := Defaults("")[KeyMuxOptions].(MuxOptions)
	if !ok {
		t.Fatalf("Defaults()[%s] is not a MuxOptions", KeyMuxOptions)
	}
	raw, err := json.Marshal(mux)
	if err != nil {
		t.Fatalf("marshal defaults: %v", err)
	}
	if strings.Contains(string(raw), "track_title_in_mkv") {
		t.Errorf("mux.options defaults still carry a track title: %s", raw)
	}
	if mux.OutputMode != MuxOutputReplace {
		t.Errorf("default output_mode = %q, want %q", mux.OutputMode, MuxOutputReplace)
	}
}

// TestSeedTargetTagFilterNeutralDefault pins ADR 0012: a fresh install ships
// an empty required-filename-tag list, so the gate blocks nothing until the
// operator configures a criterion.
func TestSeedTargetTagFilterNeutralDefault(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	tf := decode[TargetTagFilter](t, mustGet(t, s, ctx, KeyTargetTagFilter))
	if len(tf.RequiredFilenameTags) != 0 {
		t.Errorf("required tags = %v, want empty", tf.RequiredFilenameTags)
	}
	if tf.SourceMode != "filename" {
		t.Errorf("source_mode = %q, want filename", tf.SourceMode)
	}
	if len(tf.RequiredArrTags) != 0 || len(tf.ExcludedArrTags) != 0 || len(tf.RootFolderPaths) != 0 {
		t.Errorf("arr criteria = %+v, want empty", tf)
	}
	// Enforce stays on; it only has an effect once a criterion exists.
	if !tf.EnforceTagFilter || tf.TagMatchMode != "ANY" || tf.ExcludedFilenameTags == nil {
		t.Errorf("tag filter = %+v", tf)
	}
}

// legacyTagFilter is a target.tag_filter row as written before ADR-0009 added
// source_mode and the arr criteria.
const legacyTagFilter = `{"required_filename_tags":["[CUSTOM]"],"tag_match_mode":"ALL","tag_case_sensitive":true,"excluded_filename_tags":["[X]"],"enforce_tag_filter":true}`

func insertLegacyTagFilter(t *testing.T, s *Store) {
	t.Helper()
	if _, err := s.db.ExecContext(context.Background(),
		`INSERT OR REPLACE INTO settings (key, value, updated_at) VALUES (?, ?, ?)`,
		KeyTargetTagFilter, legacyTagFilter, "2026-01-01 00:00:00"); err != nil {
		t.Fatalf("insert legacy tag filter: %v", err)
	}
}

// TestLegacyTagFilterMaterializesDefaults is the regression this slice exists
// for: an existing stored section has no source_mode/arr fields, and Get, All
// and Export must all serve it as filename-only with empty arr criteria.
func TestLegacyTagFilterMaterializesDefaults(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	insertLegacyTagFilter(t, s)

	check := func(where string, raw json.RawMessage) {
		t.Helper()
		tf := decode[TargetTagFilter](t, raw)
		if tf.SourceMode != "filename" {
			t.Errorf("%s source_mode = %q, want filename", where, tf.SourceMode)
		}
		if tf.RequiredArrTags == nil || len(tf.RequiredArrTags) != 0 ||
			tf.ExcludedArrTags == nil || len(tf.ExcludedArrTags) != 0 ||
			tf.RootFolderPaths == nil || len(tf.RootFolderPaths) != 0 {
			t.Errorf("%s arr criteria = %+v, want empty slices", where, tf)
		}
		if len(tf.RequiredFilenameTags) != 1 || tf.RequiredFilenameTags[0] != "[CUSTOM]" {
			t.Errorf("%s required tags = %v, want the stored [CUSTOM]", where, tf.RequiredFilenameTags)
		}
	}

	check("Get", mustGet(t, s, ctx, KeyTargetTagFilter))
	all, err := s.All(ctx)
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	check("All", all[KeyTargetTagFilter])
	exp, err := s.Export(ctx)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	check("Export", exp.Settings[KeyTargetTagFilter])

	// Seeding an existing install must not rewrite the stored row.
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	var stored string
	if err := s.db.QueryRowContext(ctx,
		`SELECT value FROM settings WHERE key = ?`, KeyTargetTagFilter).Scan(&stored); err != nil {
		t.Fatalf("read stored row: %v", err)
	}
	if stored != legacyTagFilter {
		t.Errorf("stored row = %s, want untouched legacy value", stored)
	}
}

// TestTargetTagFilterValidation covers the new write-time checks: a known
// source mode, non-empty arr tag labels, canonical absolute root paths, and an
// enforced gate that may legitimately have no filename tags when an arr
// criterion exists.
func TestTargetTagFilterValidation(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)

	valid := `{"source_mode":"both","required_filename_tags":[],"tag_match_mode":"ANY","tag_case_sensitive":false,"excluded_filename_tags":[],"enforce_tag_filter":true,"required_arr_tags":["dub"],"excluded_arr_tags":[],"root_folder_paths":["/media/movies/","/media/tv"]}`
	if err := s.Set(ctx, KeyTargetTagFilter, json.RawMessage(valid)); err != nil {
		t.Fatalf("Set(valid arr criteria): %v", err)
	}
	tf := decode[TargetTagFilter](t, mustGet(t, s, ctx, KeyTargetTagFilter))
	if tf.SourceMode != "both" {
		t.Errorf("source_mode = %q, want both", tf.SourceMode)
	}
	if len(tf.RootFolderPaths) != 2 || tf.RootFolderPaths[0] != "/media/movies" {
		t.Errorf("root paths = %v, want canonicalized /media/movies", tf.RootFolderPaths)
	}

	// A language-looking label is a tag label, not a language token; the gate
	// section must not apply target-language rules here.
	if err := s.Set(ctx, KeyTargetTagFilter,
		json.RawMessage(`{"source_mode":"arr","tag_match_mode":"ANY","enforce_tag_filter":true,"required_arr_tags":["pl"]}`)); err != nil {
		t.Errorf("Set(arr tag label 'pl'): %v", err)
	}

	bad := map[string]string{
		"unknown source mode":                `{"source_mode":"filename_only","tag_match_mode":"ANY","enforce_tag_filter":true,"required_filename_tags":["x"]}`,
		"blank arr tag":                      `{"source_mode":"arr","tag_match_mode":"ANY","required_arr_tags":["  "]}`,
		"blank excluded arr tag":             `{"source_mode":"arr","tag_match_mode":"ANY","excluded_arr_tags":[""]}`,
		"relative root path":                 `{"source_mode":"arr","tag_match_mode":"ANY","root_folder_paths":["media/movies"]}`,
		"traversal root path":                `{"source_mode":"arr","tag_match_mode":"ANY","root_folder_paths":["../media/movies"]}`,
		"reserved token as required arr tag": `{"source_mode":"arr","tag_match_mode":"ANY","required_arr_tags":["org"]}`,
	}
	for name, body := range bad {
		if err := s.Set(ctx, KeyTargetTagFilter, json.RawMessage(body)); err == nil {
			t.Errorf("%s: Set accepted %s", name, body)
		}
	}
}

// TestSettingsRefusesAPatternThatDoesNotCompile pins #155: in REGEX mode the
// entries are patterns to the gate, so a pattern the engine refuses can never
// match anything. Accepting it would store a filter whose targets wait forever
// with no explanation, so the write is refused and the message names the
// section, the pattern and Go's own reason.
func TestSettingsRefusesAPatternThatDoesNotCompile(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)

	// A backreference: PCRE, not RE2 — the typo an operator actually makes.
	const pattern = `\d+\1`
	body := `{"tag_match_mode":"REGEX","tag_case_sensitive":false,"enforce_tag_filter":true,"required_filename_tags":["` + `\\d+\\1` + `"]}`
	err := s.Set(ctx, KeyTargetTagFilter, json.RawMessage(body))
	if err == nil {
		t.Fatalf("Set stored the uncompilable pattern %q", pattern)
	}
	if !errors.Is(err, ErrInvalidValue) {
		t.Errorf("error %v is not ErrInvalidValue", err)
	}
	for _, want := range []string{"target.tag_filter", "filename tag pattern", fmt.Sprintf("%q", pattern), "invalid escape sequence"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}

	// Nothing was stored: the refusal is not a partial write.
	if _, ok, getErr := s.Get(ctx, KeyTargetTagFilter); getErr != nil || ok {
		t.Errorf("Get after a refused write = ok=%v err=%v, want no row", ok, getErr)
	}

	// The same string is a plain substring in ANY and ALL mode, where it is
	// never compiled; refusing it there would reject a legitimate filename.
	for _, mode := range []string{"ANY", "ALL"} {
		literal := `{"tag_match_mode":"` + mode + `","enforce_tag_filter":true,"required_filename_tags":["` + `\\d+\\1` + `"]}`
		if err := s.Set(ctx, KeyTargetTagFilter, json.RawMessage(literal)); err != nil {
			t.Errorf("Set(%s mode, literal %q) = %v, want accepted", mode, pattern, err)
		}
	}
}

// TestSettingsAcceptsLookaroundInLiteralMode pins the other half of #155: a
// lookahead is not a Go pattern, but in ALL mode the entry is a filename
// substring, so it must be stored exactly as typed.
func TestSettingsAcceptsLookaroundInLiteralMode(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)

	body := `{"tag_match_mode":"ALL","enforce_tag_filter":true,"required_filename_tags":["(?=x)"]}`
	if err := s.Set(ctx, KeyTargetTagFilter, json.RawMessage(body)); err != nil {
		t.Fatalf("Set(ALL mode, literal (?=x)) = %v, want accepted", err)
	}
	tf := decode[TargetTagFilter](t, mustGet(t, s, ctx, KeyTargetTagFilter))
	if len(tf.RequiredFilenameTags) != 1 || tf.RequiredFilenameTags[0] != "(?=x)" {
		t.Errorf("required filename tags = %v, want [(?=x)] stored verbatim", tf.RequiredFilenameTags)
	}
}

// TestTagFilterValidatesOnlyTheActiveSource pins #162: arr criteria are inert
// on a filename-only filter — the gate never evaluates them — so an arr label
// that is not a Go pattern must not refuse the save. The filename criterion is
// never inert, though: the watch path and the queue classify with
// FilenameOnly(), which forces the filename source, so filename patterns are
// compiled whatever source_mode says. Arr entries stay validated as labels
// (non-empty, not a reference-language token) either way.
func TestTagFilterValidatesOnlyTheActiveSource(t *testing.T) {
	ctx := context.Background()
	// A backreference: PCRE, not RE2 — the typo an operator actually makes.
	const badFilename = `\d+\1`
	// Also not RE2 (nested repetition), yet a perfectly legal tag label.
	const badArrLabel = `C++`
	// An unclosed group: not RE2 either, and still a legal (if odd) label.
	const badExcludedArr = `(`

	refused := func(t *testing.T, s *Store, body, criterion, pattern string) {
		t.Helper()
		err := s.Set(ctx, KeyTargetTagFilter, json.RawMessage(body))
		if err == nil {
			t.Fatalf("Set accepted %s: the %s source runs %q", body, criterion, pattern)
		}
		if !errors.Is(err, ErrInvalidValue) {
			t.Errorf("error %v is not ErrInvalidValue", err)
		}
		for _, want := range []string{criterion + " tag pattern", fmt.Sprintf("%q", pattern)} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not mention %q", err, want)
			}
		}
	}

	t.Run("filename mode stores an inert arr entry", func(t *testing.T) {
		s := openStore(t)
		body := `{"source_mode":"filename","tag_match_mode":"REGEX","tag_case_sensitive":false,"enforce_tag_filter":true,"required_arr_tags":["` + badArrLabel + `"]}`
		if err := s.Set(ctx, KeyTargetTagFilter, json.RawMessage(body)); err != nil {
			t.Fatalf("Set(filename mode, inert arr entry %q) = %v, want accepted", badArrLabel, err)
		}
		tf := decode[TargetTagFilter](t, mustGet(t, s, ctx, KeyTargetTagFilter))
		if tf.SourceMode != SourceModeFilename {
			t.Errorf("source_mode = %q, want filename", tf.SourceMode)
		}
		if len(tf.RequiredArrTags) != 1 || tf.RequiredArrTags[0] != badArrLabel {
			t.Errorf("required arr tags = %v, want [%s] stored unchanged", tf.RequiredArrTags, badArrLabel)
		}
	})

	t.Run("filename mode refuses an active filename pattern", func(t *testing.T) {
		refused(t, openStore(t),
			`{"source_mode":"filename","tag_match_mode":"REGEX","enforce_tag_filter":true,"required_filename_tags":["\\d+\\1"]}`,
			"filename", badFilename)
	})

	t.Run("filename mode stores an inert excluded arr entry", func(t *testing.T) {
		s := openStore(t)
		body := `{"source_mode":"filename","tag_match_mode":"REGEX","tag_case_sensitive":false,"enforce_tag_filter":true,"excluded_arr_tags":["` + badExcludedArr + `"]}`
		if err := s.Set(ctx, KeyTargetTagFilter, json.RawMessage(body)); err != nil {
			t.Fatalf("Set(filename mode, inert excluded arr entry %q) = %v, want accepted", badExcludedArr, err)
		}
		tf := decode[TargetTagFilter](t, mustGet(t, s, ctx, KeyTargetTagFilter))
		if len(tf.ExcludedArrTags) != 1 || tf.ExcludedArrTags[0] != badExcludedArr {
			t.Errorf("excluded arr tags = %v, want [%s] stored unchanged", tf.ExcludedArrTags, badExcludedArr)
		}
	})

	t.Run("filename mode still validates an inert arr entry as a label", func(t *testing.T) {
		err := openStore(t).Set(ctx, KeyTargetTagFilter,
			json.RawMessage(`{"source_mode":"filename","tag_match_mode":"REGEX","enforce_tag_filter":true,"required_arr_tags":[""]}`))
		if err == nil {
			t.Fatal("Set(filename mode, empty arr label) accepted it")
		}
		if !strings.Contains(err.Error(), "entries must not be empty") {
			t.Errorf("error %q does not mention the empty-label check", err)
		}
	})

	t.Run("arr mode refuses a filename pattern the watch path runs", func(t *testing.T) {
		refused(t, openStore(t),
			`{"source_mode":"arr","tag_match_mode":"REGEX","enforce_tag_filter":true,"required_filename_tags":["\\d+\\1"]}`,
			"filename", badFilename)
	})

	t.Run("arr mode refuses an active arr pattern", func(t *testing.T) {
		refused(t, openStore(t),
			`{"source_mode":"arr","tag_match_mode":"REGEX","enforce_tag_filter":true,"required_arr_tags":["C++"]}`,
			"arr", badArrLabel)
	})

	t.Run("arr mode refuses an active excluded arr entry", func(t *testing.T) {
		refused(t, openStore(t),
			`{"source_mode":"arr","tag_match_mode":"REGEX","enforce_tag_filter":true,"excluded_arr_tags":["("]}`,
			"arr", badExcludedArr)
	})

	t.Run("both mode compiles both lists", func(t *testing.T) {
		refused(t, openStore(t),
			`{"source_mode":"both","tag_match_mode":"REGEX","enforce_tag_filter":true,"required_arr_tags":["C++"]}`,
			"arr", badArrLabel)
		refused(t, openStore(t),
			`{"source_mode":"both","tag_match_mode":"REGEX","enforce_tag_filter":true,"required_filename_tags":["\\d+\\1"]}`,
			"filename", badFilename)
	})
}

func TestSeedAudioOptionsIsEmpty(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	got := decode[AudioOptions](t, mustGet(t, s, ctx, KeyAudioOptions))
	if got.Rules == nil || len(got.Rules) != 0 {
		t.Fatalf("seeded audio.options = %#v, want an empty non-nil rule list (ADR-0010)", got.Rules)
	}
	all, err := s.All(ctx)
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	if _, ok := all[KeyAudioOptions]; !ok {
		t.Fatal("All is missing the seeded audio.options section")
	}
}

// A database written before audio.options existed has no row at all: Get
// reports absence (the job path must treat that as "no rules"), while an
// existing row without `rules` decodes as an empty list everywhere.
func TestLegacyAudioOptionsDecodesAsEmpty(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)

	if _, ok, err := s.Get(ctx, KeyAudioOptions); err != nil || ok {
		t.Fatalf("Get(absent) = ok=%v err=%v, want not found", ok, err)
	}
	all, err := s.All(ctx)
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	if _, ok := all[KeyAudioOptions]; ok {
		t.Fatal("All invented an audio.options row that does not exist")
	}
	exp, err := s.Export(ctx)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if _, ok := exp.Settings[KeyAudioOptions]; ok {
		t.Fatal("Export invented an audio.options row that does not exist")
	}
	// Decoding the zero section is how the worker treats an absent row.
	zero := AudioOptions{}
	if zero.Rules != nil {
		t.Fatalf("zero AudioOptions = %#v", zero.Rules)
	}

	if _, err := s.db.ExecContext(ctx,
		`INSERT OR REPLACE INTO settings (key, value, updated_at) VALUES (?, '{}', '2026-01-01 00:00:00')`,
		KeyAudioOptions); err != nil {
		t.Fatalf("insert legacy audio.options: %v", err)
	}
	check := func(where string, raw json.RawMessage) {
		t.Helper()
		got := decode[AudioOptions](t, raw)
		if got.Rules == nil || len(got.Rules) != 0 {
			t.Errorf("%s rules = %#v, want empty non-nil", where, got.Rules)
		}
	}
	check("Get", mustGet(t, s, ctx, KeyAudioOptions))
	all, err = s.All(ctx)
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	check("All", all[KeyAudioOptions])
	exp, err = s.Export(ctx)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	check("Export", exp.Settings[KeyAudioOptions])
}

func TestAudioOptionsValidation(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	bad := map[string]string{
		"unknown codec":       `{"rules":[{"enabled":true,"when":{},"then":{"codec":"mp3"}}]}`,
		"bad layout":          `{"rules":[{"enabled":true,"when":{"channel_layout":"surround"},"then":{"codec":"opus"}}]}`,
		"negative bitrate":    `{"rules":[{"enabled":true,"when":{"min_bitrate_bps":-1},"then":{"codec":"opus"}}]}`,
		"malformed regex":     `{"rules":[{"enabled":true,"when":{"source_codec_regex":"([a-z"},"then":{"codec":"opus"}}]}`,
		"unknown field":       `{"rules":[{"enabled":true,"when":{},"then":{"codec":"opus"},"bogus":1}]}`,
		"negative action bit": `{"rules":[{"enabled":true,"when":{},"then":{"codec":"aac","bitrate_bps":-8}}]}`,
	}
	for name, body := range bad {
		t.Run(name, func(t *testing.T) {
			err := s.Set(ctx, KeyAudioOptions, json.RawMessage(body))
			if err == nil {
				t.Fatal("Set accepted an invalid audio.options payload")
			}
			if !errors.Is(err, ErrInvalidValue) {
				t.Fatalf("error %v is not ErrInvalidValue", err)
			}
		})
	}

	// Valid rules round-trip and keep their order (first match wins).
	body := `{"rules":[{"enabled":true,"when":{"source_codecs":["pcm_s16le"],"min_bitrate_bps":1536000},"then":{"codec":"opus","bitrate_bps":160000,"channels":2}},{"enabled":false,"when":{},"then":{"codec":"keep"}}]}`
	if err := s.Set(ctx, KeyAudioOptions, json.RawMessage(body)); err != nil {
		t.Fatalf("Set(valid): %v", err)
	}
	got := decode[AudioOptions](t, mustGet(t, s, ctx, KeyAudioOptions))
	if len(got.Rules) != 2 || got.Rules[0].Then.Codec != "opus" || got.Rules[0].Then.BitrateBPS == nil || *got.Rules[0].Then.BitrateBPS != 160000 {
		t.Fatalf("roundtrip rules = %+v", got.Rules)
	}
	if got.Rules[1].Enabled || got.Rules[1].Then.Codec != "keep" {
		t.Fatalf("roundtrip second rule = %+v", got.Rules[1])
	}
}

// sync.defaults gained parallel_checkpoints in U-DSP.8. Every row written
// before that has no key, so the decode must resolve it to the shipped default;
// a row that *does* carry 0 must not be read as "absent", or an operator's
// explicit 0 would silently run one worker anyway.
func TestSyncDefaultsParallelCheckpointsDecode(t *testing.T) {
	const legacy = `{"max_offset_sec":180,"checkpoint_positions_pct":[10,25,40,55,70,85],` +
		`"checkpoint_window_sec":150,"preview_positions_pct":[10,25,50,75,90]}`

	var absent SyncDefaults
	if err := json.Unmarshal([]byte(legacy), &absent); err != nil {
		t.Fatalf("unmarshal legacy row: %v", err)
	}
	if absent.ParallelCheckpoints != DefaultParallelCheckpoints {
		t.Errorf("absent parallel_checkpoints = %d, want %d", absent.ParallelCheckpoints, DefaultParallelCheckpoints)
	}
	if err := validateSync(&absent); err != nil {
		t.Errorf("legacy row failed validation: %v", err)
	}

	var zero SyncDefaults
	zeroBody := `{"max_offset_sec":180,"checkpoint_positions_pct":[10,25,40,55,70,85],` +
		`"checkpoint_window_sec":150,"preview_positions_pct":[10,25,50,75,90],` +
		`"parallel_checkpoints":0}`
	if err := json.Unmarshal([]byte(zeroBody), &zero); err != nil {
		t.Fatalf("unmarshal zero: %v", err)
	}
	if zero.ParallelCheckpoints != 0 {
		t.Fatalf("present 0 decoded as %d; it must stay 0 for validation to reject", zero.ParallelCheckpoints)
	}
	if err := validateSync(&zero); err == nil {
		t.Error("validateSync accepted a present 0")
	} else if err.Error() != "parallel_checkpoints must be 1..8" {
		t.Errorf("message for a present 0 = %q", err.Error())
	}

	var five SyncDefaults
	if err := json.Unmarshal([]byte(`{"parallel_checkpoints":5}`), &five); err != nil {
		t.Fatalf("unmarshal five: %v", err)
	}
	if five.ParallelCheckpoints != 5 {
		t.Fatalf("present 5 decoded as %d", five.ParallelCheckpoints)
	}

	// A stored legacy row decodes the same way through the store.
	ctx := context.Background()
	s := openStore(t)
	if _, err := s.db.ExecContext(ctx,
		`INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`,
		KeySyncDefaults, legacy); err != nil {
		t.Fatalf("insert legacy sync.defaults: %v", err)
	}
	if got := decode[SyncDefaults](t, mustGet(t, s, ctx, KeySyncDefaults)).ParallelCheckpoints; got != DefaultParallelCheckpoints {
		t.Errorf("stored legacy row served %d, want %d", got, DefaultParallelCheckpoints)
	}
}

func TestDefaultsParallelCheckpoints(t *testing.T) {
	sd, ok := Defaults("")[KeySyncDefaults].(SyncDefaults)
	if !ok {
		t.Fatalf("Defaults()[%s] is not a SyncDefaults", KeySyncDefaults)
	}
	if sd.ParallelCheckpoints != 1 {
		t.Errorf("default parallel_checkpoints = %d, want 1", sd.ParallelCheckpoints)
	}
}

func TestValidateSyncRejectsParallelCheckpointsOutOfRange(t *testing.T) {
	for _, workers := range []int{-1, 0, 9} {
		p := validSyncDefaults()
		p.ParallelCheckpoints = workers
		err := validateSync(&p)
		if err == nil {
			t.Errorf("validateSync accepted parallel_checkpoints=%d", workers)
			continue
		}
		if err.Error() != "parallel_checkpoints must be 1..8" {
			t.Errorf("message for %d = %q, want %q", workers, err.Error(), "parallel_checkpoints must be 1..8")
		}
	}
	for _, workers := range []int{1, 4, 8} {
		p := validSyncDefaults()
		p.ParallelCheckpoints = workers
		if err := validateSync(&p); err != nil {
			t.Errorf("validateSync rejected parallel_checkpoints=%d: %v", workers, err)
		}
	}
}

// The write path must reach the same verdict as validateSync, with the same
// wording: a stored 0 is never quietly rewritten to 1.
func TestSetRejectsZeroParallelCheckpoints(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	body := `{"max_offset_sec":180,"checkpoint_positions_pct":[10,25,40,55,70,85],` +
		`"checkpoint_window_sec":150,"preview_positions_pct":[10,25,50,75,90],` +
		`"parallel_checkpoints":0}`
	err := s.Set(ctx, KeySyncDefaults, json.RawMessage(body))
	if err == nil {
		t.Fatal("Set accepted parallel_checkpoints=0")
	}
	if !strings.Contains(err.Error(), "parallel_checkpoints must be 1..8") {
		t.Fatalf("Set error %q does not carry the validation message", err)
	}
}

func TestSyncDefaultsParallelCheckpointsRoundTrips(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	body := `{"max_offset_sec":180,"checkpoint_positions_pct":[10,25,40,55,70,85],` +
		`"checkpoint_window_sec":150,"preview_positions_pct":[10,25,50,75,90],` +
		`"parallel_checkpoints":5}`
	if err := s.Set(ctx, KeySyncDefaults, json.RawMessage(body)); err != nil {
		t.Fatalf("Set: %v", err)
	}
	raw := mustGet(t, s, ctx, KeySyncDefaults)
	if got := decode[SyncDefaults](t, raw).ParallelCheckpoints; got != 5 {
		t.Fatalf("stored parallel_checkpoints = %d, want 5 (%s)", got, raw)
	}
	// The stored row keeps the key, so a client that re-reads and PATCHes the
	// section back cannot lose it.
	var stored map[string]json.RawMessage
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatalf("decode stored row: %v", err)
	}
	if string(stored["parallel_checkpoints"]) != "5" {
		t.Errorf("stored row parallel_checkpoints = %s, want 5", stored["parallel_checkpoints"])
	}
}

// validSyncDefaults is the settled section, used to exercise one validator rule
// at a time without tripping another.
func validSyncDefaults() SyncDefaults {
	return SyncDefaults{
		MaxOffsetSec:           180,
		CheckpointPositionsPct: []int{10, 25, 40, 55, 70, 85},
		CheckpointWindowSec:    150,
		PreviewPositionsPct:    []int{10, 25, 50, 75, 90},
		ParallelCheckpoints:    DefaultParallelCheckpoints,
		AnalysisSource:         DefaultAnalysisSource,
		LowpassFilter:          syncband.Default,
	}
}

// legacySyncDefaults is the section exactly as every row written before
// analysis_source (and parallel_checkpoints) existed carries it.
const legacySyncDefaults = `{"max_offset_sec":180,"checkpoint_positions_pct":[10,25,40,55,70,85],` +
	`"checkpoint_window_sec":150,"preview_positions_pct":[10,25,50,75,90]}`

// analysis_source follows the parallel_checkpoints contract: absent is the
// compiled default (now the windowed mode, which falls back to a whole-track
// decode when a plan cannot be built), a present "" stays empty so the
// boundary — not the decoder — decides what it means.
func TestSyncDefaultsAnalysisSourceDecode(t *testing.T) {
	var absent SyncDefaults
	if err := json.Unmarshal([]byte(legacySyncDefaults), &absent); err != nil {
		t.Fatalf("unmarshal legacy row: %v", err)
	}
	if absent.AnalysisSource != DefaultAnalysisSource {
		t.Errorf("absent analysis_source = %q, want %q", absent.AnalysisSource, DefaultAnalysisSource)
	}
	if err := validateSync(&absent); err != nil {
		t.Errorf("legacy row failed validation: %v", err)
	}

	var empty SyncDefaults
	if err := json.Unmarshal([]byte(`{"analysis_source":""}`), &empty); err != nil {
		t.Fatalf("unmarshal empty: %v", err)
	}
	if empty.AnalysisSource != "" {
		t.Fatalf("present \"\" decoded as %q; it must stay empty for validation to judge", empty.AnalysisSource)
	}

	for _, mode := range []string{analyze.AnalysisSourceWindows, analyze.AnalysisSourceFull} {
		var got SyncDefaults
		if err := json.Unmarshal([]byte(`{"analysis_source":"`+mode+`"}`), &got); err != nil {
			t.Fatalf("unmarshal %q: %v", mode, err)
		}
		if got.AnalysisSource != mode {
			t.Errorf("present %q decoded as %q", mode, got.AnalysisSource)
		}
	}
}

// The compiled default is 'windows': a job analyses windows and falls back to a
// whole-track decode when the plan cannot be built.
func TestDefaultsAnalysisSource(t *testing.T) {
	sd, ok := Defaults("")[KeySyncDefaults].(SyncDefaults)
	if !ok {
		t.Fatalf("Defaults()[%s] is not a SyncDefaults", KeySyncDefaults)
	}
	if sd.AnalysisSource != analyze.AnalysisSourceWindows {
		t.Errorf("default analysis_source = %q, want %q", sd.AnalysisSource, analyze.AnalysisSourceWindows)
	}
	if DefaultAnalysisSource != analyze.AnalysisSourceWindows {
		t.Errorf("DefaultAnalysisSource = %q, want the compiled default %q", DefaultAnalysisSource, analyze.AnalysisSourceWindows)
	}
}

// validateSync accepts "" as "the compiled default" and rejects everything
// outside {windows, full}. Case is not normalised, so "Windows" is a client bug
// the operator is told about instead of one silently repaired.
func TestValidateSyncAnalysisSource(t *testing.T) {
	for _, mode := range []string{"", analyze.AnalysisSourceWindows, analyze.AnalysisSourceFull} {
		p := validSyncDefaults()
		p.AnalysisSource = mode
		if err := validateSync(&p); err != nil {
			t.Errorf("validateSync rejected %q: %v", mode, err)
		}
	}
	for _, mode := range []string{"bogus", "Windows", "FULL", "windows ", " full"} {
		p := validSyncDefaults()
		p.AnalysisSource = mode
		err := validateSync(&p)
		if err == nil {
			t.Errorf("validateSync accepted %q", mode)
			continue
		}
		if err.Error() != "analysis_source must be windows or full" {
			t.Errorf("message for %q = %q, want %q", mode, err.Error(), "analysis_source must be windows or full")
		}
	}
}

// The legacy-row contract in both directions: a stored row without the key is
// served with the compiled default, PATCHing that exact served object neither
// fails nor changes the mode, and neither the read nor the write turns the row
// into an "" one.
func TestSyncDefaultsAnalysisSourceLegacyRow(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if _, err := s.db.ExecContext(ctx,
		`INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`,
		KeySyncDefaults, legacySyncDefaults); err != nil {
		t.Fatalf("insert legacy sync.defaults: %v", err)
	}

	served := mustGet(t, s, ctx, KeySyncDefaults)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(served, &fields); err != nil {
		t.Fatalf("decode served section: %v (%s)", err, served)
	}
	if got := string(fields["analysis_source"]); got != `"windows"` {
		t.Fatalf("served analysis_source = %s, want \"windows\" (%s)", got, served)
	}
	sd := decode[SyncDefaults](t, served)
	if sd.ParallelCheckpoints != DefaultParallelCheckpoints || sd.CheckpointWindowSec != 150 {
		t.Fatalf("served section lost a legacy value: %+v", sd)
	}

	// The read must not rewrite the stored bytes.
	var stored string
	if err := s.db.QueryRowContext(ctx,
		`SELECT value FROM settings WHERE key = ?`, KeySyncDefaults).Scan(&stored); err != nil {
		t.Fatalf("read stored row: %v", err)
	}
	if stored != legacySyncDefaults {
		t.Errorf("Get rewrote the stored row:\n got %s\nwant %s", stored, legacySyncDefaults)
	}

	// The PATCH the card sends when the operator saves the untouched section.
	if err := s.Set(ctx, KeySyncDefaults, served); err != nil {
		t.Fatalf("PATCH of the served legacy section: %v", err)
	}
	after := mustGet(t, s, ctx, KeySyncDefaults)
	if got := decode[SyncDefaults](t, after).AnalysisSource; got != DefaultAnalysisSource {
		t.Fatalf("analysis_source after PATCH = %q, want %q (%s)", got, DefaultAnalysisSource, after)
	}
	if strings.Contains(string(after), `"analysis_source":""`) {
		t.Errorf("stored row carries an empty analysis_source: %s", after)
	}
	var rewritten map[string]json.RawMessage
	if err := json.Unmarshal(after, &rewritten); err != nil {
		t.Fatalf("decode rewritten row: %v", err)
	}
	if got := string(rewritten["analysis_source"]); got != `"windows"` {
		t.Errorf("stored analysis_source = %s, want \"windows\"", got)
	}
	round := decode[SyncDefaults](t, after)
	if round.CheckpointWindowSec != 150 || round.MaxOffsetSec != 180 ||
		round.ParallelCheckpoints != DefaultParallelCheckpoints {
		t.Errorf("round trip changed the section: %+v", round)
	}
}

// A client that sends "" (or omits the key) must not leave the DB with a row
// every later reader has to interpret: normalize materialises the default.
func TestSetMaterialisesEmptyAnalysisSource(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	for _, body := range []string{
		legacySyncDefaults,
		`{"max_offset_sec":180,"checkpoint_positions_pct":[10,25,40,55,70,85],` +
			`"checkpoint_window_sec":150,"preview_positions_pct":[10,25,50,75,90],` +
			`"parallel_checkpoints":1,"analysis_source":""}`,
	} {
		if err := s.Set(ctx, KeySyncDefaults, json.RawMessage(body)); err != nil {
			t.Fatalf("Set(%s): %v", body, err)
		}
		raw := mustGet(t, s, ctx, KeySyncDefaults)
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatalf("decode stored row: %v (%s)", err, raw)
		}
		if got := string(fields["analysis_source"]); got != `"windows"` {
			t.Errorf("stored analysis_source = %s, want \"windows\" (%s)", got, raw)
		}
	}
}

// A stored "windows" must survive the round trip byte-for-byte in its mode, so
// U-WIN.9's flip cannot silently rewrite an operator's explicit choice.
func TestSyncDefaultsAnalysisSourceRoundTrips(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	body := `{"max_offset_sec":180,"checkpoint_positions_pct":[10,25,40,55,70,85],` +
		`"checkpoint_window_sec":150,"preview_positions_pct":[10,25,50,75,90],` +
		`"parallel_checkpoints":1,"analysis_source":"windows"}`
	if err := s.Set(ctx, KeySyncDefaults, json.RawMessage(body)); err != nil {
		t.Fatalf("Set: %v", err)
	}
	raw := mustGet(t, s, ctx, KeySyncDefaults)
	if got := decode[SyncDefaults](t, raw).AnalysisSource; got != analyze.AnalysisSourceWindows {
		t.Fatalf("stored analysis_source = %q, want windows (%s)", got, raw)
	}
}

// The low-pass band follows the analysis_source contract, with a named
// allowlist instead of a two-value mode: absent is the shipped band, a present
// "" is the compiled default and is materialised on write, and every other
// value must be an exact name from syncband. Raw ffmpeg text is an unknown
// value, not a filter.
func TestSyncDefaultsLowpassFilterDecode(t *testing.T) {
	var absent SyncDefaults
	if err := json.Unmarshal([]byte(legacySyncDefaults), &absent); err != nil {
		t.Fatalf("unmarshal legacy row: %v", err)
	}
	if absent.LowpassFilter != syncband.Default {
		t.Errorf("absent lowpass_filter = %q, want %q", absent.LowpassFilter, syncband.Default)
	}
	if err := validateSync(&absent); err != nil {
		t.Errorf("legacy row failed validation: %v", err)
	}

	var empty SyncDefaults
	if err := json.Unmarshal([]byte(`{"lowpass_filter":""}`), &empty); err != nil {
		t.Fatalf("unmarshal empty: %v", err)
	}
	if empty.LowpassFilter != "" {
		t.Fatalf("present \"\" decoded as %q; it must stay empty for the write boundary to materialise", empty.LowpassFilter)
	}

	for _, name := range syncband.Names() {
		var got SyncDefaults
		if err := json.Unmarshal([]byte(`{"lowpass_filter":"`+name+`"}`), &got); err != nil {
			t.Fatalf("unmarshal %q: %v", name, err)
		}
		if got.LowpassFilter != name {
			t.Errorf("present %q decoded as %q", name, got.LowpassFilter)
		}
	}
}

func TestDefaultsLowpassFilter(t *testing.T) {
	sd, ok := Defaults("")[KeySyncDefaults].(SyncDefaults)
	if !ok {
		t.Fatalf("Defaults()[%s] is not a SyncDefaults", KeySyncDefaults)
	}
	if sd.LowpassFilter != syncband.Default {
		t.Errorf("default lowpass_filter = %q, want %q", sd.LowpassFilter, syncband.Default)
	}
}

// "" is accepted as the compiled default; every other value must be one of the
// five names, and the rejection names all of them. Case is not normalised, so
// "Current" is a typo the operator is told about rather than silently repaired.
func TestValidateSyncLowpassFilter(t *testing.T) {
	for _, name := range append([]string{""}, syncband.Names()...) {
		p := validSyncDefaults()
		p.LowpassFilter = name
		if err := validateSync(&p); err != nil {
			t.Errorf("validateSync rejected %q: %v", name, err)
		}
	}
	allowed := "lowpass_filter must be one of " + strings.Join(syncband.Names(), ", ")
	for _, name := range []string{"nope", "Current", "CURRENT", "highpass=f=4000", "current ", " current"} {
		p := validSyncDefaults()
		p.LowpassFilter = name
		err := validateSync(&p)
		if err == nil {
			t.Errorf("validateSync accepted %q", name)
			continue
		}
		if err.Error() != allowed {
			t.Errorf("message for %q = %q, want %q", name, err.Error(), allowed)
		}
	}
}

// The served legacy section carries the field, and the PATCH of that exact
// served object stores the materialised name without rewriting anything else.
func TestSyncDefaultsLowpassFilterLegacyRow(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if _, err := s.db.ExecContext(ctx,
		`INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`,
		KeySyncDefaults, legacySyncDefaults); err != nil {
		t.Fatalf("insert legacy sync.defaults: %v", err)
	}

	served := mustGet(t, s, ctx, KeySyncDefaults)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(served, &fields); err != nil {
		t.Fatalf("decode served section: %v (%s)", err, served)
	}
	if got := string(fields["lowpass_filter"]); got != `"`+syncband.Default+`"` {
		t.Fatalf("served lowpass_filter = %s, want %q (%s)", got, syncband.Default, served)
	}
	if sd := decode[SyncDefaults](t, served); sd.LowpassFilter != syncband.Default || sd.CheckpointWindowSec != 150 {
		t.Fatalf("served section lost a value: %+v", sd)
	}

	// The read must not rewrite the stored bytes.
	var stored string
	if err := s.db.QueryRowContext(ctx,
		`SELECT value FROM settings WHERE key = ?`, KeySyncDefaults).Scan(&stored); err != nil {
		t.Fatalf("read stored row: %v", err)
	}
	if stored != legacySyncDefaults {
		t.Errorf("Get rewrote the stored row:\n got %s\nwant %s", stored, legacySyncDefaults)
	}

	if err := s.Set(ctx, KeySyncDefaults, served); err != nil {
		t.Fatalf("PATCH of the served legacy section: %v", err)
	}
	after := mustGet(t, s, ctx, KeySyncDefaults)
	if got := decode[SyncDefaults](t, after).LowpassFilter; got != syncband.Default {
		t.Fatalf("lowpass_filter after PATCH = %q, want %q (%s)", got, syncband.Default, after)
	}
	var rewritten map[string]json.RawMessage
	if err := json.Unmarshal(after, &rewritten); err != nil {
		t.Fatalf("decode rewritten row: %v", err)
	}
	if got := string(rewritten["lowpass_filter"]); got != `"`+syncband.Default+`"` {
		t.Errorf("stored lowpass_filter = %s, want %q", got, syncband.Default)
	}
}

// A direct row can carry a name the settings API never accepts (import, backup,
// hand edit). The read repairs it to the shipped band so the control-less SPA
// can save the section again; the stored bytes and the write-path refusal stay.
func TestSyncDefaultsUnknownLowpassFilterServedAsDefault(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	stored := `{"max_offset_sec":180,"checkpoint_positions_pct":[10,25,40,55,70,85],` +
		`"checkpoint_window_sec":150,"preview_positions_pct":[10,25,50,75,90],` +
		`"parallel_checkpoints":1,"analysis_source":"windows",` +
		`"lowpass_filter":"nope"}`
	if _, err := s.db.ExecContext(ctx,
		`INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`,
		KeySyncDefaults, stored); err != nil {
		t.Fatalf("insert unknown sync.defaults: %v", err)
	}

	served := mustGet(t, s, ctx, KeySyncDefaults)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(served, &fields); err != nil {
		t.Fatalf("decode served section: %v (%s)", err, served)
	}
	if got := string(fields["lowpass_filter"]); got != `"`+syncband.Default+`"` {
		t.Fatalf("served lowpass_filter = %s, want %q (%s)", got, syncband.Default, served)
	}
	if got := decode[SyncDefaults](t, served).LowpassFilter; got != syncband.Default {
		t.Fatalf("decoded lowpass_filter = %q, want %q", got, syncband.Default)
	}

	// The read must not rewrite the stored bytes.
	var rawStored string
	if err := s.db.QueryRowContext(ctx,
		`SELECT value FROM settings WHERE key = ?`, KeySyncDefaults).Scan(&rawStored); err != nil {
		t.Fatalf("read stored row: %v", err)
	}
	if rawStored != stored {
		t.Errorf("Get rewrote the stored row:\n got %s\nwant %s", rawStored, stored)
	}

	// The repaired section saves again; the unknown name is still refused on
	// the write path.
	if err := s.Set(ctx, KeySyncDefaults, served); err != nil {
		t.Fatalf("PATCH of the repaired section: %v", err)
	}
	if err := s.Set(ctx, KeySyncDefaults, json.RawMessage(stored)); err == nil {
		t.Error("Set accepted the unknown lowpass_filter directly")
	} else if !strings.Contains(err.Error(), "lowpass_filter must be one of") {
		t.Errorf("Set error %q does not carry the allowlist message", err)
	}
}

// Every name round-trips through the store unchanged, so a later default swap
// cannot silently rewrite an operator's explicit choice.
func TestSyncDefaultsLowpassFilterRoundTrips(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	for _, name := range syncband.Names() {
		body := `{"max_offset_sec":180,"checkpoint_positions_pct":[10,25,40,55,70,85],` +
			`"checkpoint_window_sec":150,"preview_positions_pct":[10,25,50,75,90],` +
			`"parallel_checkpoints":1,"analysis_source":"windows",` +
			`"lowpass_filter":"` + name + `"}`
		if err := s.Set(ctx, KeySyncDefaults, json.RawMessage(body)); err != nil {
			t.Fatalf("Set(%q): %v", name, err)
		}
		raw := mustGet(t, s, ctx, KeySyncDefaults)
		if got := decode[SyncDefaults](t, raw).LowpassFilter; got != name {
			t.Fatalf("stored lowpass_filter = %q, want %q (%s)", got, name, raw)
		}
	}
}

// A client that sends "" (or omits the key) must not leave the DB with a row
// every later reader has to interpret: normalize materialises the default.
func TestSetMaterialisesEmptyLowpassFilter(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	for _, body := range []string{
		legacySyncDefaults,
		`{"max_offset_sec":180,"checkpoint_positions_pct":[10,25,40,55,70,85],` +
			`"checkpoint_window_sec":150,"preview_positions_pct":[10,25,50,75,90],` +
			`"parallel_checkpoints":1,"analysis_source":"windows",` +
			`"lowpass_filter":""}`,
	} {
		if err := s.Set(ctx, KeySyncDefaults, json.RawMessage(body)); err != nil {
			t.Fatalf("Set(%s): %v", body, err)
		}
		raw := mustGet(t, s, ctx, KeySyncDefaults)
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatalf("decode stored row: %v (%s)", err, raw)
		}
		if got := string(fields["lowpass_filter"]); got != `"`+syncband.Default+`"` {
			t.Errorf("stored lowpass_filter = %s, want %q (%s)", got, syncband.Default, raw)
		}
	}
}

// A typo and raw ffmpeg text are refused by the write path with the allowlist
// in the message, and the stored row is left as it was.
func TestSetRejectsUnknownLowpassFilter(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Set(ctx, KeySyncDefaults, json.RawMessage(legacySyncDefaults)); err != nil {
		t.Fatalf("seed sync.defaults: %v", err)
	}
	for _, name := range []string{"nope", "Current", "highpass=f=4000"} {
		body := `{"max_offset_sec":180,"checkpoint_positions_pct":[10,25,40,55,70,85],` +
			`"checkpoint_window_sec":150,"preview_positions_pct":[10,25,50,75,90],` +
			`"parallel_checkpoints":1,"analysis_source":"windows",` +
			`"lowpass_filter":"` + name + `"}`
		err := s.Set(ctx, KeySyncDefaults, json.RawMessage(body))
		if err == nil {
			t.Errorf("Set accepted lowpass_filter=%q", name)
			continue
		}
		if !strings.Contains(err.Error(), "lowpass_filter must be one of "+strings.Join(syncband.Names(), ", ")) {
			t.Errorf("Set(%q) error %q does not name the allowed values", name, err)
		}
	}
	if got := decode[SyncDefaults](t, mustGet(t, s, ctx, KeySyncDefaults)).LowpassFilter; got != syncband.Default {
		t.Errorf("a rejected write changed lowpass_filter to %q", got)
	}
}

// The sync.strategy section: the technique pipeline #82 adds.

// defaultStrategyJSON is the shipped section, byte for byte what a fresh
// install writes. It is a literal, not a re-marshalled constant: the SPA's
// DEFAULT_SETTINGS['sync.strategy'] must match it, and a change here is a
// migration, not a refactor.
//
// A fresh install seeds the `maximum_accuracy` preset: waveform on every
// checkpoint, then MFCC as a second opinion where the waveform answer was weak.
// #84 keeps the `piecewise` block in the same section; #329 switches it on at
// the documented numbers, so a new install samples the whole film instead of
// publishing one offset. Those numbers are written out because the section is
// the document the operator edits — the UI has to be served the values it would
// be editing. That is why the block is always present here and absent from a
// report while it is off (analyze.Strategy omits it at the shipped values;
// settings.StrategyOptions always writes it).
const defaultStrategyJSON = `{"preset":"maximum_accuracy","techniques":[{"id":"waveform","enabled":true,"when":"always","min_confidence":0.1,"min_match_z":5,"z_gate":true},{"id":"mfcc","enabled":true,"when":"below_confidence","min_confidence":0.15,"min_match_z":0,"z_gate":false}],"piecewise":{"enabled":true,"step_sec":45,"window_sec":60,"split_penalty_ms":250,"min_segment_sec":120,"max_segments":12}}`

// maximumAccuracyOffStrategyJSON is the canonical maximum-accuracy section from
// before #329: the same two techniques with segmentation still off. A stored
// copy keeps its bytes and its one-offset plan until the operator saves.
const maximumAccuracyOffStrategyJSON = `{"preset":"maximum_accuracy","techniques":[{"id":"waveform","enabled":true,"when":"always","min_confidence":0.1,"min_match_z":5,"z_gate":true},{"id":"mfcc","enabled":true,"when":"below_confidence","min_confidence":0.15,"min_match_z":0,"z_gate":false}],"piecewise":{"enabled":false,"step_sec":45,"window_sec":60,"split_penalty_ms":250,"min_segment_sec":120,"max_segments":12}}`

// balancedStrategyJSON is the section a pre-change install stored: the
// `balanced` preset with segmentation off, which was the shipped default before
// a fresh install moved to `maximum_accuracy`.
const balancedStrategyJSON = `{"preset":"balanced","techniques":[{"id":"waveform","enabled":true,"when":"always","min_confidence":0.1,"min_match_z":5,"z_gate":true}],"piecewise":{"enabled":false,"step_sec":45,"window_sec":60,"split_penalty_ms":250,"min_segment_sec":120,"max_segments":12}}`

// prePiecewiseStrategyJSON is a pre-#84 row: no `piecewise` key at all. It must
// keep reading off, never inherit the new install default.
const prePiecewiseStrategyJSON = `{"preset":"balanced","techniques":[{"id":"waveform","enabled":true,"when":"always","min_confidence":0.1,"min_match_z":5,"z_gate":true}]}`

func TestKnownKeysIncludesSyncStrategy(t *testing.T) {
	if KeySyncStrategy != "sync.strategy" {
		t.Fatalf("KeySyncStrategy = %q, want %q", KeySyncStrategy, "sync.strategy")
	}
	found := false
	for _, key := range KnownKeys() {
		if key == KeySyncStrategy {
			found = true
		}
	}
	if !found {
		t.Fatalf("KnownKeys() = %v, want it to include %q", KnownKeys(), KeySyncStrategy)
	}
}

// TestSyncStrategyDefaultsAreTheMaximumAccuracyList pins the shipped section:
// the `maximum_accuracy` preset — waveform on every checkpoint, then MFCC where
// that answer was weak, with segmentation on. This is what a fresh database is
// seeded with and what the SPA's DEFAULT_SETTINGS must match.
func TestSyncStrategyDefaultsAreTheMaximumAccuracyList(t *testing.T) {
	defaults := Defaults(t.TempDir())
	raw, ok := defaults[KeySyncStrategy]
	if !ok {
		t.Fatalf("Defaults() has no %q section", KeySyncStrategy)
	}
	blob, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("marshal default: %v", err)
	}
	if string(blob) != defaultStrategyJSON {
		t.Fatalf("shipped %s =\n %s\nwant\n %s", KeySyncStrategy, blob, defaultStrategyJSON)
	}

	strategy := decode[StrategyOptions](t, blob)
	if strategy.Preset != analyze.PresetMaximumAccuracy {
		t.Fatalf("preset = %q, want %q", strategy.Preset, analyze.PresetMaximumAccuracy)
	}
	if len(strategy.Techniques) != 2 {
		t.Fatalf("techniques = %+v, want exactly two", strategy.Techniques)
	}
	first := strategy.Techniques[0]
	if first.ID != analyze.TechniqueWaveform || !first.Enabled || first.When != analyze.WhenAlways {
		t.Fatalf("shipped first entry = %+v, want waveform/always/enabled", first)
	}
	if first.MinConfidence != 0.10 || first.MinMatchZ != 5.0 || !first.ZGate {
		t.Fatalf("shipped waveform thresholds = %v/%v/%v, want 0.10/5.0/true",
			first.MinConfidence, first.MinMatchZ, first.ZGate)
	}
	second := strategy.Techniques[1]
	if second.ID != analyze.TechniqueMFCC || !second.Enabled || second.When != analyze.WhenBelowConfidence {
		t.Fatalf("shipped second entry = %+v, want mfcc/below_confidence/enabled", second)
	}
	if second.MinConfidence != 0.15 || second.MinMatchZ != 0 || second.ZGate {
		t.Fatalf("shipped mfcc thresholds = %v/%v/%v, want 0.15/0/false",
			second.MinConfidence, second.MinMatchZ, second.ZGate)
	}
	// The piecewise block is written at the documented numbers and switched on:
	// the shipped section samples the whole film and reports segments (#329).
	if got, want := strategy.Piecewise, Preset(analyze.PresetMaximumAccuracy).Piecewise; got != want {
		t.Fatalf("shipped piecewise = %+v, want the canonical section's %+v", got, want)
	}
	if !strategy.Piecewise.Enabled {
		t.Fatal("the shipped piecewise block is off: the fresh-install default enables segmentation")
	}
	if strategy.Piecewise.IsZero() {
		t.Fatal("the shipped piecewise block reads as the legacy off-at-the-documented-numbers value")
	}
}

// TestFreshInstallSeedsMaximumAccuracy: an empty database is seeded with the
// maximum-accuracy section, which is what the settings API serves and the SPA
// shows selected.
func TestFreshInstallSeedsMaximumAccuracy(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}

	raw := mustGet(t, s, ctx, KeySyncStrategy)
	if string(raw) != defaultStrategyJSON {
		t.Fatalf("seeded %s =\n %s\nwant\n %s", KeySyncStrategy, raw, defaultStrategyJSON)
	}
	if got := decode[StrategyOptions](t, raw); got.Preset != analyze.PresetMaximumAccuracy {
		t.Fatalf("seeded preset = %q, want %q", got.Preset, analyze.PresetMaximumAccuracy)
	}
	seeded := decode[StrategyOptions](t, raw)
	if !seeded.Piecewise.Enabled {
		t.Fatalf("seeded piecewise = %+v, want segmentation on", seeded.Piecewise)
	}

	all, err := s.All(ctx)
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	if string(all[KeySyncStrategy]) != defaultStrategyJSON {
		t.Fatalf("All() serves %s = %s, want %s", KeySyncStrategy, all[KeySyncStrategy], defaultStrategyJSON)
	}
}

// TestSeedKeepsASavedStrategyByteForByte is the "new installs only" guarantee:
// a stored strategy is never rewritten, and it keeps its own reading even when
// it is a section the shipped default no longer is — including a maximum-
// accuracy section from before segmentation shipped, and a pre-#84 row with no
// piecewise key at all (#329).
func TestSeedKeepsASavedStrategyByteForByte(t *testing.T) {
	cases := []struct {
		name       string
		saved      string
		wantPreset string
	}{
		{"a pre-change balanced section", balancedStrategyJSON, analyze.PresetBalanced},
		{"a maximum-accuracy section from before segmentation shipped", maximumAccuracyOffStrategyJSON, analyze.PresetMaximumAccuracy},
		{"a section written before piecewise existed", prePiecewiseStrategyJSON, analyze.PresetBalanced},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s := openStore(t)
			saved := tc.saved
			if _, err := s.db.ExecContext(ctx,
				`INSERT INTO settings (key, value) VALUES (?, ?)`, KeySyncStrategy, saved); err != nil {
				t.Fatalf("insert saved %s: %v", KeySyncStrategy, err)
			}
			if err := s.Seed(ctx, t.TempDir()); err != nil {
				t.Fatalf("Seed: %v", err)
			}

			var stored string
			if err := s.db.QueryRowContext(ctx,
				`SELECT value FROM settings WHERE key = ?`, KeySyncStrategy).Scan(&stored); err != nil {
				t.Fatalf("read stored row: %v", err)
			}
			if stored != saved {
				t.Fatalf("Seed rewrote the saved row:\n got %s\nwant %s", stored, saved)
			}
			served := decode[StrategyOptions](t, mustGet(t, s, ctx, KeySyncStrategy))
			if served.Preset != tc.wantPreset {
				t.Fatalf("served preset = %q, want the saved %q", served.Preset, tc.wantPreset)
			}
			if served.Piecewise.Enabled {
				t.Fatal("the saved section came back with segmentation on")
			}
		})
	}
}

// TestSeedGivesAnExistingInstallTheLegacyStrategy: a database that already
// carries operator data is not a new install, so it must not start segmenting
// or add a second matcher. With no stored strategy row it is seeded the legacy
// balanced/off section instead.
func TestSeedGivesAnExistingInstallTheLegacyStrategy(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	// Any durable operator row makes hasExistingInstall true; a stored
	// watch.options section is enough and is itself left alone.
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO settings (key, value) VALUES (?, ?)`, KeyWatchOptions,
		`{"scan_interval_sec":60,"stability_check_interval_sec":4,"process_mode":"automatic"}`); err != nil {
		t.Fatalf("insert existing section: %v", err)
	}
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}

	served := decode[StrategyOptions](t, mustGet(t, s, ctx, KeySyncStrategy))
	if served.Preset != analyze.PresetBalanced {
		t.Fatalf("seeded preset = %q, want %q for an existing install",
			served.Preset, analyze.PresetBalanced)
	}
	if len(served.Techniques) != 1 || served.Techniques[0].ID != analyze.TechniqueWaveform {
		t.Fatalf("seeded techniques = %+v, want the legacy waveform-only list", served.Techniques)
	}
	if got, want := served.Piecewise, analyze.DefaultPiecewisePolicy(); got != want {
		t.Fatalf("seeded piecewise = %+v, want the documented default %+v", got, want)
	}
	if served.Piecewise.Enabled {
		t.Fatal("an upgrade with no stored strategy was seeded with segmentation on")
	}
}

// TestSyncStrategyAbsentSectionMaterialises: a row written before 0.5.0 carries
// neither key. Reading it must serve the whole default list, never
// `"techniques": null` — a pipeline with nothing to run is not a setting.
//
// The reading stays the legacy balanced/off section. The maximum-accuracy
// default is seeded on a fresh database, never materialised for an old row.
func TestSyncStrategyAbsentSectionMaterialises(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if _, err := s.db.ExecContext(ctx,
		`INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`,
		KeySyncStrategy, `{}`); err != nil {
		t.Fatalf("insert legacy %s: %v", KeySyncStrategy, err)
	}

	served := mustGet(t, s, ctx, KeySyncStrategy)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(served, &fields); err != nil {
		t.Fatalf("decode served section: %v (%s)", err, served)
	}
	if string(fields["techniques"]) == "null" || len(fields["techniques"]) == 0 {
		t.Fatalf("served techniques = %s, want the default list (%s)", fields["techniques"], served)
	}
	if got := string(fields["preset"]); got != `"balanced"` {
		t.Fatalf("served preset = %s, want \"balanced\" (%s)", got, served)
	}

	// The read must not rewrite the stored bytes.
	var stored string
	if err := s.db.QueryRowContext(ctx,
		`SELECT value FROM settings WHERE key = ?`, KeySyncStrategy).Scan(&stored); err != nil {
		t.Fatalf("read stored row: %v", err)
	}
	if stored != `{}` {
		t.Errorf("Get rewrote the stored row: %s", stored)
	}
	if got := len(decode[StrategyOptions](t, served).Techniques); got != 1 {
		t.Fatalf("served techniques = %d entries, want 1", got)
	}
}

// TestSyncStrategyValidationTable is one row per rule in the #82 validation
// table, each through the write path the API uses, so a 400 comes back with the
// message the operator reads.
func TestSyncStrategyValidationTable(t *testing.T) {
	ctx := context.Background()
	cases := []struct{ name, body, wantErr string }{
		{"no techniques", `{"preset":"balanced","techniques":[]}`, "techniques must have 1..4 entries"},
		{"five techniques", `{"preset":"custom","techniques":[` +
			`{"id":"waveform","enabled":true,"when":"always","min_confidence":0.1,"min_match_z":5},` +
			`{"id":"mfcc","enabled":true,"when":"always","min_confidence":0.1,"min_match_z":5},` +
			`{"id":"waveform","enabled":true,"when":"below_confidence","min_confidence":0.1,"min_match_z":5},` +
			`{"id":"mfcc","enabled":true,"when":"above_drift","min_confidence":0.1,"min_match_z":5},` +
			`{"id":"waveform","enabled":true,"when":"always","min_confidence":0.1,"min_match_z":5}]}`, "techniques must have 1..4 entries"},
		{"unknown technique", `{"preset":"custom","techniques":[{"id":"chroma","enabled":true,"when":"always","min_confidence":0.1,"min_match_z":5}]}`, `unknown technique "chroma"`},
		{"duplicate technique", `{"preset":"custom","techniques":[` +
			`{"id":"waveform","enabled":true,"when":"always","min_confidence":0.1,"min_match_z":5},` +
			`{"id":"waveform","enabled":true,"when":"below_confidence","min_confidence":0.1,"min_match_z":5}]}`, `duplicate technique "waveform"`},
		{"nothing enabled", `{"preset":"custom","techniques":[{"id":"waveform","enabled":false,"when":"always","min_confidence":0.1,"min_match_z":5}]}`, "at least one technique must be enabled"},
		{"the first enabled step is not always", `{"preset":"custom","techniques":[` +
			`{"id":"mfcc","enabled":true,"when":"above_drift","min_confidence":0.1,"min_match_z":5},` +
			`{"id":"waveform","enabled":true,"when":"always","min_confidence":0.1,"min_match_z":5}]}`, "the first enabled technique must run always"},
		{"below_confidence needs an earlier step", `{"preset":"custom","techniques":[{"id":"mfcc","enabled":true,"when":"below_confidence","min_confidence":0.1,"min_match_z":5}]}`, `technique "mfcc" needs an earlier step to react to`},
		{"min_confidence above 1", `{"preset":"custom","techniques":[{"id":"waveform","enabled":true,"when":"always","min_confidence":1.5,"min_match_z":5}]}`, "min_confidence must be 0..1"},
		{"min_match_z above 100", `{"preset":"custom","techniques":[{"id":"waveform","enabled":true,"when":"always","min_confidence":0.1,"min_match_z":101}]}`, "min_match_z must be 0..100"},
		{"unknown preset", `{"preset":"turbo","techniques":[{"id":"waveform","enabled":true,"when":"always","min_confidence":0.1,"min_match_z":5}]}`, "preset must be fast, balanced, maximum_accuracy or custom"},
		{"unknown field", `{"preset":"balanced","technique":[]}`, "unknown field"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := openStore(t)
			err := s.Set(ctx, KeySyncStrategy, json.RawMessage(tc.body))
			if err == nil {
				t.Fatalf("Set(%s) = nil, want %q", tc.body, tc.wantErr)
			}
			if !errors.Is(err, ErrInvalidValue) {
				t.Fatalf("Set(%s) = %v, want ErrInvalidValue", tc.body, err)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Set(%s) = %q, want it to contain %q", tc.body, err, tc.wantErr)
			}
		})
	}
}

// TestWaveformEntryWithZeroZGateFailsValidation pins the rule the per-technique
// σ gate needs: a z-gated technique must carry a band to be gated by, so
// `min_match_z: 0` is legal only for an entry that says it is judged on quality
// alone. The reverse is not an error — a quality-gated entry that still carries
// a σ is accepted and the number is ignored, because it is a diagnostic there.
func TestWaveformEntryWithZeroZGateFailsValidation(t *testing.T) {
	ctx := context.Background()
	cases := []struct{ name, body, wantErr string }{
		{
			name:    "a z-gated waveform entry with no band",
			body:    `{"preset":"custom","techniques":[{"id":"waveform","enabled":true,"when":"always","min_confidence":0.1,"min_match_z":0,"z_gate":true}]}`,
			wantErr: "min_match_z must be above 0",
		},
		{
			name: "an absent z_gate reads as quality-gated, so no band is needed",
			body: `{"preset":"custom","techniques":[{"id":"waveform","enabled":true,"when":"always","min_confidence":0.1,"min_match_z":0}]}`,
		},
		{
			name: "a quality-gated mfcc entry may carry a band that is ignored",
			body: `{"preset":"custom","techniques":[` +
				`{"id":"waveform","enabled":true,"when":"always","min_confidence":0.1,"min_match_z":5,"z_gate":true},` +
				`{"id":"mfcc","enabled":true,"when":"below_confidence","min_confidence":0.15,"min_match_z":8,"z_gate":false}]}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := openStore(t)
			err := s.Set(ctx, KeySyncStrategy, json.RawMessage(tc.body))
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Set(%s) = %v, want it accepted", tc.body, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("Set(%s) = nil, want %q", tc.body, tc.wantErr)
			}
			if !errors.Is(err, ErrInvalidValue) {
				t.Fatalf("Set(%s) = %v, want ErrInvalidValue", tc.body, err)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Set(%s) = %q, want it to contain %q", tc.body, err, tc.wantErr)
			}
		})
	}
}

// TestSyncStrategyPresetBecomesCustomWhenEdited: the server never trusts the
// label. The list is authoritative, and a list that is not the named preset's
// canonical one is stored as custom, in one direction only.
func TestSyncStrategyPresetBecomesCustomWhenEdited(t *testing.T) {
	ctx := context.Background()
	cases := []struct{ name, body, wantPreset string }{
		{
			name: "an edited balanced list is custom",
			body: `{"preset":"balanced","techniques":[` +
				`{"id":"waveform","enabled":true,"when":"always","min_confidence":0.1,"min_match_z":5,"z_gate":true},` +
				`{"id":"mfcc","enabled":true,"when":"below_confidence","min_confidence":0.15,"min_match_z":0,"z_gate":false}]}`,
			wantPreset: analyze.PresetCustom,
		},
		{
			name:       "an unedited balanced list keeps its label",
			body:       `{"preset":"balanced","techniques":[{"id":"waveform","enabled":true,"when":"always","min_confidence":0.1,"min_match_z":5,"z_gate":true}]}`,
			wantPreset: analyze.PresetBalanced,
		},
		{
			// D4a: Fast keeps the waveform matcher and spends fewer
			// checkpoints, so its technique list IS the balanced one. Only the
			// label distinguishes them, and the server keeps that label.
			name:       "fast keeps its own label with the balanced list",
			body:       `{"preset":"fast","techniques":[{"id":"waveform","enabled":true,"when":"always","min_confidence":0.1,"min_match_z":5,"z_gate":true}]}`,
			wantPreset: analyze.PresetFast,
		},
		{
			name: "maximum accuracy keeps its canonical section",
			body: `{"preset":"maximum_accuracy","techniques":[` +
				`{"id":"waveform","enabled":true,"when":"always","min_confidence":0.1,"min_match_z":5,"z_gate":true},` +
				`{"id":"mfcc","enabled":true,"when":"below_confidence","min_confidence":0.15,"min_match_z":0,"z_gate":false}],` +
				`"piecewise":{"enabled":true,"step_sec":45,"window_sec":60,"split_penalty_ms":250,"min_segment_sec":120,"max_segments":12}}`,
			wantPreset: analyze.PresetMaximumAccuracy,
		},
		{
			// #329: the preset's canonical section includes segmentation on, so
			// the section that was canonical before it (block off, or absent) is
			// no longer maximum accuracy. It keeps running its old plan until
			// the operator saves, and that save is custom.
			name: "maximum accuracy with segmentation off is custom",
			body: `{"preset":"maximum_accuracy","techniques":[` +
				`{"id":"waveform","enabled":true,"when":"always","min_confidence":0.1,"min_match_z":5,"z_gate":true},` +
				`{"id":"mfcc","enabled":true,"when":"below_confidence","min_confidence":0.15,"min_match_z":0,"z_gate":false}]}`,
			wantPreset: analyze.PresetCustom,
		},
		{
			name: "a raised confidence makes maximum accuracy custom",
			body: `{"preset":"maximum_accuracy","techniques":[` +
				`{"id":"waveform","enabled":true,"when":"always","min_confidence":0.1,"min_match_z":5,"z_gate":true},` +
				`{"id":"mfcc","enabled":true,"when":"below_confidence","min_confidence":0.2,"min_match_z":0,"z_gate":false}],` +
				`"piecewise":{"enabled":true,"step_sec":45,"window_sec":60,"split_penalty_ms":250,"min_segment_sec":120,"max_segments":12}}`,
			wantPreset: analyze.PresetCustom,
		},
		{
			name:       "an absent label is derived from the list",
			body:       `{"techniques":[{"id":"waveform","enabled":true,"when":"always","min_confidence":0.1,"min_match_z":5,"z_gate":true}]}`,
			wantPreset: analyze.PresetBalanced,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := openStore(t)
			if err := s.Set(ctx, KeySyncStrategy, json.RawMessage(tc.body)); err != nil {
				t.Fatalf("Set(%s): %v", tc.body, err)
			}
			stored := decode[StrategyOptions](t, mustGet(t, s, ctx, KeySyncStrategy))
			if stored.Preset != tc.wantPreset {
				t.Fatalf("stored preset = %q, want %q", stored.Preset, tc.wantPreset)
			}
			if err := analyze.Strategy(stored).Validate(); err != nil {
				t.Fatalf("stored section does not validate: %v", err)
			}
		})
	}
}

// TestPreset pins the three canonical sections. `fast` is deliberately
// identical to `balanced` (D4a): the paid-for saving is fewer checkpoints, not
// a coarser matcher, and MFCC is never a first or only preset step.
//
// The preset covers the whole section — techniques *and* the piecewise block —
// because a preset is one statement about the job. Only `maximum_accuracy`
// segments (#329): it is the shipped fresh-install section, so a new database
// re-cuts rather than publishing one compromise offset. Piecewise changes what
// a job does to the operator's dub copy, so `fast` and `balanced` leave it off:
// picking either stops the re-encode. Every other section that enables it is
// `custom`.
func TestPreset(t *testing.T) {
	balanced := Preset(analyze.PresetBalanced)
	fast := Preset(analyze.PresetFast)
	maximum := Preset(analyze.PresetMaximumAccuracy)

	if balanced.Preset != analyze.PresetBalanced {
		t.Fatalf("balanced label = %q, want %q", balanced.Preset, analyze.PresetBalanced)
	}
	if len(balanced.Techniques) != 1 || balanced.Techniques[0].ID != analyze.TechniqueWaveform ||
		balanced.Techniques[0].When != analyze.WhenAlways {
		t.Fatalf("balanced = %+v, want one waveform/always entry", balanced.Techniques)
	}
	if !balanced.Techniques[0].ZGate {
		t.Fatalf("balanced = %+v, want its waveform entry z-gated", balanced.Techniques[0])
	}
	if len(fast.Techniques) != 1 || fast.Techniques[0] != balanced.Techniques[0] || fast.Piecewise != balanced.Piecewise {
		t.Fatalf("fast = %+v, want the balanced section (D4a)", fast)
	}
	if len(maximum.Techniques) != 2 {
		t.Fatalf("maximum_accuracy = %+v, want two entries", maximum.Techniques)
	}
	if maximum.Techniques[1].ID != analyze.TechniqueMFCC || maximum.Techniques[1].When != analyze.WhenBelowConfidence {
		t.Fatalf("maximum_accuracy second entry = %+v, want mfcc/below_confidence", maximum.Techniques[1])
	}
	// The σ gate is per technique: the waveform step keeps its 5σ band, the
	// mel-cepstral step is judged on quality alone (its z is a diagnostic on a
	// different curve), which is why it carries no band to be gated by.
	if !maximum.Techniques[0].ZGate || maximum.Techniques[1].ZGate {
		t.Fatalf("maximum_accuracy gates = %v/%v, want waveform gated and mfcc not",
			maximum.Techniques[0].ZGate, maximum.Techniques[1].ZGate)
	}
	if maximum.Techniques[1].MinConfidence != 0.15 || maximum.Techniques[1].MinMatchZ != 0 {
		t.Fatalf("maximum_accuracy thresholds = %v/%v, want 0.15/0 (quality-gated)",
			maximum.Techniques[1].MinConfidence, maximum.Techniques[1].MinMatchZ)
	}
	// Only maximum_accuracy segments, at the documented numbers plus
	// `enabled: true`: it is the shipped fresh-install section.
	wantOn := analyze.DefaultPiecewisePolicy()
	wantOn.Enabled = true
	if !maximum.Piecewise.Enabled {
		t.Fatal("maximum_accuracy does not segment: it is the shipped default (#329)")
	}
	if maximum.Piecewise != wantOn {
		t.Fatalf("maximum_accuracy piecewise = %+v, want the documented numbers switched on %+v",
			maximum.Piecewise, wantOn)
	}
	// Fast and Balanced stay off at the documented numbers: pressing either must
	// stop re-encoding a dub copy.
	for _, section := range []analyze.Strategy{balanced, fast} {
		if section.Piecewise.Enabled {
			t.Fatalf("preset %q segments: only maximum_accuracy turns it on", section.Preset)
		}
		if section.Piecewise != analyze.DefaultPiecewisePolicy() {
			t.Fatalf("preset %q piecewise = %+v, want the documented default", section.Preset, section.Piecewise)
		}
	}
	// The one preset that segments still has to validate as a stored section.
	for _, name := range []string{analyze.PresetFast, analyze.PresetBalanced, analyze.PresetMaximumAccuracy} {
		if err := Preset(name).Validate(); err != nil {
			t.Fatalf("preset %q does not validate: %v", name, err)
		}
	}
	if got := Preset(analyze.PresetCustom); !reflect.DeepEqual(got, analyze.Strategy{}) {
		t.Fatalf("custom = %+v, want the zero section", got)
	}
	// No preset may name MFCC first or alone: D4a forbids a coarser default.
	for _, preset := range []string{analyze.PresetFast, analyze.PresetBalanced} {
		for _, entry := range Preset(preset).Techniques {
			if entry.ID != analyze.TechniqueWaveform {
				t.Fatalf("preset %q names %q, want waveform only", preset, entry.ID)
			}
		}
	}
}

// spaDefaultsPath is the SPA's seeded defaults, relative to this package. A
// Go-only checkout has no frontend directory, which is why the test below skips
// rather than fails when it is absent.
const spaDefaultsPath = "../../../frontend/src/lib/defaults.ts"

// TestDefaultStrategyMatchesTheSPADefault is the cross-language half of D4.
//
// The SPA renders DEFAULT_SETTINGS['sync.strategy'] while the settings load, and
// [PresetTechniques] promises a test that pins that value to the Go default, so
// this is it: the same object literal is decoded through the same schema the
// server saves it with, and must equal Defaults() and pass the Go validation.
//
// The literal is TypeScript, so it is extracted with a brace scan and normalised
// to JSON here — no browser, no npm, and no second copy of the defaults to drift.
func TestDefaultStrategyMatchesTheSPADefault(t *testing.T) {
	source, err := os.ReadFile(spaDefaultsPath)
	if err != nil {
		t.Skipf("SPA defaults unreadable (%v): nothing to compare in a Go-only lane", err)
	}
	literal := spaObjectLiteral(t, string(source), KeySyncStrategy)
	raw := tsObjectLiteralToJSON(t, literal)

	var got StrategyOptions
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode the SPA's %s as StrategyOptions: %v (%s)", KeySyncStrategy, err, raw)
	}
	// StrategyOptions.UnmarshalJSON fills an absent key from the Go default, so
	// the same literal is decoded once more without that safety net: a key the
	// SPA forgot must fail below instead of being papered over with the value it
	// was supposed to assert.
	//
	// The comparison is made on normalised sections because the `piecewise`
	// block (#84) is legitimately absent from either side: a SPA build from
	// before the block existed posts a section without it, and the server fills
	// it from the default. Normalising both sides keeps "a key the SPA forgot
	// must fail" true for the techniques list — which is what this test is for —
	// without failing on the one block that has a defined absent meaning.
	plain := normaliseStrategy(decodeStrict[analyze.Strategy](t, raw))
	if !reflect.DeepEqual(normaliseStrategy(analyze.Strategy(got)), plain) {
		t.Fatalf("the SPA's literal is not the whole section:\n with Go defaults %+v\n as written %+v",
			analyze.Strategy(got), plain)
	}

	want, ok := Defaults("")[KeySyncStrategy].(StrategyOptions)
	if !ok {
		t.Fatalf("Defaults()[%q] is %T, want StrategyOptions", KeySyncStrategy, Defaults("")[KeySyncStrategy])
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the SPA's %s = %+v, want the Go default %+v", KeySyncStrategy, got, want)
	}
	// Field equality is not the whole contract: the two copies are the same
	// document. Compacting both and comparing the bytes also pins the key order
	// and the number spelling, so the SPA literal cannot drift formatting-wise
	// while still decoding to the same struct.
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		t.Fatalf("compact the SPA's %s: %v (%s)", KeySyncStrategy, err, raw)
	}
	wantJSON, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("marshal the Go default: %v", err)
	}
	if built, served := compact.String(), string(wantJSON); built != served {
		t.Fatalf("the SPA's literal is not byte-identical to the Go default:\n SPA %s\n Go  %s", built, served)
	}
	if err := analyze.Strategy(got).Validate(); err != nil {
		t.Fatalf("the SPA's %s fails the Go validation: %v", KeySyncStrategy, err)
	}
}

// normaliseStrategy is the canonical form the SPA parity test compares: the
// piecewise block at its documented numbers, so a section that omits the block
// and one that writes the defaults are the same statement.
func normaliseStrategy(s analyze.Strategy) analyze.Strategy {
	s.Piecewise = s.Piecewise.Normalised()
	return s
}

// decodeStrict decodes raw into T with unknown fields rejected, mirroring the
// server's own decoder.
func decodeStrict[T any](t *testing.T, raw []byte) T {
	t.Helper()
	var v T
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	if dec.More() {
		t.Fatalf("%s: trailing data", raw)
	}
	return v
}

// spaObjectLiteral returns the object literal that follows key in the SPA's
// DEFAULT_SETTINGS, braces included.
//
// It is a balanced-brace scan that knows about string literals, so a brace in a
// value (or in a comment) cannot end the object early. The scan starts at the
// first `{` after the key and stops at the brace that closes it.
func spaObjectLiteral(t *testing.T, source, key string) string {
	t.Helper()
	marker := "'" + key + "'"
	at := strings.Index(source, marker)
	if at < 0 {
		t.Fatalf("%s: no %s entry", spaDefaultsPath, marker)
	}
	rest := source[at+len(marker):]
	open := strings.Index(rest, "{")
	if open < 0 {
		t.Fatalf("%s: %s is not followed by an object literal", spaDefaultsPath, marker)
	}
	depth := 0
	var quote byte
	for i := open; i < len(rest); i++ {
		c := rest[i]
		if quote != 0 {
			if c == '\\' {
				i++
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"', '`':
			quote = c
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return rest[open : i+1]
			}
		}
	}
	t.Fatalf("%s: the %s object literal is not closed", spaDefaultsPath, marker)
	return ""
}

// tsObjectLiteralToJSON normalises one TypeScript object literal into JSON:
// unquoted keys are quoted, single-quoted strings become double-quoted, and
// comments and trailing commas are dropped.
//
// Only the constructs DEFAULT_SETTINGS uses are handled. Anything else is left
// as it stands, so json.Unmarshal — not this helper — rejects a literal the
// normaliser did not understand.
func tsObjectLiteralToJSON(t *testing.T, literal string) []byte {
	t.Helper()
	var out strings.Builder
	out.Grow(len(literal))
	for i := 0; i < len(literal); i++ {
		c := literal[i]
		switch {
		case c == '\'' || c == '"' || c == '`':
			value, next := tsString(t, literal, i)
			out.WriteString(value)
			i = next - 1
		case c == '/' && i+1 < len(literal) && literal[i+1] == '/':
			for i < len(literal) && literal[i] != '\n' {
				i++
			}
			out.WriteByte(' ')
		case c == '/' && i+1 < len(literal) && literal[i+1] == '*':
			end := strings.Index(literal[i+2:], "*/")
			if end < 0 {
				t.Fatalf("unterminated block comment in %s", literal)
			}
			i += end + 3
			out.WriteByte(' ')
		case c == ',':
			// A trailing comma is legal TypeScript and illegal JSON.
			j := i + 1
			for j < len(literal) && isTSSpace(literal[j]) {
				j++
			}
			if j < len(literal) && (literal[j] == '}' || literal[j] == ']') {
				continue
			}
			out.WriteByte(c)
		case isTSIdentStart(c):
			j := i
			for j < len(literal) && isTSIdentPart(literal[j]) {
				j++
			}
			word := literal[i:j]
			k := j
			for k < len(literal) && isTSSpace(literal[k]) {
				k++
			}
			if k < len(literal) && literal[k] == ':' {
				// An unquoted key: JSON wants it quoted.
				out.WriteByte('"')
				out.WriteString(word)
				out.WriteByte('"')
			} else {
				// true, false and null: the only bare words a JSON value allows.
				out.WriteString(word)
			}
			i = j - 1
		default:
			out.WriteByte(c)
		}
	}
	return []byte(out.String())
}

// tsString converts the string literal starting at literal[at] to its JSON form
// and returns it with the index just past the closing quote.
func tsString(t *testing.T, literal string, at int) (string, int) {
	t.Helper()
	quote := literal[at]
	var out strings.Builder
	out.WriteByte('"')
	for i := at + 1; i < len(literal); i++ {
		c := literal[i]
		switch {
		case c == '\\':
			if i+1 >= len(literal) {
				t.Fatalf("unterminated escape in %s", literal)
			}
			if literal[i+1] == '\'' {
				// `\'` is not a JSON escape; the apostrophe is plain there.
				out.WriteByte('\'')
			} else {
				out.WriteByte(c)
				out.WriteByte(literal[i+1])
			}
			i++
		case c == quote:
			out.WriteByte('"')
			return out.String(), i + 1
		case c == '"':
			out.WriteString(`\"`)
		default:
			out.WriteByte(c)
		}
	}
	t.Fatalf("unterminated string in %s", literal)
	return "", len(literal)
}

func isTSSpace(c byte) bool {
	return c == ' ' || c == '	' || c == '\n' || c == '\r'
}

func isTSIdentStart(c byte) bool {
	return c == '_' || c == '$' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isTSIdentPart(c byte) bool {
	return isTSIdentStart(c) || (c >= '0' && c <= '9')
}

// TestSyncStrategyAlwaysServesThePiecewiseBlock pins the settings-side wire
// shape, which is deliberately the opposite of the report's: the section is the
// document the operator edits, so the UI is served the block (on, since #329, at
// the documented numbers) even on a fresh install, while a report omits it for a
// job that never ran it (analyze.Strategy's omitzero).
func TestSyncStrategyAlwaysServesThePiecewiseBlock(t *testing.T) {
	raw, err := json.Marshal(Defaults("")[KeySyncStrategy])
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	block, ok := fields["piecewise"]
	if !ok {
		t.Fatalf("the served section has no piecewise block: %s", raw)
	}
	var policy analyze.PiecewisePolicy
	if err := json.Unmarshal(block, &policy); err != nil {
		t.Fatalf("piecewise block is not a policy: %v (%s)", err, block)
	}
	if want := Preset(analyze.PresetMaximumAccuracy).Piecewise; policy != want {
		t.Fatalf("served piecewise = %+v, want the shipped section's %+v", policy, want)
	}
	if !policy.Enabled {
		t.Fatal("the served block is off: the shipped fresh-install section enables it")
	}
}

// TestSyncStrategyPiecewiseRoundTrip: a section the operator switched on comes
// back switched on, with its numbers, and the preset label follows the section.
func TestSyncStrategyPiecewiseRoundTrip(t *testing.T) {
	blob := `{"preset":"maximum_accuracy","techniques":[` +
		`{"id":"waveform","enabled":true,"when":"always","min_confidence":0.1,"min_match_z":5,"z_gate":true},` +
		`{"id":"mfcc","enabled":true,"when":"below_confidence","min_confidence":0.15,"min_match_z":0,"z_gate":false}],` +
		`"piecewise":{"enabled":true,"step_sec":60,"window_sec":60,"split_penalty_ms":400,"min_segment_sec":180,"max_segments":6}}`
	stored := decode[StrategyOptions](t, []byte(blob))
	if err := validateStrategy(&stored); err != nil {
		t.Fatalf("validateStrategy: %v", err)
	}
	want := analyze.PiecewisePolicy{
		Enabled: true, StepSec: 60, WindowSec: 60,
		SplitPenaltyMS: 400, MinSegmentSec: 180, MaxSegments: 6,
	}
	if stored.Piecewise != want {
		t.Fatalf("stored piecewise = %+v, want %+v", stored.Piecewise, want)
	}
	// A tuned block is an edit like any other, so the label is `custom`: no
	// preset is silently promoted to a different one, and #329 makes
	// maximum_accuracy's own block the documented numbers with segmentation on.
	if stored.Preset != analyze.PresetCustom {
		t.Fatalf("preset = %q, want %q: a section with a tuned segmentation block is not any preset",
			stored.Preset, analyze.PresetCustom)
	}

	// Restoring the preset's own block — the documented numbers, still on since
	// #329 — makes the section the canonical `maximum_accuracy` one, piecewise
	// block included: [Preset] ships `piecewise` switched on at those numbers,
	// so a body that restores only the techniques is legitimately `custom`
	// (asserted above), and one that restores both is `maximum_accuracy`. The
	// label is posted with it because the server never promotes a section: a
	// body still labelled `custom` stays `custom`, which is what makes an edit
	// visible.
	back := stored
	back.Preset = analyze.PresetMaximumAccuracy
	back.Piecewise = Preset(analyze.PresetMaximumAccuracy).Piecewise
	if err := validateStrategy(&back); err != nil {
		t.Fatalf("validateStrategy: %v", err)
	}
	// Like with like: the restored section is field-for-field the preset's own
	// section, which is the only thing a label is allowed to name.
	if want := Preset(analyze.PresetMaximumAccuracy); !sameStrategy(analyze.Strategy(back), want) {
		t.Fatalf("restored section = %+v, want the canonical %+v", back, want)
	}
	if back.Preset != analyze.PresetMaximumAccuracy {
		t.Fatalf("preset = %q, want %q once the block is back at the default",
			back.Preset, analyze.PresetMaximumAccuracy)
	}
}

// TestSyncStrategyAbsentPiecewiseMaterialises: a row written before #84 has no
// `piecewise` key. Nothing is invented beyond the documented default, and the
// section is stored with the numbers written out — which is what D1 means by
// "no migration". Pre-#84 rows keep the legacy reading, so the absent block
// still reads off: the shipped default is seeded on a fresh database, never
// materialised for an old row.
func TestSyncStrategyAbsentPiecewiseMaterialises(t *testing.T) {
	blob := `{"preset":"balanced","techniques":[` +
		`{"id":"waveform","enabled":true,"when":"always","min_confidence":0.1,"min_match_z":5,"z_gate":true}]}`
	stored := decode[StrategyOptions](t, []byte(blob))
	if err := validateStrategy(&stored); err != nil {
		t.Fatalf("validateStrategy: %v", err)
	}
	if want := analyze.DefaultPiecewisePolicy(); stored.Piecewise != want {
		t.Fatalf("piecewise = %+v, want the documented default %+v", stored.Piecewise, want)
	}
	if stored.Piecewise.Enabled {
		t.Fatal("an absent block came back enabled: a pre-#84 row keeps the legacy off reading")
	}
	if stored.Preset != analyze.PresetBalanced {
		t.Fatalf("preset = %q, want %q", stored.Preset, analyze.PresetBalanced)
	}
}

// TestSyncStrategyPiecewiseRangesRejected: the ranges are enforced on the way in,
// with the section key prefix the settings API returns.
func TestSyncStrategyPiecewiseRangesRejected(t *testing.T) {
	cases := []struct {
		name   string
		block  string
		wantIn string
	}{
		{"step", `{"enabled":true,"step_sec":5}`, "piecewise.step_sec must be 15..300"},
		{"window", `{"enabled":true,"step_sec":45,"window_sec":19}`, "piecewise.window_sec must be 20..190"},
		{"overlap", `{"enabled":true,"step_sec":20,"window_sec":60}`, "piecewise.window_sec must be at most twice step_sec"},
		{"penalty", `{"enabled":true,"split_penalty_ms":10}`, "piecewise.split_penalty_ms must be 50..5000"},
		{"segment", `{"enabled":true,"min_segment_sec":10}`, "piecewise.min_segment_sec must be 30..3600"},
		{"count", `{"enabled":true,"max_segments":1}`, "piecewise.max_segments must be 2..40"},
		{"search bound", `{"enabled":true,"step_sec":90,"window_sec":180}`, "when piecewise is enabled"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			blob := `{"preset":"custom","techniques":[` +
				`{"id":"waveform","enabled":true,"when":"always","min_confidence":0.1,"min_match_z":5,"z_gate":true}],` +
				`"piecewise":` + tc.block + `}`
			stored := decode[StrategyOptions](t, []byte(blob))
			err := validateStrategy(&stored)
			if err == nil {
				t.Fatalf("validateStrategy(%s) = nil, want an error", tc.block)
			}
			if !strings.Contains(err.Error(), tc.wantIn) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.wantIn)
			}
			if !strings.Contains(err.Error(), KeySyncStrategy) {
				t.Fatalf("error = %v, want it prefixed with %q", err, KeySyncStrategy)
			}
		})
	}
}

// TestVaultNamingDefaultsRenderTheDocumentedPaths pins the seeded patterns and
// the fact that the retired season folder is gone from the shipped defaults.
func TestVaultNamingDefaultsRenderTheDocumentedPaths(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	raw, ok, err := s.Get(ctx, KeyVaultNaming)
	if err != nil || !ok {
		t.Fatalf("Get(%s) = (ok=%v, err=%v)", KeyVaultNaming, ok, err)
	}
	section := decode[VaultNaming](t, raw)
	if section.MovieTemplate != DefaultMovieTemplate ||
		section.EpisodeTemplate != DefaultEpisodeTemplate {
		t.Fatalf("seeded section = %+v", section)
	}
	if strings.Contains(strings.ToLower(string(raw)), "season_folder") {
		t.Fatalf("seeded section still carries season_folder: %s", raw)
	}

	movieTmpl, err := naming.Parse(section.MovieTemplate)
	if err != nil {
		t.Fatalf("Parse(movie_template): %v", err)
	}
	movie := naming.Track{
		Title: "Spirited Away", Year: 2001, Variant: "dubbing", Codec: "eac3",
		Channels: "5.1", LangISO2: "pl",
	}
	stem, err := movieTmpl.Render(movie)
	if err != nil {
		t.Fatalf("render movie: %v", err)
	}
	moviePath := naming.VaultPath("/vault/Spirited Away (2001)", movie, stem)
	if want := "/vault/Spirited Away (2001)/Spirited Away (2001) [Dubbing EAC3 5.1].pl.mka"; moviePath != want {
		t.Fatalf("movie path = %q, want %q", moviePath, want)
	}

	episodeTmpl, err := naming.Parse(section.EpisodeTemplate)
	if err != nil {
		t.Fatalf("Parse(episode_template): %v", err)
	}
	episode := naming.Track{
		Title: "The Office", Year: 2005, Season: 2, Episode: 3,
		EpisodeTitle: "Office Olympics", Variant: "lektor", Codec: "eac3",
		Channels: "2.0", LangISO2: "pl",
	}
	stem, err = episodeTmpl.Render(episode)
	if err != nil {
		t.Fatalf("render episode: %v", err)
	}
	// The folder comes from the arr library now (P3), so the naming template
	// only supplies the stem even for an episode.
	episodePath := naming.VaultPath("/vault/The Office (2005)", episode, stem)
	want := "/vault/The Office (2005)/The Office - S02E03 - Office Olympics [Lektor EAC3 2.0].pl.mka"
	if episodePath != want {
		t.Fatalf("episode path = %q, want %q", episodePath, want)
	}
}

// TestVaultNamingDefaultsOmitRetiredSeasonFolder covers the first half of the
// retirement: a fresh install has no season_folder key anywhere.
func TestVaultNamingDefaultsOmitRetiredSeasonFolder(t *testing.T) {
	blob, err := json.Marshal(Defaults(t.TempDir())[KeyVaultNaming])
	if err != nil {
		t.Fatalf("marshal defaults: %v", err)
	}
	if strings.Contains(strings.ToLower(string(blob)), "season_folder") {
		t.Fatalf("defaults still carry season_folder: %s", blob)
	}
}

// TestVaultNamingRejectsLanguageTemplate is acceptance criterion 2: the settings
// write is the gate that refuses {Language}, at the same place every other
// invalid section is refused, and the stored row is untouched.
func TestVaultNamingRejectsLanguageTemplate(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	before, _, err := s.Get(ctx, KeyVaultNaming)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	bad := `{"movie_template":"{Title} ({Year}) {Language}","episode_template":"` +
		DefaultEpisodeTemplate + `"}`
	err = s.Set(ctx, KeyVaultNaming, json.RawMessage(bad))
	if err == nil {
		t.Fatal("a {Language} pattern was accepted")
	}
	if !errors.Is(err, ErrInvalidValue) {
		t.Fatalf("error = %v, want ErrInvalidValue", err)
	}
	if !strings.Contains(err.Error(), KeyVaultNaming) || !strings.Contains(err.Error(), "{Language}") {
		t.Fatalf("error = %v, want it to name the section and the token", err)
	}

	after, _, err := s.Get(ctx, KeyVaultNaming)
	if err != nil {
		t.Fatalf("Get after refusal: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("stored section changed to %s after a refused write", after)
	}
}

// TestVaultNamingRejectsPathTemplate pins #534's narrowed rule at the settings
// write gate: a pattern whose text is a path shape is refused with the section
// and field named, and the stored row is untouched. A separator is refused
// anywhere; only a *whole-template* "." / ".." is a path shape, so literal
// punctuation such as "{Title}..{Year}" still saves.
func TestVaultNamingRejectsPathTemplate(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	before, _, err := s.Get(ctx, KeyVaultNaming)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	for _, field := range []string{"movie_template", "episode_template"} {
		for _, shape := range []string{
			"{Title}/../../etc/x",
			`{Title}\x`,
			"/absolute/{Title}",
			`\\server\share\{Title}`,
			`C:\{Title}`,
			"..",
			".",
		} {
			t.Run(field+"/"+shape, func(t *testing.T) {
				section := VaultNaming{
					MovieTemplate:   DefaultMovieTemplate,
					EpisodeTemplate: DefaultEpisodeTemplate,
				}
				if field == "movie_template" {
					section.MovieTemplate = shape
				} else {
					section.EpisodeTemplate = shape
				}
				raw, err := json.Marshal(section)
				if err != nil {
					t.Fatalf("marshal: %v", err)
				}
				err = s.Set(ctx, KeyVaultNaming, raw)
				if err == nil {
					t.Fatalf("Set(%s=%q) = nil, want a refusal", field, shape)
				}
				if !errors.Is(err, ErrInvalidValue) {
					t.Fatalf("error = %v, want ErrInvalidValue", err)
				}
				for _, want := range []string{KeyVaultNaming, field, "file name, not a path"} {
					if !strings.Contains(err.Error(), want) {
						t.Fatalf("error = %v, want it to contain %q", err, want)
					}
				}
			})
		}
	}

	// A refusal leaves the stored section byte-for-byte untouched.
	after, _, err := s.Get(ctx, KeyVaultNaming)
	if err != nil {
		t.Fatalf("Get after refusals: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("stored section changed to %s after a refused write", after)
	}

	// Literal dot punctuation is not a path component and still saves.
	for _, field := range []string{"movie_template", "episode_template"} {
		for _, good := range []string{"{Title}..{Year}", "{Title}..."} {
			section := VaultNaming{
				MovieTemplate:   DefaultMovieTemplate,
				EpisodeTemplate: DefaultEpisodeTemplate,
			}
			if field == "movie_template" {
				section.MovieTemplate = good
			} else {
				section.EpisodeTemplate = good
			}
			raw, err := json.Marshal(section)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if err := s.Set(ctx, KeyVaultNaming, raw); err != nil {
				t.Fatalf("Set(%s=%q) = %v, want it accepted", field, good, err)
			}
		}
	}
}

// TestVaultNamingServesLegacyPathTemplate is the issue's "GET must not fail"
// criterion: validation is on write, so a stored path-shaped template is still
// served by Get, All and Export, and it never blocks a later save elsewhere.
func TestVaultNamingServesLegacyPathTemplate(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	legacyRaw, err := json.Marshal(VaultNaming{
		MovieTemplate:   "{Title}/../../etc/x",
		EpisodeTemplate: DefaultEpisodeTemplate,
	})
	if err != nil {
		t.Fatalf("marshal legacy: %v", err)
	}
	legacy := string(legacyRaw)
	if _, err := s.db.ExecContext(ctx, `UPDATE settings SET value = ? WHERE key = ?`, legacy, KeyVaultNaming); err != nil {
		t.Fatalf("write legacy row: %v", err)
	}

	served, ok, err := s.Get(ctx, KeyVaultNaming)
	if err != nil || !ok {
		t.Fatalf("Get = %v ok=%v, want a legacy row served", err, ok)
	}
	if got := decode[VaultNaming](t, served); got.MovieTemplate != "{Title}/../../etc/x" {
		t.Fatalf("served movie_template = %q, want the stored legacy value", got.MovieTemplate)
	}

	all, err := s.All(ctx)
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	if got := decode[VaultNaming](t, all[KeyVaultNaming]); got.MovieTemplate != "{Title}/../../etc/x" {
		t.Fatalf("All movie_template = %q, want the stored legacy value", got.MovieTemplate)
	}

	exp, err := s.Export(ctx)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if got := decode[VaultNaming](t, exp.Settings[KeyVaultNaming]); got.MovieTemplate != "{Title}/../../etc/x" {
		t.Fatalf("Export movie_template = %q, want the stored legacy value", got.MovieTemplate)
	}

	// A later valid write to a different key is not blocked by the legacy row.
	if err := s.Set(ctx, KeyVaultOptions, json.RawMessage(`{"compress_references":true}`)); err != nil {
		t.Fatalf("Set(other key) = %v, want the legacy naming row not to block it", err)
	}

	// Serving the legacy template does not migrate or delete it.
	var stored string
	if err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, KeyVaultNaming).Scan(&stored); err != nil {
		t.Fatalf("read stored row: %v", err)
	}
	if stored != legacy {
		t.Fatalf("stored row = %s, want it untouched at %s", stored, legacy)
	}
}

func TestVaultNamingRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	body := `{"movie_template":"{Title} ({Year})","episode_template":"` +
		DefaultEpisodeTemplate + `"}`
	if err := s.Set(ctx, KeyVaultNaming, json.RawMessage(body)); err != nil {
		t.Fatalf("Set: %v", err)
	}
	raw, _, err := s.Get(ctx, KeyVaultNaming)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	got := decode[VaultNaming](t, raw)
	if got.MovieTemplate != "{Title} ({Year})" {
		t.Fatalf("movie_template = %q", got.MovieTemplate)
	}
	if got.EpisodeTemplate != DefaultEpisodeTemplate {
		t.Fatalf("episode_template = %q", got.EpisodeTemplate)
	}
}

// TestVaultOptionsRoundTrip pins the opt-in compression toggle: it seeds false,
// a save of true is served back, and the section stays strict (an unknown field
// and a non-bool value are refused, leaving the row untouched).
func TestVaultOptionsRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	if got := decode[VaultOptions](t, mustGet(t, s, ctx, KeyVaultOptions)); got.CompressReferences {
		t.Fatalf("seeded compress_references = true, want false")
	}

	if err := s.Set(ctx, KeyVaultOptions, json.RawMessage(`{"compress_references":true}`)); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if got := decode[VaultOptions](t, mustGet(t, s, ctx, KeyVaultOptions)); !got.CompressReferences {
		t.Fatal("served compress_references = false after setting it true")
	}

	for _, bad := range []string{
		`{"compress_references":true,"quality":"opus"}`,
		`{"compress_references":"yes"}`,
	} {
		if err := s.Set(ctx, KeyVaultOptions, json.RawMessage(bad)); err == nil {
			t.Errorf("Set(%s) accepted an invalid section", bad)
		}
	}
	if got := decode[VaultOptions](t, mustGet(t, s, ctx, KeyVaultOptions)); !got.CompressReferences {
		t.Fatal("a refused write changed the stored value")
	}
}

// TestVaultNamingRetiredSeasonFolder covers the stored-row half of the
// retirement: a row written before the setting was deleted still loads, but the
// key is dropped before the API serves it and the stored bytes stay untouched.
// A save that still carries it is refused naming season_folder.
func TestVaultNamingRetiredSeasonFolder(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	legacy := `{"movie_template":"` + DefaultMovieTemplate + `","episode_template":"` +
		DefaultEpisodeTemplate + `","season_folder":"Season {Season:00}"}`
	if _, err := s.db.ExecContext(ctx, `UPDATE settings SET value = ? WHERE key = ?`, legacy, KeyVaultNaming); err != nil {
		t.Fatalf("write legacy row: %v", err)
	}

	served, ok, err := s.Get(ctx, KeyVaultNaming)
	if err != nil || !ok {
		t.Fatalf("Get = %v ok=%v", err, ok)
	}
	if strings.Contains(strings.ToLower(string(served)), "season_folder") {
		t.Errorf("served %s still exposes season_folder: %s", KeyVaultNaming, served)
	}
	if got := decode[VaultNaming](t, served); got.MovieTemplate != DefaultMovieTemplate {
		t.Errorf("served section = %+v", got)
	}

	all, err := s.All(ctx)
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	if strings.Contains(strings.ToLower(string(all[KeyVaultNaming])), "season_folder") {
		t.Errorf("All still exposes season_folder: %s", all[KeyVaultNaming])
	}

	exp, err := s.Export(ctx)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if strings.Contains(strings.ToLower(string(exp.Settings[KeyVaultNaming])), "season_folder") {
		t.Errorf("Export still exposes season_folder: %s", exp.Settings[KeyVaultNaming])
	}

	var stored string
	if err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, KeyVaultNaming).Scan(&stored); err != nil {
		t.Fatalf("read stored row: %v", err)
	}
	if stored != legacy {
		t.Errorf("stored row = %s, want it untouched at %s", stored, legacy)
	}

	err = s.Set(ctx, KeyVaultNaming, json.RawMessage(legacy))
	if err == nil {
		t.Fatal("Set accepted the retired season_folder field")
	}
	if !errors.Is(err, ErrInvalidValue) {
		t.Errorf("error = %v, want ErrInvalidValue", err)
	}
	if !strings.Contains(err.Error(), "season_folder") {
		t.Errorf("Set error %q should name season_folder", err)
	}
}

// TestVaultNamingRetiredSeasonFolderCaseInsensitive pins the encoding/json
// trap: keys match struct fields case-insensitively, so a stored row spelling
// Season_Folder would slip past an exact lookup and be served raw. No letter
// case may survive.
func TestVaultNamingRetiredSeasonFolderCaseInsensitive(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	for _, variant := range []string{"Season_Folder", "SEASON_FOLDER", "season_Folder"} {
		legacy := `{"movie_template":"` + DefaultMovieTemplate + `","episode_template":"` +
			DefaultEpisodeTemplate + `","` + variant + `":"Season {Season:00}"}`
		if _, err := s.db.ExecContext(ctx, `UPDATE settings SET value = ? WHERE key = ?`, legacy, KeyVaultNaming); err != nil {
			t.Fatalf("write legacy row: %v", err)
		}

		served, ok, err := s.Get(ctx, KeyVaultNaming)
		if err != nil || !ok {
			t.Fatalf("%s: Get = %v ok=%v", variant, err, ok)
		}
		if strings.Contains(strings.ToLower(string(served)), "season_folder") {
			t.Errorf("%s: served row still exposes the retired key: %s", variant, served)
		}
		if got := decode[VaultNaming](t, served); got.MovieTemplate != DefaultMovieTemplate {
			t.Errorf("%s: served section = %+v", variant, got)
		}
	}
}

// TestGetWithUpdatedAt pins the read that ADR-0026's auto-approve boundary
// needs: the section's bytes and the second it was last written, so a caller can
// tell a posture that took effect now from one that was already in force.
func TestGetWithUpdatedAt(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)

	// A missing row is a real absence: no value, no time, no guess.
	if raw, at, ok, err := s.GetWithUpdatedAt(ctx, KeyWatchOptions); err != nil || ok || raw != nil || !at.IsZero() {
		t.Fatalf("missing row = (%q, %v, ok=%v, err=%v), want nil/zero/false/nil", raw, at, ok, err)
	}

	// A missing row for an unknown key is a caller bug, not an absence.
	if _, _, _, err := s.GetWithUpdatedAt(ctx, "not.a.section"); !errors.Is(err, ErrUnknownKey) {
		t.Fatalf("unknown key err = %v, want ErrUnknownKey", err)
	}

	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	body, err := json.Marshal(WatchOptions{
		ScanIntervalSec:           60,
		StabilityCheckIntervalSec: 4,
		ProcessMode:               WatchProcessAutomatic,
	})
	if err != nil {
		t.Fatalf("marshal watch options: %v", err)
	}
	before := time.Now().UTC().Add(-time.Second)
	if err := s.Set(ctx, KeyWatchOptions, body); err != nil {
		t.Fatalf("Set: %v", err)
	}
	raw, at, ok, err := s.GetWithUpdatedAt(ctx, KeyWatchOptions)
	if err != nil || !ok {
		t.Fatalf("GetWithUpdatedAt = ok=%v err=%v", ok, err)
	}
	if got := decode[WatchOptions](t, raw); got.ProcessMode != WatchProcessAutomatic {
		t.Errorf("value = %+v, want the value just written", got)
	}
	if at.IsZero() || at.Before(before) || at.After(time.Now().UTC().Add(time.Second)) {
		t.Errorf("updated_at = %v, want the moment of the write", at)
	}

	// The timestamp is the row's own, not the process clock: it round-trips the
	// stored column (the driver may hand DATETIME back as RFC 3339 text).
	var stored string
	if err := s.db.QueryRowContext(ctx,
		`SELECT updated_at FROM settings WHERE key = ?`, KeyWatchOptions).Scan(&stored); err != nil {
		t.Fatalf("read stored timestamp: %v", err)
	}
	parsed, ok := store.ParseTimestamp(stored)
	if !ok || !parsed.Equal(at) {
		t.Errorf("stored updated_at = %q (parsed %v), read %v", stored, parsed, at)
	}
}

// TestNilStoreGetReportsUnavailable pins #191.1: a nil *Store satisfies an
// interface (a typed nil, exactly what a caller passes when the pointer is
// nil), so the panic must be stopped in Get itself rather than in every caller.
func TestNilStoreGetReportsUnavailable(t *testing.T) {
	ctx := context.Background()
	var untyped *Store
	for name, s := range map[string]*Store{
		"nil receiver":        untyped,
		"nil database handle": {},
	} {
		raw, ok, err := s.Get(ctx, KeyStoragePaths)
		if !errors.Is(err, ErrStoreUnavailable) {
			t.Errorf("%s: err = %v, want ErrStoreUnavailable", name, err)
		}
		if ok || raw != nil {
			t.Errorf("%s: Get = %q ok=%v, want nil/false", name, raw, ok)
		}
	}

	// The guard must not change a healthy store's answer.
	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	raw, ok, err := s.Get(ctx, KeyStoragePaths)
	if err != nil || !ok || len(raw) == 0 {
		t.Fatalf("seeded Get = %q ok=%v err=%v", raw, ok, err)
	}
}

func TestVaultNamingRejectsUnknownField(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	body := `{"movie_template":"` + DefaultMovieTemplate + `","episode_template":"` +
		DefaultEpisodeTemplate + `","language":"pl"}`
	if err := s.Set(ctx, KeyVaultNaming, json.RawMessage(body)); err == nil {
		t.Fatal("an unknown field was accepted")
	}
}

// A session override is validated by the same code path as a saved setting:
// the two sync sections pass, and everything outside the closed writer surface
// (an unknown key, a protected key, an invalid value, a non-object) is refused
// with the section named.
func TestNormalizeSection(t *testing.T) {
	defaults, err := json.Marshal(Defaults("")[KeySyncDefaults])
	if err != nil {
		t.Fatalf("marshal default sync.defaults: %v", err)
	}
	strategy := `{"preset":"balanced","techniques":[{"id":"waveform","enabled":true,"when":"always","min_confidence":0.1,"min_match_z":5}]}`

	for _, tc := range []struct {
		name string
		key  string
		raw  string
	}{
		{"sync.strategy", KeySyncStrategy, strategy},
		{"sync.defaults", KeySyncDefaults, string(defaults)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NormalizeSection(tc.key, json.RawMessage(tc.raw))
			if err != nil {
				t.Fatalf("NormalizeSection(%s) = %v, want canonical JSON", tc.key, err)
			}
			if !strings.Contains(got, `"preset"`) && !strings.Contains(got, `"max_offset_sec"`) {
				t.Errorf("NormalizeSection(%s) = %s, want the section fields", tc.key, got)
			}
		})
	}

	if _, err := NormalizeSection("sync.nope", json.RawMessage(`{}`)); !errors.Is(err, ErrUnknownKey) {
		t.Errorf("unknown section = %v, want ErrUnknownKey", err)
	}
	if _, err := NormalizeSection("auth.session_key", json.RawMessage(`{}`)); !errors.Is(err, ErrProtectedKey) {
		t.Errorf("protected section = %v, want ErrProtectedKey", err)
	}
	bad := `{"max_offset_sec":180,"checkpoint_positions_pct":[10,25],"checkpoint_window_sec":150,"preview_positions_pct":[10,25],"parallel_checkpoints":0}`
	if _, err := NormalizeSection(KeySyncDefaults, json.RawMessage(bad)); !errors.Is(err, ErrInvalidValue) ||
		!strings.Contains(err.Error(), "parallel_checkpoints") {
		t.Errorf("invalid section = %v, want ErrInvalidValue naming parallel_checkpoints", err)
	}
	if _, err := NormalizeSection(KeySyncDefaults, json.RawMessage(`[1]`)); !errors.Is(err, ErrInvalidValue) {
		t.Errorf("non-object section = %v, want ErrInvalidValue", err)
	}
}

// DiffSection names leaves, not whole sections: a scalar is its own path, a
// nested object recurses, and an array is one decision. An equal section
// returns nothing, which is what drops a no-op override.
func TestDiffSection(t *testing.T) {
	automatic := json.RawMessage(`{"max_offset_sec":180,"checkpoint_positions_pct":[10,25,40],"piecewise":{"enabled":false,"step_sec":2}}`)

	scalar, err := DiffSection("sync.defaults", json.RawMessage(`{"max_offset_sec":120,"checkpoint_positions_pct":[10,25,40],"piecewise":{"enabled":false,"step_sec":2}}`), automatic)
	if err != nil {
		t.Fatalf("DiffSection scalar: %v", err)
	}
	if want := []string{"sync.defaults.max_offset_sec"}; !reflect.DeepEqual(scalar, want) {
		t.Errorf("scalar diff = %v, want %v", scalar, want)
	}

	nested, err := DiffSection("sync.defaults", json.RawMessage(`{"max_offset_sec":180,"checkpoint_positions_pct":[10,25,40],"piecewise":{"enabled":true,"step_sec":2}}`), automatic)
	if err != nil {
		t.Fatalf("DiffSection nested: %v", err)
	}
	if want := []string{"sync.defaults.piecewise.enabled"}; !reflect.DeepEqual(nested, want) {
		t.Errorf("nested diff = %v, want %v", nested, want)
	}

	// A nested object on only one side is still a subtree, not a leaf: omitzero
	// drops the whole piecewise block from an automatic section, and naming the
	// parent would claim a field the stored wrapper cannot show.
	blockOnlyInOverride, err := DiffSection("sync.defaults", automatic, json.RawMessage(`{"max_offset_sec":180,"checkpoint_positions_pct":[10,25,40]}`))
	if err != nil {
		t.Fatalf("DiffSection one-sided block: %v", err)
	}
	if want := []string{"sync.defaults.piecewise.enabled", "sync.defaults.piecewise.step_sec"}; !reflect.DeepEqual(blockOnlyInOverride, want) {
		t.Errorf("one-sided block diff = %v, want %v", blockOnlyInOverride, want)
	}

	array, err := DiffSection("sync.defaults", json.RawMessage(`{"max_offset_sec":180,"checkpoint_positions_pct":[10,25,50],"piecewise":{"enabled":false,"step_sec":2}}`), automatic)
	if err != nil {
		t.Fatalf("DiffSection array: %v", err)
	}
	if want := []string{"sync.defaults.checkpoint_positions_pct"}; !reflect.DeepEqual(array, want) {
		t.Errorf("array diff = %v, want %v", array, want)
	}

	equal, err := DiffSection("sync.defaults", automatic, automatic)
	if err != nil {
		t.Fatalf("DiffSection equal: %v", err)
	}
	if len(equal) != 0 {
		t.Errorf("equal sections diff = %v, want none", equal)
	}
}

// SecurityOptions.trusted_proxies is the only trust anchor for
// X-Forwarded-For, so the stored form has to be predictable: a seeded install
// serves [] (not null), bare addresses become single-host networks, CIDRs are
// canonicalised, and duplicates collapse without reordering what the operator
// typed.
func TestSecurityOptionsTrustedProxiesDefaultsAndNormalisation(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}

	seeded := string(mustGet(t, s, ctx, KeySecurityOptions))
	if !strings.Contains(seeded, `"trusted_proxies":[]`) {
		t.Fatalf("seeded security.options = %s, want trusted_proxies:[]", seeded)
	}
	if got := decode[SecurityOptions](t, mustGet(t, s, ctx, KeySecurityOptions)); got.TrustedProxies == nil {
		t.Fatal("seeded trusted_proxies decoded to nil, want an empty slice")
	}

	t.Run("canonical order and dedupe", func(t *testing.T) {
		body := `{"trusted_proxies":["192.0.2.5","2001:db8::1","2001:db8::/32","192.0.2.5/24","192.0.2.5"]}`
		if err := s.Set(ctx, KeySecurityOptions, json.RawMessage(body)); err != nil {
			t.Fatalf("Set: %v", err)
		}
		got := decode[SecurityOptions](t, mustGet(t, s, ctx, KeySecurityOptions)).TrustedProxies
		want := []string{"192.0.2.5/32", "2001:db8::1/128", "2001:db8::/32", "192.0.2.0/24"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("trusted_proxies = %v, want %v", got, want)
		}
	})

	// An absent field and a JSON null both mean "trust nothing", which must
	// land as [] so the served JSON never has a null to special-case.
	t.Run("empty absent and null normalise to the empty list", func(t *testing.T) {
		for _, body := range []string{
			`{"trusted_proxies":[]}`,
			`{"allow_force_tag_override":true}`,
			`{"trusted_proxies":null}`,
		} {
			if err := s.Set(ctx, KeySecurityOptions, json.RawMessage(body)); err != nil {
				t.Fatalf("Set(%s): %v", body, err)
			}
			raw := mustGet(t, s, ctx, KeySecurityOptions)
			if !strings.Contains(string(raw), `"trusted_proxies":[]`) {
				t.Errorf("Set(%s) served %s, want trusted_proxies:[]", body, raw)
			}
		}
	})

	// 0.0.0.0/0 and ::/0 are legal CIDRs; rejecting them is an ADR/deployment
	// decision, not a parser one.
	t.Run("wildcards are syntactically valid", func(t *testing.T) {
		body := `{"trusted_proxies":["0.0.0.0/0","::/0"]}`
		if err := s.Set(ctx, KeySecurityOptions, json.RawMessage(body)); err != nil {
			t.Fatalf("Set(%s): %v", body, err)
		}
		got := decode[SecurityOptions](t, mustGet(t, s, ctx, KeySecurityOptions)).TrustedProxies
		want := []string{"0.0.0.0/0", "::/0"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("trusted_proxies = %v, want %v", got, want)
		}
	})
}

// A malformed entry must be refused before anything is stored: accepting one
// silently would either trust nothing (safe but invisible) or trust a wider
// network than the operator believes.
func TestSecurityOptionsTrustedProxiesValidationTable(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	before := string(mustGet(t, s, ctx, KeySecurityOptions))

	for _, bad := range []string{
		"foo",
		"192.0.2.0/33",
		"2001:db8::/129",
		"",
		"192.0.2.1:8080",
		"example.com",
	} {
		body, err := json.Marshal(SecurityOptions{TrustedProxies: []string{bad}})
		if err != nil {
			t.Fatalf("marshal %q: %v", bad, err)
		}
		err = s.Set(ctx, KeySecurityOptions, body)
		if err == nil {
			t.Errorf("Set(trusted_proxies=[%q]) accepted a malformed entry", bad)
			continue
		}
		if !errors.Is(err, ErrInvalidValue) {
			t.Errorf("Set(%q) error = %v, want ErrInvalidValue", bad, err)
		}
		for _, want := range []string{"security.options", "trusted_proxies", fmt.Sprintf("%q", bad)} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("Set(%q) error %q should name %s", bad, err, want)
			}
		}
		if after := string(mustGet(t, s, ctx, KeySecurityOptions)); after != before {
			t.Errorf("Set(%q) changed the stored row: %s, want %s", bad, after, before)
		}
	}

	// The empty list is the shipped default and stays writable.
	if err := s.Set(ctx, KeySecurityOptions, json.RawMessage(`{"trusted_proxies":[]}`)); err != nil {
		t.Fatalf("Set(empty trusted_proxies): %v", err)
	}
	if got := decode[SecurityOptions](t, mustGet(t, s, ctx, KeySecurityOptions)).TrustedProxies; len(got) != 0 {
		t.Errorf("trusted_proxies = %v, want empty", got)
	}
}

// Export and import need no trusted-proxy code: Export re-serves the section
// and import is a normal Apply. This pins that the field survives both.
func TestSecurityOptionsTrustedProxiesRoundTripAndExport(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	body := `{"allow_force_tag_override":true,"trusted_proxies":["10.0.0.0/8","2001:db8::/32"]}`
	if err := s.Set(ctx, KeySecurityOptions, json.RawMessage(body)); err != nil {
		t.Fatalf("Set: %v", err)
	}
	want := []string{"10.0.0.0/8", "2001:db8::/32"}
	if got := decode[SecurityOptions](t, mustGet(t, s, ctx, KeySecurityOptions)); !reflect.DeepEqual(got.TrustedProxies, want) || !got.AllowForceTagOverride {
		t.Fatalf("served security.options = %+v, want %v with the override on", got, want)
	}

	exp, err := s.Export(ctx)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	exported, ok := exp.Settings[KeySecurityOptions]
	if !ok {
		t.Fatal("Export dropped security.options")
	}
	if !strings.Contains(string(exported), `"trusted_proxies":["10.0.0.0/8","2001:db8::/32"]`) {
		t.Errorf("exported security.options = %s, want the normalized array", exported)
	}

	// Import-shaped write: the exported section goes back in through Apply.
	if err := s.Apply(ctx, map[string]json.RawMessage{KeySecurityOptions: exported}); err != nil {
		t.Fatalf("Apply(exported section): %v", err)
	}
	if got := decode[SecurityOptions](t, mustGet(t, s, ctx, KeySecurityOptions)); !reflect.DeepEqual(got.TrustedProxies, want) {
		t.Errorf("after import trusted_proxies = %v, want %v", got.TrustedProxies, want)
	}
}

// A row stored before the field existed still serves an explicit empty list on
// Get/All/Export, and the legacy bytes stay untouched until the operator saves.
func TestSecurityOptionsLegacyRowServesEmptyTrustedProxies(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	legacy := `{"allow_force_tag_override":true}`
	if _, err := s.db.ExecContext(ctx, `UPDATE settings SET value = ? WHERE key = ?`, legacy, KeySecurityOptions); err != nil {
		t.Fatalf("write legacy row: %v", err)
	}

	served := mustGet(t, s, ctx, KeySecurityOptions)
	if !strings.Contains(string(served), `"trusted_proxies":[]`) {
		t.Errorf("served %s, want trusted_proxies:[]", served)
	}
	sec := decode[SecurityOptions](t, served)
	if sec.TrustedProxies == nil || len(sec.TrustedProxies) != 0 || !sec.AllowForceTagOverride {
		t.Errorf("served security.options = %+v, want an empty non-nil list and the stored override", sec)
	}

	all, err := s.All(ctx)
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	if !strings.Contains(string(all[KeySecurityOptions]), `"trusted_proxies":[]`) {
		t.Errorf("All serves %s, want trusted_proxies:[]", all[KeySecurityOptions])
	}
	exp, err := s.Export(ctx)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if !strings.Contains(string(exp.Settings[KeySecurityOptions]), `"trusted_proxies":[]`) {
		t.Errorf("Export serves %s, want trusted_proxies:[]", exp.Settings[KeySecurityOptions])
	}

	var stored string
	if err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, KeySecurityOptions).Scan(&stored); err != nil {
		t.Fatalf("read stored row: %v", err)
	}
	if stored != legacy {
		t.Errorf("stored row = %s, want it untouched at %s", stored, legacy)
	}

	// A write of the legacy payload is normalised on the way in.
	if err := s.Set(ctx, KeySecurityOptions, json.RawMessage(legacy)); err != nil {
		t.Fatalf("Set(legacy payload): %v", err)
	}
	if got := string(mustGet(t, s, ctx, KeySecurityOptions)); !strings.Contains(got, `"trusted_proxies":[]`) {
		t.Errorf("normalised write serves %s, want trusted_proxies:[]", got)
	}
}
