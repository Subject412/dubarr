package vaultapi

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/Subject412/dubarr/backend/internal/store"
)

// Track history read bounds. The API accepts 1..200 and refuses anything else
// that is present; the store re-clamps as the defensive owner of the read.
const (
	trackHistoryDefaultLimit = 100
	trackHistoryMaxLimit     = 200
)

// TrackHistoryEvent is one recorded event on one archived track, newest first.
// Optional string fields are omitted when the kind does not carry them; every
// field the UI labels unconditionally is always present.
type TrackHistoryEvent struct {
	Kind        string `json:"kind"`
	ID          int64  `json:"id"`
	At          string `json:"at"`
	Status      string `json:"status"`
	Path        string `json:"path,omitempty"`
	RelatedPath string `json:"related_path,omitempty"`
	Actor       string `json:"actor,omitempty"`
	Reason      string `json:"reason,omitempty"`
	Donor       string `json:"donor,omitempty"`
	OldSHA256   string `json:"old_sha256,omitempty"`
	NewSHA256   string `json:"new_sha256,omitempty"`
	RefID       int64  `json:"ref_id"`
}

// TrackHistoryResponse is the per-track history envelope. Items is always an
// array, never null, so a track with no events renders as an empty list.
type TrackHistoryResponse struct {
	Items     []TrackHistoryEvent `json:"items"`
	Truncated bool                `json:"truncated"`
}

// handleTrackHistory serves one archived track's recorded events, newest first.
// It is read-only: it reads the audit rows Dubarr already owns and never touches
// the vault or the filesystem.
func (s *Service) handleTrackHistory(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "vault store is not configured")
		return
	}
	trackID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || trackID <= 0 {
		writeError(w, http.StatusBadRequest, "track id must be a positive integer")
		return
	}
	limit := trackHistoryDefaultLimit
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > trackHistoryMaxLimit {
			writeError(w, http.StatusBadRequest, "limit must be an integer between 1 and 200")
			return
		}
		limit = n
	}
	history, err := s.store.VaultTrackHistory(r.Context(), trackID, limit)
	if errors.Is(err, store.ErrVaultTrackNotFound) {
		writeError(w, http.StatusNotFound, "vault track not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the track history")
		return
	}
	items := make([]TrackHistoryEvent, 0, len(history.Items))
	for _, event := range history.Items {
		items = append(items, TrackHistoryEvent{
			Kind:        event.Kind,
			ID:          event.ID,
			At:          event.At,
			Status:      event.Status,
			Path:        event.Path,
			RelatedPath: event.RelatedPath,
			Actor:       event.Actor,
			Reason:      event.Reason,
			Donor:       event.Donor,
			OldSHA256:   event.OldSHA256,
			NewSHA256:   event.NewSHA256,
			RefID:       event.RefID,
		})
	}
	writeJSON(w, http.StatusOK, TrackHistoryResponse{Items: items, Truncated: history.Truncated})
}
