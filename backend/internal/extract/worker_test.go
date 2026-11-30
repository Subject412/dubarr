package extract

import (
	"context"
	"testing"

	"github.com/Subject412/dubarr/backend/internal/store"
)

// TestExtractionCarriesReplaceTrackID proves a replacement approval travels the
// ordinary extraction path: the selected stream is extracted (it is not a reuse
// entry), and the vault hook receives the audio_tracks id to replace on the
// job's selection, which is what it forwards to vault.Request.ReplaceTrackID.
func TestExtractionCarriesReplaceTrackID(t *testing.T) {
	h := newHarness(t)
	var (
		capturedJob    store.ImportExtractionJob
		capturedTracks []StagedTrack
	)
	w, err := New(Dependencies{
		Store:    h.db,
		Settings: h.worker.settings,
		DataDir:  h.data,
		Prober:   h.worker.prober,
		VaultHook: func(_ context.Context, job store.ImportExtractionJob, tracks []StagedTrack) error {
			capturedJob, capturedTracks = job, tracks
			return nil
		},
		Logf: func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("extract.New with vault hook: %v", err)
	}
	donor := buildAudioDonor(t, t.TempDir(), "Movie PL.mkv", testDonorTrack{lang: "pol", seconds: 0.1, channels: 1})
	id := h.seedApproved(donor, []store.ImportTrackSelection{{
		StreamIndex:         0,
		LangISO2:            "pl",
		ProbedLangISO2:      "pl",
		Mux:                 true,
		ReplaceVaultTrackID: 41,
	}})
	if processed, err := w.ProcessOnce(h.ctx); err != nil || !processed {
		t.Fatalf("ProcessOnce = (%v, %v), want (true, nil)", processed, err)
	}
	if status, msg := h.status(id); status != "completed" || msg != "" {
		t.Fatalf("status = %q err %q, want completed", status, msg)
	}
	if len(capturedTracks) != 1 || capturedTracks[0].Path == "" {
		t.Fatalf("staged = %+v, want the replacement stream extracted", capturedTracks)
	}
	if len(capturedJob.SelectedTracks) != 1 {
		t.Fatalf("hook selection = %+v, want 1", capturedJob.SelectedTracks)
	}
	if got := capturedJob.SelectedTracks[0].ReplaceVaultTrackID; got != 41 {
		t.Errorf("ReplaceVaultTrackID = %d, want 41", got)
	}
	if got := capturedJob.SelectedTracks[0].ReuseVaultTrackID; got != 0 {
		t.Errorf("ReuseVaultTrackID = %d, want 0 for a replacement", got)
	}
}
