package syncjob

import (
	"bytes"
	"context"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Subject412/dubarr/backend/internal/analyze"
	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/reflang"
	syncpkg "github.com/Subject412/dubarr/backend/internal/sync"
)

// The issue's pair (#249): the container claims a 600.021 s target track
// against a 660.000 s donor, but the whole decode of that track ends a few
// samples before the probe's claim. The donor decode holds exactly what the
// probe said, so only the target is short.
const (
	issueProbeTargetSec      = 600.021
	issueProbeDonorSec       = 660.000
	issueProbeBaseSec        = issueProbeTargetSec // min(target, donor)
	issueDecodedTargetFrames = 4_800_108           // 600.0135 s at 8 kHz
	issueDecodedDonorFrames  = 5_280_000           // 660.000 s at 8 kHz
)

// TestPlanBaseSec is the clamp's own table: the carried mode base is an upper
// bound, never a floor, and the decoded pair is the truth. A base the decodes
// cannot serve shrinks; a base they can serve is kept byte-identical; a
// nonsensical decoded duration is an error rather than a silent fallback.
func TestPlanBaseSec(t *testing.T) {
	cases := []struct {
		name                   string
		carried, target, donor float64
		want                   float64
		wantErr                bool
	}{
		{
			name:    "carried overstates the decoded target",
			carried: issueProbeBaseSec, target: 600.0135, donor: 660,
			want: 600.0135,
		},
		{
			name:    "carried equals the decoded base",
			carried: 600.0135, target: 600.0135, donor: 660,
			want: 600.0135,
		},
		{
			name:    "decoded donor understates the carried base",
			carried: 600.000, target: 600.0135, donor: 600.000,
			want: 600.000,
		},
		{
			name:    "carried understates both decodes and is never grown",
			carried: 599.500, target: 600.0135, donor: 660,
			want: 599.500,
		},
		{
			name:    "no carried claim takes the shorter decode",
			carried: 0, target: 600.0135, donor: 660,
			want: 600.0135,
		},
		{
			name:    "negative carried means no claim",
			carried: -1, target: 60, donor: 66,
			want: 60,
		},
		{
			name:    "decoded target is zero",
			carried: 600, target: 0, donor: 660,
			wantErr: true,
		},
		{
			name:    "decoded donor is zero",
			carried: 600, target: 660, donor: 0,
			wantErr: true,
		},
		{
			name:    "decoded target is negative",
			carried: 600, target: -5, donor: 660,
			wantErr: true,
		},
		{
			name:    "decoded target is NaN",
			carried: 600, target: math.NaN(), donor: 660,
			wantErr: true,
		},
		{
			name:    "decoded donor is +Inf",
			carried: 600, target: 660, donor: math.Inf(1),
			wantErr: true,
		},
		{
			name:    "carried is NaN",
			carried: math.NaN(), target: 600, donor: 660,
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := planBaseSec(tc.carried, tc.target, tc.donor)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("planBaseSec(%v, %v, %v) = %v, want an error",
						tc.carried, tc.target, tc.donor, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("planBaseSec(%v, %v, %v): %v", tc.carried, tc.target, tc.donor, err)
			}
			if got != tc.want {
				t.Errorf("planBaseSec(%v, %v, %v) = %v, want %v",
					tc.carried, tc.target, tc.donor, got, tc.want)
			}
		})
	}
}

// TestDecodedWAVSeconds reads a header-only WAV's real frame count. The header
// declares the audio; the file is extended to that length because wav.Open
// clamps the declared data chunk to the bytes the file actually holds.
func TestDecodedWAVSeconds(t *testing.T) {
	dir := t.TempDir()

	t.Run("exact seconds at the analysis rate", func(t *testing.T) {
		path := filepath.Join(dir, "decoded.wav")
		if err := writeSizedWAV(path, 100_000, windowSampleRate); err != nil {
			t.Fatal(err)
		}
		got, err := decodedWAVSeconds(path)
		if err != nil {
			t.Fatalf("decodedWAVSeconds: %v", err)
		}
		if want := 12.5; math.Abs(got-want) > 1e-12 {
			t.Errorf("decodedWAVSeconds = %v s, want %v s", got, want)
		}
	})

	t.Run("missing file", func(t *testing.T) {
		if _, err := decodedWAVSeconds(filepath.Join(dir, "missing.wav")); err == nil {
			t.Fatal("decodedWAVSeconds(missing) = nil error, want a loud read failure")
		}
	})

	t.Run("no audio", func(t *testing.T) {
		path := filepath.Join(dir, "empty.wav")
		if err := writeSizedWAV(path, 0, windowSampleRate); err != nil {
			t.Fatal(err)
		}
		if _, err := decodedWAVSeconds(path); err == nil {
			t.Fatal("decodedWAVSeconds(0 frames) = nil error, want an error naming the path")
		}
	})
}

// TestWholeAnalysisPlansFromDecodedWAVs is the issue's geometry: the carried
// probe base is 600.021 s, the decoded target holds 600.0135 s. The whole-file
// plan must be made from the decoded base, so its 85 % window ends exactly at
// the last decoded sample instead of asking for audio that is not there.
func TestWholeAnalysisPlansFromDecodedWAVs(t *testing.T) {
	jr := wholeRunFixture(t, issueProbeBaseSec, issueDecodedTargetFrames, issueDecodedDonorFrames)
	engine := &wholeRunEngine{}

	run, err := wholeRunService().runWhole(context.Background(), engine, jr)
	if err != nil {
		t.Fatalf("runWhole: %v", err)
	}

	decodedTargetSec := float64(issueDecodedTargetFrames) / windowSampleRate
	oneSample := 1.0 / windowSampleRate

	jobs := engine.jobs()
	if len(jobs) == 0 {
		t.Fatal("the whole-file pass ran no engine job")
	}
	for _, job := range jobs {
		if end := job.SliceStartSec + job.SliceLenSec; end > decodedTargetSec+oneSample {
			t.Errorf("engine job %.6f+%.6f ends at %.6f s, decoded target holds %.6f s",
				job.SliceStartSec, job.SliceLenSec, end, decodedTargetSec)
		}
	}

	checkpoint := checkpointAt(t, run.Report, 85)
	if want := 410.0135; math.Abs(checkpoint.SliceStartSec-want) > 1e-9 {
		t.Errorf("85%% slice_start_sec = %v, want %v", checkpoint.SliceStartSec, want)
	}
	if want := sliceLenSec(analyze.DefaultConfig()); checkpoint.SliceLenSec != want {
		t.Errorf("85%% slice_len_sec = %v, want %v", checkpoint.SliceLenSec, want)
	}
	if end := checkpoint.SliceStartSec + checkpoint.SliceLenSec; math.Abs(end-decodedTargetSec) > oneSample {
		t.Errorf("85%% window ends at %.6f s, decoded target ends at %.6f s", end, decodedTargetSec)
	}
}

// TestFullModeKeepsTheTargetDurationForPiecewise guards the base clamp's one
// regression: a full mode that carried no duration (DurationSec == 0) must
// leave Analyze to derive each source's own length from the staged WAVs. If the
// clamp overwrites DurationSec with min(decoded), both lengths collapse to the
// shorter donor, tileToFilm ends the last segment at the donor and the rendered
// dub loses the film's tail while TailSilenceMS reads 0.
func TestFullModeKeepsTheTargetDurationForPiecewise(t *testing.T) {
	const donorFrames = 4_800_000 // 600.000 s: shorter than the decoded target
	jr := wholeRunFixture(t, 0, issueDecodedTargetFrames, donorFrames)
	jr.cfg.Piecewise = analyze.DefaultPiecewisePolicy()
	jr.cfg.Piecewise.Enabled = true
	engine := &wholeRunEngine{}

	run, err := wholeRunService().runWhole(context.Background(), engine, jr)
	if err != nil {
		t.Fatalf("runWhole: %v", err)
	}
	if run.Report.Piecewise == nil {
		t.Fatal("report.Piecewise is nil: the dense plan ran and must be reported")
	}
	if reason := run.Report.Piecewise.RejectedReason; reason != "" {
		t.Fatalf("piecewise rejected: %s", reason)
	}
	segments := run.Report.Piecewise.Segments
	if len(segments) == 0 {
		t.Fatal("piecewise report has no segments")
	}
	decodedTargetSec := float64(issueDecodedTargetFrames) / windowSampleRate
	decodedDonorSec := float64(donorFrames) / windowSampleRate
	if got := segments[len(segments)-1].EndSec; math.Abs(got-decodedTargetSec) > 1e-9 {
		t.Errorf("last segment ends at %v s, want the film/target length %v s (the donor holds %v s)",
			got, decodedTargetSec, decodedDonorSec)
	}
}

// TestWholeAnalysisFailsLoudlyOnAnUnreadableWAV is the edge case: a decode that
// wrote no audio is a syncjob error naming the file, never a silent reuse of the
// probe base, and it fails before the engine is asked for anything.
func TestWholeAnalysisFailsLoudlyOnAnUnreadableWAV(t *testing.T) {
	jr := wholeRunFixture(t, issueProbeBaseSec, issueDecodedTargetFrames, 0)
	engine := &wholeRunEngine{}

	_, err := wholeRunService().runWhole(context.Background(), engine, jr)
	if err == nil {
		t.Fatal("runWhole = nil error, want a loud whole-decode duration failure")
	}
	if !strings.Contains(err.Error(), "syncjob: whole decode duration") {
		t.Errorf("runWhole error = %q, want it to name the whole decode duration", err)
	}
	if jobs := engine.jobs(); len(jobs) != 0 {
		t.Errorf("engine ran %d job(s) after the WAV read failed, want none", len(jobs))
	}
}

// TestWholeAnalysisKeepsTheModeBaseWhenItFits is the unchanged-healthy-pair
// guard: when the carried base is at or below both decodes, it stays the base
// and the six checkpoints are exactly the pre-change plan.
func TestWholeAnalysisKeepsTheModeBaseWhenItFits(t *testing.T) {
	const (
		probeTarget = 600.021
		probeDonor  = 600.000
		carried     = probeDonor // min(probe target, probe donor)
	)
	// The decoded target is longer than the probe's claim: the clamp must not
	// grow the carried base to meet it.
	jr := wholeRunFixture(t, carried, issueDecodedTargetFrames, 4_800_000)
	engine := &wholeRunEngine{}

	run, err := wholeRunService().runWhole(context.Background(), engine, jr)
	if err != nil {
		t.Fatalf("runWhole: %v", err)
	}

	// The probe timing the mode decision made its plan from, before this
	// change: an equal-or-shorter donor must reproduce it field by field.
	probeTiming := analyze.Timing{
		Target: analyze.SourceTiming{DurationSec: probeTarget, OriginKnown: true},
		Donor:  analyze.SourceTiming{DurationSec: probeDonor, OriginKnown: true},
	}
	want, err := analyze.PlanWindows(probeTiming, analyze.DefaultCheckpointPositionsPct,
		sliceLenSec(analyze.DefaultConfig()))
	if err != nil {
		t.Fatalf("reference plan: %v", err)
	}
	if len(run.Report.Checkpoints) != len(want) {
		t.Fatalf("checkpoints = %d, want %d", len(run.Report.Checkpoints), len(want))
	}
	for i := range want {
		got := run.Report.Checkpoints[i]
		if math.Abs(got.SliceStartSec-want[i].FilmStartSec) > 1e-9 {
			t.Errorf("checkpoint %d%% slice_start_sec = %v, want %v",
				got.PositionPct, got.SliceStartSec, want[i].FilmStartSec)
		}
		if got.SliceLenSec != want[i].LenSec {
			t.Errorf("checkpoint %d%% slice_len_sec = %v, want %v",
				got.PositionPct, got.SliceLenSec, want[i].LenSec)
		}
	}
}

// wholeRunService is the service seam runWhole needs: the decodes are already
// fixtures on disk, so the decode stub writes nothing.
func wholeRunService() *Service {
	return &Service{
		wholeDecode: func(context.Context, string, string, int, string, string) error { return nil },
	}
}

// wholeRunFixture builds the jobRun runWhole consumes: a carried duration base
// and two header-only WAVs of the given frame counts, as the whole decodes
// would have written them.
func wholeRunFixture(t *testing.T, carried float64, targetFrames, donorFrames int64) jobRun {
	t.Helper()
	dir := t.TempDir()
	targetWAV := filepath.Join(dir, "target.wav")
	donorWAV := filepath.Join(dir, "donor.wav")
	for path, frames := range map[string]int64{targetWAV: targetFrames, donorWAV: donorFrames} {
		if err := writeSizedWAV(path, frames, windowSampleRate); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	return jobRun{
		jobID: 1,
		cfg:   analyze.DefaultConfig(),
		req: analyze.Request{
			TargetPath:       targetWAV,
			DonorPath:        donorWAV,
			DurationSec:      carried,
			TargetTracks:     []probe.AudioTrack{{Index: 0, Channels: 2, Language: "eng", LanguageISO1: "en"}},
			VaultTracks:      []probe.AudioTrack{{Index: 0, Channels: 2, Language: "pl", LanguageISO1: "pl"}, {Index: 1, Channels: 2, Language: "en", LanguageISO1: "en"}},
			Policy:           reflang.Languages{},
			OriginalLanguage: "eng",
		},
		decode: analysisDecode{
			targetPath: filepath.Join(dir, "Movie.mkv"),
			donorPath:  filepath.Join(dir, "track.pl.mka"),
			targetWAV:  targetWAV,
			donorWAV:   donorWAV,
		},
	}
}

// wholeRunEngine answers every whole-file checkpoint exactly as it was planned,
// so the echo check passes, and remembers each job's slice for the span
// assertion.
type wholeRunEngine struct {
	mu       sync.Mutex
	admitted []syncpkg.Job
}

func (e *wholeRunEngine) Run(_ context.Context, job syncpkg.Job) (syncpkg.Result, error) {
	e.mu.Lock()
	e.admitted = append(e.admitted, job)
	e.mu.Unlock()
	return syncpkg.Result{
		OffsetMS:           -340,
		CorrelationQuality: 0.9,
		SampleRate:         windowSampleRate,
		Analyzed:           syncpkg.Analyzed{Start: job.SliceStartSec, Len: job.SliceLenSec},
	}, nil
}

func (e *wholeRunEngine) jobs() []syncpkg.Job {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]syncpkg.Job(nil), e.admitted...)
}

func checkpointAt(t *testing.T, report analyze.Report, pct int) analyze.Checkpoint {
	t.Helper()
	for _, checkpoint := range report.Checkpoints {
		if checkpoint.PositionPct == pct {
			return checkpoint
		}
	}
	t.Fatalf("report has no checkpoint at %d%%", pct)
	return analyze.Checkpoint{}
}

// writeSizedWAV writes a PCM16 mono WAV whose header declares frames of audio
// at sampleRate, then extends the file to the declared data length. No samples
// are written (the file is sparse), which is what lets a fixture describe a
// 600 s decode without allocating it. wav.Open clamps a declared chunk to the
// bytes the file holds, so the extension is what makes the frame count real.
func writeSizedWAV(path string, frames int64, sampleRate int) error {
	const bits = 16
	const sampleBytes = bits / 8
	dataSize := uint32(frames * sampleBytes)

	var buf bytes.Buffer
	buf.WriteString("RIFF")
	binary.Write(&buf, binary.LittleEndian, uint32(36))
	buf.WriteString("WAVEfmt ")
	binary.Write(&buf, binary.LittleEndian, uint32(16))
	binary.Write(&buf, binary.LittleEndian, uint16(1)) // PCM
	binary.Write(&buf, binary.LittleEndian, uint16(1)) // mono
	binary.Write(&buf, binary.LittleEndian, uint32(sampleRate))
	binary.Write(&buf, binary.LittleEndian, uint32(sampleRate*sampleBytes))
	binary.Write(&buf, binary.LittleEndian, uint16(sampleBytes)) // block align
	binary.Write(&buf, binary.LittleEndian, uint16(bits))
	buf.WriteString("data")
	binary.Write(&buf, binary.LittleEndian, dataSize)

	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	if _, err := file.Write(buf.Bytes()); err != nil {
		file.Close()
		return err
	}
	if err := file.Truncate(int64(buf.Len()) + int64(dataSize)); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}
