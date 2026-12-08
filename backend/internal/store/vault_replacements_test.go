package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func allVaultReplacementStatuses() []VaultReplacementStatus {
	return []VaultReplacementStatus{
		VaultReplacementPrepared,
		VaultReplacementCompleted,
		VaultReplacementRolledBack,
		VaultReplacementNeedsAttention,
	}
}

// legalVaultReplacementMoves is the plan's transition table, hand-written so a
// widening of vaultReplacementTransitions fails here instead of silently
// loosening the guarded UPDATE.
func legalVaultReplacementMoves() [][2]VaultReplacementStatus {
	return [][2]VaultReplacementStatus{
		{VaultReplacementPrepared, VaultReplacementCompleted},      // the swap committed
		{VaultReplacementPrepared, VaultReplacementRolledBack},     // compensated
		{VaultReplacementPrepared, VaultReplacementNeedsAttention}, // unprovable
	}
}

func vaultReplacementMoveIsLegal(from, to VaultReplacementStatus) bool {
	for _, move := range legalVaultReplacementMoves() {
		if move[0] == from && move[1] == to {
			return true
		}
	}
	return false
}

// TestVaultReplacementTransitionTable asserts every declared move is true and
// every other pair of statuses is false, including self-moves and any move out
// of a terminal status.
func TestVaultReplacementTransitionTable(t *testing.T) {
	for _, from := range allVaultReplacementStatuses() {
		for _, to := range allVaultReplacementStatuses() {
			want := vaultReplacementMoveIsLegal(from, to)
			if got := CanTransitionVaultReplacement(from, to); got != want {
				t.Errorf("CanTransitionVaultReplacement(%q, %q) = %v, want %v", from, to, got, want)
			}
		}
	}
}

// TestVaultReplacementTerminalStatusesDeriveFromTable proves terminal is
// terminal: only prepared has an outgoing move, so the other three can never be
// re-entered.
func TestVaultReplacementTerminalStatusesDeriveFromTable(t *testing.T) {
	for _, status := range allVaultReplacementStatuses() {
		terminal := len(vaultReplacementTransitions[status]) == 0
		if status == VaultReplacementPrepared && terminal {
			t.Fatalf("prepared must have outgoing moves")
		}
		if status != VaultReplacementPrepared && !terminal {
			t.Fatalf("%q has outgoing moves, want terminal", status)
		}
	}
}

// seedReplacementTrack inserts the media and audio_tracks row a replacement
// closes over and returns the track id.
func seedReplacementTrack(t *testing.T, s *Store) int64 {
	t.Helper()
	ctx := context.Background()
	mediaID, err := s.EnsureVaultMedia(ctx, VaultMediaRecord{
		MediaType: "movie",
		Title:     "Spirited Away",
		Year:      2001,
		TMDBID:    129,
	})
	if err != nil {
		t.Fatalf("EnsureVaultMedia: %v", err)
	}
	id, err := s.RecordVaultTrack(ctx, VaultTrackRecord{
		VaultMediaID: mediaID,
		GroupUUID:    "group-1",
		LangISO2:     "pl",
		LangISO3:     "pol",
		Variant:      "standard",
		FilePath:     "movies/Spirited Away (2001)/Spirited Away (2001).pl.mka",
		SHA256:       "old-sha",
		Codec:        "ac3",
		Channels:     "5.1",
		ChannelCount: 6,
		BitrateBPS:   640000,
	})
	if err != nil {
		t.Fatalf("RecordVaultTrack: %v", err)
	}
	return id
}

func seedImportQueue(t *testing.T, s *Store) int64 {
	t.Helper()
	res, err := s.DB.Exec(
		`INSERT INTO import_queue (source_file_path, filename, file_size, status)
		 VALUES ('/donor.mkv', 'donor.mkv', 1, 'completed')`)
	if err != nil {
		t.Fatalf("insert import_queue: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("import_queue id: %v", err)
	}
	return id
}

func TestVaultReplacementWorkflow(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	trackID := seedReplacementTrack(t, s)
	queueID := seedImportQueue(t, s)

	mediaID, err := s.EnsureVaultMedia(ctx, VaultMediaRecord{
		MediaType: "movie", Title: "Spirited Away", Year: 2001, TMDBID: 129,
	})
	if err != nil {
		t.Fatalf("EnsureVaultMedia: %v", err)
	}
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	id, err := s.CreateVaultReplacement(ctx, VaultReplacementRecord{
		TrackID:       trackID,
		ImportQueueID: queueID,
		VaultMediaID:  mediaID,
		LangISO2:      "pl",
		FinalPath:     "movies/Spirited Away (2001)/Spirited Away (2001).pl.mka",
		TrashPath:     ".trash/20261130T120000Z-1-old-sha-Spirited Away (2001).pl.mka",
		OldSHA256:     "old-sha",
		NewSHA256:     "new-sha",
		Status:        VaultReplacementPrepared,
		Actor:         "operator",
		Reason:        "better dub",
		StartedAt:     now,
		Detail:        `{"codec":"eac3"}`,
	})
	if err != nil {
		t.Fatalf("CreateVaultReplacement: %v", err)
	}

	rec, found, err := s.VaultReplacementByID(ctx, id)
	if err != nil || !found {
		t.Fatalf("VaultReplacementByID = (found=%v, err=%v)", found, err)
	}
	if rec.Status != VaultReplacementPrepared || rec.TrackID != trackID || rec.ImportQueueID != queueID ||
		rec.OldSHA256 != "old-sha" || rec.NewSHA256 != "new-sha" ||
		rec.FinalPath != "movies/Spirited Away (2001)/Spirited Away (2001).pl.mka" ||
		rec.TrashPath != ".trash/20261130T120000Z-1-old-sha-Spirited Away (2001).pl.mka" ||
		rec.Actor != "operator" || rec.Reason != "better dub" || rec.Detail != `{"codec":"eac3"}` ||
		!rec.StartedAt.Equal(now) || !rec.FinishedAt.IsZero() {
		t.Fatalf("record = %+v", rec)
	}
	prepared, err := s.ListPreparedVaultReplacements(ctx)
	if err != nil {
		t.Fatalf("ListPreparedVaultReplacements: %v", err)
	}
	if len(prepared) != 1 || prepared[0].ID != id {
		t.Fatalf("prepared rows = %+v, want the new row", prepared)
	}

	if err := s.CompleteVaultReplacement(ctx, id, VaultTrackUpdate{
		TrackID:       trackID,
		OldSHA256:     "old-sha",
		SHA256:        "new-sha",
		Codec:         "eac3",
		Channels:      "2.0",
		ChannelCount:  2,
		BitrateBPS:    1536000,
		SampleRate:    48000,
		SourceFPS:     23.976,
		DurationMS:    11620,
		ImportQueueID: queueID,
	}, now.Add(time.Minute)); err != nil {
		t.Fatalf("CompleteVaultReplacement: %v", err)
	}

	track, found, err := s.VaultTrackByID(ctx, trackID)
	if err != nil || !found {
		t.Fatalf("VaultTrackByID = (found=%v, err=%v)", found, err)
	}
	if track.SHA256 != "new-sha" || track.Codec != "eac3" || track.Channels != "2.0" ||
		track.ChannelCount != 2 || track.BitrateBPS != 1536000 || track.DurationMS != 11620 ||
		track.ImportQueueID != queueID {
		t.Errorf("track after completion = %+v", track)
	}
	// Identity columns are not the writer's to change.
	if track.ID != trackID || track.VaultMediaID != mediaID || track.GroupUUID != "group-1" ||
		track.LangISO2 != "pl" || track.LangISO3 != "pol" || track.Variant != "standard" ||
		track.FilePath != "movies/Spirited Away (2001)/Spirited Away (2001).pl.mka" {
		t.Errorf("identity changed: %+v", track)
	}

	rec, _, err = s.VaultReplacementByID(ctx, id)
	if err != nil {
		t.Fatalf("VaultReplacementByID: %v", err)
	}
	if rec.Status != VaultReplacementCompleted || !rec.FinishedAt.Equal(now.Add(time.Minute)) {
		t.Fatalf("closed record = %+v, want completed at the completion time", rec)
	}
	if prepared, err := s.ListPreparedVaultReplacements(ctx); err != nil || len(prepared) != 0 {
		t.Fatalf("prepared rows after completion = %+v (err %v), want none", prepared, err)
	}

	// Terminal is terminal: the guarded UPDATE refuses a second close.
	if err := s.FinishVaultReplacement(ctx, id, VaultReplacementRolledBack, "", now); !errors.Is(err, ErrVaultReplacementNotPrepared) {
		t.Fatalf("second Finish error = %v, want ErrVaultReplacementNotPrepared", err)
	}
}

func TestCompleteVaultReplacementGuardsTheOldDigest(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	trackID := seedReplacementTrack(t, s)
	now := time.Now().UTC()

	id, err := s.CreateVaultReplacement(ctx, VaultReplacementRecord{
		TrackID:      trackID,
		VaultMediaID: 1,
		LangISO2:     "pl",
		FinalPath:    "a.pl.mka",
		TrashPath:    ".trash/a.pl.mka",
		OldSHA256:    "stale-sha",
		NewSHA256:    "new-sha",
		StartedAt:    now,
	})
	if err != nil {
		t.Fatalf("CreateVaultReplacement: %v", err)
	}
	err = s.CompleteVaultReplacement(ctx, id, VaultTrackUpdate{
		TrackID:      trackID,
		OldSHA256:    "stale-sha",
		SHA256:       "new-sha",
		Codec:        "eac3",
		Channels:     "5.1",
		ChannelCount: 6,
	}, now)
	if !errors.Is(err, ErrVaultTrackChanged) {
		t.Fatalf("CompleteVaultReplacement error = %v, want ErrVaultTrackChanged", err)
	}
	track, _, err := s.VaultTrackByID(ctx, trackID)
	if err != nil {
		t.Fatalf("VaultTrackByID: %v", err)
	}
	if track.SHA256 != "old-sha" || track.Codec != "ac3" {
		t.Errorf("track changed despite the failed guard: %+v", track)
	}
	rec, _, err := s.VaultReplacementByID(ctx, id)
	if err != nil {
		t.Fatalf("VaultReplacementByID: %v", err)
	}
	if rec.Status != VaultReplacementPrepared {
		t.Errorf("replacement status = %q, want prepared after the rollback", rec.Status)
	}
}

func TestCreateVaultReplacementRequiresVaultRelativePaths(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	base := VaultReplacementRecord{
		TrackID:      1,
		VaultMediaID: 1,
		LangISO2:     "pl",
		FinalPath:    "a.pl.mka",
		TrashPath:    ".trash/a.pl.mka",
		OldSHA256:    "old",
		NewSHA256:    "new",
		StartedAt:    time.Now().UTC(),
	}
	cases := []struct {
		name   string
		mutate func(*VaultReplacementRecord)
	}{
		{"absolute final", func(r *VaultReplacementRecord) { r.FinalPath = "/vault/a.pl.mka" }},
		{"absolute trash", func(r *VaultReplacementRecord) { r.TrashPath = "/tmp/trash/a.pl.mka" }},
		{"empty digests", func(r *VaultReplacementRecord) { r.OldSHA256, r.NewSHA256 = "", "" }},
		{"not prepared", func(r *VaultReplacementRecord) { r.Status = VaultReplacementCompleted }},
	}
	for _, tc := range cases {
		rec := base
		tc.mutate(&rec)
		if _, err := s.CreateVaultReplacement(ctx, rec); err == nil {
			t.Errorf("%s: CreateVaultReplacement = nil error, want a refusal", tc.name)
		}
	}
}

// TestCountPreparedVaultReplacementsForQueueIsScoped proves the count a failed
// whole-set upgrade leans on sees only the open rows one queue row wrote: a
// completed row and another queue's prepared row must not read as a write.
func TestCountPreparedVaultReplacementsForQueueIsScoped(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	trackID := seedReplacementTrack(t, s)
	queueA := seedImportQueue(t, s)
	res, err := s.DB.Exec(
		`INSERT INTO import_queue (source_file_path, filename, file_size, status)
		 VALUES ('/other.mkv', 'other.mkv', 1, 'completed')`)
	if err != nil {
		t.Fatalf("insert the second import_queue: %v", err)
	}
	queueB, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("second import_queue id: %v", err)
	}

	newPrepared := func(queueID int64) int64 {
		t.Helper()
		id, err := s.CreateVaultReplacement(ctx, VaultReplacementRecord{
			TrackID:       trackID,
			ImportQueueID: queueID,
			VaultMediaID:  1,
			LangISO2:      "pl",
			FinalPath:     "a.pl.mka",
			TrashPath:     ".trash/a.pl.mka",
			OldSHA256:     "old",
			NewSHA256:     "new",
			StartedAt:     time.Now().UTC(),
		})
		if err != nil {
			t.Fatalf("CreateVaultReplacement for queue %d: %v", queueID, err)
		}
		return id
	}

	completedA := newPrepared(queueA)
	if err := s.FinishVaultReplacement(ctx, completedA, VaultReplacementCompleted, "", time.Now().UTC()); err != nil {
		t.Fatalf("close the completed row: %v", err)
	}
	preparedA := newPrepared(queueA)
	preparedB := newPrepared(queueB)

	got, err := s.CountPreparedVaultReplacementsForQueue(ctx, queueA)
	if err != nil {
		t.Fatalf("CountPreparedVaultReplacementsForQueue(queueA): %v", err)
	}
	if got != 1 {
		t.Errorf("prepared rows for queueA = %d, want only %d (not the completed row)", got, preparedA)
	}
	got, err = s.CountPreparedVaultReplacementsForQueue(ctx, queueB)
	if err != nil {
		t.Fatalf("CountPreparedVaultReplacementsForQueue(queueB): %v", err)
	}
	if got != 1 {
		t.Errorf("prepared rows for queueB = %d, want only %d", got, preparedB)
	}
	if got, err := s.CountPreparedVaultReplacementsForQueue(ctx, 0); err != nil || got != 0 {
		t.Errorf("prepared rows for queue 0 = %d (err %v), want 0", got, err)
	}
}

// TestVaultReplacementKeepsOrUpdatesRole pins the upgrade path: a supplied role
// and its provenance overwrite the row, an unset role leaves the stored role and
// provenance alone rather than silently resetting them to archival.
func TestVaultReplacementKeepsOrUpdatesRole(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	trackID := seedReplacementTrack(t, s)
	now := time.Now().UTC()

	complete := func(name, oldSHA, newSHA string, update VaultTrackUpdate) {
		t.Helper()
		id, err := s.CreateVaultReplacement(ctx, VaultReplacementRecord{
			TrackID:      trackID,
			VaultMediaID: 1,
			LangISO2:     "pl",
			FinalPath:    name + ".pl.mka",
			TrashPath:    ".trash/" + name + ".pl.mka",
			OldSHA256:    oldSHA,
			NewSHA256:    newSHA,
			StartedAt:    now,
		})
		if err != nil {
			t.Fatalf("%s: CreateVaultReplacement: %v", name, err)
		}
		update.TrackID = trackID
		update.OldSHA256 = oldSHA
		update.SHA256 = newSHA
		if err := s.CompleteVaultReplacement(ctx, id, update, now.Add(time.Minute)); err != nil {
			t.Fatalf("%s: CompleteVaultReplacement: %v", name, err)
		}
	}
	read := func(name string) VaultTrackRecord {
		t.Helper()
		rec, found, err := s.VaultTrackByID(ctx, trackID)
		if err != nil || !found {
			t.Fatalf("%s: VaultTrackByID = (found=%v, err=%v)", name, found, err)
		}
		return rec
	}

	// A supplied role overwrites the archival row, with its provenance.
	complete("reference", "old-sha", "sha-reference", VaultTrackUpdate{
		Codec: "opus", Channels: "2.0", ChannelCount: 2,
		TrackRole: TrackRoleReference, SourceCodec: "pcm_s16le", SourceChannelCount: 6,
	})
	if got := read("reference"); got.TrackRole != TrackRoleReference ||
		got.SourceCodec != "pcm_s16le" || got.SourceChannelCount != 6 {
		t.Fatalf("after a supplied reference role = %q/%q/%d, want reference/pcm_s16le/6",
			got.TrackRole, got.SourceCodec, got.SourceChannelCount)
	}

	// An unset role (the legacy caller shape) preserves the stored role and
	// provenance.
	complete("unset", "sha-reference", "sha-unset", VaultTrackUpdate{
		Codec: "opus", Channels: "2.0", ChannelCount: 2,
	})
	if got := read("unset"); got.TrackRole != TrackRoleReference ||
		got.SourceCodec != "pcm_s16le" || got.SourceChannelCount != 6 {
		t.Fatalf("after an unset role = %q/%q/%d, want the row preserved as reference/pcm_s16le/6",
			got.TrackRole, got.SourceCodec, got.SourceChannelCount)
	}

	// A supplied archival role overwrites it back; empty source is SQL NULL.
	complete("archival", "sha-unset", "sha-archival", VaultTrackUpdate{
		Codec: "eac3", Channels: "5.1", ChannelCount: 6, TrackRole: TrackRoleArchival,
	})
	if got := read("archival"); got.TrackRole != TrackRoleArchival ||
		got.SourceCodec != "" || got.SourceChannelCount != 0 {
		t.Fatalf("after a supplied archival role = %q/%q/%d, want archival/empty",
			got.TrackRole, got.SourceCodec, got.SourceChannelCount)
	}
}

// TestVaultReplacementDetailRoundTrip covers the maintenance detail: the kind
// and the before/after identity survive the prepared-row JSON round-trip, so
// reconciliation and the audit read the same facts the writer recorded.
func TestVaultReplacementDetailRoundTrip(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	trackID := seedReplacementTrack(t, s)

	lang := "pol"
	want := VaultReplacementDetail{
		Kind:            "language_metadata",
		Codec:           "ac3",
		Channels:        "5.1",
		ChannelCount:    6,
		BitrateBPS:      640000,
		SampleRate:      48000,
		OldCodec:        "ac3",
		OldChannels:     "5.1",
		OldChannelCount: 6,
		OldBitrateBPS:   640000,
		OldSampleRate:   48000,
		OldBytes:        1024,
		NewBytes:        1040,
		LangISO3:        &lang,
	}
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("marshal detail: %v", err)
	}
	id, err := s.CreateVaultReplacement(ctx, VaultReplacementRecord{
		TrackID:      trackID,
		VaultMediaID: 1,
		LangISO2:     "pl",
		FinalPath:    "a.pl.mka",
		TrashPath:    ".trash/a.pl.mka",
		OldSHA256:    "old-sha",
		NewSHA256:    "new-sha",
		Detail:       string(raw),
	})
	if err != nil {
		t.Fatalf("CreateVaultReplacement: %v", err)
	}
	rec, found, err := s.VaultReplacementByID(ctx, id)
	if err != nil || !found {
		t.Fatalf("VaultReplacementByID = (found=%v, err=%v)", found, err)
	}
	var got VaultReplacementDetail
	if err := json.Unmarshal([]byte(rec.Detail), &got); err != nil {
		t.Fatalf("unmarshal detail: %v", err)
	}
	if got.Kind != want.Kind || got.OldCodec != want.OldCodec || got.OldChannels != want.OldChannels ||
		got.OldChannelCount != want.OldChannelCount || got.OldBitrateBPS != want.OldBitrateBPS ||
		got.OldSampleRate != want.OldSampleRate || got.OldBytes != want.OldBytes ||
		got.NewBytes != want.NewBytes || got.LangISO3 == nil || *got.LangISO3 != lang {
		t.Fatalf("detail round-trip = %+v, want %+v", got, want)
	}
}

// TestCompleteVaultReplacementOptionalLangISO3 pins the guarded fill: a nil
// pointer preserves the stored column, a set pointer fills it, and both are
// still guarded by the old digest.
func TestCompleteVaultReplacementOptionalLangISO3(t *testing.T) {
	cases := []struct {
		name     string
		fill     *string
		wantISO3 string
	}{
		{name: "fill", fill: strPtrStore("pol"), wantISO3: "pol"},
		{name: "preserve", fill: nil, wantISO3: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, err := Open(t.TempDir())
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			t.Cleanup(func() { _ = s.Close() })
			ctx := context.Background()

			mediaID, err := s.EnsureVaultMedia(ctx, VaultMediaRecord{
				MediaType: "movie", Title: "Movie", TMDBID: 7,
			})
			if err != nil {
				t.Fatalf("EnsureVaultMedia: %v", err)
			}
			trackID, err := s.RecordVaultTrack(ctx, VaultTrackRecord{
				VaultMediaID: mediaID,
				GroupUUID:    "g",
				LangISO2:     "pl",
				Variant:      "standard",
				FilePath:     "movie.pl.mka",
				SHA256:       "old-sha",
				Codec:        "ac3",
				Channels:     "5.1",
				ChannelCount: 6,
			})
			if err != nil {
				t.Fatalf("RecordVaultTrack: %v", err)
			}
			now := time.Now().UTC()
			id, err := s.CreateVaultReplacement(ctx, VaultReplacementRecord{
				TrackID:      trackID,
				VaultMediaID: mediaID,
				LangISO2:     "pl",
				FinalPath:    "movie.pl.mka",
				TrashPath:    ".trash/movie.pl.mka",
				OldSHA256:    "old-sha",
				NewSHA256:    "new-sha",
				StartedAt:    now,
			})
			if err != nil {
				t.Fatalf("CreateVaultReplacement: %v", err)
			}
			if err := s.CompleteVaultReplacement(ctx, id, VaultTrackUpdate{
				TrackID:      trackID,
				OldSHA256:    "old-sha",
				SHA256:       "new-sha",
				Codec:        "ac3",
				Channels:     "5.1",
				ChannelCount: 6,
				LangISO3:     tc.fill,
			}, now); err != nil {
				t.Fatalf("CompleteVaultReplacement: %v", err)
			}
			got, _, err := s.VaultTrackByID(ctx, trackID)
			if err != nil {
				t.Fatalf("VaultTrackByID: %v", err)
			}
			if got.SHA256 != "new-sha" || got.LangISO3 != tc.wantISO3 {
				t.Fatalf("track = sha %q iso3 %q, want new-sha/%q", got.SHA256, got.LangISO3, tc.wantISO3)
			}
		})
	}

	// A stale digest still refuses the fill.
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	trackID := seedReplacementTrack(t, s)
	now := time.Now().UTC()
	id, err := s.CreateVaultReplacement(ctx, VaultReplacementRecord{
		TrackID:      trackID,
		VaultMediaID: 1,
		LangISO2:     "pl",
		FinalPath:    "a.pl.mka",
		TrashPath:    ".trash/a.pl.mka",
		OldSHA256:    "stale-sha",
		NewSHA256:    "new-sha",
		StartedAt:    now,
	})
	if err != nil {
		t.Fatalf("CreateVaultReplacement: %v", err)
	}
	err = s.CompleteVaultReplacement(ctx, id, VaultTrackUpdate{
		TrackID: trackID, OldSHA256: "stale-sha", SHA256: "new-sha",
		Codec: "eac3", Channels: "2.0", ChannelCount: 2,
		LangISO3: strPtrStore("eng"),
	}, now)
	if !errors.Is(err, ErrVaultTrackChanged) {
		t.Fatalf("stale fill error = %v, want ErrVaultTrackChanged", err)
	}
	if got, _, _ := s.VaultTrackByID(ctx, trackID); got.LangISO3 != "pol" {
		t.Fatalf("lang_iso3 = %q, want the stored pol preserved", got.LangISO3)
	}
}

func strPtrStore(s string) *string { return &s }
