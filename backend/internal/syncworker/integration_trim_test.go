package syncworker

// #240 / ADR-0027: the generated-media end-to-end proof. The existing
// integration_test.go chain covers the positive offset on a 30 s fixture; this
// file proves the other four paths on media it generates itself (no
// testfiles/, no DUBARR_PARITY): a negative offset, a dub that already fits, a
// matched Transcode Rule folding the cut into its one encode, and separate
// output mode. Every job runs the real muxer and mkvmerge; only the analyser is
// stood in for, because the point of the test is the trim and the publish, not
// the correlator.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/analyze"
	"github.com/Subject412/dubarr/backend/internal/mux"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
	"github.com/Subject412/dubarr/backend/internal/transcode"
)

// countingTranscoder wraps the real ffmpeg-backed transcoder and counts the
// two seams the plan cares about: a rule's single encode and the no-rule copy
// trim. Everything else is forwarded untouched.
type countingTranscoder struct {
	Transcoder
	encodes int
	trims   int
}

func (c *countingTranscoder) Transcode(ctx context.Context, req transcode.Request) (transcode.Result, error) {
	c.encodes++
	return c.Transcoder.Transcode(ctx, req)
}

func (c *countingTranscoder) TrimCopy(ctx context.Context, req transcode.TrimRequest) (transcode.TrimResult, error) {
	c.trims++
	return c.Transcoder.TrimCopy(ctx, req)
}

// trimCase is one generated-media shape: the static offset the analyser
// reports, the dub the vault archives, and the result the publish must show.
type trimCase struct {
	name        string
	offsetMS    int64
	dubSeconds  int
	rule        bool
	separate    bool
	wantTrimmed int64 // 0 = the job must report no cut at all
	wantCodec   string
}

// TestTrimGeneratedMediaE2E proves ADR-0027's five constant-offset shapes on
// generated media: positive offset, negative offset, a fitting dub, a rule
// encode with the cut folded in, and separate output mode.
func TestTrimGeneratedMediaE2E(t *testing.T) {
	for _, tool := range []string{"ffmpeg", "ffprobe", "mkvmerge"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not on PATH", tool)
		}
	}

	cases := []trimCase{
		{name: "positive offset", offsetMS: 2500, dubSeconds: 100, wantTrimmed: 62500, wantCodec: "flac"},
		{name: "negative offset", offsetMS: -2500, dubSeconds: 100, wantTrimmed: 57500, wantCodec: "flac"},
		{name: "dub fits", offsetMS: 0, dubSeconds: 40, wantCodec: "flac"},
		{name: "rule encode", offsetMS: 2500, dubSeconds: 100, rule: true, wantTrimmed: 62500, wantCodec: "opus"},
		{name: "separate mode", offsetMS: 2500, dubSeconds: 100, separate: true, wantTrimmed: 62500, wantCodec: "flac"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.rule {
				if ok, detail := transcode.New(transcode.Dependencies{}).EncoderAvailable(
					context.Background(), "libopus"); !ok {
					t.Skipf("libopus encoder not available: %s", detail)
				}
			}
			runTrimCase(t, tc)
		})
	}
}

// runTrimCase builds one fixture and runs the two passes Manual mode needs:
// analysis parks the job, an operator request starts the mux.
func runTrimCase(t *testing.T, tc trimCase) {
	t.Helper()
	offsetMS, dubSeconds := tc.offsetMS, tc.dubSeconds
	rule, separate := tc.rule, tc.separate
	wantTrimmed, wantCodec := tc.wantTrimmed, tc.wantCodec

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ss := settings.New(st.DB)
	if err := ss.Seed(ctx, filepath.Join(dir, "data")); err != nil {
		t.Fatalf("seed settings: %v", err)
	}

	work := filepath.Join(dir, "work")
	vault := filepath.Join(dir, "vault")
	outDir := filepath.Join(dir, "output")
	media := filepath.Join(dir, "library")
	for _, path := range []string{work, vault, outDir, media} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", path, err)
		}
	}
	setStoragePaths(t, ss, settings.StoragePaths{
		WorkDir: work, VaultDir: vault, OutputDir: outDir,
	})
	mode := settings.MuxOutputReplace
	if separate {
		mode = settings.MuxOutputSeparate
	}
	setMuxOptions(t, ss, settings.MuxOptions{
		OutputMode:  mode,
		ProcessMode: settings.MuxProcessManual,
	})
	seedLibraryRoot(t, st, "movie", media)

	// A real picture the trim's clock can read: testsrc is 40 s of video with
	// no per-stream duration in Matroska, so the film clock must use its packet
	// span. The target audio is a real 40 s AC3 "eng" track.
	target := makeTrimTarget(t, media)
	videoBefore := videoStreamHash(t, target)
	targetBefore := sha256File(t, target)

	dub := makeTrimDub(t, vault, dubSeconds)
	mediaID, err := st.EnsureVaultMedia(ctx, store.VaultMediaRecord{
		MediaType: "movie", Title: "Movie", Year: 2020, FolderPath: media,
	})
	if err != nil {
		t.Fatalf("EnsureVaultMedia: %v", err)
	}
	// The rule matcher reads audio_tracks.codec, so the row must carry the real
	// FLAC metadata ffprobe states, not insertTrack's hard-coded PCM row.
	trackID := insertProbedTrack(t, st, mediaID, dub)

	res, err := st.DB.Exec(`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4)
		VALUES ('trim-e2e', 'radarr', 'http://fixture.invalid', X'00', '0000')`)
	if err != nil {
		t.Fatalf("insert arr instance: %v", err)
	}
	instanceID, _ := res.LastInsertId()
	res, err = st.DB.Exec(`INSERT INTO arr_library_cache
		(arr_instance_id, media_type, external_item_id, title, original_language_iso2,
		 target_file_path, eligibility_status, matches_target_tags, audio_languages_json)
		VALUES (?, 'movie', 7, 'Movie', 'eng', ?, 'eligible', 1, '["eng"]')`,
		instanceID, target)
	if err != nil {
		t.Fatalf("insert library: %v", err)
	}
	libID, _ := res.LastInsertId()

	r := &rig{store: st, settings: ss, workDir: work, target: target, libID: libID, trackID: trackID}
	if rule {
		setAudioRules(t, r, `{"rules":[{"enabled":true,"when":{"source_codecs":["flac"],"lang_iso2":"pl"},
			"then":{"codec":"opus","bitrate_bps":96000,"channels":2}}]}`)
	}
	jobID := r.newJob(t)

	counting := &countingTranscoder{Transcoder: transcode.New(transcode.Dependencies{})}
	w, err := New(Dependencies{
		Store:    st,
		Settings: ss,
		// A static analyser: the offsets are exactly the constant the trim and
		// the mux must agree on, so a mismatch is never the correlator's drift.
		Executor: &fakeExecutor{report: analyze.Report{
			Verdict:        analyze.VerdictOK,
			Classification: analyze.ClassificationStable,
			SyncMethod:     "same_lang_reference",
			OffsetsMS:      []float64{float64(offsetMS), float64(offsetMS), float64(offsetMS)},
		}},
		Muxer:      mux.New(mux.Dependencies{}),
		Rescanner:  &fakeRescanner{},
		Transcoder: counting,
		WorkDir:    work,
		Interval:   time.Millisecond,
		Logf:       t.Logf,
	})
	if err != nil {
		t.Fatalf("syncworker.New: %v", err)
	}

	// Pass one: analysis parks the job. The trim is a mux decision, so the
	// parked report must not name one yet.
	processed, err := w.ProcessOnce(ctx)
	if err != nil {
		t.Fatalf("analysis ProcessOnce: %v", err)
	}
	if !processed {
		t.Fatalf("analysis ProcessOnce processed nothing")
	}
	rec := jobRec(t, r, jobID)
	if rec.Status != store.SyncJobReadyForReview {
		t.Fatalf("status after analysis = %q (%s), want ready_for_review", rec.Status, rec.ErrorMessage)
	}
	if strings.Contains(rec.CheckpointsJSON, "trimmed_ms") {
		t.Fatalf("parked report already carries trimmed_ms: %s", rec.CheckpointsJSON)
	}

	if err := st.RequestSyncJobMux(ctx, jobID); err != nil {
		t.Fatalf("RequestSyncJobMux: %v", err)
	}
	processed, err = w.ProcessOnce(ctx)
	if err != nil {
		t.Fatalf("mux ProcessOnce: %v", err)
	}
	if !processed {
		t.Fatalf("mux ProcessOnce processed nothing")
	}

	rec = jobRec(t, r, jobID)
	if rec.Status != store.SyncJobCompleted {
		t.Fatalf("status after mux = %q (%s), want completed", rec.Status, rec.ErrorMessage)
	}
	if rec.CalculatedOffsetMS != offsetMS {
		t.Fatalf("offset = %d, want %d", rec.CalculatedOffsetMS, offsetMS)
	}

	var report analyze.Report
	if err := json.Unmarshal([]byte(rec.CheckpointsJSON), &report); err != nil {
		t.Fatalf("decode report: %v", err)
	}
	gotTrimmed := int64(0)
	if report.Application != nil {
		gotTrimmed = report.Application.TrimmedMS
	}
	if wantTrimmed == 0 {
		if gotTrimmed != 0 || strings.Contains(rec.CheckpointsJSON, "trimmed_ms") {
			t.Fatalf("trimmed_ms = %d for a fitting dub, want none: %s", gotTrimmed, rec.CheckpointsJSON)
		}
	} else if gotTrimmed < wantTrimmed-250 || gotTrimmed > wantTrimmed+250 {
		t.Fatalf("trimmed_ms = %d, want %d ± 250", gotTrimmed, wantTrimmed)
	}
	if rule {
		if report.Application == nil || report.Application.Mode != "re-encoded" {
			t.Fatalf("application = %+v, want the rule encode reported as re-encoded", report.Application)
		}
		if !strings.Contains(report.Application.Note, "trimmed") {
			t.Fatalf("application note = %q, want it to name the trim", report.Application.Note)
		}
	}

	// The two seams: the no-rule paths take one TrimCopy and no encode; the
	// matched rule takes its one encode and no separate cut.
	if rule {
		if counting.encodes != 1 || counting.trims != 0 {
			t.Fatalf("rule job ran %d encodes and %d trims, want exactly one encode and no TrimCopy",
				counting.encodes, counting.trims)
		}
	} else if counting.encodes != 0 || counting.trims != 1 {
		t.Fatalf("copy job ran %d encodes and %d trims, want no encode and one TrimCopy",
			counting.encodes, counting.trims)
	}

	published := target
	if separate {
		if got := sha256File(t, target); got != targetBefore {
			t.Fatalf("separate mode rewrote the library target (%s -> %s)", targetBefore, got)
		}
		resolvedOut, err := filepath.EvalSymlinks(outDir)
		if err != nil {
			t.Fatalf("resolve output dir: %v", err)
		}
		published = filepath.Join(resolvedOut, "Movie (2020) [ArcA310]"+mux.SeparateSuffix)
		if rec.OutputPath != published {
			t.Fatalf("output_path = %q, want %q", rec.OutputPath, published)
		}
		if _, err := os.Stat(published); err != nil {
			t.Fatalf("separate deliverable missing: %v", err)
		}
	} else {
		if got := videoStreamHash(t, target); got != videoBefore {
			t.Fatalf("published video hash = %s, want the original %s (the video was re-encoded)", got, videoBefore)
		}
		if _, err := os.Stat(target + ".bak"); !os.IsNotExist(err) {
			t.Fatalf("publish wrote a backup beside the target (stat err = %v)", err)
		}
	}

	if ms := containerDurationMS(t, published); ms > 40250 {
		t.Fatalf("published container = %d ms, want at most 40250 ms (40 s film + 250 ms)", ms)
	}
	if n := audioStreamCount(t, published); n != 2 {
		t.Fatalf("published audio streams = %d, want the target's eng track plus the dub", n)
	}
	if codec := audioCodec(t, published, "a:1"); codec != wantCodec {
		t.Fatalf("published added-track codec = %q, want %q", codec, wantCodec)
	}
	if ms := packetSpanMS(t, published, "a:1"); ms > 40250 {
		t.Fatalf("published added track = %d ms, want at most 40250 ms", ms)
	} else if wantTrimmed == 0 {
		dubMS := probeTrimAudio(t, dub).durationMS
		if diff := ms - dubMS; diff < -250 || diff > 250 {
			t.Fatalf("fitting dub published as %d ms, want its %d ms within the mux's 250 ms", ms, dubMS)
		}
	}

	// Staging is removed with the finished job, as the existing real chain
	// proves; a leftover directory would make the next run see a different
	// fixture.
	if _, err := os.Stat(filepath.Join(work, "jobs", strconv.FormatInt(jobID, 10))); !os.IsNotExist(err) {
		t.Fatalf("staging should be removed after a completed job, stat err = %v", err)
	}
}

// makeTrimTarget writes a 40 s testsrc video and a 40 s AC3 "eng" track into a
// real Matroska target. Matroska states no per-stream duration for either, so
// this is also the fixture that forces the film clock onto its packet span.
func makeTrimTarget(t *testing.T, dir string) string {
	t.Helper()
	video := filepath.Join(dir, "testsrc.mkv")
	runTool(t, "ffmpeg", "-hide_banner", "-v", "error", "-y",
		"-f", "lavfi", "-i", "testsrc=size=320x240:rate=25:duration=40",
		"-c:v", "mpeg4", "-q:v", "5", "-an", video)
	audio := filepath.Join(dir, "target.eng.ac3")
	runTool(t, "ffmpeg", "-hide_banner", "-v", "error", "-y",
		"-f", "lavfi", "-i", "anoisesrc=color=pink:duration=40:sample_rate=48000",
		"-ac", "2", "-c:a", "ac3", "-b:a", "192k", audio)
	target := filepath.Join(dir, "Movie (2020) [ArcA310].mkv")
	// The language option belongs to the audio input, so it precedes it.
	runTool(t, "mkvmerge", "-o", target, "--quiet", video, "--language", "0:eng", audio)
	return target
}

// makeTrimDub writes a FLAC track in the .mka container the vault stages: the
// overhang cases use a 100 s dub, the fitting case a 40 s one.
func makeTrimDub(t *testing.T, vaultDir string, seconds int) string {
	t.Helper()
	path := filepath.Join(vaultDir, fmt.Sprintf("dub-%d.pl.mka", seconds))
	runTool(t, "ffmpeg", "-hide_banner", "-v", "error", "-y",
		"-f", "lavfi", "-i", fmt.Sprintf("anoisesrc=color=brown:duration=%d:sample_rate=48000", seconds),
		"-ac", "2", "-c:a", "flac", path)
	return path
}

// trimAudio is the real metadata a vault row is inserted from.
type trimAudio struct {
	codec      string
	channels   int
	sampleRate int
	durationMS int64
}

func probeTrimAudio(t *testing.T, path string) trimAudio {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-select_streams", "a:0",
		"-show_entries", "stream=codec_name,channels,sample_rate:format=duration",
		"-of", "json", path).Output()
	if err != nil {
		t.Fatalf("ffprobe %s: %v", path, err)
	}
	var probe struct {
		Streams []struct {
			CodecName  string `json:"codec_name"`
			Channels   int    `json:"channels"`
			SampleRate string `json:"sample_rate"`
		} `json:"streams"`
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if err := json.Unmarshal(out, &probe); err != nil {
		t.Fatalf("decode ffprobe %s: %v", path, err)
	}
	if len(probe.Streams) != 1 {
		t.Fatalf("ffprobe %s reported %d audio streams, want 1", path, len(probe.Streams))
	}
	rate, err := strconv.Atoi(probe.Streams[0].SampleRate)
	if err != nil {
		t.Fatalf("parse sample rate %q of %s: %v", probe.Streams[0].SampleRate, path, err)
	}
	seconds, err := strconv.ParseFloat(probe.Format.Duration, 64)
	if err != nil {
		t.Fatalf("parse duration %q of %s: %v", probe.Format.Duration, path, err)
	}
	return trimAudio{
		codec:      probe.Streams[0].CodecName,
		channels:   probe.Streams[0].Channels,
		sampleRate: rate,
		durationMS: int64(math.Round(seconds * 1000)),
	}
}

// insertProbedTrack archives a track with the metadata ffprobe actually
// reports. insertTrack's row is hard-coded PCM and would make the FLAC rule
// test match the wrong source codec.
func insertProbedTrack(t *testing.T, st *store.Store, mediaID int64, path string) int64 {
	t.Helper()
	meta := probeTrimAudio(t, path)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read track: %v", err)
	}
	sum := sha256.Sum256(data)
	res, err := st.DB.Exec(`INSERT INTO audio_tracks
		(vault_media_id, group_uuid, lang_iso2, lang_iso3, variant, file_path, sha256,
		 codec, channels, channel_count, sample_rate, duration_ms)
		VALUES (?, 'group-1', 'pl', 'pol', 'dubbing', ?, ?, ?, ?, ?, ?, ?)`,
		mediaID, path, hex.EncodeToString(sum[:]), meta.codec,
		fmt.Sprintf("%d.0", meta.channels), meta.channels, meta.sampleRate, meta.durationMS)
	if err != nil {
		t.Fatalf("insert probed track: %v", err)
	}
	id, _ := res.LastInsertId()
	return id
}

// videoStreamHash hashes the packet payload of the first video stream with
// ffmpeg's md5 muxer. A remux keeps those bytes; a re-encode cannot.
func videoStreamHash(t *testing.T, path string) string {
	t.Helper()
	out, err := exec.Command("ffmpeg", "-v", "error", "-i", path,
		"-map", "0:v:0", "-c", "copy", "-f", "md5", "-").Output()
	if err != nil {
		t.Fatalf("hash video stream of %s: %v", path, err)
	}
	hash := strings.TrimSpace(string(out))
	if hash == "" {
		t.Fatalf("hash video stream of %s: empty output", path)
	}
	return hash
}

// packetSpanMS measures one stream's demuxed timeline: max(pts + duration) −
// min(pts). Matroska rarely states a stream duration, so this is how a track's
// real published length is read without decoding it.
func packetSpanMS(t *testing.T, path, selector string) int64 {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-select_streams", selector,
		"-show_entries", "packet=pts_time,duration_time", "-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatalf("ffprobe packets of %s (%s): %v", path, selector, err)
	}
	var (
		minPTS  float64
		maxEnd  float64
		have    bool
		lastDur float64
	)
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Split(line, ",")
		if len(fields) == 0 || strings.TrimSpace(fields[0]) == "" || fields[0] == "N/A" {
			continue
		}
		pts, err := strconv.ParseFloat(strings.TrimSpace(fields[0]), 64)
		if err != nil {
			continue
		}
		dur := lastDur
		if len(fields) > 1 && strings.TrimSpace(fields[1]) != "" && fields[1] != "N/A" {
			if parsed, err := strconv.ParseFloat(strings.TrimSpace(fields[1]), 64); err == nil {
				dur = parsed
				lastDur = parsed
			}
		}
		end := pts + dur
		if !have {
			minPTS, maxEnd, have = pts, end, true
			continue
		}
		if pts < minPTS {
			minPTS = pts
		}
		if end > maxEnd {
			maxEnd = end
		}
	}
	if !have {
		t.Fatalf("no packets in stream %s of %s", selector, path)
	}
	return int64(math.Round((maxEnd - minPTS) * 1000))
}

func containerDurationMS(t *testing.T, path string) int64 {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error",
		"-show_entries", "format=duration", "-of", "default=nw=1:nk=1", path).Output()
	if err != nil {
		t.Fatalf("ffprobe duration of %s: %v", path, err)
	}
	seconds, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil {
		t.Fatalf("parse duration %q of %s: %v", strings.TrimSpace(string(out)), path, err)
	}
	return int64(math.Round(seconds * 1000))
}

func audioStreamCount(t *testing.T, path string) int {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-select_streams", "a",
		"-show_entries", "stream=index", "-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatalf("ffprobe audio streams of %s: %v", path, err)
	}
	if text := strings.TrimSpace(string(out)); text != "" {
		return len(strings.Fields(text))
	}
	return 0
}

func audioCodec(t *testing.T, path, selector string) string {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-select_streams", selector,
		"-show_entries", "stream=codec_name", "-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatalf("ffprobe codec of %s (%s): %v", path, selector, err)
	}
	return strings.TrimSpace(string(out))
}

func sha256File(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func runTool(t *testing.T, name string, args ...string) {
	t.Helper()
	if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
}
