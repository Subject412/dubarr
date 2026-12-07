// Per-track vault history (#325): the read-only union of the audit rows Dubarr
// already owns. There is no history table and this file adds none: an archived
// track is its audio_tracks row, an organise event is a vault_organise_files
// row, a replacement is a vault_replacements row and a muxed event is a
// terminal sync_mux_jobs row. Retirements are excluded because retiring deletes
// the audio_tracks row and nulls every track_id, so nothing can join them back
// to a live track (ADR-0015).
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
)

// ErrVaultTrackNotFound means the requested audio_tracks row does not exist.
// The history read reports it instead of an empty list, so an unknown track
// cannot be mistaken for a track with no recorded events.
var ErrVaultTrackNotFound = errors.New("store: vault track not found")

// The event kinds of the per-track history. The store owns the vocabulary the
// query produces; the API layer only maps it onto its JSON shape.
const (
	vaultEventArchived  = "archived"
	vaultEventOrganised = "organised"
	vaultEventReplaced  = "replaced"
	vaultEventMuxed     = "muxed"
)

// Per-track history bounds. The API validates the same range and refuses a bad
// limit; the store clamps so a direct caller cannot ask for an unbounded read.
const (
	vaultHistoryDefaultLimit = 100
	vaultHistoryMaxLimit     = 200
)

// VaultTrackEvent is one recorded event on one archived track. It carries no
// JSON tags: the API type owns the wire shape.
//
// At is normalised by SQL to "YYYY-MM-DD HH:MM:SS" so rows written in different
// layouts order numerically; an unparseable or empty timestamp is "" and sorts
// last. Path, RelatedPath and the optional strings are empty when the kind does
// not carry that field.
type VaultTrackEvent struct {
	Kind        string
	Status      string
	Path        string
	RelatedPath string
	Actor       string
	Reason      string
	Donor       string
	OldSHA256   string
	NewSHA256   string
	At          string
	ID          int64
	RefID       int64
}

// VaultTrackHistory is the newest-first event list for one track. Truncated is
// true when more events exist than the requested limit returned.
type VaultTrackHistory struct {
	Items     []VaultTrackEvent
	Truncated bool
}

// VaultTrackHistory returns the recorded events of one archived track, newest
// first, at most limit of them.
//
// It is one SQL statement with one UNION ALL of the four sources. Inclusion
// derives from the lifecycle owners instead of retyped strings: organise events
// are the renamed/reconciled files of an applied or needs_attention run, a
// replacement is completed or needs_attention, and a mux event is a terminal
// sync job. A rolled_back run, a renamed_back/failed organise result, a
// prepared/rolled_back replacement and a live mux job are not history.
//
// The mux target path is reduced to its basename: the API must never expose an
// absolute media path. This method reads only the database; it never touches the
// filesystem.
func (s *Store) VaultTrackHistory(ctx context.Context, trackID int64, limit int) (VaultTrackHistory, error) {
	if limit <= 0 {
		limit = vaultHistoryDefaultLimit
	}
	if limit > vaultHistoryMaxLimit {
		limit = vaultHistoryMaxLimit
	}

	// Existence is its own probe, not a VaultTrackByID read: the full row is
	// unnecessary here, and an unknown track must be a 404 rather than an empty
	// list.
	var one int
	err := s.DB.QueryRowContext(ctx,
		`SELECT 1 FROM audio_tracks WHERE id = ?`, trackID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return VaultTrackHistory{}, fmt.Errorf("%w: track %d", ErrVaultTrackNotFound, trackID)
	}
	if err != nil {
		return VaultTrackHistory{}, fmt.Errorf("store: check vault track %d: %w", trackID, err)
	}

	terminal := SyncJobTerminalStatuses()
	args := make([]any, 0, 16)
	args = append(args,
		string(ImportCompleted), trackID,
		trackID, OrganiseStatusApplied, OrganiseStatusNeedsAttention,
		OrganiseResultRenamed, OrganiseResultReconciled,
		trackID, string(VaultReplacementCompleted), string(VaultReplacementNeedsAttention),
		trackID,
	)
	for _, status := range syncJobStatusStrings(terminal) {
		args = append(args, status)
	}
	args = append(args, limit+1)

	// strftime normalises both writer layouts (organiseTimeLayout text and
	// RFC3339Nano) to one sortable second-resolution string. An empty or
	// unparseable timestamp becomes "" and sorts last under DESC.
	query := `
		SELECT '` + vaultEventArchived + `' AS kind,
		       t.id AS id,
		       COALESCE(strftime('%Y-%m-%d %H:%M:%S', t.created_at), '') AS at,
		       ? AS status,
		       '' AS path,
		       '' AS related_path,
		       '' AS actor,
		       '' AS reason,
		       COALESCE(iq.filename, COALESCE(t.source_release_name, '')) AS donor,
		       '' AS old_sha256,
		       '' AS new_sha256,
		       COALESCE(t.import_queue_id, 0) AS ref_id
		  FROM audio_tracks t
		  LEFT JOIN import_queue iq ON iq.id = t.import_queue_id
		 WHERE t.id = ?

		UNION ALL

		SELECT '` + vaultEventOrganised + `',
		       f.id,
		       COALESCE(strftime('%Y-%m-%d %H:%M:%S', r.finished_at),
		                strftime('%Y-%m-%d %H:%M:%S', r.started_at), ''),
		       f.result,
		       f.source_path,
		       f.destination_path,
		       COALESCE(r.actor, ''),
		       '',
		       '',
		       '',
		       '',
		       r.id
		  FROM vault_organise_files f
		  JOIN vault_organise_runs r ON r.id = f.run_id
		 WHERE f.track_id = ?
		   AND r.status IN (` + placeholders(2) + `)
		   AND f.result IN (` + placeholders(2) + `)

		UNION ALL

		SELECT '` + vaultEventReplaced + `',
		       vp.id,
		       COALESCE(strftime('%Y-%m-%d %H:%M:%S', vp.finished_at),
		                strftime('%Y-%m-%d %H:%M:%S', vp.started_at), ''),
		       vp.status,
		       vp.final_path,
		       vp.trash_path,
		       COALESCE(vp.actor, ''),
		       COALESCE(vp.reason, ''),
		       '',
		       vp.old_sha256,
		       vp.new_sha256,
		       vp.id
		  FROM vault_replacements vp
		 WHERE vp.track_id = ?
		   AND vp.status IN (` + placeholders(2) + `)

		UNION ALL

		SELECT '` + vaultEventMuxed + `',
		       j.id,
		       COALESCE(strftime('%Y-%m-%d %H:%M:%S', j.updated_at),
		                strftime('%Y-%m-%d %H:%M:%S', j.created_at), ''),
		       j.status,
		       '',
		       j.target_video_path,
		       '',
		       COALESCE(j.error_message, ''),
		       '',
		       '',
		       '',
		       j.id
		  FROM sync_mux_jobs j
		 WHERE j.target_track_id = ?
		   AND j.status IN (` + placeholders(len(terminal)) + `)

		ORDER BY at DESC, kind ASC, id DESC
		LIMIT ?`

	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return VaultTrackHistory{}, fmt.Errorf("store: read vault track history %d: %w", trackID, err)
	}
	defer rows.Close()

	items := []VaultTrackEvent{}
	for rows.Next() {
		var event VaultTrackEvent
		if err := rows.Scan(&event.Kind, &event.ID, &event.At, &event.Status,
			&event.Path, &event.RelatedPath, &event.Actor, &event.Reason,
			&event.Donor, &event.OldSHA256, &event.NewSHA256, &event.RefID); err != nil {
			return VaultTrackHistory{}, fmt.Errorf("store: scan vault track history: %w", err)
		}
		if event.Kind == vaultEventMuxed {
			// Only an absolute media path's basename is exposed, and the
			// error message only describes a failure.
			if event.RelatedPath != "" {
				event.RelatedPath = filepath.Base(event.RelatedPath)
			}
			if event.Status != string(SyncJobFailed) {
				event.Reason = ""
			}
		}
		items = append(items, event)
	}
	if err := rows.Err(); err != nil {
		return VaultTrackHistory{}, fmt.Errorf("store: iterate vault track history: %w", err)
	}

	truncated := len(items) > limit
	if truncated {
		items = items[:limit]
	}
	return VaultTrackHistory{Items: items, Truncated: truncated}, nil
}
