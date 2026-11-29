package vaultapi

import (
	"net/http"
	"testing"
)

// TestOrganisePreviewRendersIDs is U07's end-to-end path over HTTP: a movie
// whose vault_media row carries tmdb 129 previews a vault-relative destination
// with a bare "[129]", and the arr target decides the folder.
func TestOrganisePreviewRendersIDs(t *testing.T) {
	h := newOrganiseHarness(t)
	movieID, movieFolder := h.media("movie", "Spirited Away", 2001, 129)
	h.arrTarget(movieID, nil, nil)
	h.track(movieID, movieFolder, "legacy name.pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)
	h.setNaming("{Title} ({Year}) [{TmdbId}][{ImdbId}]", "{Title} [{TvdbId}]")

	status, plan, body := h.previewAll()
	if status != http.StatusOK {
		t.Fatalf("preview = %d %s", status, body)
	}
	if len(plan.Files) != 1 {
		t.Fatalf("files = %d, want 1: %s", len(plan.Files), body)
	}
	// No mirror row carries an IMDb id, so {ImdbId} is unknown: the empty
	// group goes with it. The folder comes from the arr target.
	want := "movies/Spirited Away (2001)/Spirited Away (2001) [129].pl.mka"
	if got := plan.Files[0].Destination; got != want {
		t.Fatalf("destination = %q, want %q", got, want)
	}
}
