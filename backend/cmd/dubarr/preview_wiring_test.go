package main

import (
	"testing"

	"github.com/Subject412/dubarr/backend/internal/preview"
)

// TestNilPreviewManagerYieldsNilInterfaces pins the typed-nil trap: a failed
// preview.New leaves a nil *preview.Manager, and assigning it straight to a
// hook interface would yield a non-nil interface holding a nil pointer, so the
// `previewer == nil` guards would pass it through to Ensure/Delete/State.
func TestNilPreviewManagerYieldsNilInterfaces(t *testing.T) {
	var manager *preview.Manager
	if got := syncPreviewer(manager); got != nil {
		t.Errorf("syncPreviewer(nil) = %#v, want a nil interface", got)
	}
	if got := workerPreviewer(manager); got != nil {
		t.Errorf("workerPreviewer(nil) = %#v, want a nil interface", got)
	}
}
