package store

import (
	"context"
	"reflect"
	"testing"
)

// TestExtractingImportLanguages pins the #514 guard's read: the languages other
// extracting rows for one target are about to write. It also pins what must NOT
// count, so the refusal cannot become over-broad — a reuse-only entry writes no
// vault member, another target is another member key, a row that is not
// extracting owns nothing in flight, and the row asking is never its own rival.
func TestExtractingImportLanguages(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()

	res, err := s.DB.Exec(
		`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4)
		 VALUES ('main', 'radarr', 'http://radarr.invalid', x'00', '0000')`)
	if err != nil {
		t.Fatalf("insert arr instance: %v", err)
	}
	instanceID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("instance id: %v", err)
	}
	target := seedHistoryCacheRow(t, s, instanceID, 1, "movie", "Heat", 0, nil, nil)
	other := seedHistoryCacheRow(t, s, instanceID, 2, "movie", "Alien", 0, nil, nil)

	// The only member write for this target: Polish is extracted, English is a
	// reuse entry (the vault already holds it), so English owns no member key.
	writer := seedHistoryQueueRow(t, s, "writer.mkv", ImportExtracting,
		`[{"stream_index":1,"lang_iso2":"pl","reuse_vault_track_id":0},{"stream_index":2,"lang_iso2":"en","reuse_vault_track_id":7}]`,
		target, "")
	// A second writer of the same language: the map reports the first rival id,
	// which is the row order the operator's queue shows.
	later := seedHistoryQueueRow(t, s, "later.mkv", ImportExtracting,
		`[{"stream_index":1,"lang_iso2":"pl"}]`, target, "")
	// Not extracting: a pending row's selection is intent, not an in-flight
	// write.
	seedHistoryQueueRow(t, s, "pending.mkv", ImportPendingApproval,
		`[{"stream_index":1,"lang_iso2":"fr"}]`, target, "")
	// A different target is a different member key.
	seedHistoryQueueRow(t, s, "elsewhere.mkv", ImportExtracting,
		`[{"stream_index":1,"lang_iso2":"de"}]`, other, "")
	// A malformed selection contributes nothing: the worker fails that row on
	// its own, and this read must not fail the whole approval with it.
	seedHistoryQueueRow(t, s, "malformed.mkv", ImportExtracting, `{not json`, target, "")

	got, err := s.ExtractingImportLanguages(ctx, target, 0)
	if err != nil {
		t.Fatalf("ExtractingImportLanguages: %v", err)
	}
	want := map[string]int64{"pl": writer}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ExtractingImportLanguages = %v, want %v", got, want)
	}
	if _, busy := got["en"]; busy {
		t.Errorf("a reuse-only language was reported as a member write: %v", got)
	}
	if _, busy := got["de"]; busy {
		t.Errorf("another target's extraction was reported: %v", got)
	}

	// The row asking is excluded, so its own selection is never its rival: the
	// next writer of that language takes over as the reported id.
	got, err = s.ExtractingImportLanguages(ctx, target, writer)
	if err != nil {
		t.Fatalf("ExtractingImportLanguages excluding the writer: %v", err)
	}
	want = map[string]int64{"pl": later}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ExtractingImportLanguages(exclude=%d) = %v, want %v", writer, got, want)
	}
}
