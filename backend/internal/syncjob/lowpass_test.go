package syncjob

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/analyze"
	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/reflang"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
	syncpkg "github.com/Subject412/dubarr/backend/internal/sync"
	"github.com/Subject412/dubarr/backend/internal/syncband"
)

// currentExpr is the shipped band's expression, resolved through the same
// allowlist the job uses.
func currentExpr(t *testing.T) string {
	t.Helper()
	expr, ok := syncband.Expr(syncband.Default)
	if !ok {
		t.Fatalf("syncband.Expr(%q) not found", syncband.Default)
	}
	return expr
}

// storeBand writes one sync.defaults row directly, the way a backup import or a
// hand edit can: the settings API's validation is deliberately bypassed.
func storeBand(t *testing.T, f *fixture, value string) {
	t.Helper()
	row := `{"lowpass_filter":"` + value + `"}`
	if _, err := f.db.DB.ExecContext(context.Background(),
		`INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`,
		settings.KeySyncDefaults, row); err != nil {
		t.Fatalf("insert sync.defaults %s: %v", row, err)
	}
}

// TestAnalysisPolicyLowpassBand is the fallback table: no settings service, the
// seeded default, a stored name and a row the API would have refused all resolve
// to a runnable band, from the same snapshot that produced the analyzer config.
func TestAnalysisPolicyLowpassBand(t *testing.T) {
	ctx := context.Background()
	wantExpr := currentExpr(t)

	t.Run("nil settings", func(t *testing.T) {
		_, _, name, expr, _ := (&Service{}).analysisPolicy(ctx, store.SyncJobRecord{})
		if name != syncband.Default || expr != wantExpr {
			t.Errorf("nil settings = %q/%q, want %q/%q", name, expr, syncband.Default, wantExpr)
		}
	})

	f := newFixture(t)
	if _, _, name, expr, _ := f.svc.analysisPolicy(ctx, store.SyncJobRecord{}); name != syncband.Default || expr != wantExpr {
		t.Errorf("seeded row = %q/%q, want %q/%q", name, expr, syncband.Default, wantExpr)
	}

	if expr, ok := syncband.Expr("bandreject_speech"); ok {
		// One row, one snapshot: the band and the windows both come from this
		// read, so a second read that disagreed could not slip between them.
		row := `{"lowpass_filter":"bandreject_speech","parallel_checkpoints":3}`
		if _, err := f.db.DB.ExecContext(ctx,
			`INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`,
			settings.KeySyncDefaults, row); err != nil {
			t.Fatalf("insert sync.defaults %s: %v", row, err)
		}
		_, cfg, name, got, _ := f.svc.analysisPolicy(ctx, store.SyncJobRecord{})
		if name != "bandreject_speech" || got != expr {
			t.Errorf("stored row = %q/%q, want bandreject_speech/%q", name, got, expr)
		}
		if cfg.ParallelCheckpoints != 3 {
			t.Errorf("stored row parallel_checkpoints = %d, want 3", cfg.ParallelCheckpoints)
		}
	}

	// A direct row can name anything; the job must run the shipped band rather
	// than hand ffmpeg an unknown expression or fail the decode.
	storeBand(t, f, "nope")
	if _, _, name, expr, _ := f.svc.analysisPolicy(ctx, store.SyncJobRecord{}); name != syncband.Default || expr != wantExpr {
		t.Errorf("unknown row = %q/%q, want %q/%q", name, expr, syncband.Default, wantExpr)
	}

	// A present empty value is accepted by the settings API as the compiled
	// default; this path must agree.
	storeBand(t, f, "")
	if _, _, name, expr, _ := f.svc.analysisPolicy(ctx, store.SyncJobRecord{}); name != syncband.Default || expr != wantExpr {
		t.Errorf("empty row = %q/%q, want %q/%q", name, expr, syncband.Default, wantExpr)
	}
}

// TestAnalysisFilterSelectsTheBand pins the one rule: the fallback runs the
// configured expression, and a same-language pair keeps the literal speech
// band whatever the setting says.
func TestAnalysisFilterSelectsTheBand(t *testing.T) {
	const candidate = "highpass=f=3000"
	if got := analysisFilter(reflang.LowpassFallback, candidate); got != candidate {
		t.Errorf("fallback filter = %q, want %q", got, candidate)
	}
	if got := analysisFilter(reflang.SameLangReference, candidate); got != "highpass=f=80,lowpass=f=3500" {
		t.Errorf("same-language filter = %q, want the fixed speech band", got)
	}
}

// fallbackFixture builds the Polish-only shape analysisInputs needs to reach
// Priority 3: a pl vault track, an eng-only target, and no shared language.
func fallbackFixture(t *testing.T) (*fixture, store.SyncJobRecord) {
	t.Helper()
	f := newFixture(t)
	dir := t.TempDir()
	target := filepath.Join(dir, "Movie.mkv")
	track := filepath.Join(dir, "track.pl.mka")
	for path, body := range map[string]string{target: "matroska", track: "pl"} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	mediaID := insertMedia(t, f.db)
	trackID := insertTrack(t, f.db.DB, mediaID, "group-lowpass", "pl", track)
	libID := insertLibrary(t, f.db.DB, target, "eligible", "eng")
	f.svc.probeTarget = func(_ context.Context, path string) (probe.MediaInfo, error) {
		return probe.MediaInfo{
			Path: path, Duration: 10 * time.Minute, StartTimeKnown: true,
			Tracks: []probe.AudioTrack{{
				Index: 0, Channels: 2, Codec: "pcm_s16le",
				Language: "eng", LanguageISO1: "en", LanguageISO2B: "eng",
				Duration: 10 * time.Minute, StartTimeKnown: true,
			}},
		}, nil
	}
	rec, err := f.db.CreateSyncJob(context.Background(), store.SyncJobCreate{
		VaultTrackID:         trackID,
		TargetLibraryCacheID: libID,
		TargetVideoPath:      target,
		TargetLangISO2:       "pl",
	})
	if err != nil {
		t.Fatalf("create job: %v", err)
	}
	return f, rec
}

// TestAnalysisInputsFallbackCarriesTheSetting: a stored band reaches both the
// expression the decodes run and the name the report echoes.
func TestAnalysisInputsFallbackCarriesTheSetting(t *testing.T) {
	f, rec := fallbackFixture(t)
	storeBand(t, f, "bandreject_speech")

	in, err := f.svc.analysisInputs(context.Background(), rec, false)
	if err != nil {
		t.Fatalf("analysisInputs: %v", err)
	}
	if in.pair.Method != reflang.LowpassFallback {
		t.Fatalf("pair method = %q, want %q", in.pair.Method, reflang.LowpassFallback)
	}
	wantExpr, ok := syncband.Expr("bandreject_speech")
	if !ok {
		t.Fatal("bandreject_speech is not in the allowlist")
	}
	if in.filter != wantExpr {
		t.Errorf("filter = %q, want %q", in.filter, wantExpr)
	}
	if in.filterName != "bandreject_speech" {
		t.Errorf("filter name = %q, want bandreject_speech", in.filterName)
	}
}

// TestAnalysisInputsSameLangIgnoresTheSetting: a shared reference language
// still decodes the fixed speech band, even with a different stored band.
func TestAnalysisInputsSameLangIgnoresTheSetting(t *testing.T) {
	h := newHintHarness(t)
	rec := h.job(h.newJob(store.SyncJobQueued))
	storeBand(t, h.f, "bandreject_speech")

	in, err := h.f.svc.analysisInputs(context.Background(), rec, false)
	if err != nil {
		t.Fatalf("analysisInputs: %v", err)
	}
	if in.pair.Method != reflang.SameLangReference {
		t.Fatalf("pair method = %q, want %q", in.pair.Method, reflang.SameLangReference)
	}
	if in.filter != "highpass=f=80,lowpass=f=3500" {
		t.Errorf("same-language filter = %q, want the fixed speech band", in.filter)
	}
}

// assertOneAF is the argv rule: a decode names its band exactly once.
func assertOneAF(t *testing.T, args []string, want string) {
	t.Helper()
	count := 0
	for i, arg := range args {
		if arg != "-af" {
			continue
		}
		count++
		if i+1 == len(args) || args[i+1] != want {
			t.Fatalf("-af value = %q, want %q (argv %q)", args[i+1:], want, args)
		}
	}
	if count != 1 {
		t.Fatalf("-af appears %d times, want exactly one (argv %q)", count, args)
	}
}

// TestDecodeArgsCarriesOneLowpassBand covers every allowlisted expression on
// both paths: the whole-track decode and a window decode each emit one -af with
// that expression and nothing else.
func TestDecodeArgsCarriesOneLowpassBand(t *testing.T) {
	for _, filter := range syncband.Filters {
		t.Run(filter.Name, func(t *testing.T) {
			whole := decodeArgs(decodeRequest{
				Input:  "/media/in.mkv",
				Stream: 2,
				Filter: filter.Expr,
				Output: "/work/out.wav",
			})
			assertOneAF(t, whole, filter.Expr)

			window := windowRequest("/media/in.mkv", 2, filter.Expr,
				analyze.Window{
					PositionPct: 25, FilmStartSec: 100, LenSec: 10,
					TargetSeekSec: 100.5, DonorSeekSec: 100,
				}, SideTarget, WindowPrerollSec, "/work/win/25/t.wav")
			assertOneAF(t, decodeArgs(window), filter.Expr)
		})
	}
}

// TestWholeReportNamesOnlyAFallbackBand is the report echo: a low-pass report
// carries the selected name, and a same-language report omits the key entirely.
func TestWholeReportNamesOnlyAFallbackBand(t *testing.T) {
	t.Run("fallback", func(t *testing.T) {
		jr := wholeRunFixture(t, 0, issueDecodedTargetFrames, issueDecodedDonorFrames)
		jr.req.TargetTracks = []probe.AudioTrack{{Index: 0, Channels: 2, Language: "eng", LanguageISO1: "en"}}
		jr.req.VaultTracks = []probe.AudioTrack{{Index: 0, Channels: 2, Language: "pol", LanguageISO1: "pl"}}
		jr.req.Policy = reflang.Languages{Targets: []string{"pl"}, References: []string{"en"}}
		jr.req.OriginalLanguage = "jpn"
		jr.decode.filterName = "bandreject_speech"

		run, err := wholeRunService().runWhole(context.Background(), &wholeRunEngine{}, jr)
		if err != nil {
			t.Fatalf("runWhole: %v", err)
		}
		if run.Report.SyncMethod != reflang.LowpassFallback {
			t.Fatalf("sync_method = %q, want %q", run.Report.SyncMethod, reflang.LowpassFallback)
		}
		if run.Report.LowpassFilter != "bandreject_speech" {
			t.Errorf("lowpass_filter = %q, want bandreject_speech", run.Report.LowpassFilter)
		}
	})

	t.Run("same language", func(t *testing.T) {
		jr := wholeRunFixture(t, 0, issueDecodedTargetFrames, issueDecodedDonorFrames)
		jr.decode.filterName = "bandreject_speech"

		run, err := wholeRunService().runWhole(context.Background(), &wholeRunEngine{}, jr)
		if err != nil {
			t.Fatalf("runWhole: %v", err)
		}
		if run.Report.SyncMethod == reflang.LowpassFallback {
			t.Fatalf("sync_method = %q, want a same-language pair", run.Report.SyncMethod)
		}
		if run.Report.LowpassFilter != "" {
			t.Errorf("same-language report carries lowpass_filter = %q", run.Report.LowpassFilter)
		}
		data, err := json.Marshal(run.Report)
		if err != nil {
			t.Fatalf("marshal report: %v", err)
		}
		if strings.Contains(string(data), `"lowpass_filter"`) {
			t.Errorf("same-language report has the key: %s", data)
		}
	})
}

// TestLabeledReport is the report-echo rule both analysis paths share: only a
// fallback names a band, and a same-language report stays empty.
func TestLabeledReport(t *testing.T) {
	jr := jobRun{decode: analysisDecode{filterName: "bandreject_speech"}}

	fallback := jr.labeledReport(analyze.Report{SyncMethod: reflang.LowpassFallback})
	if fallback.LowpassFilter != "bandreject_speech" {
		t.Errorf("fallback label = %q, want bandreject_speech", fallback.LowpassFilter)
	}

	sameLang := jr.labeledReport(analyze.Report{SyncMethod: reflang.SameLangReference})
	if sameLang.LowpassFilter != "" {
		t.Errorf("same-language label = %q, want empty", sameLang.LowpassFilter)
	}
}

// TestRetryKeepsTheLowpassName: a suspect-window retry rebuilds the report
// through replaceCheckpoint, and that copy must not drop the band. The
// same-language shape stays unnamed through the same rewrite.
func TestRetryKeepsTheLowpassName(t *testing.T) {
	result := syncpkg.Result{OffsetMS: 90, CorrelationQuality: 0.6, MatchZ: 2, PrecisionMS: 0.125}
	retry := func(report analyze.Report) analyze.Report {
		report.Checkpoints = []analyze.Checkpoint{{PositionPct: 25}}
		report.OffsetsMS = []float64{100}
		report.Qualities = []float64{0.5}
		report.MatchZ = []float64{1}
		return replaceCheckpoint(report, 0, analyze.TechniqueWaveform, result)
	}

	fallback := retry(analyze.Report{
		SyncMethod:    reflang.LowpassFallback,
		LowpassFilter: "bandreject_speech",
	})
	if fallback.LowpassFilter != "bandreject_speech" {
		t.Errorf("retried fallback label = %q, want bandreject_speech", fallback.LowpassFilter)
	}

	sameLang := retry(analyze.Report{SyncMethod: reflang.SameLangReference})
	if sameLang.LowpassFilter != "" {
		t.Errorf("retried same-language label = %q, want empty", sameLang.LowpassFilter)
	}
}

// TestAnalysisInputsOverrideBandReachesTheHintSeam: the band a job carries is
// the one its hint re-run decodes with. The override is read back from the row
// the hint handler reads, and the saved setting stays untouched.
func TestAnalysisInputsOverrideBandReachesTheHintSeam(t *testing.T) {
	f, rec := fallbackFixture(t)
	ctx := context.Background()
	storeBand(t, f, syncband.Default)

	section := syncDefaultsBody(t, func(m map[string]any) {
		m["lowpass_filter"] = "bandreject_speech"
	})
	wrapper := overrideWrapperBody(t, map[string]json.RawMessage{
		settings.KeySyncDefaults: json.RawMessage(section),
	})
	if _, err := f.db.DB.ExecContext(ctx,
		`UPDATE sync_mux_jobs SET config_override_json = ? WHERE id = ?`, wrapper, rec.ID); err != nil {
		t.Fatalf("store override: %v", err)
	}
	reread, ok, err := f.db.SyncJobByID(ctx, rec.ID)
	if err != nil || !ok {
		t.Fatalf("re-read job = ok=%v err=%v", ok, err)
	}
	if reread.ConfigOverrideJSON != wrapper {
		t.Fatalf("override survived read = %q, want %q", reread.ConfigOverrideJSON, wrapper)
	}

	in, err := f.svc.analysisInputs(ctx, reread, false)
	if err != nil {
		t.Fatalf("analysisInputs: %v", err)
	}
	if in.pair.Method != reflang.LowpassFallback {
		t.Fatalf("pair method = %q, want %q", in.pair.Method, reflang.LowpassFallback)
	}
	if in.filterName != "bandreject_speech" {
		t.Errorf("filter name = %q, want the job's override", in.filterName)
	}
	if want, _ := syncband.Expr("bandreject_speech"); in.filter != want {
		t.Errorf("filter = %q, want %q", in.filter, want)
	}

	// The saved row is unchanged: the override is job-scoped.
	raw, ok, err := f.settings.Get(ctx, settings.KeySyncDefaults)
	if err != nil || !ok {
		t.Fatalf("re-read sync.defaults = ok=%v err=%v", ok, err)
	}
	var saved settings.SyncDefaults
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatalf("decode saved sync.defaults: %v", err)
	}
	if saved.LowpassFilter != syncband.Default {
		t.Errorf("saved lowpass_filter = %q, want %q", saved.LowpassFilter, syncband.Default)
	}
}
