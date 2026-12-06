package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// VaultSetState is the persisted lifecycle of a vault_sets row (migration
// 0017, ADR-0028). It is the one owner of the set-state vocabulary: the
// pipeline, reconciliation and this package's guards import these constants
// instead of retyping the schema strings, so the transition table below and
// every SQL guard derived from it cannot drift.
//
// Creation is not a transition: CreateVaultSet inserts a row directly as
// VaultSetActive (an ordinary archive) or VaultSetInstalling (a whole-set
// upgrade), so there is no "(create)" key in vaultSetTransitions.
type VaultSetState string

const (
	// VaultSetActive is a set eligible to supply references and be replaced.
	VaultSetActive VaultSetState = "active"
	// VaultSetInstalling is a new set a whole-set upgrade is writing into.
	// It becomes active only once every member is in place.
	VaultSetInstalling VaultSetState = "installing"
	// VaultSetRetiring is the old set while its replacement installs. A
	// compensated early failure returns it to active; a completed upgrade
	// retires it to superseded.
	VaultSetRetiring VaultSetState = "retiring"
	// VaultSetSuperseded is terminal and must be member-less: the partial
	// unique member index cannot read the set state, so a member left behind
	// would hold its media+episode+language+variant key forever.
	VaultSetSuperseded VaultSetState = "superseded"
	// VaultSetNeedsAttention is unusable until an operator supplies evidence
	// through ActivateVaultSet, or retires it to superseded.
	VaultSetNeedsAttention VaultSetState = "needs_attention"
)

// vaultSetStateOrder is the declaration order. Every derivation walks this
// slice rather than the map, so guards and their arguments are deterministic.
var vaultSetStateOrder = []VaultSetState{
	VaultSetActive,
	VaultSetInstalling,
	VaultSetRetiring,
	VaultSetSuperseded,
	VaultSetNeedsAttention,
}

// vaultSetTransitions is the single authority for persisted set moves:
// vaultSetTransitions[from] lists every state a set may move to. Terminal
// states are present with no moves. Self-moves are not transitions and are
// absent by construction. Anything not declared here is refused.
//
// needs_attention -> active is declared here because it is a real move, but
// TransitionVaultSet never admits it: ActivateVaultSet is the only writer of
// that edge, because re-admitting a set without checking its members would let
// sync stage a cross-title sibling again. Likewise installing/retiring ->
// needs_attention is declared here but only MarkVaultSetNeedsAttention may
// write it, because entering that state must carry the reason that put it there.
var vaultSetTransitions = map[VaultSetState][]VaultSetState{
	// Begin a replacement, or retire a set whose members are all gone.
	VaultSetActive: {VaultSetRetiring, VaultSetSuperseded},
	// Installation completed, was abandoned, or failed unprovably.
	VaultSetInstalling: {VaultSetActive, VaultSetSuperseded, VaultSetNeedsAttention},
	// The upgrade completed, was compensated, or failed unprovably.
	VaultSetRetiring: {VaultSetActive, VaultSetSuperseded, VaultSetNeedsAttention},
	// An operator re-admits the set (ActivateVaultSet only), or retires it.
	VaultSetNeedsAttention: {VaultSetActive, VaultSetSuperseded},
	// Terminal.
	VaultSetSuperseded: nil,
}

// CanTransitionVaultSet reports whether a set may move from -> to. A self-move,
// an unknown state and any undeclared pair are false.
func CanTransitionVaultSet(from, to VaultSetState) bool {
	if from == to {
		return false
	}
	for _, move := range vaultSetTransitions[from] {
		if move == to {
			return true
		}
	}
	return false
}

// vaultSetSources returns the states from which to is a legal target, in
// declaration order. It is derived from vaultSetTransitions so a guarded UPDATE
// admits exactly the rows the transition table allows; a target with no source
// returns nil.
func vaultSetSources(to VaultSetState) []VaultSetState {
	var sources []VaultSetState
	for _, from := range vaultSetStateOrder {
		for _, move := range vaultSetTransitions[from] {
			if move == to {
				sources = append(sources, from)
				break
			}
		}
	}
	return sources
}

// vaultSetOwnedEdges names the moves a dedicated event owns instead of the
// exported TransitionVaultSet: needs_attention -> active belongs to
// ActivateVaultSet, and installing/retiring -> needs_attention belongs to
// MarkVaultSetNeedsAttention. The table still declares them; the exported guard
// subtracts them, and each named event's guard is the table's sources for its
// target minus the exported guard, so an operator-only edge cannot drift.
var vaultSetOwnedEdges = map[VaultSetState][]VaultSetState{
	VaultSetActive:         {VaultSetNeedsAttention},
	VaultSetNeedsAttention: {VaultSetInstalling, VaultSetRetiring},
}

// vaultSetSourcesMinus returns sources without the excluded states, preserving
// declaration order. A nil excluded list returns sources unchanged.
func vaultSetSourcesMinus(sources, excluded []VaultSetState) []VaultSetState {
	if len(excluded) == 0 {
		return sources
	}
	drop := make(map[VaultSetState]bool, len(excluded))
	for _, state := range excluded {
		drop[state] = true
	}
	out := make([]VaultSetState, 0, len(sources))
	for _, source := range sources {
		if !drop[source] {
			out = append(out, source)
		}
	}
	return out
}

// vaultSetTransitionSources narrows the table's sources to the exported
// TransitionVaultSet event by dropping every edge a named event owns.
func vaultSetTransitionSources(to VaultSetState) []VaultSetState {
	return vaultSetSourcesMinus(vaultSetSources(to), vaultSetOwnedEdges[to])
}

// vaultSetActivationSources returns the states ActivateVaultSet alone may move
// from: the table's sources for active minus the sources the exported
// TransitionVaultSet already admits. It is a set difference over
// vaultSetTransitions, not a second exception list, so the operator-only edge
// (needs_attention) cannot drift from the table that declares it.
func vaultSetActivationSources() []VaultSetState {
	return vaultSetSourcesMinus(vaultSetSources(VaultSetActive),
		vaultSetTransitionSources(VaultSetActive))
}

// vaultSetMarkAttentionSources returns the states MarkVaultSetNeedsAttention
// alone may move from: the table's sources for needs_attention minus the sources
// the exported TransitionVaultSet already admits. Marking a set is the same kind
// of set difference as activation, so the reason-carrying edge cannot drift from
// the table that declares it.
func vaultSetMarkAttentionSources() []VaultSetState {
	return vaultSetSourcesMinus(vaultSetSources(VaultSetNeedsAttention),
		vaultSetTransitionSources(VaultSetNeedsAttention))
}

// vaultSetMoveClause builds the SQL predicate guarding the move into to through
// TransitionVaultSet: "state IN (?, …)" plus one arg per declared source. A
// target with no admitted source cannot be moved into, and an empty IN list is
// invalid SQL, so the predicate is "1 = 0" with no args and admits nothing.
func vaultSetMoveClause(to VaultSetState) (string, []any) {
	return vaultSetStateClause(vaultSetTransitionSources(to))
}

// vaultSetStateClause renders the predicate for an exact source list, in the
// order given. Named events (ActivateVaultSet) pass a narrowed list here so two
// events that share a target state keep separate guards.
func vaultSetStateClause(sources []VaultSetState) (string, []any) {
	if len(sources) == 0 {
		return "1 = 0", nil
	}
	placeholders := make([]string, len(sources))
	args := make([]any, len(sources))
	for i, source := range sources {
		placeholders[i] = "?"
		args[i] = string(source)
	}
	return "state IN (" + strings.Join(placeholders, ", ") + ")", args
}

// vaultSetWritableStates lists the states a set accepts members in. It is the
// single owner of that vocabulary: the replacement UPDATE renders its guard from
// this list and the refusal classification asks the same function.
func vaultSetWritableStates() []VaultSetState {
	return []VaultSetState{VaultSetActive, VaultSetInstalling}
}

// VaultSetAcceptsMembers reports whether state may gain a member. A terminal or
// in-flight set must not: the unique member index cannot read set state, so a
// member stranded under such a set would lock its key forever (ADR-0028).
func VaultSetAcceptsMembers(state VaultSetState) bool {
	for _, writable := range vaultSetWritableStates() {
		if state == writable {
			return true
		}
	}
	return false
}

// Errors reported by set lifecycle writes.
var (
	// ErrVaultSetNotEmpty reports a superseded move refused because the set
	// still holds at least one member. The wrapped error names the count.
	ErrVaultSetNotEmpty = errors.New("store: vault set still holds members")
	// ErrVaultSetMemberExists reports that a member key is already owned by a
	// set in some state. Use VaultSetMemberExistsError so the language and
	// variant are always named.
	ErrVaultSetMemberExists = errors.New("store: a vault set already owns this member key")
	// ErrVaultSetCrossesScope reports ActivateVaultSet evidence that does not
	// hold: at least one member still sits on another title or episode.
	ErrVaultSetCrossesScope = errors.New("store: vault set members still cross a title or episode")
	// ErrVaultSetEmpty reports ActivateVaultSet evidence that cannot prove
	// anything because the set has no members. It is distinct from a crossing
	// member, so P2 can map it to a 4xx without matching the message.
	ErrVaultSetEmpty = errors.New("store: vault set has no members")
	// ErrVaultSetState reports an undeclared target state for a set move.
	ErrVaultSetState = errors.New("store: vault set cannot make this move")
	// ErrVaultSetReasonRequired reports a move into needs_attention without the
	// evidence that put the set there. It is distinct from a blank detail so a
	// caller can map it without matching the message.
	ErrVaultSetReasonRequired = errors.New("store: marking a vault set needs_attention requires a reason")
	// ErrVaultSetNotFound reports a set lifecycle write naming an unknown row.
	// It is distinct from a known row whose state refuses the move, so P2 can
	// map 404 and 409 separately.
	ErrVaultSetNotFound = errors.New("store: vault set not found")
)

// VaultSetMemberExistsError wraps ErrVaultSetMemberExists with the member key
// and the owning set, so P2's RecordVaultTrack names the collision the same way
// everywhere: language, variant and the set that owns them.
func VaultSetMemberExistsError(key VaultSetMemberKey, setID int64) error {
	return fmt.Errorf("%w (%s/%s, set %d)", ErrVaultSetMemberExists,
		key.LangISO2, key.Variant, setID)
}

// VaultSetRecord is one row of vault_sets (migration 0017) as the set domain
// needs it. SeasonNumber/EpisodeNumber are nil for movies. RetiredAt is empty
// until the set is superseded.
type VaultSetRecord struct {
	ID            int64
	GroupUUID     string
	VaultMediaID  int64
	SeasonNumber  *int
	EpisodeNumber *int
	State         VaultSetState
	// ImportQueueID is the donor job the set came from (0 when absent).
	ImportQueueID int64
	// DonorLabel is the donor's source_release_name snapshot.
	DonorLabel string
	CreatedAt  string
	RetiredAt  string
	Detail     string
}

// VaultSetCreate is the insert shape for CreateVaultSet. State may be empty
// (active), VaultSetActive or VaultSetInstalling; every other state is a
// transition and is refused here.
type VaultSetCreate struct {
	GroupUUID     string
	VaultMediaID  int64
	SeasonNumber  *int
	EpisodeNumber *int
	State         VaultSetState
	ImportQueueID int64
	DonorLabel    string
}

const vaultSetColumns = `
	s.id, s.group_uuid, s.vault_media_id, s.season_number, s.episode_number,
	s.state, COALESCE(s.import_queue_id, 0), COALESCE(s.donor_label, ''),
	COALESCE(CAST(s.created_at AS TEXT), ''), COALESCE(CAST(s.retired_at AS TEXT), ''),
	COALESCE(s.detail, '')`

// vaultSetScanDest is the one scan destination list for vaultSetColumns, in the
// same order. It is shared by the single-set reads and the joined set listing,
// so a column cannot be selected in one place and scanned only in the other.
func vaultSetScanDest(rec *VaultSetRecord, season, episode *sql.NullInt64) []any {
	return []any{&rec.ID, &rec.GroupUUID, &rec.VaultMediaID, season, episode,
		&rec.State, &rec.ImportQueueID, &rec.DonorLabel, &rec.CreatedAt,
		&rec.RetiredAt, &rec.Detail}
}

// finishVaultSet converts the nullable season/episode vaultSetScanDest read
// into the record's optional pointers.
func finishVaultSet(rec VaultSetRecord, season, episode sql.NullInt64) VaultSetRecord {
	if season.Valid {
		v := int(season.Int64)
		rec.SeasonNumber = &v
	}
	if episode.Valid {
		v := int(episode.Int64)
		rec.EpisodeNumber = &v
	}
	return rec
}

func scanVaultSet(scanner rowScanner) (VaultSetRecord, error) {
	var (
		rec             VaultSetRecord
		season, episode sql.NullInt64
	)
	if err := scanner.Scan(vaultSetScanDest(&rec, &season, &episode)...); err != nil {
		return VaultSetRecord{}, err
	}
	return finishVaultSet(rec, season, episode), nil
}

// CreateVaultSet inserts a set and returns the persisted row. Only an ordinary
// archive (active) and a whole-set upgrade (installing) may be created; every
// later move goes through TransitionVaultSet.
func (s *Store) CreateVaultSet(ctx context.Context, c VaultSetCreate) (VaultSetRecord, error) {
	if strings.TrimSpace(c.GroupUUID) == "" {
		return VaultSetRecord{}, errors.New("store: a vault set needs a group uuid")
	}
	if c.VaultMediaID <= 0 {
		return VaultSetRecord{}, errors.New("store: a vault set needs a vault media id")
	}
	state := c.State
	if state == "" {
		state = VaultSetActive
	}
	if state != VaultSetActive && state != VaultSetInstalling {
		return VaultSetRecord{}, fmt.Errorf("store: a new vault set must be active or installing, not %q", state)
	}

	res, err := s.DB.ExecContext(ctx, `
		INSERT INTO vault_sets
		    (group_uuid, vault_media_id, season_number, episode_number, state,
		     import_queue_id, donor_label)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		c.GroupUUID, c.VaultMediaID, nullableOptionalInt(c.SeasonNumber),
		nullableOptionalInt(c.EpisodeNumber), string(state),
		nullableID(c.ImportQueueID), nullableText(c.DonorLabel))
	if err != nil {
		return VaultSetRecord{}, fmt.Errorf("store: insert vault set: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return VaultSetRecord{}, fmt.Errorf("store: vault set id: %w", err)
	}
	rec, ok, err := s.VaultSetByID(ctx, id)
	if err != nil {
		return VaultSetRecord{}, err
	}
	if !ok {
		return VaultSetRecord{}, errors.New("store: inserted vault set not found")
	}
	return rec, nil
}

// VaultSetByID reads one set, reporting found=false when it does not exist.
func (s *Store) VaultSetByID(ctx context.Context, id int64) (VaultSetRecord, bool, error) {
	rec, err := scanVaultSet(s.DB.QueryRowContext(ctx,
		`SELECT `+vaultSetColumns+` FROM vault_sets s WHERE s.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return VaultSetRecord{}, false, nil
	}
	if err != nil {
		return VaultSetRecord{}, false, fmt.Errorf("store: read vault set %d: %w", id, err)
	}
	return rec, true, nil
}

// VaultSetByGroupUUID reads the set whose immutable ingest provenance is
// groupUUID, reporting found=false when it does not exist.
func (s *Store) VaultSetByGroupUUID(ctx context.Context, groupUUID string) (VaultSetRecord, bool, error) {
	rec, err := scanVaultSet(s.DB.QueryRowContext(ctx,
		`SELECT `+vaultSetColumns+` FROM vault_sets s WHERE s.group_uuid = ?`, groupUUID))
	if errors.Is(err, sql.ErrNoRows) {
		return VaultSetRecord{}, false, nil
	}
	if err != nil {
		return VaultSetRecord{}, false, fmt.Errorf("store: read vault set for group %q: %w", groupUUID, err)
	}
	return rec, true, nil
}

// ListVaultSets returns every set, grouped by media and episode for the
// read-only vault listing. It performs no writes.
func (s *Store) ListVaultSets(ctx context.Context) ([]VaultSetRecord, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT `+vaultSetColumns+` FROM vault_sets s
		 ORDER BY s.vault_media_id, COALESCE(s.season_number, -1),
		          COALESCE(s.episode_number, -1), s.id`)
	if err != nil {
		return nil, fmt.Errorf("store: list vault sets: %w", err)
	}
	defer rows.Close()

	out := []VaultSetRecord{}
	for rows.Next() {
		rec, err := scanVaultSet(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan vault set: %w", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate vault sets: %w", err)
	}
	return out, nil
}

// VaultSetMembers lists the audio_tracks rows attached to a set, oldest first.
// It is the member view an upgrade preview and the vault listing group by; a
// legacy row (set_id NULL) is never returned.
func (s *Store) VaultSetMembers(ctx context.Context, setID int64) ([]VaultTrackRecord, error) {
	return s.vaultMemberRows(ctx, "set_id = ?", setID)
}

// ListLegacyVaultTracks returns the pre-0017 rows with no set, oldest first.
// The report shows them as a distinct legacy group: they are never an invented
// set, a reference, a reuse target or an upgrade target. Read-only.
func (s *Store) ListLegacyVaultTracks(ctx context.Context) ([]VaultTrackRecord, error) {
	return s.vaultMemberRows(ctx, "set_id IS NULL")
}

// vaultMemberColumns selects the audio_tracks fields every member read shares.
// It is qualified with the t alias and every column is COALESCEd, so the one
// list serves both the plain member reads and the set listing's LEFT JOIN: a
// set with no members still yields one row whose member id is 0. Sharing the
// list is what keeps ListVaultSetListings a fixed number of queries without a
// second column definition to drift.
const vaultMemberColumns = `
	COALESCE(t.id, 0), COALESCE(t.vault_media_id, 0), t.season_number,
	t.episode_number, COALESCE(t.group_uuid, ''), COALESCE(t.lang_iso2, ''),
	COALESCE(t.lang_iso3, ''), COALESCE(t.variant, ''),
	COALESCE(t.is_original_lang, 0), COALESCE(t.file_path, ''),
	COALESCE(t.sha256, ''), COALESCE(t.codec, ''), COALESCE(t.channels, ''),
	COALESCE(t.channel_count, 0), COALESCE(t.bitrate_bps, 0),
	COALESCE(t.sample_rate, 0), COALESCE(t.source_fps, 0),
	COALESCE(t.duration_ms, 0), COALESCE(t.source_release_name, ''),
	COALESCE(t.notes, ''), COALESCE(t.import_queue_id, 0), COALESCE(t.set_id, 0),
	COALESCE(t.track_role, 'archival'), COALESCE(t.source_codec, ''),
	COALESCE(t.source_channel_count, 0)`

// vaultMemberScanDest is the one scan destination list for vaultMemberColumns,
// in the same order.
func vaultMemberScanDest(rec *VaultTrackRecord, season, episode *sql.NullInt64) []any {
	return []any{&rec.ID, &rec.VaultMediaID, season, episode, &rec.GroupUUID,
		&rec.LangISO2, &rec.LangISO3, &rec.Variant, &rec.IsOriginalLang,
		&rec.FilePath, &rec.SHA256, &rec.Codec, &rec.Channels, &rec.ChannelCount,
		&rec.BitrateBPS, &rec.SampleRate, &rec.SourceFPS, &rec.DurationMS,
		&rec.SourceReleaseName, &rec.Notes, &rec.ImportQueueID, &rec.SetID,
		&rec.TrackRole, &rec.SourceCodec, &rec.SourceChannelCount}
}

// finishVaultMember converts the nullable season/episode vaultMemberScanDest
// read into the record's optional pointers.
func finishVaultMember(rec VaultTrackRecord, season, episode sql.NullInt64) VaultTrackRecord {
	if season.Valid {
		v := int(season.Int64)
		rec.SeasonNumber = &v
	}
	if episode.Valid {
		v := int(episode.Int64)
		rec.EpisodeNumber = &v
	}
	return rec
}

func scanVaultMemberRow(scanner rowScanner) (VaultTrackRecord, error) {
	var (
		rec             VaultTrackRecord
		season, episode sql.NullInt64
	)
	if err := scanner.Scan(vaultMemberScanDest(&rec, &season, &episode)...); err != nil {
		return VaultTrackRecord{}, err
	}
	return finishVaultMember(rec, season, episode), nil
}

// vaultMemberRows is the one read behind VaultSetMembers and the legacy group
// listing. where is a fixed predicate (never caller text) and args bind it.
func (s *Store) vaultMemberRows(ctx context.Context, where string, args ...any) ([]VaultTrackRecord, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+vaultMemberColumns+
		` FROM audio_tracks t WHERE `+where+` ORDER BY t.id`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list vault member rows (%s): %w", where, err)
	}
	defer rows.Close()

	out := []VaultTrackRecord{}
	for rows.Next() {
		rec, err := scanVaultMemberRow(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan vault member row (%s): %w", where, err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate vault member rows (%s): %w", where, err)
	}
	return out, nil
}

// vaultSetMixDimensions names the five donor dimensions the report compares, in
// declaration order. It is the report's vocabulary, not a lifecycle constant.
var vaultSetMixDimensions = []string{
	"import_queue_id",
	"source_release_name",
	"vault_media_id",
	"season_number",
	"episode_number",
}

// VaultSetMixedDimensions returns, in declaration order, the dimensions on
// which a set's attached members disagree: the donor job, the donor release,
// the title, the season and the episode. An empty result is the quiet case —
// every member is the same donor's track. Season and episode compare like the
// migration's COALESCE(..., -1) predicate, so a nil season differs from season
// zero while nil matches nil. It is a pure read: nothing is rewritten.
func VaultSetMixedDimensions(members []VaultTrackRecord) []string {
	if len(members) < 2 {
		return nil
	}
	first := members[0]
	var mixed []string
	for _, dimension := range vaultSetMixDimensions {
		for _, member := range members[1:] {
			if vaultMemberDimensionDiffers(dimension, first, member) {
				mixed = append(mixed, dimension)
				break
			}
		}
	}
	return mixed
}

// vaultMemberDimensionDiffers compares one named donor dimension.
func vaultMemberDimensionDiffers(dimension string, a, b VaultTrackRecord) bool {
	switch dimension {
	case "import_queue_id":
		return a.ImportQueueID != b.ImportQueueID
	case "source_release_name":
		return a.SourceReleaseName != b.SourceReleaseName
	case "vault_media_id":
		return a.VaultMediaID != b.VaultMediaID
	case "season_number":
		return !sameOptionalInt(a.SeasonNumber, b.SeasonNumber)
	case "episode_number":
		return !sameOptionalInt(a.EpisodeNumber, b.EpisodeNumber)
	default:
		return false
	}
}

// sameOptionalInt compares nullable season/episode values, keeping nil distinct
// from 0 (the database's COALESCE(x, -1) semantics).
func sameOptionalInt(a, b *int) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// VaultSetListing is one set with its attached members and the dimensions on
// which those members disagree. It is the read-only shape the set and anomaly
// reports render; an empty MixedDimensions is a clean set. MixedGroupConflict
// is true when an unresolved mixed_group conflict names the set, which the
// attached members cannot show: the backfill recorded the conflict because a
// detached duplicate made the group cross a donor, title or episode.
type VaultSetListing struct {
	Set                VaultSetRecord
	Members            []VaultTrackRecord
	MixedDimensions    []string
	MixedGroupConflict bool
}

// ListVaultSetListings returns every set with its members and mixed
// computation, ordered by media and episode like ListVaultSets. It reads in a
// fixed number of queries: one LEFT JOIN over sets and members, grouped in Go,
// plus one read of the unresolved mixed_group conflict groups. A set with no
// members still appears, with an empty member list. It performs no writes.
func (s *Store) ListVaultSetListings(ctx context.Context) ([]VaultSetListing, error) {
	conflicted, err := s.mixedGroupConflictGroups(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT `+vaultSetColumns+`, `+vaultMemberColumns+`
		  FROM vault_sets s
		  LEFT JOIN audio_tracks t ON t.set_id = s.id
		 ORDER BY s.vault_media_id, COALESCE(s.season_number, -1),
		          COALESCE(s.episode_number, -1), s.id, t.id`)
	if err != nil {
		return nil, fmt.Errorf("store: list vault set listings: %w", err)
	}
	defer rows.Close()

	out := []VaultSetListing{}
	for rows.Next() {
		var (
			set                  VaultSetRecord
			member               VaultTrackRecord
			setSeason, setEps    sql.NullInt64
			memberSeason, memEps sql.NullInt64
		)
		dest := vaultSetScanDest(&set, &setSeason, &setEps)
		dest = append(dest, vaultMemberScanDest(&member, &memberSeason, &memEps)...)
		if err := rows.Scan(dest...); err != nil {
			return nil, fmt.Errorf("store: scan vault set listing: %w", err)
		}
		set = finishVaultSet(set, setSeason, setEps)
		if n := len(out); n > 0 && out[n-1].Set.ID == set.ID {
			out[n-1].Members = append(out[n-1].Members, finishVaultMember(member, memberSeason, memEps))
			continue
		}
		listing := VaultSetListing{
			Set:                set,
			Members:            []VaultTrackRecord{},
			MixedGroupConflict: conflicted[set.GroupUUID],
		}
		// A LEFT JOIN yields one row with member id 0 for a member-less set.
		if member.ID > 0 {
			listing.Members = append(listing.Members, finishVaultMember(member, memberSeason, memEps))
		}
		out = append(out, listing)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate vault set listings: %w", err)
	}
	for i := range out {
		out[i].MixedDimensions = VaultSetMixedDimensions(out[i].Members)
	}
	return out, nil
}

// mixedGroupConflictGroups returns the group uuids named by unresolved
// mixed_group conflicts. The listing uses it so a set whose attached members
// agree still reports mixed when the backfill recorded a group crossing it. It
// is a read: resolving a conflict is an operator action, never a side effect.
func (s *Store) mixedGroupConflictGroups(ctx context.Context) (map[string]bool, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT DISTINCT group_uuid
		  FROM vault_set_conflicts
		 WHERE kind = 'mixed_group' AND resolved_at IS NULL
		   AND group_uuid IS NOT NULL AND group_uuid <> ''`)
	if err != nil {
		return nil, fmt.Errorf("store: list mixed group conflicts: %w", err)
	}
	defer rows.Close()

	groups := map[string]bool{}
	for rows.Next() {
		var group string
		if err := rows.Scan(&group); err != nil {
			return nil, fmt.Errorf("store: scan mixed group conflict: %w", err)
		}
		groups[group] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate mixed group conflicts: %w", err)
	}
	return groups, nil
}

// VaultSetConflictRecord is one row of vault_set_conflicts with the file path
// its track still holds. FilePath is empty when the conflict names no track
// (mixed_group, legacy_set) or the track has been deleted; TrackID 0 means the
// same. Nothing here is resolved or rewritten by a read.
type VaultSetConflictRecord struct {
	ID            int64
	Kind          string
	VaultMediaID  int64
	SeasonNumber  *int
	EpisodeNumber *int
	LangISO2      string
	Variant       string
	GroupUUID     string
	TrackID       int64
	Detail        string
	DetectedAt    string
	ResolvedAt    string
	FilePath      string
}

// ListVaultSetConflicts returns the recorded set anomalies, ordered by kind and
// id, each joined to the path its track still holds. ResolvedAt is exposed so a
// report can distinguish history from a live anomaly; the read writes nothing.
func (s *Store) ListVaultSetConflicts(ctx context.Context) ([]VaultSetConflictRecord, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT c.id, c.kind, c.vault_media_id, c.season_number, c.episode_number,
		       COALESCE(c.lang_iso2, ''), COALESCE(c.variant, ''),
		       COALESCE(c.group_uuid, ''), COALESCE(c.track_id, 0),
		       COALESCE(c.detail, ''), COALESCE(CAST(c.detected_at AS TEXT), ''),
		       COALESCE(CAST(c.resolved_at AS TEXT), ''), COALESCE(t.file_path, '')
		  FROM vault_set_conflicts c
		  LEFT JOIN audio_tracks t ON t.id = c.track_id
		 ORDER BY c.kind, c.id`)
	if err != nil {
		return nil, fmt.Errorf("store: list vault set conflicts: %w", err)
	}
	defer rows.Close()

	out := []VaultSetConflictRecord{}
	for rows.Next() {
		var (
			rec             VaultSetConflictRecord
			season, episode sql.NullInt64
		)
		if err := rows.Scan(&rec.ID, &rec.Kind, &rec.VaultMediaID, &season, &episode,
			&rec.LangISO2, &rec.Variant, &rec.GroupUUID, &rec.TrackID, &rec.Detail,
			&rec.DetectedAt, &rec.ResolvedAt, &rec.FilePath); err != nil {
			return nil, fmt.Errorf("store: scan vault set conflict: %w", err)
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
		return nil, fmt.Errorf("store: iterate vault set conflicts: %w", err)
	}
	return out, nil
}

// VaultSetMemberKey is the database member key: one row per media, season,
// episode, language and variant across every set state (ADR-0028). A nil
// season/episode is a movie and compares equal to another NULL.
type VaultSetMemberKey struct {
	VaultMediaID  int64
	SeasonNumber  *int
	EpisodeNumber *int
	LangISO2      string
	Variant       string
}

// VaultSetMemberOwner returns the set that already owns key, in any state
// (including superseded), so a caller can refuse a duplicate before copying a
// file. found=false means the key is free; a legacy row with set_id NULL is
// outside the index and is never an owner.
func (s *Store) VaultSetMemberOwner(ctx context.Context, key VaultSetMemberKey) (VaultSetRecord, bool, error) {
	if key.VaultMediaID <= 0 {
		return VaultSetRecord{}, false, errors.New("store: a member key needs a vault media id")
	}
	if key.LangISO2 == "" {
		return VaultSetRecord{}, false, errors.New("store: a member key needs a language")
	}
	rec, err := scanVaultSet(s.DB.QueryRowContext(ctx, `
		SELECT `+vaultSetColumns+`
		  FROM audio_tracks t
		  JOIN vault_sets s ON s.id = t.set_id
		 WHERE t.vault_media_id = ?
		   AND COALESCE(t.season_number, -1) = COALESCE(?, -1)
		   AND COALESCE(t.episode_number, -1) = COALESCE(?, -1)
		   AND t.lang_iso2 = ? AND t.variant = ?
		 ORDER BY s.id LIMIT 1`,
		key.VaultMediaID, nullableOptionalInt(key.SeasonNumber),
		nullableOptionalInt(key.EpisodeNumber), key.LangISO2, key.Variant))
	if errors.Is(err, sql.ErrNoRows) {
		return VaultSetRecord{}, false, nil
	}
	if err != nil {
		return VaultSetRecord{}, false, fmt.Errorf("store: read owner of vault set member %s/%s: %w",
			key.LangISO2, key.Variant, err)
	}
	return rec, true, nil
}

// TransitionVaultSet performs one table-guarded move into to. It is the only
// writer of vault_sets.state apart from CreateVaultSet, ActivateVaultSet and
// MarkVaultSetNeedsAttention. ErrVaultSetNotFound means the row is unknown;
// found=false means the row exists but is not in a source the table declares
// for this event, and it is left untouched.
//
// A move to superseded is refused while the set still holds a member
// (ErrVaultSetNotEmpty, naming the count): the partial unique member index
// cannot read the set state, so a member left under a terminal set would lock
// its media+episode+language+variant key forever.
func (s *Store) TransitionVaultSet(ctx context.Context, id int64, to VaultSetState) (bool, error) {
	if len(vaultSetTransitionSources(to)) == 0 {
		return false, fmt.Errorf("%w: %q has no incoming move", ErrVaultSetState, to)
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("store: begin vault set %d transition: %w", id, err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed

	if err := vaultSetMustExist(ctx, tx, id); err != nil {
		return false, err
	}

	if to == VaultSetSuperseded {
		var members int
		if err := tx.QueryRowContext(ctx,
			`SELECT count(*) FROM audio_tracks WHERE set_id = ?`, id).Scan(&members); err != nil {
			return false, fmt.Errorf("store: count members of vault set %d: %w", id, err)
		}
		if members > 0 {
			return false, fmt.Errorf("%w: %d member(s) would keep their key under a terminal set",
				ErrVaultSetNotEmpty, members)
		}
	}

	clause, guardArgs := vaultSetMoveClause(to)
	moved, err := s.transitionVaultSet(ctx, tx, id, to, "", clause, guardArgs)
	if err != nil {
		return false, err
	}
	if !moved {
		return false, nil
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("store: commit vault set %d transition to %s: %w", id, to, err)
	}
	return true, nil
}

// VaultSetActivationKind names the evidence an operator supplies to re-admit a
// needs_attention set. A bare state write is never enough.
type VaultSetActivationKind string

const (
	// VaultSetActivationMembersReconciled means the crossing was resolved: every
	// member now shares the set's vault_media_id, season and episode.
	VaultSetActivationMembersReconciled VaultSetActivationKind = "members_reconciled"
	// VaultSetActivationUpgradeProven is reserved for the reconciliation-proved
	// upgrade (P4a). Until that machinery exists ActivateVaultSet refuses it
	// rather than trusting a caller's claim.
	//
	// TODO(P4a): verify the interrupted upgrade's forward moves through
	// vault_replacements and admit this kind once each member is proven moved.
	VaultSetActivationUpgradeProven VaultSetActivationKind = "upgrade_proven"
)

// VaultSetActivationEvidence is the proof ActivateVaultSet checks before it
// moves needs_attention -> active. The zero value is refused.
type VaultSetActivationEvidence struct {
	Kind VaultSetActivationKind
}

// vaultSetActivationBeforeWrite, when non-nil, runs between the evidence check
// and the guarded state write in ActivateVaultSet. It exists so the concurrency
// test can commit a crossing member at exactly that point instead of sleeping;
// production leaves it nil.
var vaultSetActivationBeforeWrite func()

// ActivateVaultSet is the only path from needs_attention to active. It reads
// the set, checks the supplied evidence and writes the guarded move in one
// transaction, so a member attached concurrently cannot appear between the
// evidence count and the state write. With VaultSetActivationMembersReconciled
// the set must hold at least one member and every member must now share the
// set's title, season and episode, so re-admitting the set cannot let sync
// stage a cross-title sibling again.
//
// found=false means the set is unknown or was not needs_attention.
func (s *Store) ActivateVaultSet(ctx context.Context, id int64, evidence VaultSetActivationEvidence) (bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("store: begin vault set %d activation: %w", id, err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed

	set, err := scanVaultSet(tx.QueryRowContext(ctx,
		`SELECT `+vaultSetColumns+` FROM vault_sets s WHERE s.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: read vault set %d for activation: %w", id, err)
	}
	if set.State != VaultSetNeedsAttention {
		return false, nil
	}

	switch evidence.Kind {
	case VaultSetActivationMembersReconciled:
		total, crossing, err := vaultSetMemberCounts(ctx, tx, set)
		if err != nil {
			return false, err
		}
		if total == 0 {
			return false, fmt.Errorf(
				"%w: vault set %d; reconciliation evidence proves nothing", ErrVaultSetEmpty, id)
		}
		if crossing > 0 {
			return false, fmt.Errorf("%w: %d member(s) still sit on another title or episode",
				ErrVaultSetCrossesScope, crossing)
		}
	case VaultSetActivationUpgradeProven:
		return false, fmt.Errorf(
			"store: vault set %d upgrade-proven activation needs reconciliation support (P4a)", id)
	default:
		return false, fmt.Errorf("store: vault set %d activation evidence %q is not recognised",
			id, evidence.Kind)
	}

	if hook := vaultSetActivationBeforeWrite; hook != nil {
		hook()
	}

	// The guard is the table's sources for active minus the exported
	// transition's sources, i.e. exactly the operator-only edge.
	clause, guardArgs := vaultSetStateClause(vaultSetActivationSources())
	moved, err := s.transitionVaultSet(ctx, tx, id, VaultSetActive, "", clause, guardArgs)
	if err != nil {
		return false, err
	}
	if !moved {
		return false, nil
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("store: commit vault set %d activation: %w", id, err)
	}
	return true, nil
}

// MarkVaultSetNeedsAttention is the only writer of the needs_attention state:
// it moves a set and records why in the same guarded UPDATE. The move is guarded
// by the states MarkVaultSetNeedsAttention alone owns (installing, retiring), so
// a state with no such edge (active, superseded) is refused with
// ErrVaultSetState and left untouched. ErrVaultSetNotFound means the row is
// unknown. A blank reason is refused with ErrVaultSetReasonRequired: a
// needs_attention set must always carry the evidence that put it there. The
// existence check and the guarded UPDATE run in one transaction, so a set
// deleted between them is reported as not found rather than a state refusal.
func (s *Store) MarkVaultSetNeedsAttention(ctx context.Context, id int64, reason string) error {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return fmt.Errorf("%w: vault set %d", ErrVaultSetReasonRequired, id)
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin vault set %d mark needs_attention: %w", id, err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed

	if err := vaultSetMustExist(ctx, tx, id); err != nil {
		return err
	}
	clause, guardArgs := vaultSetStateClause(vaultSetMarkAttentionSources())
	moved, err := s.transitionVaultSet(ctx, tx, id, VaultSetNeedsAttention, reason, clause, guardArgs)
	if err != nil {
		return err
	}
	if !moved {
		return fmt.Errorf("%w: vault set %d has no declared move to needs_attention",
			ErrVaultSetState, id)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit vault set %d mark needs_attention: %w", id, err)
	}
	return nil
}

// vaultSetMemberCounts counts the set's attached members and how many do not
// share its title, season and episode. Detached legacy rows have no set_id and
// cannot be staged as a member, so they are outside both counts.
func vaultSetMemberCounts(ctx context.Context, tx *sql.Tx, set VaultSetRecord) (total, crossing int, err error) {
	err = tx.QueryRowContext(ctx, `
		SELECT count(*),
		       COALESCE(SUM(CASE
		           WHEN vault_media_id <> ?
		                OR COALESCE(season_number, -1) <> COALESCE(?, -1)
		                OR COALESCE(episode_number, -1) <> COALESCE(?, -1)
		           THEN 1 ELSE 0 END), 0)
		  FROM audio_tracks
		 WHERE set_id = ?`,
		set.VaultMediaID, nullableOptionalInt(set.SeasonNumber),
		nullableOptionalInt(set.EpisodeNumber), set.ID).Scan(&total, &crossing)
	if err != nil {
		return 0, 0, fmt.Errorf("store: count members of vault set %d: %w", set.ID, err)
	}
	return total, crossing, nil
}

// vaultSetQuerier is the subset of *sql.DB and *sql.Tx the not-found check
// needs, so it can read inside the transaction that also writes the move.
type vaultSetQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// vaultSetMustExist reports ErrVaultSetNotFound, naming the id, when the row is
// absent. It runs before the guarded UPDATE so an unknown id is a 404 for P2,
// distinct from a known row whose state refuses the move (409).
func vaultSetMustExist(ctx context.Context, q vaultSetQuerier, id int64) error {
	var one int
	err := q.QueryRowContext(ctx, `SELECT 1 FROM vault_sets WHERE id = ?`, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: vault set %d", ErrVaultSetNotFound, id)
	}
	if err != nil {
		return fmt.Errorf("store: check vault set %d exists: %w", id, err)
	}
	return nil
}

// transitionVaultSet is the one guarded write behind TransitionVaultSet,
// ActivateVaultSet and MarkVaultSetNeedsAttention. The caller supplies the exact
// predicate (from vaultSetMoveClause or a narrowed source list), so each event
// admits only its own source states. Entering active clears detail: it
// describes why the set left active and is stale once the set is re-admitted.
// Entering needs_attention requires a non-blank reason and always records it in
// the same UPDATE, so the state and its explanation can never disagree; a blank
// reason returns ErrVaultSetReasonRequired and writes nothing. It reports
// moved=false for a zero-row write.
func (s *Store) transitionVaultSet(ctx context.Context, ex sqlExecer, id int64, to VaultSetState, reason string, clause string, guardArgs []any) (bool, error) {
	if to == VaultSetNeedsAttention && strings.TrimSpace(reason) == "" {
		return false, fmt.Errorf("%w: vault set %d", ErrVaultSetReasonRequired, id)
	}
	assignments := "state = ?"
	args := []any{string(to)}
	if to == VaultSetSuperseded {
		assignments += ", retired_at = CURRENT_TIMESTAMP"
	}
	if to == VaultSetActive {
		assignments += ", detail = NULL"
	}
	if to == VaultSetNeedsAttention {
		assignments += ", detail = ?"
		args = append(args, reason)
	}
	args = append(args, id)
	args = append(args, guardArgs...)

	res, err := ex.ExecContext(ctx,
		`UPDATE vault_sets SET `+assignments+` WHERE id = ? AND `+clause, args...)
	if err != nil {
		return false, fmt.Errorf("store: transition vault set %d to %s: %w", id, to, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: transition vault set %d to %s rows: %w", id, to, err)
	}
	return n == 1, nil
}

// nullableOptionalInt renders a nullable season/episode: nil stays SQL NULL and
// 0 stays 0 (season zero is not the same as "no season").
func nullableOptionalInt(n *int) any {
	if n == nil {
		return nil
	}
	return *n
}
