package extract

import (
	"context"
	"testing"

	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/store"
)

// TestIngestTagsTheArchivedLanguageAndTitle pins #324: both archive paths
// write the selected track's ISO 639-2/B language code and its display name as
// the stream title. The values come from the approved language, so a donor
// whose own tag and release name say English is still archived as the Polish
// track the operator chose — the filename is never read.
func TestIngestTagsTheArchivedLanguageAndTitle(t *testing.T) {
	tool(t, "ffmpeg")
	tool(t, "ffprobe")
	tool(t, "mkvmerge")

	// The donor track is tagged English and the release name says ENGLISH;
	// the approval names Polish and confirmed it.
	selections := []store.ImportTrackSelection{{
		StreamIndex:       0,
		LangISO2:          "pol",
		ProbedLangISO2:    "eng",
		LanguageConfirmed: true,
		Mux:               true,
		TrackRole:         store.TrackRoleArchival,
	}}
	want, ok := probe.ParseLanguage("pol")
	if !ok {
		t.Fatal("probe.ParseLanguage(pol) = false, want the table entry")
	}

	cases := []struct {
		name  string
		build func(t *testing.T, dir string) string
	}{
		{
			name: "matroska",
			build: func(t *testing.T, dir string) string {
				return buildAudioDonor(t, dir, "Movie 2021 ENGLISH 1080p.mkv",
					testDonorTrack{lang: "eng", seconds: 0.5, channels: 2})
			},
		},
		{
			name: "ffmpeg",
			build: func(t *testing.T, dir string) string {
				return buildMP4Donor(t, dir, "Movie 2021 ENGLISH 1080p.mp4", "eng", 0.5, 2)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			var captured []StagedTrack
			w := h.workerWithTranscoder(t, &fakeTranscoder{available: true},
				func(_ context.Context, _ store.ImportExtractionJob, tracks []StagedTrack) error {
					captured = tracks
					return nil
				})
			donor := tc.build(t, t.TempDir())
			id := h.seedApproved(donor, selections)
			if processed, err := w.ProcessOnce(h.ctx); err != nil || !processed {
				t.Fatalf("ProcessOnce = (%v, %v), want (true, nil)", processed, err)
			}
			if status, msg := h.status(id); status != "completed" || msg != "" {
				t.Fatalf("status = %q err %q, want completed", status, msg)
			}
			if len(captured) != 1 {
				t.Fatalf("staged tracks = %d, want 1", len(captured))
			}
			if captured[0].Language != want.Code {
				t.Errorf("staged language = %q, want %q", captured[0].Language, want.Code)
			}

			info, err := h.worker.prober.Probe(h.ctx, captured[0].Path)
			if err != nil {
				t.Fatalf("probe staged file: %v", err)
			}
			if len(info.Tracks) != 1 {
				t.Fatalf("staged file has %d audio tracks, want 1", len(info.Tracks))
			}
			got := info.Tracks[0]
			if got.LanguageISO2B != want.ISO2B {
				t.Errorf("archived language tag = %q, want the database lang_iso3 %q",
					got.LanguageISO2B, want.ISO2B)
			}
			if got.Title != want.Name {
				t.Errorf("archived title = %q, want %q", got.Title, want.Name)
			}
		})
	}
}
