package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestVaultTrackByID(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()

	season, episode := 1, 2
	mediaID, err := s.EnsureVaultMedia(ctx, VaultMediaRecord{
		MediaType:  "series",
		Title:      "Show",
		FolderPath: "/vault/Show",
	})
	if err != nil {
		t.Fatalf("EnsureVaultMedia: %v", err)
	}
	id, err := s.RecordVaultTrack(ctx, VaultTrackRecord{
		VaultMediaID:  mediaID,
		SeasonNumber:  &season,
		EpisodeNumber: &episode,
		GroupUUID:     "g",
		LangISO2:      "pl",
		LangISO3:      "pol",
		Variant:       "dubbing",
		FilePath:      "/vault/Show.S01E02.pl.mka",
		SHA256:        "abc",
		Codec:         "eac3",
		Channels:      "5.1",
		ChannelCount:  6,
		BitrateBPS:    640000,
		SampleRate:    48000,
		DurationMS:    1234,
	})
	if err != nil {
		t.Fatalf("RecordVaultTrack: %v", err)
	}

	rec, found, err := s.VaultTrackByID(ctx, id)
	if err != nil || !found {
		t.Fatalf("VaultTrackByID = (found=%v, err=%v)", found, err)
	}
	if rec.SeasonNumber == nil || *rec.SeasonNumber != 1 || rec.EpisodeNumber == nil || *rec.EpisodeNumber != 2 {
		t.Errorf("season/episode = %v/%v, want 1/2", rec.SeasonNumber, rec.EpisodeNumber)
	}
	if rec.FilePath != "/vault/Show.S01E02.pl.mka" || rec.SHA256 != "abc" || rec.LangISO3 != "pol" {
		t.Errorf("record = %+v", rec)
	}
	if rec.BitrateBPS != 640000 || rec.SampleRate != 48000 || rec.DurationMS != 1234 {
		t.Errorf("numeric fields = %+v", rec)
	}

	if _, found, err := s.VaultTrackByID(ctx, 4242); err != nil || found {
		t.Errorf("unknown id = (found=%v, err=%v), want (false, nil)", found, err)
	}
}

// TestRecordVaultTrackLosingMemberRaceReportsMemberExists covers the backstop
// after the pre-check: a writer that claims the member key between the read and
// the insert must still surface the typed collision, not the partial unique
// index's raw error.
func TestRecordVaultTrackLosingMemberRaceReportsMemberExists(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	mediaID := newVaultMedia(t, st.DB, "Race", "/vault/Race")

	loser := mustCreateVaultSet(t, st, VaultSetCreate{
		GroupUUID: "race-loser", VaultMediaID: mediaID,
	})
	winner := mustCreateVaultSet(t, st, VaultSetCreate{
		GroupUUID: "race-winner", VaultMediaID: mediaID,
	})

	// The hook runs after this call's pre-check found the key free; the winner
	// claims the same key before the insert below.
	beforeMemberInsert = func() {
		insertVaultSetMember(t, st, winner.ID, mediaID, nil, nil, "pl", "dubbing")
	}
	t.Cleanup(func() { beforeMemberInsert = nil })

	_, err = st.RecordVaultTrack(ctx, VaultTrackRecord{
		VaultMediaID: mediaID, GroupUUID: "race-loser", LangISO2: "pl",
		Variant: "dubbing", FilePath: "/vault/race.pl.mka", SHA256: "sha-race",
		Codec: "eac3", Channels: "2.0", ChannelCount: 2, SetID: loser.ID,
	})
	if err == nil {
		t.Fatal("the losing RecordVaultTrack succeeded, want a member-exists error")
	}
	if !errors.Is(err, ErrVaultSetMemberExists) {
		t.Errorf("losing error = %v, want ErrVaultSetMemberExists", err)
	}
	for _, want := range []string{"pl/dubbing", fmt.Sprint(winner.ID)} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("losing error = %q, want it to name %q", err, want)
		}
	}
}
