package vault

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Subject412/dubarr/backend/internal/naming"
	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
)

// Pipeline errors. Collision also matches fs.ErrExist so callers can test
// either.
var (
	// ErrCollision reports that <base>.<iso2>.mka already exists in the vault.
	// The existing file is never overwritten.
	ErrCollision = errors.New("vault: destination already exists")
	// ErrNotConfigured reports that storage.paths.vault_dir is unset.
	ErrNotConfigured = errors.New("vault: vault directory is not configured")
	// ErrInvalidRequest reports a malformed write request (bad base name,
	// language, media metadata, ...).
	ErrInvalidRequest = errors.New("vault: invalid request")
	// ErrStagingCleanup reports that the vault write and database record
	// succeeded but the staged file could not be removed. A non-nil Entry is
	// returned alongside it: the archive is complete and durable.
	ErrStagingCleanup = errors.New("vault: staging cleanup failed")
	// ErrIdentityMismatch reports that a replacement target does not match the
	// request's media, language, variant or season/episode — or that the track
	// no longer exists. Nothing is changed.
	ErrIdentityMismatch = errors.New("vault: replacement identity does not match")
	// ErrRetirementCleanup reports that a retirement was recorded and its bytes
	// are safe in the Vault Trash, but the original destination could not be
	// unlinked. The retirement itself stands.
	ErrRetirementCleanup = errors.New("vault: retirement committed but the original could not be removed")
)

// Recorder persists vault entries and replacement audits. *store.Store
// satisfies it.
type Recorder interface {
	EnsureVaultMedia(ctx context.Context, media store.VaultMediaRecord) (int64, error)
	VaultMediaIDByRecord(ctx context.Context, media store.VaultMediaRecord) (int64, bool, error)
	RecordVaultTrack(ctx context.Context, track store.VaultTrackRecord) (int64, error)
	VaultTrackByID(ctx context.Context, id int64) (store.VaultTrackRecord, bool, error)
	// VaultSetMemberOwner reports the set that already owns a member key in any
	// state, so a new archive is refused before its file is copied instead of
	// colliding with the unique member index afterwards (ADR-0028).
	VaultSetMemberOwner(ctx context.Context, key store.VaultSetMemberKey) (store.VaultSetRecord, bool, error)
	VaultSetByID(ctx context.Context, id int64) (store.VaultSetRecord, bool, error)
	TransitionVaultSet(ctx context.Context, id int64, to store.VaultSetState) (bool, error)
	// RetireVaultTrack writes the retirement audit and deletes the member row in
	// one transaction (ADR-0028). The caller has already linked the file into
	// the Vault Trash and removes it again if this returns an error.
	RetireVaultTrack(ctx context.Context, rec store.VaultRetirementRecord) error
	// RetirementExistsByTrashPath reports whether the audit row for a specific
	// trash path committed, which settles an ambiguous retirement transaction.
	RetirementExistsByTrashPath(ctx context.Context, trashRel string) (bool, error)
	CreateVaultReplacement(ctx context.Context, rec store.VaultReplacementRecord) (int64, error)
	ListPreparedVaultReplacements(ctx context.Context) ([]store.VaultReplacementRecord, error)
	FinishVaultReplacement(ctx context.Context, id int64, status store.VaultReplacementStatus, detail string, finishedAt time.Time) error
	CompleteVaultReplacement(ctx context.Context, id int64, update store.VaultTrackUpdate, finishedAt time.Time) error
	// RenameVaultTrackPath writes one verified path change and its audit row in
	// one transaction. The caller has already renamed the file and compensates
	// the filesystem when this fails.
	RenameVaultTrackPath(ctx context.Context, rec store.VaultPathRename) error
}

// SettingsReader reads the storage section. *settings.Store satisfies it.
type SettingsReader interface {
	Get(ctx context.Context, key string) (json.RawMessage, bool, error)
}

// Dependencies configures a Writer.
type Dependencies struct {
	// Store records vault entries. Required.
	Store Recorder
	// Settings supplies storage.paths. Required: the vault directory is never
	// guessed.
	Settings SettingsReader
	// DataDir is the fallback base for WORK_DIR when storage.paths.work_dir is
	// unset, mirroring package extract.
	DataDir string
}

// Request describes one staged track to archive.
type Request struct {
	// StagedPath is the M3-1 output file under WORK_DIR/extract/<id>/.
	StagedPath string
	// BaseName is the archived file's stem, e.g. "Spirited Away (2001)".
	// The suffix ".<iso2>.mka" is appended by the writer.
	BaseName string
	// Folder is the vault-relative folder the archive belongs in, e.g.
	// "movies/Shrek (2001)". Empty means the vault root. It comes from the arr
	// projection, never from a naming template.
	Folder string
	// Language is the extracted track's language as ISO 639-1 or ISO 639-2/B
	// (pol, pl, eng, en, ...). It is normalized to the ISO 639-1 filename
	// suffix; a rare 3-letter code is kept when no 2-letter form exists.
	Language string

	// Media identifies the vault_media parent row.
	Media store.VaultMediaRecord
	// ImportQueueID is the import_queue row this archive was approved from; 0
	// when the write has no queue row. It is stored on the track so the
	// organisers can resolve the episode title from the row the approval named
	// rather than from a survivor rule (#192.2).
	ImportQueueID int64
	// SeasonNumber/EpisodeNumber are set for series episodes.
	SeasonNumber  *int
	EpisodeNumber *int
	// GroupUUID links tracks extracted from the same donor; generated when
	// empty.
	GroupUUID string
	// SetID is the Vault Set this new track joins (migration 0017, ADR-0028).
	// The extraction hook creates one active set per donor and passes its id
	// to every Write, so every member shares it. A new archive with SetID 0 is
	// refused by writeNew: it would bypass the member check and set
	// membership. On a replacement it is the target set the row moves into;
	// 0 preserves the row's current set/group.
	SetID int64
	// Variant is dubbing, lektor, original, standard or commentary; empty
	// means standard.
	Variant        string
	IsOriginalLang bool
	// TrackRole is the role the approval recorded (migration 0019, ADR-0031).
	// The zero value archives as archival; only an explicit reference can be
	// timing-only. Entry is unchanged: the role is stored, not returned.
	TrackRole store.TrackRole

	Codec        string
	Channels     string
	ChannelCount int
	BitrateBPS   int
	SampleRate   int
	// SourceCodec/SourceChannelCount describe the lossless staged track a
	// reference-only track was encoded from. Empty/0 are stored NULL; they stay
	// zero for an archival track and until ingest compression exists (P3).
	SourceCodec        string
	SourceChannelCount int
	// SourceFPS is the donor video's frame rate (0 = unknown), the same value on
	// every track archived from one donor. ADR-0032's cross-check compares the
	// measured tempo against target_fps / SourceFPS. Unknown is written as 0,
	// never NULL, and reads COALESCE it back to 0.
	SourceFPS         float64
	DurationMS        int64
	SourceReleaseName string
	Notes             string

	// ReplaceTrackID is the audio_tracks row this write replaces in place
	// (ADR-0015). 0 preserves the write-once archive path. When set, the
	// writer verifies the stored identity, keeps the row and the vault-relative
	// stored path, links the old file into the Vault Trash, and records one
	// vault_replacements row.
	ReplaceTrackID int64
	// ReplaceSetID is the old Vault Set the replaced row must belong to
	// (migration 0017, ADR-0028). It is verified before anything is touched; 0
	// skips the check for the per-track replacement shape. SetID is the target
	// the row moves into.
	ReplaceSetID int64
	// Actor and Reason are recorded on the replacement audit row. They are
	// ignored for a plain archive.
	Actor  string
	Reason string
}

// Entry is the outcome of a successful vault write.
type Entry struct {
	ID           int64
	Path         string
	SHA256       string
	Size         int64
	LanguageISO2 string
	LanguageISO3 string
	CreatedAt    time.Time
}

// Writer publishes staged tracks into VAULT_DIR. It is safe for concurrent use
// and does not start goroutines.
type Writer struct {
	store    Recorder
	settings SettingsReader
	dataDir  string

	// Test seams.
	renameFile func(oldPath, newPath string) error
	linkFile   func(oldPath, newPath string) error
	// syncDir fsyncs a directory. Tests swap it to fail a durability step; the
	// compensation path keeps using the package function.
	syncDir func(path string) error
	now     func() time.Time
	// beforeSwap pauses a replacement after its audit row exists and before it
	// takes the lock. Tests use it to park two attempts at the link race.
	beforeSwap func()

	mu sync.Mutex
}

// New validates deps and builds a Writer.
func New(deps Dependencies) (*Writer, error) {
	if deps.Store == nil {
		return nil, errors.New("vault: recorder is required")
	}
	if deps.Settings == nil {
		return nil, errors.New("vault: settings reader is required")
	}
	return &Writer{
		store:      deps.Store,
		settings:   deps.Settings,
		dataDir:    deps.DataDir,
		renameFile: os.Rename,
		linkFile:   os.Link,
		syncDir:    syncDir,
		now:        time.Now,
	}, nil
}

// nowUTC is the single clock the replacement path reads, so a test can pin the
// trash name and a concurrent pair agrees on it.
func (w *Writer) nowUTC() time.Time {
	if w.now == nil {
		return time.Now().UTC()
	}
	return w.now().UTC()
}

// Write archives one staged file. On success the staged file (and its import
// directory when empty) is removed. On failure before the rename the vault is
// untouched and the staged file remains; after the rename the returned error
// names the durable final path and its SHA-256.
func (w *Writer) Write(ctx context.Context, req Request) (*Entry, error) {
	media := req.Media
	if err := validateRequest(req, media); err != nil {
		return nil, err
	}
	iso2, iso3 := "", ""
	if lang, ok := probe.ParseLanguage(req.Language); ok {
		iso2, iso3 = lang.Code, lang.ISO2B
	} else {
		return nil, fmt.Errorf("%w: language %q has no ISO 639 code", ErrInvalidRequest, req.Language)
	}

	vaultDir, workDir, err := w.storagePaths(ctx)
	if err != nil {
		return nil, err
	}
	extractRoot := filepath.Join(workDir, "extract")

	staged, err := canonicalStaged(req.StagedPath, extractRoot)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(staged)
	if err != nil {
		return nil, fmt.Errorf("vault: staged file %s: %w", staged, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: staged path %s is not a regular file", ErrInvalidRequest, staged)
	}

	if req.ReplaceTrackID > 0 {
		return w.writeReplacement(ctx, req, vaultDir, staged, info.Size(), iso2, iso3)
	}
	return w.writeNew(ctx, req, vaultDir, staged, info.Size(), iso2, iso3)
}

// writeNew is the write-once archive path: a new track beside the template's
// destination, refused when anything already lives there.
func (w *Writer) writeNew(ctx context.Context, req Request, vaultDir, staged string, size int64, iso2, iso3 string) (*Entry, error) {
	// A new archive is always a Vault Set member (ADR-0028). SetID 0 would
	// skip the member check and write a track no set owns, so the pipeline
	// refuses it; the store stays lenient for pre-0017 rows and fixtures.
	if req.SetID <= 0 {
		return nil, fmt.Errorf("%w: SetID is required for a new archive", ErrInvalidRequest)
	}
	finalPath := naming.VaultPath(
		filepath.Join(vaultDir, filepath.FromSlash(strings.TrimSpace(req.Folder))),
		naming.Track{LangISO2: iso2},
		req.BaseName,
	)
	archiveDir := filepath.Dir(finalPath)
	storedPath, err := filepath.Rel(vaultDir, finalPath)
	if err != nil || !within(vaultDir, finalPath) {
		return nil, fmt.Errorf("%w: archive folder %q is outside %s", ErrInvalidRequest, req.Folder, vaultDir)
	}

	// A set member must not duplicate a member key another set already owns.
	// The check runs before the destination check and the copy, so a refused
	// archive touches no file and names the language and variant instead of
	// surfacing a late unique-index error (ADR-0028).
	if err := w.checkMemberFree(ctx, req, iso2); err != nil {
		return nil, err
	}

	// Write-once: refuse an existing destination before copying anything, so a
	// refused overwrite reports ErrCollision rather than surfacing a copy error
	// (ENOSPC, EACCES) and never wastes a full copy of the staged file. The
	// mutex closes the check/rename race inside this process; see the package
	// comment for the cross-process TOCTOU note.
	w.mu.Lock()
	err = checkDestinationFree(finalPath)
	w.mu.Unlock()
	if err != nil {
		return nil, err
	}

	// The destination folder is created before the temp copy, and the temp file
	// lives in it so the publish is a same-directory rename. Containment is
	// checked on the nearest existing ancestor BEFORE MkdirAll: otherwise a
	// symlinked subfolder inside VAULT_DIR makes the writer create directories
	// outside the vault and only then refuse (ADR-0024).
	resolvedDir, err := resolveExistingPath(archiveDir)
	if err != nil {
		return nil, fmt.Errorf("vault: resolve archive folder %s: %w", archiveDir, err)
	}
	if !within(vaultDir, resolvedDir) {
		return nil, fmt.Errorf("%w: archive folder %q resolves to %s, outside %s",
			ErrInvalidRequest, req.Folder, resolvedDir, vaultDir)
	}
	if err := os.MkdirAll(archiveDir, 0o755); err != nil {
		return nil, fmt.Errorf("vault: create archive folder %s: %w", archiveDir, err)
	}
	// Re-check after creation: the folder now exists, so EvalSymlinks covers
	// every component and a symlink swapped in since the pre-check cannot
	// redirect the publish.
	resolvedDir, err = filepath.EvalSymlinks(archiveDir)
	if err != nil {
		return nil, fmt.Errorf("vault: resolve archive folder %s: %w", archiveDir, err)
	}
	if !within(vaultDir, resolvedDir) {
		return nil, fmt.Errorf("%w: archive folder %q resolves to %s, outside %s",
			ErrInvalidRequest, req.Folder, resolvedDir, vaultDir)
	}

	digest, size, tempPath, err := w.copyToTemp(staged, archiveDir, size)
	if err != nil {
		return nil, err
	}
	// Until published, every failure removes the temp file: the vault then
	// holds only previously archived tracks.
	published := false
	defer func() {
		if !published {
			_ = os.Remove(tempPath)
		}
	}()

	// Belt-and-braces: re-check under the same mutex immediately before the
	// rename, in case the destination appeared since the check above.
	w.mu.Lock()
	if err := checkDestinationFree(finalPath); err != nil {
		w.mu.Unlock()
		return nil, err
	}
	if err := w.renameFile(tempPath, finalPath); err != nil {
		w.mu.Unlock()
		return nil, fmt.Errorf("vault: rename %s -> %s: %w", tempPath, finalPath, err)
	}
	published = true
	w.mu.Unlock()

	if err := syncDir(archiveDir); err != nil {
		return nil, fmt.Errorf("vault: fsync %s after publishing %s (sha256 %s): %w",
			archiveDir, finalPath, digest, err)
	}
	if err := os.Chmod(finalPath, 0o444); err != nil {
		return nil, fmt.Errorf("vault: chmod 0444 %s (sha256 %s): %w", finalPath, digest, err)
	}

	mediaID, err := w.store.EnsureVaultMedia(ctx, req.Media)
	if err != nil {
		return nil, fmt.Errorf("vault: record media for %s (file durable, sha256 %s): %w",
			finalPath, digest, err)
	}
	groupUUID := req.GroupUUID
	if groupUUID == "" {
		groupUUID, err = newGroupUUID()
		if err != nil {
			return nil, fmt.Errorf("vault: generate group uuid for %s (file durable, sha256 %s): %w",
				finalPath, digest, err)
		}
	}
	id, err := w.store.RecordVaultTrack(ctx, store.VaultTrackRecord{
		VaultMediaID:       mediaID,
		SeasonNumber:       req.SeasonNumber,
		EpisodeNumber:      req.EpisodeNumber,
		GroupUUID:          groupUUID,
		LangISO2:           iso2,
		LangISO3:           iso3,
		Variant:            variantOrDefault(req.Variant),
		IsOriginalLang:     req.IsOriginalLang,
		TrackRole:          req.TrackRole,
		FilePath:           storedPath,
		SHA256:             digest,
		Codec:              req.Codec,
		Channels:           req.Channels,
		ChannelCount:       req.ChannelCount,
		BitrateBPS:         req.BitrateBPS,
		SampleRate:         req.SampleRate,
		SourceCodec:        req.SourceCodec,
		SourceChannelCount: req.SourceChannelCount,
		SourceFPS:          req.SourceFPS,
		DurationMS:         req.DurationMS,
		SourceReleaseName:  req.SourceReleaseName,
		Notes:              req.Notes,
		ImportQueueID:      req.ImportQueueID,
		SetID:              req.SetID,
	})
	if err != nil {
		return nil, fmt.Errorf("vault: record track %s (file durable, sha256 %s): %w",
			finalPath, digest, err)
	}

	entry := &Entry{
		ID:           id,
		Path:         finalPath,
		SHA256:       digest,
		Size:         size,
		LanguageISO2: iso2,
		LanguageISO3: iso3,
		CreatedAt:    time.Now().UTC(),
	}

	// Success: no staging leftovers. The import directory is removed only when
	// this was its last track (os.Remove fails harmlessly on a non-empty dir).
	if err := os.Remove(staged); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return entry, fmt.Errorf("%w: %s (vault entry %d is complete): %w",
			ErrStagingCleanup, staged, id, err)
	}
	_ = os.Remove(filepath.Dir(staged))
	return entry, nil
}

// checkMemberFree refuses a new member whose key another set already owns, in
// any state (ADR-0028). It reads the existing media row without inserting one,
// so a refusal leaves no catalogue row behind; a media with no row cannot own a
// member key. The set named by req.SetID is expected to be empty or to own only
// other keys, so a hit is always another set's member.
func (w *Writer) checkMemberFree(ctx context.Context, req Request, iso2 string) error {
	mediaID, found, err := w.store.VaultMediaIDByRecord(ctx, req.Media)
	if err != nil {
		return fmt.Errorf("vault: read member key media: %w", err)
	}
	if !found {
		return nil
	}
	key := store.VaultSetMemberKey{
		VaultMediaID:  mediaID,
		SeasonNumber:  req.SeasonNumber,
		EpisodeNumber: req.EpisodeNumber,
		LangISO2:      iso2,
		Variant:       variantOrDefault(req.Variant),
	}
	owner, exists, err := w.store.VaultSetMemberOwner(ctx, key)
	if err != nil {
		return err
	}
	if exists {
		return store.VaultSetMemberExistsError(key, owner.ID)
	}
	return nil
}

// writeReplacement swaps a better source into an existing audio_tracks row
// (ADR-0015): identity is verified against the stored row, the destination is
// the stored path, the old file is hard-linked into the Vault Trash before the
// atomic rename, and one vault_replacements row records both digests. The row
// keeps its id, media, language and variant; a set move rewrites set_id and
// group_uuid from the target set, so the member never claims the old donor's
// group.
func (w *Writer) writeReplacement(ctx context.Context, req Request, vaultDir, staged string, size int64, iso2, iso3 string) (*Entry, error) {
	old, found, err := w.store.VaultTrackByID(ctx, req.ReplaceTrackID)
	if err != nil {
		return nil, fmt.Errorf("vault: read replacement target %d: %w", req.ReplaceTrackID, err)
	}
	if !found || !replacementIdentityMatches(req, old, iso2) {
		return nil, fmt.Errorf("%w: track %d", ErrIdentityMismatch, req.ReplaceTrackID)
	}
	if req.ReplaceSetID > 0 && old.SetID != req.ReplaceSetID {
		return nil, fmt.Errorf("%w: track %d belongs to set %d, not set %d",
			ErrIdentityMismatch, req.ReplaceTrackID, old.SetID, req.ReplaceSetID)
	}
	// Moving a legacy row into a set that already owns its member key would
	// violate the unique index only after the file swap, and reconciliation
	// would retry the raw UNIQUE error forever. Refuse it here, before any
	// durable step, with the language and variant named.
	if req.SetID > 0 {
		key := store.VaultSetMemberKey{
			VaultMediaID:  old.VaultMediaID,
			SeasonNumber:  old.SeasonNumber,
			EpisodeNumber: old.EpisodeNumber,
			LangISO2:      iso2,
			Variant:       old.Variant,
		}
		owner, exists, err := w.store.VaultSetMemberOwner(ctx, key)
		if err != nil {
			return nil, fmt.Errorf("vault: read owner of replacement member %s/%s: %w",
				key.LangISO2, key.Variant, err)
		}
		if exists && owner.ID != old.SetID {
			return nil, store.VaultSetMemberExistsError(key, owner.ID)
		}
	}
	// A read-only lookup: a refused replacement must not insert a vault_media
	// row as a side effect of proving the identity.
	mediaID, mediaFound, err := w.store.VaultMediaIDByRecord(ctx, req.Media)
	if err != nil {
		return nil, fmt.Errorf("vault: read replacement media: %w", err)
	}
	if !mediaFound || mediaID != old.VaultMediaID {
		return nil, fmt.Errorf("%w: track %d belongs to another media", ErrIdentityMismatch, req.ReplaceTrackID)
	}

	finalPath, err := resolveStoredTrackPath(vaultDir, old.FilePath)
	if err != nil {
		return nil, err
	}
	// #512: a restore may be the only way to bring back audio whose file was
	// removed. A proven-absent destination is not an identity failure then:
	// there are no old bytes to digest-check, link into the Trash or re-check
	// under the lock. Every other stat failure is still refused, and nothing
	// that exists is ever overwritten differently.
	info, statErr := os.Stat(finalPath)
	oldMissing := false
	switch {
	case statErr == nil:
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%w: stored path %s is not a regular file", ErrIdentityMismatch, finalPath)
		}
	case errors.Is(statErr, fs.ErrNotExist):
		oldMissing = true
		info = nil
	default:
		return nil, fmt.Errorf("%w: stored file %s: %v", ErrIdentityMismatch, finalPath, statErr)
	}
	if !oldMissing {
		oldDigest, err := fileSHA256(finalPath)
		if err != nil {
			return nil, fmt.Errorf("vault: hash replacement target %s: %w", finalPath, err)
		}
		if oldDigest != old.SHA256 {
			return nil, fmt.Errorf("%w: stored file %s is sha256 %s, not the recorded %s",
				ErrIdentityMismatch, finalPath, oldDigest, old.SHA256)
		}
	}

	archiveDir := filepath.Dir(finalPath)
	resolvedDir, err := resolveExistingPath(archiveDir)
	if err != nil {
		return nil, fmt.Errorf("vault: resolve replacement folder %s: %w", archiveDir, err)
	}
	if !within(vaultDir, resolvedDir) {
		return nil, fmt.Errorf("%w: replacement folder %q resolves to %s, outside %s",
			ErrIdentityMismatch, old.FilePath, resolvedDir, vaultDir)
	}
	if oldMissing {
		// The folder may have gone with the file. Create it before the temp copy
		// and re-prove containment afterwards, the same rule new archives use
		// (ADR-0024).
		if err := os.MkdirAll(archiveDir, 0o755); err != nil {
			return nil, fmt.Errorf("vault: create replacement folder %s: %w", archiveDir, err)
		}
		resolvedDir, err = filepath.EvalSymlinks(archiveDir)
		if err != nil {
			return nil, fmt.Errorf("vault: resolve replacement folder %s: %w", archiveDir, err)
		}
		if !within(vaultDir, resolvedDir) {
			return nil, fmt.Errorf("%w: replacement folder %q resolves to %s, outside %s",
				ErrIdentityMismatch, old.FilePath, resolvedDir, vaultDir)
		}
	}

	// The new bytes land in a temp beside the destination, so the publish is a
	// same-directory atomic rename over the old name.
	digest, copied, tempPath, err := w.copyToTemp(staged, archiveDir, size)
	if err != nil {
		return nil, err
	}
	published := false
	defer func() {
		if !published {
			_ = os.Remove(tempPath)
		}
	}()

	trashRel, err := naming.TrashPath(old.ID, old.SHA256, filepath.Base(finalPath), w.nowUTC())
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	// The audit always names the trash path it would have used. With no old
	// bytes there is nothing to link, so the folder is not created and no stale
	// link is claimed (#512).
	trashPath := filepath.Join(vaultDir, filepath.FromSlash(trashRel))
	resolvedTrashDir := ""
	if !oldMissing {
		trashDir := filepath.Join(vaultDir, filepath.Dir(filepath.FromSlash(trashRel)))
		if err := os.MkdirAll(trashDir, 0o700); err != nil {
			return nil, fmt.Errorf("vault: create trash folder %s: %w", trashDir, err)
		}
		if err := os.Chmod(trashDir, 0o700); err != nil {
			return nil, fmt.Errorf("vault: secure trash folder %s: %w", trashDir, err)
		}
		resolvedTrashDir, err = filepath.EvalSymlinks(trashDir)
		if err != nil {
			return nil, fmt.Errorf("vault: resolve trash folder %s: %w", trashDir, err)
		}
		if !within(vaultDir, resolvedTrashDir) {
			return nil, fmt.Errorf("%w: trash folder %q resolves to %s, outside %s",
				ErrInvalidRequest, trashRel, resolvedTrashDir, vaultDir)
		}
		trashPath = filepath.Join(resolvedTrashDir, filepath.Base(filepath.FromSlash(trashRel)))
	}

	storedFinal, err := filepath.Rel(vaultDir, finalPath)
	if err != nil {
		return nil, fmt.Errorf("%w: stored path %q: %v", ErrIdentityMismatch, old.FilePath, err)
	}
	now := w.nowUTC()
	oldSetID := req.ReplaceSetID
	newSetID := req.SetID
	newGroupUUID := strings.TrimSpace(req.GroupUUID)
	var targetSet store.VaultSetRecord
	targetSetFound := false
	if newSetID > 0 {
		if oldSetID == 0 {
			// A same-set move (or a caller that did not name the old set)
			// still guards the row's current membership.
			oldSetID = old.SetID
		}
		set, found, err := w.store.VaultSetByID(ctx, newSetID)
		if err != nil {
			return nil, fmt.Errorf("vault: read replacement target set %d: %w", newSetID, err)
		}
		if !found {
			return nil, fmt.Errorf("%w: target set %d does not exist", ErrIdentityMismatch, newSetID)
		}
		if newGroupUUID != "" && newGroupUUID != set.GroupUUID {
			return nil, fmt.Errorf("%w: target set %d carries group %q, not %q",
				ErrInvalidRequest, newSetID, set.GroupUUID, newGroupUUID)
		}
		// The target must share the row's scope, not just its media: a set for
		// the right media but another episode would let the UPDATE overwrite
		// the destination and then fail completion, which reconciliation would
		// record as a false "track changed". Refuse before the audit, link and
		// rename; CompleteVaultReplacement repeats the scope guard in SQL.
		if set.VaultMediaID != old.VaultMediaID ||
			!sameOptionalInt(set.SeasonNumber, old.SeasonNumber) ||
			!sameOptionalInt(set.EpisodeNumber, old.EpisodeNumber) {
			return nil, fmt.Errorf("%w: set %d is scoped to another title or episode",
				store.ErrVaultReplacementTargetSet, set.ID)
		}
		// The set owns its group: a member must carry the same group_uuid or it
		// would claim a sibling relationship the set does not have.
		newGroupUUID = set.GroupUUID
		targetSet = set
		targetSetFound = true
	}
	detailRaw, err := json.Marshal(store.VaultReplacementDetail{
		Codec:              req.Codec,
		Channels:           req.Channels,
		ChannelCount:       req.ChannelCount,
		BitrateBPS:         req.BitrateBPS,
		SampleRate:         req.SampleRate,
		SourceCodec:        req.SourceCodec,
		SourceChannelCount: req.SourceChannelCount,
		SourceFPS:          req.SourceFPS,
		DurationMS:         req.DurationMS,
		SourceReleaseName:  req.SourceReleaseName,
		Notes:              req.Notes,
		ImportQueueID:      req.ImportQueueID,
		TrackRole:          req.TrackRole,
		OldSetID:           oldSetID,
		NewSetID:           newSetID,
		NewGroupUUID:       newGroupUUID,
		OldFileMissing:     oldMissing,
	})
	if err != nil {
		return nil, fmt.Errorf("vault: encode replacement detail: %w", err)
	}
	replacementID, err := w.store.CreateVaultReplacement(ctx, store.VaultReplacementRecord{
		TrackID:       old.ID,
		ImportQueueID: req.ImportQueueID,
		VaultMediaID:  mediaID,
		LangISO2:      iso2,
		FinalPath:     storedFinal,
		TrashPath:     trashRel,
		OldSHA256:     old.SHA256,
		NewSHA256:     digest,
		Status:        store.VaultReplacementPrepared,
		Actor:         req.Actor,
		Reason:        req.Reason,
		StartedAt:     now,
		Detail:        string(detailRaw),
	})
	if err != nil {
		return nil, fmt.Errorf("vault: record replacement audit for %s: %w", finalPath, err)
	}

	// Refuse a terminal/in-flight target before the link and rename. Doing this
	// after the prepared audit exists leaves reconciliation with the record it
	// needs, while the destination bytes, the trash and the track row are still
	// untouched. The SQL guard in CompleteVaultReplacement repeats this check as
	// race defence.
	if targetSetFound && !store.VaultSetAcceptsMembers(targetSet.State) {
		return nil, fmt.Errorf("%w: set %d is %s",
			store.ErrVaultReplacementTargetSet, targetSet.ID, targetSet.State)
	}

	if w.beforeSwap != nil {
		w.beforeSwap()
	}

	// Hard link before the rename: the old bytes are preserved under .trash and
	// the destination is never absent. A filesystem without hard links fails
	// here, before anything at the destination changed. One lock spans the free
	// check, the link and the rename, so a second replacement of the same track
	// cannot pass the check on this attempt's trash name and later unlink the
	// link this attempt created. linked records whether the link is ours; the
	// abort path may only unlink one it created. A restore over an absent file
	// has no link to take: it only proves the destination is still absent.
	linked := false
	w.mu.Lock()
	if oldMissing {
		switch _, statErr := os.Lstat(finalPath); {
		case statErr == nil:
			w.mu.Unlock()
			w.finishReplacement(ctx, replacementID, store.VaultReplacementRolledBack,
				"the stored file reappeared before the swap; nothing was touched", w.nowUTC())
			return nil, fmt.Errorf("%w: stored file %s reappeared before the swap", ErrIdentityMismatch, finalPath)
		case !errors.Is(statErr, fs.ErrNotExist):
			w.mu.Unlock()
			return nil, w.abortReplacement(ctx, replacementID, old.SHA256, digest, finalPath, trashPath, linked, oldMissing, statErr)
		}
	} else {
		// The digest was proven before the lock; prove the same file is still
		// there now, so the link below captures exactly the bytes old_sha256
		// names. A competing replacement that swapped the destination between
		// the pre-check and here makes this attempt refuse rather than record a
		// false audit.
		current, statErr := os.Stat(finalPath)
		if statErr != nil || !os.SameFile(info, current) ||
			current.Size() != info.Size() || !current.ModTime().Equal(info.ModTime()) {
			w.mu.Unlock()
			w.finishReplacement(ctx, replacementID, store.VaultReplacementRolledBack,
				"the stored file changed before the swap; nothing was touched", w.nowUTC())
			if statErr != nil {
				return nil, fmt.Errorf("%w: stored file %s changed before the swap: %v", ErrIdentityMismatch, finalPath, statErr)
			}
			return nil, fmt.Errorf("%w: stored file %s changed before the swap", ErrIdentityMismatch, finalPath)
		}
		if err := checkDestinationFree(trashPath); err != nil {
			w.mu.Unlock()
			return nil, w.abortReplacement(ctx, replacementID, old.SHA256, digest, finalPath, trashPath, linked, oldMissing, err)
		}
		if err := w.linkFile(finalPath, trashPath); err != nil {
			w.mu.Unlock()
			return nil, w.abortReplacement(ctx, replacementID, old.SHA256, digest, finalPath, trashPath, linked, oldMissing, err)
		}
		linked = true
		if err := syncDir(resolvedTrashDir); err != nil {
			w.mu.Unlock()
			return nil, w.abortReplacement(ctx, replacementID, old.SHA256, digest, finalPath, trashPath, linked, oldMissing, err)
		}
	}
	err = w.renameFile(tempPath, finalPath)
	w.mu.Unlock()
	if err != nil {
		return nil, w.abortReplacement(ctx, replacementID, old.SHA256, digest, finalPath, trashPath, linked, oldMissing, err)
	}
	published = true
	if err := syncDir(archiveDir); err != nil {
		return nil, w.abortReplacement(ctx, replacementID, old.SHA256, digest, finalPath, trashPath, linked, oldMissing, err)
	}
	if err := os.Chmod(finalPath, 0o444); err != nil {
		return nil, w.abortReplacement(ctx, replacementID, old.SHA256, digest, finalPath, trashPath, linked, oldMissing, err)
	}

	if err := w.store.CompleteVaultReplacement(ctx, replacementID, store.VaultTrackUpdate{
		TrackID:            old.ID,
		OldSHA256:          old.SHA256,
		SHA256:             digest,
		Codec:              req.Codec,
		Channels:           req.Channels,
		ChannelCount:       req.ChannelCount,
		BitrateBPS:         req.BitrateBPS,
		SampleRate:         req.SampleRate,
		SourceFPS:          req.SourceFPS,
		DurationMS:         req.DurationMS,
		SourceReleaseName:  req.SourceReleaseName,
		Notes:              req.Notes,
		ImportQueueID:      req.ImportQueueID,
		OldSetID:           oldSetID,
		NewSetID:           newSetID,
		NewGroupUUID:       newGroupUUID,
		TrackRole:          req.TrackRole,
		SourceCodec:        req.SourceCodec,
		SourceChannelCount: req.SourceChannelCount,
	}, w.nowUTC()); err != nil {
		return nil, fmt.Errorf("vault: complete replacement %s (new bytes durable, sha256 %s; reconciliation will finish it): %w",
			finalPath, digest, err)
	}

	entry := &Entry{
		ID:           old.ID,
		Path:         finalPath,
		SHA256:       digest,
		Size:         copied,
		LanguageISO2: iso2,
		LanguageISO3: iso3,
		CreatedAt:    now,
	}
	if err := os.Remove(staged); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return entry, fmt.Errorf("%w: %s (vault replacement is complete): %w",
			ErrStagingCleanup, staged, err)
	}
	_ = os.Remove(filepath.Dir(staged))
	return entry, nil
}

// RetireTrack moves one Vault Set member to the Vault Trash and deletes its
// audio_tracks row (ADR-0015, ADR-0028). It refuses before touching anything
// when the stored file no longer carries the recorded digest, when the reason is
// blank, or when the track or its set no longer exists. The old bytes are
// hard-linked into .trash first; the audit row and the member delete commit
// together; only then is the original destination unlinked. A DB failure is
// reconciled against the audit row this retirement prepared: a rollback removes
// the trash link and leaves the original in place, while a commit that landed
// despite its error keeps the link and completes the retirement.
//
// The set is moved to superseded after the member delete when the retirement
// drained it. TransitionVaultSet derives that guard from the set transition
// table and refuses while another member remains (ErrVaultSetNotEmpty), so a
// non-last retirement leaves the set active. A set-transition failure is logged
// and does not undo the retirement: the audit row already proves it.
func (w *Writer) RetireTrack(ctx context.Context, trackID int64, reason, actor string) error {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return fmt.Errorf("%w: track %d", store.ErrVaultRetirementReasonRequired, trackID)
	}
	vaultDir, _, err := w.storagePaths(ctx)
	if err != nil {
		return err
	}

	track, found, err := w.store.VaultTrackByID(ctx, trackID)
	if err != nil {
		return fmt.Errorf("vault: read retirement target %d: %w", trackID, err)
	}
	if !found {
		return fmt.Errorf("%w: track %d does not exist", ErrIdentityMismatch, trackID)
	}
	if track.SetID > 0 {
		if _, found, err := w.store.VaultSetByID(ctx, track.SetID); err != nil {
			return fmt.Errorf("vault: read retirement set %d: %w", track.SetID, err)
		} else if !found {
			return fmt.Errorf("%w: track %d names unknown set %d",
				ErrIdentityMismatch, trackID, track.SetID)
		}
	}

	finalPath, err := resolveStoredTrackPath(vaultDir, track.FilePath)
	if err != nil {
		return err
	}
	info, err := os.Stat(finalPath)
	if err != nil {
		return fmt.Errorf("%w: stored file %s: %v", ErrIdentityMismatch, finalPath, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: stored path %s is not a regular file", ErrIdentityMismatch, finalPath)
	}
	digest, err := fileSHA256(finalPath)
	if err != nil {
		return fmt.Errorf("vault: hash retirement target %s: %w", finalPath, err)
	}
	if digest != track.SHA256 {
		return fmt.Errorf("%w: stored file %s is sha256 %s, not the recorded %s",
			ErrIdentityMismatch, finalPath, digest, track.SHA256)
	}
	fileRel, err := filepath.Rel(vaultDir, finalPath)
	if err != nil {
		return fmt.Errorf("%w: stored path %q: %v", ErrIdentityMismatch, track.FilePath, err)
	}

	trashRel, err := naming.TrashPath(track.ID, track.SHA256, filepath.Base(finalPath), w.nowUTC())
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	trashDir := filepath.Join(vaultDir, filepath.Dir(filepath.FromSlash(trashRel)))
	if err := os.MkdirAll(trashDir, 0o700); err != nil {
		return fmt.Errorf("vault: create trash folder %s: %w", trashDir, err)
	}
	if err := os.Chmod(trashDir, 0o700); err != nil {
		return fmt.Errorf("vault: secure trash folder %s: %w", trashDir, err)
	}
	resolvedTrashDir, err := filepath.EvalSymlinks(trashDir)
	if err != nil {
		return fmt.Errorf("vault: resolve trash folder %s: %w", trashDir, err)
	}
	if !within(vaultDir, resolvedTrashDir) {
		return fmt.Errorf("%w: trash folder %q resolves to %s, outside %s",
			ErrInvalidRequest, trashRel, resolvedTrashDir, vaultDir)
	}
	trashPath := filepath.Join(resolvedTrashDir, filepath.Base(filepath.FromSlash(trashRel)))

	// One lock spans the free check, the link and the identity re-check, so a
	// concurrent replacement cannot swap the destination between the digest
	// proof and the link this retirement captures.
	w.mu.Lock()
	current, statErr := os.Stat(finalPath)
	if statErr != nil || !os.SameFile(info, current) ||
		current.Size() != info.Size() || !current.ModTime().Equal(info.ModTime()) {
		w.mu.Unlock()
		if statErr != nil {
			return fmt.Errorf("%w: stored file %s changed before retirement: %v",
				ErrIdentityMismatch, finalPath, statErr)
		}
		return fmt.Errorf("%w: stored file %s changed before retirement", ErrIdentityMismatch, finalPath)
	}
	if err := checkDestinationFree(trashPath); err != nil {
		w.mu.Unlock()
		return err
	}
	if err := w.linkFile(finalPath, trashPath); err != nil {
		w.mu.Unlock()
		return fmt.Errorf("vault: link retirement target %s into %s: %w", finalPath, trashPath, err)
	}
	if err := syncDir(resolvedTrashDir); err != nil {
		w.mu.Unlock()
		_ = os.Remove(trashPath)
		return fmt.Errorf("vault: fsync trash folder %s: %w", resolvedTrashDir, err)
	}
	w.mu.Unlock()

	rec := store.VaultRetirementRecord{
		SetID:         track.SetID,
		TrackID:       track.ID,
		VaultMediaID:  track.VaultMediaID,
		SeasonNumber:  track.SeasonNumber,
		EpisodeNumber: track.EpisodeNumber,
		LangISO2:      track.LangISO2,
		Variant:       track.Variant,
		FilePath:      fileRel,
		TrashPath:     trashRel,
		SHA256:        track.SHA256,
		Reason:        reason,
		Actor:         strings.TrimSpace(actor),
		RetiredAt:     w.nowUTC(),
	}
	if retireErr := w.store.RetireVaultTrack(ctx, rec); retireErr != nil {
		removeLink := func() {
			if rmErr := os.Remove(trashPath); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
				slog.Warn("vault: could not remove the trash link after a refused retirement",
					"track", trackID, "trash", trashPath, "error", rmErr)
			} else {
				_ = syncDir(resolvedTrashDir)
			}
		}
		// A sentinel the store returns before tx.Commit proves the transaction
		// rolled back. That rollback holds even when a concurrent retirement has
		// since deleted the member row: the audit insert and the member delete
		// share this attempt's transaction, so neither wrote. The link this
		// attempt created is therefore unrecorded and must go, without asking
		// the audit or member row to settle an outcome that is already known.
		if storeRetirementRolledBack(retireErr) {
			removeLink()
			return fmt.Errorf("vault: record retirement of track %d (this attempt rolled back; a concurrent retirement may have won): %w", trackID, retireErr)
		}
		// Otherwise the failure is a commit-style error, which is ambiguous: the
		// transaction may still have landed. Our audit row decides, because the
		// audit insert and the member delete commit together: a present audit
		// proves the retirement is durable and an absent audit proves this
		// attempt rolled back. The lookup is keyed by the trash path this attempt
		// created with checkDestinationFree and os.Link under w.mu, not by a name
		// that is unique by construction (a trash name is only second-granular).
		// The member row is consulted only when the audit read itself failed, and
		// then a surviving row is the only proof of a rollback: an absent row
		// could be this attempt's own commit.
		auditExists, auditErr := w.retirementAuditExists(ctx, trashRel)
		switch {
		case auditErr == nil && auditExists:
			// Our audit row committed, so the retirement is durable. Keep the
			// link and finish the unlink below exactly as a clean commit would.
			slog.Warn("vault: retirement committed despite an error; continuing",
				"track", trackID, "trash", trashPath, "error", retireErr)
		case auditErr == nil && !auditExists:
			// The audit insert and the member delete share one transaction, so
			// an absent audit proves this attempt rolled back. The link it
			// created is the duplicate: remove it. If the member row is gone as
			// well, a concurrent retirement of the same track won this one.
			removeLink()
			return fmt.Errorf("vault: record retirement of track %d (this attempt rolled back; a concurrent retirement may have won): %w", trackID, retireErr)
		default:
			// The audit could not be read. Only a member row that survives
			// proves a rollback; an absent row proves nothing here, because
			// this attempt's own commit could be the one that removed it.
			memberExists, memberErr := w.retirementMemberExists(ctx, trackID)
			if memberErr == nil && memberExists {
				removeLink()
				return fmt.Errorf("vault: record retirement of track %d (nothing was deleted): %w", trackID, retireErr)
			}
			// Unprovable: neither row proves the outcome. Keep both copies and
			// give the operator the pair to reconcile by hand. Removing the
			// link could orphan an audit that committed; removing the original
			// could lose the only copy if it did not.
			slog.Error("vault: retirement outcome unknown, keeping both copies",
				"track", trackID, "original", finalPath, "trash", trashPath,
				"retire_error", retireErr, "audit_error", auditErr, "member_error", memberErr)
			return fmt.Errorf("vault: record retirement of track %d (outcome unknown, both copies kept at %s and %s): %w",
				trackID, finalPath, trashPath, errors.Join(retireErr, auditErr, memberErr))
		}
	}

	// The audit and the member delete are durable, so only now may the original
	// name go. The bytes survive through the trash link either way. A missing
	// original is already complete: a concurrent retirement of the same track
	// may have unlinked it while this one kept the link and the audit.
	w.mu.Lock()
	removeErr := os.Remove(finalPath)
	if removeErr == nil {
		removeErr = syncDir(filepath.Dir(finalPath))
	}
	w.mu.Unlock()
	if removeErr != nil && !errors.Is(removeErr, fs.ErrNotExist) {
		return fmt.Errorf("%w: track %d: %v", ErrRetirementCleanup, trackID, removeErr)
	}

	if track.SetID > 0 {
		// The retirement is durable, so the drained-set move must not depend on
		// the request that triggered it: a cancelled request would otherwise
		// leave a member-less set active. Only a drained set may become
		// superseded (the transition table guards it), so a non-last retirement
		// is a normal ErrVaultSetNotEmpty, and a nil/false result means another
		// cleanup already superseded the set. Both are success.
		cleanupCtx, cancel := retirementReconcileContext(ctx)
		_, err := w.store.TransitionVaultSet(cleanupCtx, track.SetID, store.VaultSetSuperseded)
		cancel()
		switch {
		case err == nil:
		case errors.Is(err, store.ErrVaultSetNotEmpty):
		case errors.Is(err, store.ErrVaultSetNotFound):
			// The set is already gone: nothing remains to supersede.
		default:
			slog.Warn("vault: retired a member but could not move a drained set to superseded",
				"track", trackID, "set", track.SetID, "error", err)
		}
	}
	return nil
}

// vaultRetirementCleanupTimeout bounds the retirement reconciliation and the
// post-commit set move, mirroring vaultSetCleanupTimeout in cmd/dubarr.
const vaultRetirementCleanupTimeout = 5 * time.Second

// retirementReconcileContext keeps the request's values but not its
// cancellation, so a request that failed because it was cancelled can still
// settle the retirement it started.
func retirementReconcileContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), vaultRetirementCleanupTimeout)
}

// retirementMemberExists reports whether the member row still exists. It is a
// fallback for when the audit read itself failed: a surviving row proves the
// transaction rolled back, while an absent row proves nothing, because this
// attempt's own commit could be the one that deleted it.
func (w *Writer) retirementMemberExists(ctx context.Context, trackID int64) (bool, error) {
	readCtx, cancel := retirementReconcileContext(ctx)
	defer cancel()
	_, found, err := w.store.VaultTrackByID(readCtx, trackID)
	if err != nil {
		return false, fmt.Errorf("vault: re-read retirement target %d: %w", trackID, err)
	}
	return found, nil
}

// storeRetirementRolledBack reports whether err is a sentinel RetireVaultTrack
// returns before tx.Commit, which proves the audit insert and the member delete
// both rolled back. It deliberately excludes the commit error: that one is
// returned after the transaction may already have landed, so only the audit row
// can settle it.
func storeRetirementRolledBack(err error) bool {
	return errors.Is(err, store.ErrVaultRetirementTrackChanged) ||
		errors.Is(err, store.ErrVaultRetirementReasonRequired)
}

// retirementAuditExists reports whether this attempt's audit row committed. The
// trash path belongs to this attempt because checkDestinationFree and os.Link
// created it under the writer lock; naming.TrashPath is only second-granular, so
// its uniqueness comes from that check-and-link, not from the name. Its presence
// is proof that the retirement transaction landed, even when a concurrent
// retirement of the same track has already removed the member row.
func (w *Writer) retirementAuditExists(ctx context.Context, trashRel string) (bool, error) {
	readCtx, cancel := retirementReconcileContext(ctx)
	defer cancel()
	exists, err := w.store.RetirementExistsByTrashPath(readCtx, trashRel)
	if err != nil {
		return false, fmt.Errorf("vault: re-read retirement audit %q: %w", trashRel, err)
	}
	return exists, nil
}

// abortReplacement compensates a failure after the audit row exists. It never
// guesses: the destination digest decides. New bytes in place are left for boot
// reconciliation; old bytes in place or an absent destination are rolled back;
// anything unprovable becomes needs_attention. A destination that was already
// missing when the replacement was prepared (oldMissing) has nothing to restore:
// an absent destination is a clean rollback, not an operator problem (#512).
func (w *Writer) abortReplacement(ctx context.Context, id int64, oldSHA, newSHA, finalPath, trashPath string, linked, oldMissing bool, cause error) error {
	now := w.nowUTC()
	digest, statErr := fileSHA256(finalPath)
	switch {
	case statErr == nil && digest == newSHA:
		return cause
	case statErr == nil && digest == oldSHA:
		// Only a link this attempt created may be removed: a concurrent attempt
		// that lost the trash-name race must not unlink the winner's copy.
		if linked {
			if err := os.Remove(trashPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
				w.needsAttention(ctx, id, fmt.Sprintf("could not remove the trash link: %v", err), now)
				return cause
			}
			// The unlink is durable before the row turns terminal, so a crash
			// cannot resurrect a link the audit says is gone.
			if err := syncDir(filepath.Dir(trashPath)); err != nil {
				w.needsAttention(ctx, id, fmt.Sprintf("could not fsync the trash folder: %v", err), now)
				return cause
			}
		}
		w.finishReplacement(ctx, id, store.VaultReplacementRolledBack, "rolled back before the swap", now)
		return cause
	case errors.Is(statErr, fs.ErrNotExist):
		if oldMissing {
			w.finishReplacement(ctx, id, store.VaultReplacementRolledBack,
				"the previous file was already missing; nothing was touched", now)
			return cause
		}
		if !linked {
			w.needsAttention(ctx, id, "the destination is missing and this attempt has no trash link", now)
			return cause
		}
		if err := os.Rename(trashPath, finalPath); err != nil {
			w.needsAttention(ctx, id, fmt.Sprintf("could not restore the trash link: %v", err), now)
			return cause
		}
		if err := syncDir(filepath.Dir(trashPath)); err != nil {
			w.needsAttention(ctx, id, fmt.Sprintf("could not fsync the trash folder: %v", err), now)
			return cause
		}
		if err := syncDir(filepath.Dir(finalPath)); err != nil {
			w.needsAttention(ctx, id, fmt.Sprintf("could not fsync the restored destination: %v", err), now)
			return cause
		}
		w.finishReplacement(ctx, id, store.VaultReplacementRolledBack, "restored from the trash after the swap failed", now)
		return cause
	default:
		detail := "the destination digest does not match either recorded digest"
		if statErr != nil {
			detail = fmt.Sprintf("the destination could not be read after the failed swap: %v", statErr)
		}
		w.needsAttention(ctx, id, detail, now)
		return cause
	}
}

func (w *Writer) needsAttention(ctx context.Context, id int64, detail string, now time.Time) {
	if err := w.store.FinishVaultReplacement(ctx, id, store.VaultReplacementNeedsAttention, detail, now); err != nil {
		slog.Warn("vault: could not mark vault replacement needs_attention", "replacement", id, "error", err)
	}
}

func (w *Writer) finishReplacement(ctx context.Context, id int64, status store.VaultReplacementStatus, detail string, now time.Time) {
	if err := w.store.FinishVaultReplacement(ctx, id, status, detail, now); err != nil {
		slog.Warn("vault: could not close vault replacement", "replacement", id, "status", status, "error", err)
	}
}

func replacementIdentityMatches(req Request, old store.VaultTrackRecord, iso2 string) bool {
	return strings.EqualFold(old.LangISO2, iso2) &&
		variantOrDefault(req.Variant) == old.Variant &&
		sameOptionalInt(old.SeasonNumber, req.SeasonNumber) &&
		sameOptionalInt(old.EpisodeNumber, req.EpisodeNumber)
}

func sameOptionalInt(a, b *int) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// resolveStoredTrackPath turns a stored audio_tracks.file_path into the
// absolute destination, refusing anything that resolves outside VAULT_DIR. The
// leaf may be absent (a removed file, #512): only the ancestors that exist are
// resolved, so the path stays the same file the row names.
func resolveStoredTrackPath(vaultDir, stored string) (string, error) {
	stored = strings.TrimSpace(stored)
	if stored == "" {
		return "", fmt.Errorf("%w: the stored track path is empty", ErrIdentityMismatch)
	}
	candidate := stored
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(vaultDir, filepath.FromSlash(stored))
	}
	resolved, err := resolveExistingPath(candidate)
	if err != nil {
		return "", fmt.Errorf("%w: stored track path %q: %v", ErrIdentityMismatch, stored, err)
	}
	if !within(vaultDir, resolved) {
		return "", fmt.Errorf("%w: stored track path %q resolves to %s, outside %s",
			ErrIdentityMismatch, stored, resolved, vaultDir)
	}
	return resolved, nil
}

// fileSHA256 hashes a file without changing it.
func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// checkDestinationFree enforces write-once: it returns ErrCollision (matching
// fs.ErrExist) when finalPath already exists. Callers hold w.mu so the check
// and the rename that follows it are atomic within this process.
func checkDestinationFree(finalPath string) error {
	if _, err := os.Lstat(finalPath); err == nil {
		return fmt.Errorf("%w: %s: %w", ErrCollision, finalPath, fs.ErrExist)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("vault: check destination %s: %w", finalPath, err)
	}
	return nil
}

// copyToTemp streams src into a hidden temp file inside vaultDir, hashing the
// archived bytes, and fsyncs the file. It returns the digest, size and temp
// path; the caller owns removal of the temp file.
func (w *Writer) copyToTemp(src, vaultDir string, wantSize int64) (digest string, size int64, tempPath string, err error) {
	in, err := os.Open(src)
	if err != nil {
		return "", 0, "", fmt.Errorf("vault: open staged file %s: %w", src, err)
	}
	defer in.Close()

	tempPath, out, err := createTemp(vaultDir)
	if err != nil {
		return "", 0, "", err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = out.Close()
			_ = os.Remove(tempPath)
		}
	}()

	hasher := sha256.New()
	size, err = io.Copy(io.MultiWriter(out, hasher), in)
	if err != nil {
		return "", 0, "", fmt.Errorf("vault: write %s: %w", tempPath, err)
	}
	if size != wantSize {
		return "", 0, "", fmt.Errorf("vault: staged file %s changed while copying (size %d, want %d)", src, size, wantSize)
	}
	if err := out.Sync(); err != nil {
		return "", 0, "", fmt.Errorf("vault: fsync %s: %w", tempPath, err)
	}
	if err := out.Close(); err != nil {
		return "", 0, "", fmt.Errorf("vault: close %s: %w", tempPath, err)
	}
	cleanup = false
	return hex.EncodeToString(hasher.Sum(nil)), size, tempPath, nil
}

// createTemp opens a fresh hidden temp file in dir with 0600, retrying on the
// (astronomically unlikely) name collision.
func createTemp(dir string) (string, *os.File, error) {
	for attempt := 0; attempt < 4; attempt++ {
		var raw [8]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return "", nil, fmt.Errorf("vault: random temp name: %w", err)
		}
		path := filepath.Join(dir, ".dubarr-"+hex.EncodeToString(raw[:])+".tmp")
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", nil, fmt.Errorf("vault: create temp in %s: %w", dir, err)
		}
		return path, f, nil
	}
	return "", nil, fmt.Errorf("vault: create temp in %s: no unique name after retries", dir)
}

// syncDir flushes a directory entry so the rename survives a crash.
func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// storagePaths resolves and canonicalizes VAULT_DIR and WORK_DIR. The vault
// directory is created 0755 when missing; it is never made read-only so later
// atomic renames keep working (see package comment).
func (w *Writer) storagePaths(ctx context.Context) (vaultDir, workDir string, err error) {
	paths := settings.StoragePaths{}
	raw, ok, err := w.settings.Get(ctx, settings.KeyStoragePaths)
	if err != nil {
		return "", "", fmt.Errorf("vault: read storage.paths: %w", err)
	}
	if ok {
		if err := json.Unmarshal(raw, &paths); err != nil {
			return "", "", fmt.Errorf("vault: decode storage.paths: %w", err)
		}
	}

	vaultDir = strings.TrimSpace(paths.VaultDir)
	if vaultDir == "" {
		return "", "", ErrNotConfigured
	}
	if err := os.MkdirAll(vaultDir, 0o755); err != nil {
		return "", "", fmt.Errorf("vault: create vault dir %s: %w", vaultDir, err)
	}
	vaultDir, err = filepath.EvalSymlinks(vaultDir)
	if err != nil {
		return "", "", fmt.Errorf("vault: canonicalize vault dir: %w", err)
	}

	workDir = strings.TrimSpace(paths.WorkDir)
	if workDir == "" {
		if strings.TrimSpace(w.dataDir) == "" {
			return "", "", errors.New("vault: work directory is not configured")
		}
		workDir = filepath.Join(w.dataDir, "temp")
	}
	workDir, err = filepath.EvalSymlinks(workDir)
	if err != nil {
		return "", "", fmt.Errorf("vault: canonicalize work dir %s: %w", workDir, err)
	}
	return vaultDir, workDir, nil
}

// canonicalStaged resolves the staged file and confines it to the extraction
// root (path guard).
func canonicalStaged(path, extractRoot string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", fmt.Errorf("%w: staged path is required", ErrInvalidRequest)
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("vault: resolve staged file %s: %w", path, err)
	}
	if !within(extractRoot, canonical) {
		return "", fmt.Errorf("%w: staged file %s is outside %s", ErrInvalidRequest, canonical, extractRoot)
	}
	return canonical, nil
}

// resolveExistingPath resolves every symlink in the deepest ancestor of path
// that exists and appends the not-yet-created suffix unchanged. The archive
// folder usually does not exist yet, so EvalSymlinks on the whole path is not
// enough; a pre-existing symlinked ancestor must still be caught before any
// directory is created (ADR-0024).
func resolveExistingPath(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return resolved, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	parent := filepath.Dir(path)
	if parent == path {
		return "", err
	}
	resolvedParent, err := resolveExistingPath(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(resolvedParent, filepath.Base(path)), nil
}

// within reports whether path is root or below it.
func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func validateRequest(req Request, media store.VaultMediaRecord) error {
	if err := validateBaseName(req.BaseName); err != nil {
		return err
	}
	if err := validateFolder(req.Folder); err != nil {
		return err
	}
	if strings.TrimSpace(req.Language) == "" {
		return fmt.Errorf("%w: language is required", ErrInvalidRequest)
	}
	if media.MediaType != "movie" && media.MediaType != "series" {
		return fmt.Errorf("%w: media type %q is not movie/series", ErrInvalidRequest, media.MediaType)
	}
	if strings.TrimSpace(media.Title) == "" {
		return fmt.Errorf("%w: media title is required", ErrInvalidRequest)
	}
	if strings.TrimSpace(req.Codec) == "" {
		return fmt.Errorf("%w: codec is required", ErrInvalidRequest)
	}
	if strings.TrimSpace(req.Channels) == "" {
		return fmt.Errorf("%w: channel layout is required", ErrInvalidRequest)
	}
	if req.ChannelCount <= 0 {
		return fmt.Errorf("%w: channel count must be positive, got %d", ErrInvalidRequest, req.ChannelCount)
	}
	switch variantOrDefault(req.Variant) {
	case "dubbing", "lektor", "original", "standard", "commentary":
	default:
		return fmt.Errorf("%w: variant %q", ErrInvalidRequest, req.Variant)
	}
	return nil
}

// validateFolder accepts a vault-relative folder only. "" (and ".") mean the
// vault root; an absolute path or a ".." escape is refused before anything is
// created.
func validateFolder(folder string) error {
	folder = strings.TrimSpace(folder)
	if folder == "" || folder == "." {
		return nil
	}
	if filepath.IsAbs(folder) {
		return fmt.Errorf("%w: folder %q must be vault-relative", ErrInvalidRequest, folder)
	}
	cleaned := filepath.Clean(folder)
	if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%w: folder %q escapes the vault", ErrInvalidRequest, folder)
	}
	for _, part := range strings.Split(cleaned, string(filepath.Separator)) {
		if part == ".." {
			return fmt.Errorf("%w: folder %q escapes the vault", ErrInvalidRequest, folder)
		}
	}
	return nil
}

func validateBaseName(base string) error {
	if base == "" {
		return fmt.Errorf("%w: base name is required", ErrInvalidRequest)
	}
	if base == "." || base == ".." {
		return fmt.Errorf("%w: base name %q", ErrInvalidRequest, base)
	}
	if strings.ContainsAny(base, `/\`+"\x00") {
		return fmt.Errorf("%w: base name %q contains a path separator", ErrInvalidRequest, base)
	}
	for _, r := range base {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%w: base name contains a control character", ErrInvalidRequest)
		}
	}
	return nil
}

func variantOrDefault(v string) string {
	if strings.TrimSpace(v) == "" {
		return "standard"
	}
	return strings.ToLower(strings.TrimSpace(v))
}

func newGroupUUID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}
