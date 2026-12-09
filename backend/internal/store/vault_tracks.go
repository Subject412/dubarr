package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// VaultMediaRecord identifies the movie/series row an archived audio track
// belongs to (schema table 6, vault_media). TMDBID/TVDBID of 0 are stored as
// NULL. FolderPath is the vault folder holding the media's tracks.
type VaultMediaRecord struct {
	// MediaType is "movie" or "series".
	MediaType string
	Title     string
	Year      int
	TMDBID    int64
	TVDBID    int64
	// OriginalLanguageISO2 is the library's original language, when known.
	OriginalLanguageISO2 string
	FolderPath           string
}

// TrackRole is the one persisted role of an archived audio track (migration
// 0019, ADR-0031). A shared language is archival (the stronger role wins);
// reference means timing-only and is never a mux source. This package is the
// single owner of the vocabulary: no other package re-declares the strings.
type TrackRole string

const (
	TrackRoleArchival  TrackRole = "archival"
	TrackRoleReference TrackRole = "reference"
)

// Effective maps the zero value to archival. Only an explicit "reference" means
// reference: an absent JSON field or an unset request can never silently
// compress a track, and a legacy row reads archival.
func (r TrackRole) Effective() TrackRole {
	if r == "" {
		return TrackRoleArchival
	}
	return r
}

// Valid reports whether r is exactly one of the two persisted roles. The zero
// value is not valid here; call Effective first to normalise it.
func (r TrackRole) Valid() bool {
	return r == TrackRoleArchival || r == TrackRoleReference
}

// VaultTrackRecord is one immutable archived .mka (schema table 7,
// audio_tracks). SeasonNumber/EpisodeNumber are nil for movies. LangISO2 is the
// filename suffix language, LangISO3 the ISO 639-2/B code when known.
type VaultTrackRecord struct {
	// ID is the audio_tracks primary key (0 when the caller constructed a
	// record for insertion; populated by reads).
	ID                int64
	VaultMediaID      int64
	SeasonNumber      *int
	EpisodeNumber     *int
	GroupUUID         string
	LangISO2          string
	LangISO3          string
	Variant           string
	IsOriginalLang    bool
	FilePath          string
	SHA256            string
	Codec             string
	Channels          string
	ChannelCount      int
	BitrateBPS        int
	SampleRate        int
	SourceFPS         float64
	DurationMS        int64
	SourceReleaseName string
	Notes             string
	// ImportQueueID is the import_queue row the approval that produced this
	// track named (0 for a movie, a legacy row or a track with no queue row).
	// It is the direct link the organisers resolve an episode title through,
	// so a track archived before a sync job was born still names its own row.
	ImportQueueID int64
	// SetID is the vault_sets row this track is a member of (migration 0017).
	// 0 means the track has no set: a pre-0017 legacy row or a detached
	// duplicate, which is never a reference, reuse or upgrade target.
	SetID int64
	// TrackRole is the stored role (migration 0019). The zero value on a write
	// means archival; the column is NOT NULL DEFAULT 'archival', so every read
	// returns a role. A reference row is a legal timing reference and never a
	// mux source.
	TrackRole TrackRole
	// SourceCodec/SourceChannelCount describe the lossless staged track a
	// reference was encoded from. Both are empty for an archival row and for a
	// reference kept lossless (the setting was off); source IS NULL with
	// TrackRoleReference is the auditably "kept lossless" case.
	SourceCodec        string
	SourceChannelCount int
}

// EnsureVaultMedia returns the id of the vault_media row for the record,
// inserting it when absent. Identity is (media_type, tmdb_id, tvdb_id); 0 ids
// are matched as SQL NULL so a movie/series without an id is still found on the
// next call. The read and the insert share a transaction, so concurrent callers
// cannot create duplicates.
func (s *Store) EnsureVaultMedia(ctx context.Context, m VaultMediaRecord) (int64, error) {
	if m.MediaType != "movie" && m.MediaType != "series" {
		return 0, fmt.Errorf("store: vault media type %q is not movie/series", m.MediaType)
	}
	if m.Title == "" {
		return 0, errors.New("store: vault media title is required")
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: begin vault media: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed

	tmdb, tvdb := nullableID(m.TMDBID), nullableID(m.TVDBID)
	var id int64
	err = tx.QueryRowContext(ctx,
		`SELECT id FROM vault_media
		 WHERE media_type = ? AND tmdb_id IS ? AND tvdb_id IS ?`,
		m.MediaType, tmdb, tvdb).Scan(&id)
	switch {
	case err == nil:
		return id, nil
	case !errors.Is(err, sql.ErrNoRows):
		return 0, fmt.Errorf("store: read vault media: %w", err)
	}

	res, err := tx.ExecContext(ctx,
		`INSERT INTO vault_media
		   (media_type, title, year, tmdb_id, tvdb_id, original_language_iso2, vault_folder_path)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		m.MediaType, m.Title, nullableInt(m.Year), tmdb, tvdb,
		nullableText(m.OriginalLanguageISO2), m.FolderPath)
	if err != nil {
		return 0, fmt.Errorf("store: insert vault media: %w", err)
	}
	id, err = res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("store: vault media id: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: commit vault media: %w", err)
	}
	return id, nil
}

// VaultMediaIDByRecord returns the id of the existing vault_media row for the
// record. Unlike EnsureVaultMedia it never inserts, so a caller that is only
// proving an identity cannot leave a catalogue row behind when it refuses.
func (s *Store) VaultMediaIDByRecord(ctx context.Context, m VaultMediaRecord) (int64, bool, error) {
	if m.MediaType != "movie" && m.MediaType != "series" {
		return 0, false, fmt.Errorf("store: vault media type %q is not movie/series", m.MediaType)
	}
	if m.Title == "" {
		return 0, false, errors.New("store: vault media title is required")
	}
	var id int64
	err := s.DB.QueryRowContext(ctx,
		`SELECT id FROM vault_media
		 WHERE media_type = ? AND tmdb_id IS ? AND tvdb_id IS ?`,
		m.MediaType, nullableID(m.TMDBID), nullableID(m.TVDBID)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("store: read vault media id: %w", err)
	}
	return id, true, nil
}

// beforeMemberInsert is a test seam between the member pre-check and the
// insert. Production leaves it nil; the store tests use it to simulate a
// competing writer that claims the key after the check.
var beforeMemberInsert func()

// RecordVaultTrack inserts an audio_tracks row and returns its id. file_path is
// UNIQUE: a second insert for the same path fails rather than replacing the
// archived track (write-once).
//
// A SetID > 0 makes the row a Vault Set member (ADR-0028). The member key
// (media, season, episode, language, variant) is checked across every set state
// before the insert, so a duplicate is reported as ErrVaultSetMemberExists
// naming the language and variant instead of leaking the partial unique
// index's raw error. SetID 0 is the detached, pre-0017/legacy form; it sits
// outside the index and skips the check, so old rows and tests stay insertable.
// The archive writer always passes the set it created for the donor.
func (s *Store) RecordVaultTrack(ctx context.Context, t VaultTrackRecord) (int64, error) {
	role := t.TrackRole.Effective()
	if !role.Valid() {
		return 0, fmt.Errorf("store: vault track role %q is not %q or %q",
			t.TrackRole, TrackRoleArchival, TrackRoleReference)
	}
	if t.SetID > 0 {
		key := VaultSetMemberKey{
			VaultMediaID:  t.VaultMediaID,
			SeasonNumber:  t.SeasonNumber,
			EpisodeNumber: t.EpisodeNumber,
			LangISO2:      t.LangISO2,
			Variant:       t.Variant,
		}
		owner, found, err := s.VaultSetMemberOwner(ctx, key)
		if err != nil {
			return 0, err
		}
		if found {
			return 0, VaultSetMemberExistsError(key, owner.ID)
		}
	}
	if beforeMemberInsert != nil {
		beforeMemberInsert()
	}
	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO audio_tracks
		   (vault_media_id, season_number, episode_number, group_uuid, lang_iso2, lang_iso3,
		    variant, is_original_lang, file_path, sha256, codec, channels, channel_count,
		    bitrate_bps, sample_rate, source_fps, duration_ms, source_release_name, notes,
		    import_queue_id, set_id, track_role, source_codec, source_channel_count)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.VaultMediaID, t.SeasonNumber, t.EpisodeNumber, t.GroupUUID, t.LangISO2,
		nullableText(t.LangISO3), t.Variant, t.IsOriginalLang, t.FilePath, t.SHA256,
		t.Codec, t.Channels, t.ChannelCount, nullableInt(t.BitrateBPS),
		nullableInt(t.SampleRate), t.SourceFPS, t.DurationMS,
		nullableText(t.SourceReleaseName), nullableText(t.Notes),
		nullableID(t.ImportQueueID), nullableID(t.SetID), string(role),
		nullableText(t.SourceCodec), nullableInt(t.SourceChannelCount))
	if err != nil {
		// The pre-check above lost a race: another writer claimed the key
		// between the read and the insert. Re-read the owner so the caller
		// gets the same typed collision as the checked path instead of the
		// partial unique index's raw error.
		if t.SetID > 0 {
			key := VaultSetMemberKey{
				VaultMediaID:  t.VaultMediaID,
				SeasonNumber:  t.SeasonNumber,
				EpisodeNumber: t.EpisodeNumber,
				LangISO2:      t.LangISO2,
				Variant:       t.Variant,
			}
			if owner, found, lookupErr := s.VaultSetMemberOwner(ctx, key); lookupErr == nil && found {
				return 0, VaultSetMemberExistsError(key, owner.ID)
			}
		}
		return 0, fmt.Errorf("store: record vault track %s: %w", t.FilePath, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("store: vault track id: %w", err)
	}
	return id, nil
}

// VaultTrackListing is one archived track joined with its catalog row, as
// shown by the read-only vault UI.
type VaultTrackListing struct {
	ID                int64
	MediaType         string
	Title             string
	Year              int
	SeasonNumber      *int
	EpisodeNumber     *int
	FilePath          string
	SHA256            string
	LangISO2          string
	LangISO3          string
	Variant           string
	Codec             string
	Channels          string
	ChannelCount      int
	SourceReleaseName string
	CreatedAt         string
	// The arr mirror row the projection reads: the matched target path, the
	// arr folder (movie folder / show folder) and the tokens a naming template
	// may use. Empty when the mirror has no matching row.
	ArrTargetPath      string
	ArrMediaFolderPath string
	EpisodeTitle       string
	TMDBID             int
	TVDBID             int
	IMDBID             string
	// SetID is the vault_sets row this track is a member of (migration 0017).
	// 0 means no set: the legacy/unset group the vault list shows separately.
	SetID int64
	// SetGroupUUID, SetState and SetDonorLabel describe the member's set in the
	// same listing read (migration 0017, ADR-0028). They are empty for a
	// legacy row (SetID 0).
	SetGroupUUID  string
	SetState      VaultSetState
	SetDonorLabel string
	// Legacy marks a pre-0017 row with no set. The vault list shows it in a
	// separate group; it is never a reference, reuse or upgrade target.
	Legacy bool
	// TrackRole is the stored role (migration 0019, ADR-0031). A legacy row
	// reads archival; only an explicit reference marks a timing-only track.
	TrackRole TrackRole
}

// ListVaultTracks returns every archived audio track, newest first, with the
// vault_media catalog row attached. The arr mirror is joined with the same
// deterministic survivor rule the organiser uses (newest observation first,
// never-observed last, then highest cache id), so the Vault page and an
// Organise preview project one answer from one row.
//
// It is strictly read-only: the vault itself is write-once and never modified
// through this path.
func (s *Store) ListVaultTracks(ctx context.Context) ([]VaultTrackListing, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT t.id, m.media_type, m.title, COALESCE(m.year, 0),
		       t.season_number, t.episode_number,
		       t.file_path, t.sha256, t.lang_iso2, COALESCE(t.lang_iso3, ''),
		       t.variant, t.codec, t.channels, t.channel_count,
		       COALESCE(t.source_release_name, ''), CAST(t.created_at AS TEXT),
		       COALESCE(alc.target_file_path, ''), COALESCE(alc.media_folder_path, ''),
		       COALESCE(alc.episode_title, ''), COALESCE(m.tmdb_id, 0), COALESCE(m.tvdb_id, 0),
		       COALESCE((
		           SELECT c.imdb_id
		             FROM arr_library_cache c
		            WHERE c.media_type = CASE m.media_type WHEN 'movie' THEN 'movie' ELSE 'episode' END
		              AND c.imdb_id IS NOT NULL AND c.imdb_id <> ''
		              AND ((m.tmdb_id IS NOT NULL AND c.tmdb_id = m.tmdb_id)
		                OR (m.tvdb_id IS NOT NULL AND c.tvdb_id = m.tvdb_id))
		            ORDER BY CASE WHEN m.tmdb_id IS NOT NULL AND c.tmdb_id = m.tmdb_id THEN 0 ELSE 1 END,
		                     c.id DESC
		            LIMIT 1), '') AS imdb_id,
		       COALESCE(t.set_id, 0),
		       COALESCE(vs.group_uuid, ''), COALESCE(vs.state, ''),
		       COALESCE(vs.donor_label, ''),
		       COALESCE(t.track_role, 'archival')
		  FROM audio_tracks t
		  JOIN vault_media m ON m.id = t.vault_media_id
		  LEFT JOIN vault_sets vs ON vs.id = t.set_id
		  LEFT JOIN arr_library_cache alc ON alc.id = (
		      SELECT c.id
		        FROM arr_library_cache c
		       WHERE c.media_type = CASE m.media_type WHEN 'movie' THEN 'movie' ELSE 'episode' END
		         AND ((m.tmdb_id IS NOT NULL AND c.tmdb_id = m.tmdb_id)
		           OR (m.tvdb_id IS NOT NULL AND c.tvdb_id = m.tvdb_id))
		         AND (m.media_type = 'movie'
		              OR (c.season_number = t.season_number
		                  AND c.episode_number = t.episode_number))
		       ORDER BY c.last_seen_at IS NULL, c.last_seen_at DESC, c.id DESC
		       LIMIT 1)
		ORDER BY t.created_at DESC, t.id DESC`)
	if err != nil {
		return nil, fmt.Errorf("store: list vault tracks: %w", err)
	}
	defer rows.Close()

	out := []VaultTrackListing{}
	for rows.Next() {
		var (
			l               VaultTrackListing
			season, episode sql.NullInt64
		)
		if err := rows.Scan(&l.ID, &l.MediaType, &l.Title, &l.Year, &season, &episode,
			&l.FilePath, &l.SHA256, &l.LangISO2, &l.LangISO3,
			&l.Variant, &l.Codec, &l.Channels, &l.ChannelCount,
			&l.SourceReleaseName, &l.CreatedAt,
			&l.ArrTargetPath, &l.ArrMediaFolderPath, &l.EpisodeTitle,
			&l.TMDBID, &l.TVDBID, &l.IMDBID, &l.SetID,
			&l.SetGroupUUID, &l.SetState, &l.SetDonorLabel,
			&l.TrackRole); err != nil {
			return nil, fmt.Errorf("store: scan vault track: %w", err)
		}
		l.Legacy = l.SetID == 0
		if season.Valid {
			v := int(season.Int64)
			l.SeasonNumber = &v
		}
		if episode.Valid {
			v := int(episode.Int64)
			l.EpisodeNumber = &v
		}
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate vault tracks: %w", err)
	}
	if err := overwriteLinkedEpisodeTitles(ctx, s, out); err != nil {
		return nil, fmt.Errorf("store: list vault tracks: %w", err)
	}
	return out, nil
}

// overwriteLinkedEpisodeTitles replaces each row's survivor title with the
// title of the cache row its approval named. Rows without a link keep the
// survivor answer.
func overwriteLinkedEpisodeTitles(ctx context.Context, s *Store, rows []VaultTrackListing) error {
	ids := make([]int64, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	titles, err := s.linkedEpisodeTitles(ctx, ids)
	if err != nil {
		return err
	}
	for i := range rows {
		if title, ok := titles[rows[i].ID]; ok {
			rows[i].EpisodeTitle = title
		}
	}
	return nil
}

// VaultTrackByID returns the audio_tracks row with id. found is false for an
// unknown id. It is a read-only lookup used by Copy-on-Work staging to learn
// the expected SHA-256 of a track before copying it out of the vault.
func (s *Store) VaultTrackByID(ctx context.Context, id int64) (VaultTrackRecord, bool, error) {
	var (
		rec             VaultTrackRecord
		season, episode sql.NullInt64
	)
	err := s.DB.QueryRowContext(ctx, `
		SELECT id, vault_media_id, season_number, episode_number, group_uuid,
		       lang_iso2, COALESCE(lang_iso3, ''), variant, is_original_lang,
		       file_path, sha256, codec, channels, channel_count,
		       COALESCE(bitrate_bps, 0), COALESCE(sample_rate, 0),
		       COALESCE(source_fps, 0), COALESCE(duration_ms, 0),
		       COALESCE(source_release_name, ''), COALESCE(notes, ''),
		       COALESCE(import_queue_id, 0), COALESCE(set_id, 0),
		       COALESCE(track_role, 'archival'), COALESCE(source_codec, ''),
		       COALESCE(source_channel_count, 0)
		FROM audio_tracks WHERE id = ?`, id).
		Scan(&rec.ID, &rec.VaultMediaID, &season, &episode, &rec.GroupUUID,
			&rec.LangISO2, &rec.LangISO3, &rec.Variant, &rec.IsOriginalLang,
			&rec.FilePath, &rec.SHA256, &rec.Codec, &rec.Channels, &rec.ChannelCount,
			&rec.BitrateBPS, &rec.SampleRate, &rec.SourceFPS, &rec.DurationMS,
			&rec.SourceReleaseName, &rec.Notes, &rec.ImportQueueID, &rec.SetID,
			&rec.TrackRole, &rec.SourceCodec, &rec.SourceChannelCount)
	if errors.Is(err, sql.ErrNoRows) {
		return VaultTrackRecord{}, false, nil
	}
	if err != nil {
		return VaultTrackRecord{}, false, fmt.Errorf("store: read vault track %d: %w", id, err)
	}
	if season.Valid {
		v := int(season.Int64)
		rec.SeasonNumber = &v
	}
	if episode.Valid {
		v := int(episode.Int64)
		rec.EpisodeNumber = &v
	}
	return rec, true, nil
}

// VaultMaintenanceTrack is one archived track plus the set state the vault
// maintenance actions (language-tag backfill, reference compression) need to
// decide whether a rewrite is allowed. SetState is empty for a detached legacy
// row (SetID 0); a non-active set is never rewritten.
type VaultMaintenanceTrack struct {
	VaultTrackRecord
	SetState VaultSetState
}

// ListVaultTracksForMaintenance returns every archived audio track with its
// full row and the joined set state, oldest first so a run is deterministic. It
// is a read-only listing: nothing here touches a file.
func (s *Store) ListVaultTracksForMaintenance(ctx context.Context) ([]VaultMaintenanceTrack, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT t.id, t.vault_media_id, t.season_number, t.episode_number, t.group_uuid,
		       t.lang_iso2, COALESCE(t.lang_iso3, ''), t.variant, t.is_original_lang,
		       t.file_path, t.sha256, t.codec, t.channels, t.channel_count,
		       COALESCE(t.bitrate_bps, 0), COALESCE(t.sample_rate, 0),
		       COALESCE(t.source_fps, 0), COALESCE(t.duration_ms, 0),
		       COALESCE(t.source_release_name, ''), COALESCE(t.notes, ''),
		       COALESCE(t.import_queue_id, 0), COALESCE(t.set_id, 0),
		       COALESCE(t.track_role, 'archival'), COALESCE(t.source_codec, ''),
		       COALESCE(t.source_channel_count, 0), COALESCE(vs.state, '')
		  FROM audio_tracks t
		  LEFT JOIN vault_sets vs ON vs.id = t.set_id
		 ORDER BY t.id`)
	if err != nil {
		return nil, fmt.Errorf("store: list vault tracks for maintenance: %w", err)
	}
	defer rows.Close()

	out := []VaultMaintenanceTrack{}
	for rows.Next() {
		var (
			rec             VaultMaintenanceTrack
			season, episode sql.NullInt64
		)
		if err := rows.Scan(&rec.ID, &rec.VaultMediaID, &season, &episode, &rec.GroupUUID,
			&rec.LangISO2, &rec.LangISO3, &rec.Variant, &rec.IsOriginalLang,
			&rec.FilePath, &rec.SHA256, &rec.Codec, &rec.Channels, &rec.ChannelCount,
			&rec.BitrateBPS, &rec.SampleRate, &rec.SourceFPS, &rec.DurationMS,
			&rec.SourceReleaseName, &rec.Notes, &rec.ImportQueueID, &rec.SetID,
			&rec.TrackRole, &rec.SourceCodec, &rec.SourceChannelCount,
			&rec.SetState); err != nil {
			return nil, fmt.Errorf("store: scan vault track for maintenance: %w", err)
		}
		if season.Valid {
			v := int(season.Int64)
			rec.SeasonNumber = &v
		}
		if episode.Valid {
			v := int(episode.Int64)
			rec.EpisodeNumber = &v
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate vault tracks for maintenance: %w", err)
	}
	return out, nil
}

// VaultTracksForLibraryIDs returns, for each arr_library_cache id, the vault's
// languages for that title as a lang -> newest audio_tracks.id map. It is one
// batched read for a whole page (never N+1); an unknown id is simply absent.
// Only an active-set member is a candidate; a legacy or non-active row never
// becomes a reuse/upgrade target (ADR-0028).
//
// Movie rows match vault_media by tmdb_id, then tvdb_id when tmdb is absent,
// then title+year, and only tracks with no season/episode. Episode rows match
// the series vault_media and the exact season/episode track; an episode row
// whose vault holds no track yet is simply absent from the map.
func (s *Store) VaultTracksForLibraryIDs(ctx context.Context, cacheIDs []int64) (map[int64]map[string]int64, error) {
	out := make(map[int64]map[string]int64, len(cacheIDs))
	ids := uniqueIDs(cacheIDs)
	if len(ids) == 0 {
		return out, nil
	}
	// Chunked so a page never approaches SQLite's bind-variable ceiling; each
	// chunk adds to the same map, so the answer is independent of the splits.
	const chunk = 300
	for start := 0; start < len(ids); start += chunk {
		end := start + chunk
		if end > len(ids) {
			end = len(ids)
		}
		if err := s.readVaultTracksForLibraryIDs(ctx, ids[start:end], out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// mediaIdentityPredicate is the reuse join's media identity: the clause that
// says a vault_media row (vm) and an arr_library_cache row (alc) describe the
// same title. It is shared with VaultTrackMatchesLibraryTarget so selection and
// refusal cannot drift: a movie matches by tmdb, else tvdb, else title+year; an
// episode matches its series by tvdb, else tmdb, else title.
const mediaIdentityPredicate = `
		  (alc.media_type = 'movie' AND vm.media_type = 'movie' AND (
		     (COALESCE(alc.tmdb_id, 0) > 0 AND vm.tmdb_id = alc.tmdb_id)
		     OR (COALESCE(alc.tmdb_id, 0) = 0 AND COALESCE(alc.tvdb_id, 0) > 0 AND vm.tvdb_id = alc.tvdb_id)
		     OR (COALESCE(alc.tmdb_id, 0) = 0 AND COALESCE(alc.tvdb_id, 0) = 0
		         AND vm.title = alc.title COLLATE NOCASE
		         AND COALESCE(vm.year, 0) = COALESCE(alc.year, 0))
		  ))
		  OR
		  (alc.media_type = 'episode' AND vm.media_type = 'series' AND (
		     (COALESCE(alc.tvdb_id, 0) > 0 AND vm.tvdb_id = alc.tvdb_id)
		     OR (COALESCE(alc.tvdb_id, 0) = 0 AND COALESCE(alc.tmdb_id, 0) > 0 AND vm.tmdb_id = alc.tmdb_id)
		     OR (COALESCE(alc.tvdb_id, 0) = 0 AND COALESCE(alc.tmdb_id, 0) = 0
		         AND vm.title = alc.title COLLATE NOCASE)
		  ))`

// audioTrackCoordinatesPredicate is the reuse join's track coordinates: a movie
// track has no season/episode; an episode track matches the cache row's exact
// season and episode.
const audioTrackCoordinatesPredicate = `((alc.media_type = 'movie'
		        AND at.season_number IS NULL AND at.episode_number IS NULL)
		       OR (alc.media_type = 'episode'
		           AND at.season_number = alc.season_number
		           AND at.episode_number = alc.episode_number))`

// readVaultTracksForLibraryIDs runs the batched read for one chunk of ids and
// merges the rows into out.
//
// Only members of an active set are reuse/upgrade candidates (ADR-0028): a
// legacy row and a member of a retiring, installing, superseded or
// needs_attention set are excluded. The one exception keeps a pre-0017 database
// readable: a detached row whose group has no set at all is a pre-migration
// archive, not a duplicate, so it still answers. Once the group owns any set,
// every detached row from it is legacy and excluded — keyed on provenance, not
// on the set row's title/episode, because migration 0017 may place the one set
// of a title-crossing group at another title or episode.
//
// Role outranks age for one language: an archival row is preferred over a
// newer reference sibling (#507), because approve refuses a reference as a mux
// source while the archival row is a legal reuse.
func (s *Store) readVaultTracksForLibraryIDs(ctx context.Context, cacheIDs []int64, out map[int64]map[string]int64) error {
	args := make([]any, 0, len(cacheIDs))
	for _, id := range cacheIDs {
		args = append(args, id)
	}
	query := `
		SELECT alc.id, at.lang_iso2, at.id, COALESCE(at.track_role, 'archival')
		FROM arr_library_cache alc
		JOIN vault_media vm ON (` + mediaIdentityPredicate + `)
		JOIN audio_tracks at ON at.vault_media_id = vm.id
		  AND ` + audioTrackCoordinatesPredicate + `
		LEFT JOIN vault_sets vs ON vs.id = at.set_id
		WHERE alc.id IN (` + placeholders(len(cacheIDs)) + `)
		  AND (vs.state = 'active'
		       OR (at.set_id IS NULL AND NOT EXISTS (
		             SELECT 1 FROM vault_sets s2
		              WHERE s2.group_uuid = at.group_uuid)))
		ORDER BY at.id`
	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("store: read vault tracks for library ids: %w", err)
	}
	defer rows.Close()

	// roleOf mirrors out per language so the preference needs no type ripple:
	// the public map stays lang -> id.
	roleOf := make(map[int64]map[string]TrackRole, len(cacheIDs))
	for rows.Next() {
		var (
			cacheID int64
			lang    string
			trackID int64
			rawRole string
		)
		if err := rows.Scan(&cacheID, &lang, &trackID, &rawRole); err != nil {
			return fmt.Errorf("store: scan vault track for library ids: %w", err)
		}
		langs := out[cacheID]
		if langs == nil {
			langs = make(map[string]int64)
			out[cacheID] = langs
		}
		roles := roleOf[cacheID]
		if roles == nil {
			roles = make(map[string]TrackRole)
			roleOf[cacheID] = roles
		}
		role := TrackRole(rawRole).Effective()
		// Rows are ordered by id, so a later row is the newer track, except
		// that an archival row outranks a newer reference for the same
		// language.
		if _, ok := langs[lang]; !ok || (roles[lang] != TrackRoleArchival && role == TrackRoleArchival) {
			langs[lang] = trackID
			roles[lang] = role
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store: iterate vault tracks for library ids: %w", err)
	}
	return nil
}

// VaultTrackMatchesLibraryTarget reports whether the archived track and the
// arr_library_cache row describe the same media. It is the reuse join's
// identity rule as a boolean: a movie by tmdb, else tvdb, else title+year; an
// episode by series tvdb, else tmdb, else title, and the same season/episode.
// Unknown ids answer false, nil.
func (s *Store) VaultTrackMatchesLibraryTarget(ctx context.Context, vaultTrackID, libraryCacheID int64) (bool, error) {
	if vaultTrackID <= 0 || libraryCacheID <= 0 {
		return false, nil
	}
	var one int
	err := s.DB.QueryRowContext(ctx, `
		SELECT 1
		FROM audio_tracks at
		JOIN vault_media vm ON vm.id = at.vault_media_id
		JOIN arr_library_cache alc ON alc.id = ? AND (`+mediaIdentityPredicate+`)
		WHERE at.id = ? AND `+audioTrackCoordinatesPredicate,
		libraryCacheID, vaultTrackID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: compare vault track %d with library cache %d: %w",
			vaultTrackID, libraryCacheID, err)
	}
	return true, nil
}

// VaultTracksForTarget is the single-title convenience over the batched read,
// used by approve for one matched row.
func (s *Store) VaultTracksForTarget(ctx context.Context, cacheID int64) (map[string]int64, error) {
	all, err := s.VaultTracksForLibraryIDs(ctx, []int64{cacheID})
	if err != nil {
		return nil, err
	}
	if tracks, ok := all[cacheID]; ok {
		return tracks, nil
	}
	return map[string]int64{}, nil
}

func nullableID(id int64) any {
	if id <= 0 {
		return nil
	}
	return id
}

func nullableInt(n int) any {
	if n == 0 {
		return nil
	}
	return n
}

func nullableText(s string) any {
	if s == "" {
		return nil
	}
	return s
}
