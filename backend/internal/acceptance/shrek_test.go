package acceptance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/analyze"
	"github.com/Subject412/dubarr/backend/internal/arrrescan"
	"github.com/Subject412/dubarr/backend/internal/extract"
	"github.com/Subject412/dubarr/backend/internal/gate"
	"github.com/Subject412/dubarr/backend/internal/mux"
	"github.com/Subject412/dubarr/backend/internal/reflang"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
	syncengine "github.com/Subject412/dubarr/backend/internal/sync"
	"github.com/Subject412/dubarr/backend/internal/syncjob"
	"github.com/Subject412/dubarr/backend/internal/syncworker"
)

// shrekGoldenCheckpoints is the reference engine's recorded output for Shrek's
// six checkpoints, copied from backend/internal/dsp/testdata/GOLDEN.md
// ("Tier B — real material", the shrek table) so the parity check needs no
// testdata parse. GOLDEN.md is the authority if the two ever disagree.
//
// What this table does and does not prove: the goldens were captured from the
// committed 10 s excerpts with window_sec=10, while this test analyses the
// production 190 s slice (analyze.searchWindowSec) at the same positions — the
// same fixtures, but not the same correlation input, so a few samples and a
// visibly different prominence score are expected here. The 1-sample
// (0.125 ms) parity proof on *identical* inputs is internal/dsp/correlate's
// golden test (U-DSP.4) over those excerpts; keep the two apart, this one
// covers the whole pipeline on real material and the other covers the
// correlator alone.
type goldenCheckpoint struct {
	positionPct int
	offsetMS    float64
	quality     float64
}

// shrekGoldenExcerptSec is the length of the excerpts those values were
// captured from (GOLDEN.md, "Excerpt length and the committed-size budget").
const shrekGoldenExcerptSec = 10

var shrekGoldenCheckpoints = []goldenCheckpoint{
	{10, -335.500, 0.286},
	{25, -354.125, 0.395},
	{40, -347.875, 0.598},
	{55, -347.500, 0.597},
	{70, -336.000, 0.553},
	{85, -338.125, 0.251},
}

// shrekGoldenVerdict is GOLDEN.md's recorded verdict for every shrek checkpoint
// (all qualities are above the 0.10 floor, so the report aggregates to ok).
const shrekGoldenVerdict = analyze.VerdictOK

// TestShrekEndToEnd is the M5-5 same-language proof over copies of the Shrek
// fixtures: queue → approve → extract → vault → sync job → syncworker
// (execute → mux) → rescan-skip. The 5.1 Polish dub is archived as a vault
// track and later muxed into a copy of the AV1 target using the English
// sibling track as the reference, because the target is already English
// (reflang priority 1/2), which is exactly the same-language path.
func TestShrekEndToEnd(t *testing.T) {
	requireAcceptanceTools(t)
	h := newHarness(t)
	const secretMarker = "sk-acceptance-DO-NOT-LOG-5hrek"
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()

	// 1. Copies of the fixtures, then the arr library row the job targets.
	target := h.copyFixture(t, shrekTargetPattern, h.media)
	donor := h.copyFixture(t, shrekDonorPattern, h.donors)
	instanceID := h.insertInstance(t, "http://127.0.0.1:1", false) // disabled → rescan-skip
	libraryID := h.insertLibraryRow(t, instanceID, "Shrek", 2001, "en", target)

	preTargetSHA := sha256File(t, target)
	preVideo := videoStreamHash(t, target)

	// 2. Queue: the donor is discovered (store candidate) and approved.
	created, err := h.st.RecordImportCandidate(ctx, donor, filepath.Base(donor), fileSize(t, donor))
	if err != nil || !created {
		t.Fatalf("RecordImportCandidate = %v/%v, want created", created, err)
	}
	// Zero-untagged-mux proof (PLAN.md M5-5): a target without the required
	// [ArcA310] tag must classify as waiting_for_tags and the muxer must
	// refuse it before writing. This runs before the job is approved so the
	// donor remains candidate 1.
	h.assertUntaggedGateBlocksMux(t, target)
	h.approveImport(t, 1, libraryID, donor)

	// 3. Extract → vault with the real worker and vault writer.
	ew, err := extract.New(extract.Dependencies{
		Store: h.st, Settings: h.ss, DataDir: h.data,
		VaultHook: h.vaultHook(t), Logf: h.logs.printf,
	})
	if err != nil {
		t.Fatalf("extract.New: %v", err)
	}
	if processed, err := ew.ProcessOnce(ctx); err != nil || !processed {
		t.Fatalf("extract.ProcessOnce = %v/%v, want true/nil", processed, err)
	}
	if status := importStatus(t, h, 1); status != "completed" {
		t.Fatalf("import_queue status = %q, want completed", status)
	}

	tracks := h.vaultTracks(t)
	if len(tracks) != 2 {
		t.Fatalf("vault tracks = %d, want pol + eng sibling", len(tracks))
	}
	pol := h.trackByLang(t, "pl")
	eng := h.trackByLang(t, "en")
	for _, tr := range []vaultTrack{pol, eng} {
		if got := sha256File(t, tr.Path); got != tr.SHA256 {
			t.Fatalf("vault track %d (%s) sha256 = %s, file is %s (checksum seeding bug)",
				tr.ID, tr.LangISO2, tr.SHA256, got)
		}
	}
	polVaultSHA, engVaultSHA := sha256File(t, pol.Path), sha256File(t, eng.Path)

	// 4. Sync job + the real worker chain.
	rec, err := h.st.CreateSyncJob(ctx, store.SyncJobCreate{
		VaultTrackID: pol.ID, TargetLibraryCacheID: libraryID,
		TargetVideoPath: target, TargetLangISO2: "pl",
	})
	if err != nil {
		t.Fatalf("CreateSyncJob: %v", err)
	}
	// Same construction as the other acceptance tests: the shared budget is on
	// the runner too, so its 30 s default cannot undercut testJobTimeout.
	engine := syncengine.New(syncengine.WithTimeout(testJobTimeout))
	router := http.NewServeMux()
	jobSvc := syncjob.RegisterRoutes(router, syncjob.Dependencies{
		DB: h.st.DB, Settings: h.ss, WorkDir: h.work, Engine: budgetEngine{inner: engine},
		RequireAdmin: func(next http.Handler) http.Handler { return next },
	})
	rescanner, err := arrrescan.New(arrrescan.Deps{DB: h.st.DB, Secrets: fakeDecrypter{marker: secretMarker}})
	if err != nil {
		t.Fatalf("arrrescan.New: %v", err)
	}
	worker, err := syncworker.New(syncworker.Dependencies{
		Store: h.st, Settings: h.ss, Executor: jobSvc,
		Muxer: mux.New(mux.Dependencies{}), Rescanner: rescanner,
		WorkDir: h.work, Interval: time.Millisecond, Logf: h.logs.printf,
	})
	if err != nil {
		t.Fatalf("syncworker.New: %v", err)
	}
	// Manual mode (mux.options.process_mode's default) holds the whole run: one
	// operator Start requests it, the analysis pass parks the job at
	// ready_for_review with the recorded report, and the marker survives the
	// park so the second pass muxes. Both steps run here so the parity and
	// publish assertions below still describe what the mux executed.
	if err := h.st.RequestSyncJobMux(ctx, rec.ID); err != nil {
		t.Fatalf("RequestSyncJobMux(%d): %v", rec.ID, err)
	}
	if processed, err := worker.ProcessOnce(ctx); err != nil || !processed {
		t.Fatalf("syncworker.ProcessOnce (analysis) = %v/%v, want true/nil", processed, err)
	}
	parked, ok, err := h.st.SyncJobByID(ctx, rec.ID)
	if err != nil || !ok {
		t.Fatalf("SyncJobByID after analysis = %v/%v", ok, err)
	}
	if parked.Status != store.SyncJobReadyForReview {
		t.Fatalf("job status after analysis = %q (%s), want ready_for_review; logs:\n%s", parked.Status, parked.ErrorMessage, h.logs.String())
	}
	var parkedReport analyze.Report
	if err := json.Unmarshal([]byte(parked.CheckpointsJSON), &parkedReport); err != nil {
		t.Fatalf("analysis parked without a decodable report: %v", err)
	}
	if parkedReport.SyncMethod != reflang.SameLangReference {
		t.Fatalf("parked report sync_method = %q, want %q (the analysis report was not persisted)", parkedReport.SyncMethod, reflang.SameLangReference)
	}
	if processed, err := worker.ProcessOnce(ctx); err != nil || !processed {
		t.Fatalf("syncworker.ProcessOnce (mux) = %v/%v, want true/nil", processed, err)
	}

	final, ok, err := h.st.SyncJobByID(ctx, rec.ID)
	if err != nil || !ok {
		t.Fatalf("SyncJobByID = %v/%v", ok, err)
	}
	if final.Status != store.SyncJobCompleted {
		t.Fatalf("job status = %q (%s), want completed; checkpoints: %s; logs:\n%s", final.Status, final.ErrorMessage, final.CheckpointsJSON, h.logs.String())
	}

	// Same-language proof: the English sibling was the reference, priority 1.
	var report analyze.Report
	if err := json.Unmarshal([]byte(final.CheckpointsJSON), &report); err != nil {
		t.Fatalf("decode persisted report: %v", err)
	}
	if report.SyncMethod != reflang.SameLangReference {
		t.Fatalf("sync_method = %q, want %q", report.SyncMethod, reflang.SameLangReference)
	}
	// Parity with the recorded Rust values (U-DSP.9). GOLDEN.md holds the
	// reference engine's output for these checkpoints; this block prints it
	// beside the Go report so a human can read every delta and margin without
	// a debugger, and asserts the parts that must not regress.
	//
	// Why the offsets are asserted against this test's documented band rather
	// than against each golden value within one sample: the goldens were
	// captured from the committed 10 s excerpts (window_sec=10), while this job
	// analyses the production 190 s slice (analyze.searchWindowSec =
	// max(150, 180+10)) at the same positions. That is a different correlation
	// input, and the measured per-checkpoint deltas (+0.000, +6.250, −1.125,
	// −1.500, +0.125, +3.125 ms at 10/25/40/55/70/85 %) are a property of the
	// window length, not of the port: re-running the reference binary
	// (sync-engine/target/release/dubarr-sync) on those same six 190 s windows
	// reproduced all six Go offsets to the sample and all six qualities to
	// three decimals. The one-sample parity on identical inputs is
	// internal/dsp/correlate's golden test over those excerpts (U-DSP.4); do
	// not conflate the two — this test covers the whole pipeline on real
	// material, that one covers the correlator alone.
	const (
		// The band the settled constant offset must land in on these fixtures
		// (the reference engine measures −335.5..−349) and its spread bound.
		offsetMinMS = -355.0
		offsetMaxMS = -330.0
		maxSpreadMS = 25.0
		// The hard floor (analyze.LowQualityThreshold) plus 0.02 of slack: a
		// value that only just clears 0.10 is a sign-off matter, not
		// something to round away.
		qualityFloor = analyze.LowQualityThreshold + 0.02
		// One sample at the 8 kHz analysis rate GOLDEN.md records.
		oneSampleMS = 1000.0 / 8000.0
	)
	if report.Verdict != shrekGoldenVerdict {
		t.Fatalf("verdict = %q (%s), recorded verdict = %q", report.Verdict, report.Reason, shrekGoldenVerdict)
	}
	if len(report.Checkpoints) != len(shrekGoldenCheckpoints) ||
		len(report.OffsetsMS) != len(shrekGoldenCheckpoints) ||
		len(report.Qualities) != len(shrekGoldenCheckpoints) {
		t.Fatalf("report rows = %d checkpoints / %d offsets / %d qualities, golden rows = %d",
			len(report.Checkpoints), len(report.OffsetsMS), len(report.Qualities), len(shrekGoldenCheckpoints))
	}

	table := make([]string, 0, len(shrekGoldenCheckpoints)+1)
	table = append(table, fmt.Sprintf("%-5s %11s %11s %9s %6s %7s %7s %8s %8s",
		"pos", "go_offset", "golden_off", "d_ms", "d_smp", "go_q", "golden_q", "d_q", "margin"))
	for i, want := range shrekGoldenCheckpoints {
		got := report.Checkpoints[i]
		table = append(table, fmt.Sprintf("%-5d %11.3f %11.3f %+9.3f %+6.0f %7.3f %7.3f %+8.3f %+8.3f",
			want.positionPct, got.OffsetMS, want.offsetMS,
			got.OffsetMS-want.offsetMS, (got.OffsetMS-want.offsetMS)/oneSampleMS,
			got.Quality, want.quality, got.Quality-want.quality,
			got.Quality-analyze.LowQualityThreshold))
	}
	t.Logf("shrek parity vs internal/dsp/testdata/GOLDEN.md (%d s excerpts, recorded verdict %q, quality floor %.2f) over %.0f s analysis slices:\n%s",
		shrekGoldenExcerptSec, shrekGoldenVerdict, qualityFloor,
		report.Checkpoints[0].SliceLenSec, strings.Join(table, "\n"))

	for i, want := range shrekGoldenCheckpoints {
		got := report.Checkpoints[i]
		if got.PositionPct != want.positionPct {
			t.Fatalf("checkpoint row %d position = %d%%, golden row is %d%% (report order changed)",
				i, got.PositionPct, want.positionPct)
		}
		// The golden offset and the delta to it are logged above; the
		// assertion is the band, because the window length differs (see the
		// comment on the constants).
		if got.OffsetMS < offsetMinMS || got.OffsetMS > offsetMaxMS {
			t.Fatalf("checkpoint %d%% offset = %.3f ms, want within %.0f..%.0f (golden %.3f ms on the %d s excerpt, delta %+.3f ms); all %v",
				want.positionPct, got.OffsetMS, offsetMinMS, offsetMaxMS,
				want.offsetMS, shrekGoldenExcerptSec, got.OffsetMS-want.offsetMS, report.OffsetsMS)
		}
		if got.Quality < qualityFloor {
			t.Fatalf("checkpoint %d%% quality = %.3f (margin %+.3f over the %.2f floor), want >= %.2f; golden %.3f on the %d s excerpt, delta %+.3f; all %v",
				want.positionPct, got.Quality, got.Quality-analyze.LowQualityThreshold,
				analyze.LowQualityThreshold, qualityFloor, want.quality,
				shrekGoldenExcerptSec, got.Quality-want.quality, report.Qualities)
		}
	}
	// New peak-prominence metric: the real fixtures must land in a constant
	// offset with a small spread (observed 14 ms; the settled constant-offset
	// bound is 40 ms).
	if report.MaxDriftMS > maxSpreadMS {
		t.Fatalf("checkpoint spread = %v ms, want <= %v (constant offset); all %v", report.MaxDriftMS, maxSpreadMS, report.OffsetsMS)
	}

	// 5. Muxed output: the Polish track was appended, tagged, video untouched.
	tags := audioStreamTags(t, target)
	if len(tags) != 2 {
		t.Fatalf("published target audio streams = %v, want original + pl", tags)
	}
	foundPol := false
	for _, tag := range tags {
		if strings.HasPrefix(tag, "pol|") && strings.Contains(tag, "Polish") {
			foundPol = true
		}
	}
	if !foundPol {
		t.Fatalf("published target audio tags = %v, want a pol track named Polish", tags)
	}
	if got := videoStreamHash(t, target); got != preVideo {
		t.Fatalf("video stream hash changed: %s → %s (target video must never be transcoded)", preVideo, got)
	}

	// 6. No backup sidecar: the temp was validated before the atomic rename,
	// so the target was replaced in place (its bytes changed) and no
	// <target>.bak appeared.
	if got := sha256File(t, target); got == preTargetSHA {
		t.Fatalf("published target sha256 = %s, unchanged from the pre-mux original", got)
	}
	if _, err := os.Stat(target + ".bak"); !os.IsNotExist(err) {
		t.Fatalf("publish created a .bak beside the target (stat err = %v)", err)
	}

	// 7. Vault is write-once: both archives are byte-identical across the run.
	if got := sha256File(t, pol.Path); got != polVaultSHA {
		t.Fatalf("vault pol track changed during the run: %s → %s", polVaultSHA, got)
	}
	if got := sha256File(t, eng.Path); got != engVaultSHA {
		t.Fatalf("vault eng sibling changed during the run: %s → %s", engVaultSHA, got)
	}

	// 8. Rescan-skip: the disabled instance produced no request and the job
	// still completed (M5-4 best-effort).
	logs := h.logs.String()
	if !strings.Contains(logs, "rescan") || !strings.Contains(logs, "disabled") {
		t.Fatalf("missing rescan-skip diagnostic; logs:\n%s", logs)
	}

	// The API response is another leak surface: fetch the completed job
	// through the real handler and scan the body alongside the logs.
	respRec := httptest.NewRecorder()
	router.ServeHTTP(respRec, httptest.NewRequest(http.MethodGet, "/api/sync/jobs/"+strconv.FormatInt(rec.ID, 10), nil))
	if respRec.Code != http.StatusOK {
		t.Fatalf("GET /api/sync/jobs/%d = %d: %s", rec.ID, respRec.Code, respRec.Body.String())
	}
	apiResponse := respRec.Body.String()
	if !strings.Contains(apiResponse, `"status":"done"`) {
		t.Fatalf("job response %q does not report done", apiResponse)
	}
	assertNoSecrets(t, secretMarker, logs, apiResponse)

	// Issue #23: a completed sync job leaves no {WORK_DIR}/jobs/{id}/ behind.
	if _, err := os.Stat(filepath.Join(h.work, "jobs", strconv.FormatInt(rec.ID, 10))); !os.IsNotExist(err) {
		t.Fatalf("staging should be removed after a completed job, stat err = %v", err)
	}

	// 9. History (issue #199): the terminal rows this run produced are the
	// ledger. Both reads project rows already written above, so this adds no
	// fixture run — the caches and vault are the same ones.
	muxes := getHistoryPage[syncjob.MuxHistoryItem](t, router, "/api/history/muxes")
	if len(muxes.Items) != 1 {
		t.Fatalf("GET /api/history/muxes = %d rows, want the one completed Shrek job: %+v", len(muxes.Items), muxes.Items)
	}
	muxRow := muxes.Items[0]
	if muxRow.ID != rec.ID || muxRow.Status != string(store.SyncJobCompleted) {
		t.Fatalf("history mux row = id %d status %q, want id %d completed", muxRow.ID, muxRow.Status, rec.ID)
	}
	if muxRow.MediaTitle != "Shrek" || muxRow.TargetFilename != filepath.Base(target) {
		t.Fatalf("history mux row title/target = %q/%q, want Shrek/%q",
			muxRow.MediaTitle, muxRow.TargetFilename, filepath.Base(target))
	}
	if muxRow.Language != "pl" || muxRow.LanguageName != "Polish" {
		t.Fatalf("history mux row language = %q (%q), want pl (Polish)", muxRow.Language, muxRow.LanguageName)
	}
	// Output path and report fields are the completed job's own, read back
	// through the projection rather than re-derived from the request.
	if muxRow.OutputPath != target {
		t.Fatalf("history mux row output_path = %q, want the published target %q", muxRow.OutputPath, target)
	}
	if muxRow.Verdict != report.Verdict || muxRow.PrecisionMS != report.PrecisionMS || muxRow.PrecisionMS <= 0 {
		t.Fatalf("history mux row verdict/precision = %q/%.3f, want the job report's %q/%.3f",
			muxRow.Verdict, muxRow.PrecisionMS, report.Verdict, report.PrecisionMS)
	}

	extractions := getHistoryPage[syncjob.ExtractionHistoryItem](t, router, "/api/history/extractions")
	if len(extractions.Items) != 1 {
		t.Fatalf("GET /api/history/extractions = %d rows, want the one completed Shrek donor: %+v",
			len(extractions.Items), extractions.Items)
	}
	donorRow := extractions.Items[0]
	if donorRow.Status != string(store.ImportCompleted) || donorRow.DonorFilename != filepath.Base(donor) {
		t.Fatalf("history extraction row = status %q donor %q, want completed %q",
			donorRow.Status, donorRow.DonorFilename, filepath.Base(donor))
	}
	// The approval selected both of the donor's audio tracks — the Polish dub
	// and the English sibling the sync job later uses as its reference — so the
	// row reports that archived set. This harness's vault hook does not set
	// audio_tracks.import_queue_id, so the row reads the selection fallback; the
	// linked path sorts the same two languages, hence a set comparison.
	if donorRow.TrackCount != 2 || len(donorRow.Languages) != 2 ||
		!slices.Contains(donorRow.Languages, "pl") || !slices.Contains(donorRow.Languages, "en") {
		t.Fatalf("history extraction languages = %v (count %d), want the donor's two tracks [pl en]",
			donorRow.Languages, donorRow.TrackCount)
	}

	// The per-file filter and the global list must agree on the same row.
	scoped := getHistoryPage[syncjob.MuxHistoryItem](t, router,
		"/api/history/muxes?library_cache_id="+strconv.FormatInt(libraryID, 10))
	if len(scoped.Items) != 1 || scoped.Items[0].ID != muxRow.ID {
		t.Fatalf("per-file history = %+v, want the same row %d", scoped.Items, muxRow.ID)
	}

	// With a single row, limit=1 is already the last page, so the cursor is
	// omitted. Asking past that row's id yields an empty page with no cursor,
	// and keyset pagination cannot repeat the row.
	firstPage := getHistoryPage[syncjob.MuxHistoryItem](t, router, "/api/history/muxes?limit=1")
	if len(firstPage.Items) != 1 || firstPage.Items[0].ID != muxRow.ID {
		t.Fatalf("history page 1 = %+v, want only row %d", firstPage.Items, muxRow.ID)
	}
	if firstPage.NextBeforeID != 0 {
		t.Fatalf("history page 1 next_before_id = %d, want no cursor on the last page", firstPage.NextBeforeID)
	}
	secondPage := getHistoryPage[syncjob.MuxHistoryItem](t, router,
		fmt.Sprintf("/api/history/muxes?limit=1&before_id=%d", muxRow.ID))
	if len(secondPage.Items) != 0 || secondPage.NextBeforeID != 0 {
		t.Fatalf("history page 2 = %+v (next %d), want an empty last page without row %d",
			secondPage.Items, secondPage.NextBeforeID, muxRow.ID)
	}
}

func importStatus(t *testing.T, h *harness, id int64) string {
	t.Helper()
	var status string
	if err := h.st.DB.QueryRow(`SELECT status FROM import_queue WHERE id = ?`, id).Scan(&status); err != nil {
		t.Fatalf("read import_queue %d: %v", id, err)
	}
	return status
}

func fileSize(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return info.Size()
}

// assertUntaggedGateBlocksMux proves PLAN.md M5-5's "zero untagged mux": an
// untagged copy of the target classifies as waiting_for_tags through the real
// gate rule/settings store, and the muxer rejects it with ErrIneligible before
// any write (no .bak, no audio stream, bytes unchanged). The control is a
// hardlink so the proof costs no additional fixture bytes; mux publishes by
// renaming a temp over its own target, so the link never aliases a written
// file.
func (h *harness) assertUntaggedGateBlocksMux(t *testing.T, tagged string) {
	t.Helper()
	ctx := context.Background()
	// ADR-0012 ships an empty required-tag default, so the M5-5 proof sets the
	// marker it exercises explicitly instead of relying on seed data.
	raw, err := json.Marshal(settings.TargetTagFilter{
		RequiredFilenameTags: []string{"[ArcA310]"},
		TagMatchMode:         "ANY",
		EnforceTagFilter:     true,
	})
	if err != nil {
		t.Fatalf("marshal tag filter: %v", err)
	}
	if err := h.ss.Set(ctx, settings.KeyTargetTagFilter, raw); err != nil {
		t.Fatalf("set target.tag_filter: %v", err)
	}
	stored, ok, err := h.ss.Get(ctx, settings.KeyTargetTagFilter)
	if err != nil || !ok {
		t.Fatalf("read target.tag_filter = %v/%v, want seeded value", ok, err)
	}
	var tf settings.TargetTagFilter
	if err := json.Unmarshal(stored, &tf); err != nil {
		t.Fatalf("decode target.tag_filter: %v", err)
	}
	rule := gate.RuleFromTagFilter(tf)
	if got := rule.Classify(filepath.Base(tagged)); got.Status != gate.StatusEligible {
		t.Fatalf("tagged target %q gate = %s, want eligible", filepath.Base(tagged), got.Status)
	}

	control := filepath.Join(h.media, "Shrek (2001) untagged control.mkv")
	if err := os.Link(tagged, control); err != nil {
		t.Fatalf("link untagged control: %v", err)
	}
	controlSHA := sha256File(t, control)

	// The gate applies to the target itself: classifying the untagged control
	// by its own basename must report waiting_for_tags. Discovery never gated
	// the donor; mux is where that verdict is enforced.
	if got := rule.Classify(filepath.Base(control)); got.Status != gate.StatusWaitingForTags {
		t.Fatalf("untagged control gate = %s, want waiting_for_tags", got.Status)
	}

	_, err = mux.New(mux.Dependencies{}).Mux(ctx, mux.Job{
		ID:             9000,
		WorkDir:        h.work,
		TargetPath:     control,
		TargetLangISO2: "pl",
		AudioPath:      filepath.Join(h.work, "unused-control.mka"),
		Gate:           rule,
		Report:         analyze.Report{Verdict: analyze.VerdictOK},
	})
	if !errors.Is(err, mux.ErrIneligible) {
		t.Fatalf("mux on untagged control error = %v, want ErrIneligible", err)
	}
	if _, err := os.Stat(control + ".bak"); !os.IsNotExist(err) {
		t.Fatalf("untagged mux produced a .bak (stat err = %v)", err)
	}
	if got := sha256File(t, control); got != controlSHA {
		t.Fatalf("untagged control bytes changed: %s → %s", controlSHA, got)
	}
	if tags := audioStreamTags(t, control); len(tags) != 1 {
		t.Fatalf("untagged control audio streams = %v, want the untouched single track", tags)
	}
}

// getHistoryPage performs one history read against the composed router and
// decodes the shared page envelope, so the acceptance assertions cover the API
// surface the SPA consumes rather than the store directly.
func getHistoryPage[T any](t *testing.T, router http.Handler, path string) syncjob.HistoryPage[T] {
	t.Helper()
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d: %s", path, rec.Code, rec.Body.String())
	}
	var page syncjob.HistoryPage[T]
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode GET %s: %v (%s)", path, err, rec.Body.String())
	}
	return page
}
