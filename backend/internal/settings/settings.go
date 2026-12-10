// Package settings persists Dubarr's application configuration in the
// `settings` key/value table and validates every write.
//
// Layout: one row per settings section, the row value being
// the JSON object for that section. Section keys:
//
//	storage.paths      watch_dir, vault_dir, work_dir, output_dir
//	languages.policy   donor/target/reference language groups, export mode
//	target.tag_filter  Processing Gate: filename tags + optional arr tags/roots (ADR-0005, ADR-0009)
//	sync.defaults      max offset, checkpoint/preview sampling positions, parallel checkpoints, low-pass band
//	security.options   tag override, trusted proxy addresses/CIDRs
//	mux.options        mux output destination mode, replace or separate (ADR-0011)
//	audio.options      opt-in Transcode Rules: codec/channels/bitrate/sample rate (ADR-0010)
//	watch.options      watch-folder scan cadence and stability window
//	arr.radarr.options Radarr poll cadence and hide-unmonitored-movies toggle
//	arr.sonarr.options Sonarr poll cadence and hide-unmonitored-episodes toggle
//	arr.connections    Radarr/Sonarr instances (API keys live in internal/secrets)
//	vault.naming       arr-style vault file name patterns
//	vault.options      reference-only track compression (opt-in, default off)
//
// mux/watch/arr sections are an extension of the original key list: the spec
// only names the first five, but the settled defaults for the mux output mode,
// the 10 s watch scan and the 300 s *arr poll need a home. They live as
// separate sections rather than being smuggled into sync.defaults.
//
// Secret material NEVER belongs in a served section: auth.session_key and any
// key that looks like a credential are rejected on write and stripped from
// reads/exports.
package settings

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Subject412/dubarr/backend/internal/analyze"
	"github.com/Subject412/dubarr/backend/internal/langtoken"
	"github.com/Subject412/dubarr/backend/internal/naming"
	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/secrets"
	"github.com/Subject412/dubarr/backend/internal/store"
	"github.com/Subject412/dubarr/backend/internal/syncband"
	"github.com/Subject412/dubarr/backend/internal/transcode"
)

// Section keys.
const (
	KeyStoragePaths    = "storage.paths"
	KeyLanguagesPolicy = "languages.policy"
	KeyTargetTagFilter = "target.tag_filter"
	KeySyncDefaults    = "sync.defaults"
	KeySyncStrategy    = "sync.strategy"
	KeySecurityOptions = "security.options"
	KeyMuxOptions      = "mux.options"
	KeyWatchOptions    = "watch.options"
	// KeyArrRadarrOptions and KeyArrSonarrOptions configure one product each:
	// its own poll cadence and its own hide-unmonitored toggle. Two structs,
	// not one shared shape, so a toggle cannot be written under the wrong
	// product (the strict decode rejects the other product's field).
	KeyArrRadarrOptions = "arr.radarr.options"
	KeyArrSonarrOptions = "arr.sonarr.options"
	KeyArrConnections   = "arr.connections"
	KeyAudioOptions     = "audio.options"
	KeyVaultNaming      = "vault.naming"
	KeyVaultOptions     = "vault.options"
)

// KeyImportsOptions was the donor-pattern section. It is retired: donor
// discovery no longer uses filename markers (the donor is always the dropped
// file), so this section is neither served nor writable. The name stays only so
// the orphan row a pre-0.6.0 install left in the kv table can be named; All and
// Export skip it because it is not a known key, and the row itself is never
// deleted or rewritten.
const KeyImportsOptions = "imports.options"

// keyArrOptionsLegacy is the retired arr.options section: one poll interval
// shared by both products. It is never written, served or exported any more; a
// row left by a pre-0.9 install is read only as the seed for a missing
// arr.radarr.options / arr.sonarr.options (see legacyArrOptionsSeed), so a
// saved interval survives the upgrade instead of resetting to the default.
const keyArrOptionsLegacy = "arr.options"

var knownKeys = []string{
	KeyStoragePaths, KeyLanguagesPolicy, KeyTargetTagFilter, KeySyncDefaults,
	KeySyncStrategy, KeySecurityOptions, KeyMuxOptions, KeyWatchOptions,
	KeyArrRadarrOptions, KeyArrSonarrOptions, KeyArrConnections,
	KeyAudioOptions, KeyVaultNaming, KeyVaultOptions,
}

// KnownKeys returns the writable section keys in stable order.
func KnownKeys() []string { return append([]string(nil), knownKeys...) }

// StoragePaths are the four logical storage areas. Empty values
// mean "not configured yet" and are filled by the setup wizard.
//
// The library roots are not a storage setting: they are the arr's root folders,
// read-only (ADR-0025). media_roots was retired and is only ever dropped by
// serveable from a row written before that.
type StoragePaths struct {
	WatchDir string `json:"watch_dir"`
	VaultDir string `json:"vault_dir"`
	WorkDir  string `json:"work_dir"`
	// OutputDir is the target-independent destination root for
	// mux.options.output_mode=separate. It is a root in its own right (the
	// muxer canonicalizes it again with EvalSymlinks) and must never overlap
	// the Audio Vault (ADR-0002).
	OutputDir string `json:"output_dir"`
}

// LanguagesPolicy is the one policy that drives donor selection: which donor
// tracks may be taken, which languages must be added to a target when it lacks
// them, and which languages may serve as the sync timing reference.
type LanguagesPolicy struct {
	// DonorLanguages gates what may ever be taken from a donor. `org` is the
	// arr-reported Original Language; `all` is not a language and is refused.
	DonorLanguages []string `json:"donor_languages"`
	// TargetLanguages is what must be added to a target when it lacks it. It
	// must be a subset of DonorLanguages (token for token).
	TargetLanguages []string `json:"target_languages"`
	// ReferenceLanguages may serve as the sync timing reference. It must be a
	// subset of DonorLanguages; `all` is allowed here only and expands to the
	// languages the donor actually has.
	ReferenceLanguages []string `json:"reference_languages"`
	// OriginalLanguageFromArr is kept in the payload for compatibility and is
	// accepted but ignored: the arr original is always used.
	OriginalLanguageFromArr bool `json:"original_language_from_arr"`
	// PreferOriginalLanguage makes the arr original the first-choice reference.
	// Off keeps it available as an ordinary reference candidate.
	PreferOriginalLanguage bool `json:"prefer_original_language"`
}

// DefaultLanguagesPolicy returns the shipped languages policy. It is the single
// source of the three groups' defaults: Defaults() seeds it, so a fresh install
// and an upgraded one agree on what the groups contain.
func DefaultLanguagesPolicy() LanguagesPolicy {
	return LanguagesPolicy{
		DonorLanguages:          []string{"pl", "en", "org"},
		TargetLanguages:         []string{"pl", "org"},
		ReferenceLanguages:      []string{"en", "org"},
		OriginalLanguageFromArr: true,
		PreferOriginalLanguage:  true,
	}
}

// UnmarshalJSON refuses the retired export_mode by name before the strict
// decode: donor selection is rule-based and no consumer ever read "all", so a
// stored knob could only disagree with the policy (ADR-0005). It also makes an
// absent prefer_original_language mean true: legacy rows written before the key
// existed predate the settled upgrade default, so plain decoding would read
// them as false and silently flip the operator's policy. An explicit false is
// preserved. Unknown fields stay rejected like every other section decoded by
// normalize.
func (p *LanguagesPolicy) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	// Case-insensitive: encoding/json matches object keys to struct fields
	// that way, so every spelling of the retired key has to be refused, not
	// just the canonical one.
	for name := range fields {
		if strings.EqualFold(name, "export_mode") {
			return errors.New("export_mode is no longer a setting: donor selection is rule-based and every donor track follows donor_languages (ADR-0005); remove the key")
		}
	}
	type plain LanguagesPolicy
	aux := struct {
		*plain
		PreferOriginalLanguage *bool `json:"prefer_original_language"`
	}{plain: (*plain)(p)}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&aux); err != nil {
		return err
	}
	if aux.PreferOriginalLanguage == nil {
		p.PreferOriginalLanguage = true
	} else {
		p.PreferOriginalLanguage = *aux.PreferOriginalLanguage
	}
	return nil
}

// TargetTagFilter is the Processing Gate (GLOSSARY.md): the filename criterion
// from ADR-0005 plus the optional arr criterion from ADR-0009.
//
// SourceMode selects which sources are consulted ("filename", "arr" or
// "both"); the active sources are AND-ed, so adding the arr source can only
// narrow eligibility. RequiredArrTags/ExcludedArrTags are Radarr/Sonarr tag
// labels (matched case-insensitively by default) and RootFolderPaths are
// canonical arr root-folder paths. Legacy stored rows predate these fields and
// decode as source_mode=filename with empty arr criteria (see UnmarshalJSON).
type TargetTagFilter struct {
	RequiredFilenameTags []string `json:"required_filename_tags"`
	TagMatchMode         string   `json:"tag_match_mode"`
	TagCaseSensitive     bool     `json:"tag_case_sensitive"`
	ExcludedFilenameTags []string `json:"excluded_filename_tags"`
	EnforceTagFilter     bool     `json:"enforce_tag_filter"`
	// SourceMode is filename (default) | arr | both.
	SourceMode string `json:"source_mode"`
	// RequiredArrTags/ExcludedArrTags are arr tag labels; the same ANY/ALL/
	// REGEX match mode and case sensitivity apply. Excluded labels always win.
	RequiredArrTags []string `json:"required_arr_tags"`
	ExcludedArrTags []string `json:"excluded_arr_tags"`
	// RootFolderPaths is an allowlist of canonical arr root folders.
	RootFolderPaths []string `json:"root_folder_paths"`
}

// Processing Gate source modes (ADR-0009).
const (
	SourceModeFilename = "filename"
	SourceModeArr      = "arr"
	SourceModeBoth     = "both"
)

// UnmarshalJSON materialises the ADR-0009 defaults, so a section written before
// source_mode existed keeps its exact previous behaviour and Get/All/Export all
// serve the complete shape. Unknown fields still fail: the settings store
// rejects typos rather than silently dropping them.
func (t *TargetTagFilter) UnmarshalJSON(data []byte) error {
	type plain TargetTagFilter
	aux := struct {
		*plain
		SourceMode *string `json:"source_mode"`
	}{plain: (*plain)(t)}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&aux); err != nil {
		return err
	}
	if aux.SourceMode == nil {
		t.SourceMode = SourceModeFilename
	} else {
		t.SourceMode = strings.ToLower(strings.TrimSpace(*aux.SourceMode))
	}
	if t.RequiredArrTags == nil {
		t.RequiredArrTags = []string{}
	}
	if t.ExcludedArrTags == nil {
		t.ExcludedArrTags = []string{}
	}
	if t.RootFolderPaths == nil {
		t.RootFolderPaths = []string{}
	}
	return nil
}

// SyncDefaults bounds the automatic offset search and sampling windows.
type SyncDefaults struct {
	// MaxOffsetSec is the accepted |offset| bound in seconds, 1..3600: the
	// analyser searches a positive bound, so 0 is refused rather than read as
	// "no limit".
	MaxOffsetSec int `json:"max_offset_sec"`
	// CheckpointPositionsPct is validated by analyze.ValidateCheckpointPositions
	// — distinct positions in 1..99, at least two — the same function the job
	// itself validates with.
	CheckpointPositionsPct []int `json:"checkpoint_positions_pct"`
	CheckpointWindowSec    int   `json:"checkpoint_window_sec"`
	PreviewPositionsPct    []int `json:"preview_positions_pct"`
	// Preview slices are a fixed six-minute window (ADR-0030); the retired
	// preview_window_sec is refused by [SyncDefaults.UnmarshalJSON] and
	// stripped on read by [serveable].
	// ParallelCheckpoints is how many checkpoints one sync job analyses at
	// the same time (1..8; see analyze.MaxParallelCheckpoints for the engine's
	// hard bound). Absent in a row written before the key existed, which
	// [SyncDefaults.UnmarshalJSON] resolves to [DefaultParallelCheckpoints].
	ParallelCheckpoints int `json:"parallel_checkpoints"`
	// AnalysisSource is where a checkpoint's engine job gets its audio from:
	// [analyze.AnalysisSourceWindows] or [analyze.AnalysisSourceFull]. Absent
	// in a row written before the key existed, which
	// [SyncDefaults.UnmarshalJSON] resolves to [DefaultAnalysisSource].
	AnalysisSource string `json:"analysis_source"`
	// LowpassFilter selects the band the low-pass fallback decodes with, by
	// name from the [syncband] allowlist; the setting never carries ffmpeg
	// text. Absent in a row written before the key existed, which
	// [SyncDefaults.UnmarshalJSON] resolves to [syncband.Default].
	LowpassFilter string `json:"lowpass_filter"`
}

// DefaultAnalysisSource is the shipped analysis mode: each sync job analyses a
// track in 190 s windows decoded with a 2.0 s pre-roll, instead of decoding both
// sources whole. It falls back to a whole-track decode whenever a window plan
// cannot be built (unknown duration/origin, a setting that says full) or a
// window fails twice, so the shipped mode never fails where the whole-track
// path would have succeeded. [analyze.AnalysisSourceFull] stays selectable for
// operators who would rather never fall back. This is the only place in the
// backend the default is written down, so flipping it is one constant; the SPA
// mirrors it in DEFAULTS['sync.defaults'] and its select fallback.
const DefaultAnalysisSource = analyze.AnalysisSourceWindows

// DefaultParallelCheckpoints is the shipped worker count: one checkpoint at a
// time, i.e. exactly the behaviour every install had before the setting
// existed.
const DefaultParallelCheckpoints = 1

// UnmarshalJSON refuses the retired preview_window_sec by name before the
// strict decode: preview slices are a fixed six-minute window (ADR-0030), so a
// stored knob could only disagree with the Preview Sample. It also makes an
// absent parallel_checkpoints mean
// [DefaultParallelCheckpoints], an absent analysis_source mean
// [DefaultAnalysisSource] and an absent lowpass_filter mean
// [syncband.Default]. Legacy rows written before the keys existed must
// keep analysing one checkpoint at a time; their absent analysis_source now
// resolves to the shipped windowed mode, which falls back to a whole-track
// decode when a window plan cannot be built. A plain decode would read the
// two as 0 and "", and fail validation. A *present* 0 is kept as 0
// so validateSync rejects it: treating it as "absent" would make an operator's
// explicit 0 silently mean 1. A present-but-empty analysis_source or
// lowpass_filter is kept empty for the same reason, so "" and absent stay
// distinguishable at the boundary (validateSync accepts "" as the compiled
// default and normalize materialises it before storing).
func (s *SyncDefaults) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	// Case-insensitive: encoding/json matches object keys to struct fields
	// that way, so every spelling of the retired key has to be refused, not
	// just the canonical one.
	for name := range fields {
		if strings.EqualFold(name, "preview_window_sec") {
			return errors.New("preview_window_sec is no longer a setting: preview slices are a fixed six-minute window (ADR-0030); remove the key")
		}
	}
	type plain SyncDefaults
	aux := struct {
		*plain
		ParallelCheckpoints *int    `json:"parallel_checkpoints"`
		AnalysisSource      *string `json:"analysis_source"`
		LowpassFilter       *string `json:"lowpass_filter"`
	}{plain: (*plain)(s)}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&aux); err != nil {
		return err
	}
	if aux.ParallelCheckpoints == nil {
		s.ParallelCheckpoints = DefaultParallelCheckpoints
	} else {
		s.ParallelCheckpoints = *aux.ParallelCheckpoints
	}
	if aux.AnalysisSource == nil {
		s.AnalysisSource = DefaultAnalysisSource
	} else {
		s.AnalysisSource = *aux.AnalysisSource
	}
	if aux.LowpassFilter == nil {
		s.LowpassFilter = syncband.Default
	} else {
		s.LowpassFilter = *aux.LowpassFilter
	}
	return nil
}

// StrategyOptions is the sync.strategy section: which sync techniques run, in
// what order, and where each one's answer has to clear to be used (#82).
//
// It is the analyzer's [analyze.Strategy] with a settings-side decoder,
// so the JSON the UI sends, the JSON that is stored, and the value the pipeline
// runs are one schema — no translation layer to drift.
type StrategyOptions analyze.Strategy

// UnmarshalJSON materialises the legacy balanced baseline when the section does
// not carry a list.
//
// Three cases need it. A row written before 0.5.0 has no `techniques` key at
// all; the SPA's generic section editor posts back exactly what it was served;
// and an operator who deletes the list from the advanced editor must not end up
// with a pipeline that has nothing to run. An explicit empty list is a
// *present* key and stays empty, so [validateStrategy] can reject it with the
// message the operator needs rather than silently replacing their edit.
//
// The `piecewise` block (0.5.0, #84) is decoded the same absent-tolerant way: a
// row written before the block existed — and a client that has never heard of it
// — keeps the documented default, which is "off" (D5). That is why no migration
// is needed and why there is no "exists but does nothing" flag (D1).
func (o *StrategyOptions) UnmarshalJSON(data []byte) error {
	var aux struct {
		Preset     *string                  `json:"preset"`
		Techniques *[]analyze.Technique     `json:"techniques"`
		Piecewise  *analyze.PiecewisePolicy `json:"piecewise"`
	}
	// Unknown fields are rejected here, not only by the caller's decoder: the
	// section is served back to the UI as it was stored, so a stray key
	// (`checkpoints`, a field of a different section) must fail the save.
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&aux); err != nil {
		return err
	}
	strategy := analyze.DefaultStrategy()
	if aux.Preset != nil {
		strategy.Preset = *aux.Preset
	}
	if aux.Techniques != nil {
		strategy.Techniques = *aux.Techniques
	}
	if aux.Piecewise != nil {
		strategy.Piecewise = *aux.Piecewise
	}
	*o = StrategyOptions(strategy)
	return nil
}

// MarshalJSON always writes the piecewise block, at the documented numbers when
// the section does not carry them.
//
// The analyzer's own [analyze.Strategy] omits the block while it is "off at the
// shipped numbers", because every stored report embeds it and a report must not
// grow a key for a feature that never ran. The *settings section* is the
// opposite contract: it is the document the operator edits, so the UI has to be
// served the numbers it would be editing even on a fresh install.
func (o StrategyOptions) MarshalJSON() ([]byte, error) {
	type section struct {
		Preset     string                  `json:"preset"`
		Techniques []analyze.Technique     `json:"techniques"`
		Piecewise  analyze.PiecewisePolicy `json:"piecewise"`
	}
	return json.Marshal(section{
		Preset:     o.Preset,
		Techniques: o.Techniques,
		Piecewise:  o.Piecewise.Normalised(),
	})
}

// SecurityOptions are appliance-wide safety switches.
type SecurityOptions struct {
	AllowForceTagOverride bool `json:"allow_force_tag_override"`
	// TrustedProxies are the IP addresses and CIDRs whose TCP peer may set
	// X-Forwarded-For. Empty (the default) means no proxy is trusted and the
	// header is ignored.
	TrustedProxies []string `json:"trusted_proxies"`
}

// ParseTrustedProxies validates the X-Forwarded-For trust anchor. A bare IPv4
// or IPv6 address is normalised to a single-host network (/32 or /128), a CIDR
// keeps its network, every entry is canonicalised to net.IPNet.String() form,
// and exact duplicates are dropped while the operator's order is preserved.
//
// The error names the field and the offending value: a typo in the trust list
// would otherwise silently change whose forwarded header is believed. The list
// is syntax-checked only, so 0.0.0.0/0 and ::/0 are accepted; refusing those is
// a deployment rule, not a parser one.
func ParseTrustedProxies(values []string) ([]*net.IPNet, error) {
	nets := make([]*net.IPNet, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, raw := range values {
		n, ok := parseTrustedProxy(raw)
		if !ok {
			return nil, fmt.Errorf("trusted_proxies: %q is not an IP address or CIDR", raw)
		}
		canonical := n.String()
		if _, dup := seen[canonical]; dup {
			continue
		}
		seen[canonical] = struct{}{}
		nets = append(nets, n)
	}
	return nets, nil
}

// TrustedProxyNets is the lenient read path for deriving a login throttle key:
// a legacy or hand-edited row must not break sign-in, so malformed entries are
// skipped instead of reported. It never errors, and an all-invalid list yields
// an empty result, which callers treat as "trust no proxy".
func TrustedProxyNets(values []string) []*net.IPNet {
	nets := make([]*net.IPNet, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, raw := range values {
		n, ok := parseTrustedProxy(raw)
		if !ok {
			continue
		}
		canonical := n.String()
		if _, dup := seen[canonical]; dup {
			continue
		}
		seen[canonical] = struct{}{}
		nets = append(nets, n)
	}
	return nets
}

// parseTrustedProxy turns one stored entry into a network. It accepts a bare
// address (normalised to a one-host network) or a CIDR and nothing else:
// host:port pairs, host names and out-of-range prefixes are refused.
func parseTrustedProxy(raw string) (*net.IPNet, bool) {
	entry := strings.TrimSpace(raw)
	if entry == "" {
		return nil, false
	}
	if strings.Contains(entry, "/") {
		_, network, err := net.ParseCIDR(entry)
		if err != nil {
			return nil, false
		}
		return network, true
	}
	ip := net.ParseIP(entry)
	if ip == nil {
		return nil, false
	}
	if v4 := ip.To4(); v4 != nil {
		return &net.IPNet{IP: v4, Mask: net.CIDRMask(32, 32)}, true
	}
	return &net.IPNet{IP: ip, Mask: net.CIDRMask(128, 128)}, true
}

// Mux output destination modes (ADR-0011).
const (
	MuxOutputReplace  = "replace"
	MuxOutputSeparate = "separate"
)

// Mux Process Modes. Manual parks an analysed job in ready_for_review until an
// operator asks for the mux; Automatic lets the worker mux it on its own next
// pass. Distinct from watch.options.process_mode, which stays inert.
const (
	MuxProcessManual    = "manual"
	MuxProcessAutomatic = "automatic"
)

// MuxOptions control atomic muxing side effects. The Matroska track title is
// not configurable (U10): mux names the track after its language.
type MuxOptions struct {
	// OutputMode is "replace" (atomically replace the Target, current
	// behaviour) or "separate" (write <basename>.dubarr.mkv into
	// storage.paths.output_dir and leave the Target untouched, ADR-0011).
	OutputMode string `json:"output_mode"`
	// ProcessMode is "manual" (park the analysed job in ready_for_review,
	// current behaviour) or "automatic" (the worker muxes it unprompted).
	ProcessMode string `json:"process_mode"`
}

// UnmarshalJSON makes an absent output_mode mean "replace" and an absent
// process_mode mean "manual". Legacy rows written before either key existed
// must keep the current behaviour; plain decoding would read them as empty
// modes and fail validation.
func (m *MuxOptions) UnmarshalJSON(data []byte) error {
	type plain MuxOptions
	aux := struct {
		*plain
		OutputMode  *string `json:"output_mode"`
		ProcessMode *string `json:"process_mode"`
	}{plain: (*plain)(m)}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&aux); err != nil {
		return err
	}
	if aux.OutputMode == nil {
		m.OutputMode = MuxOutputReplace
	} else {
		m.OutputMode = *aux.OutputMode
	}
	if aux.ProcessMode == nil {
		m.ProcessMode = MuxProcessManual
	} else {
		m.ProcessMode = *aux.ProcessMode
	}
	return nil
}

// AudioOptions is the audio.options section: an ordered, first-match-wins list
// of Transcode Rules (ADR-0010). The type lives in internal/transcode so the
// rule engine and the settings validator share one schema; an empty or absent
// list keeps the lossless-copy behaviour.
type AudioOptions = transcode.Options

// Watch Process Modes (D3). They are a persisted preference: the shipped
// default is Automatic for a fresh install and Manual for an upgrade (see
// [Store.Seed]). Approval itself still stays with the operator until the
// auto-accept gate reads the mode.
const (
	WatchProcessManual    = "manual"
	WatchProcessAutomatic = "automatic"
)

// WatchOptions configure donor-folder scanning. StabilityCheckIntervalSec is
// how far apart the two size checks must be (>= 4 s per the watch contract).
//
// ProcessMode is the Watch Folder's approval posture (D3). Defaults() ships
// Automatic, which is what a first-run database is seeded with; Seed seeds
// Manual instead when the database already carries durable user data, so an
// upgrade never starts approving donors on its own.
type WatchOptions struct {
	ScanIntervalSec           int    `json:"scan_interval_sec"`
	StabilityCheckIntervalSec int    `json:"stability_check_interval_sec"`
	ProcessMode               string `json:"process_mode"`
}

// ArrRadarrOptions is the arr.radarr.options section: how often Radarr is
// polled and whether the Library lists movies whose own monitored flag is off.
//
// The two products have their own structs on purpose. A toggle written under
// the wrong product is an unknown field and a 400, never a silently ignored
// setting.
type ArrRadarrOptions struct {
	// PollIntervalSec is the Radarr poll cadence in seconds (30..86400).
	PollIntervalSec int `json:"poll_interval_sec"`
	// HideUnmonitoredMovies drops a movie whose own monitored flag is off from
	// the Library list. A movie is one unit: the detail route still answers.
	HideUnmonitoredMovies bool `json:"hide_unmonitored_movies"`
}

// ArrSonarrOptions is the arr.sonarr.options section: how often Sonarr is
// polled and whether the Library lists episodes whose own monitored flag is
// off. A series is always listed, whatever its own flag says.
type ArrSonarrOptions struct {
	// PollIntervalSec is the Sonarr poll cadence in seconds (30..86400).
	PollIntervalSec int `json:"poll_interval_sec"`
	// HideUnmonitoredEpisodes drops episodes whose own monitored flag is off
	// (extras, specials) from the series tree and its counts.
	HideUnmonitoredEpisodes bool `json:"hide_unmonitored_episodes"`
}

// DefaultArrPollIntervalSec is the shipped per-product poll cadence.
const DefaultArrPollIntervalSec = 300

// UnmarshalJSON materialises the per-product defaults: an absent toggle means
// true (a pre-0.9 row cannot silently turn the filter off) and an absent
// interval means 300. An explicit false or a present interval is preserved, so
// an operator's choice survives; a present 0 stays 0 and validation rejects it
// rather than reading it as "absent". Unknown fields still fail, which is what
// makes the other product's toggle a 400.
func (o *ArrRadarrOptions) UnmarshalJSON(data []byte) error {
	type plain ArrRadarrOptions
	aux := struct {
		*plain
		PollIntervalSec       *int  `json:"poll_interval_sec"`
		HideUnmonitoredMovies *bool `json:"hide_unmonitored_movies"`
	}{plain: (*plain)(o)}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&aux); err != nil {
		return err
	}
	if aux.PollIntervalSec == nil {
		o.PollIntervalSec = DefaultArrPollIntervalSec
	} else {
		o.PollIntervalSec = *aux.PollIntervalSec
	}
	if aux.HideUnmonitoredMovies == nil {
		o.HideUnmonitoredMovies = true
	} else {
		o.HideUnmonitoredMovies = *aux.HideUnmonitoredMovies
	}
	return nil
}

// UnmarshalJSON is the Sonarr half of the contract documented on
// [ArrRadarrOptions.UnmarshalJSON]: hide_unmonitored_episodes materialises as
// true and poll_interval_sec as 300 when absent.
func (o *ArrSonarrOptions) UnmarshalJSON(data []byte) error {
	type plain ArrSonarrOptions
	aux := struct {
		*plain
		PollIntervalSec         *int  `json:"poll_interval_sec"`
		HideUnmonitoredEpisodes *bool `json:"hide_unmonitored_episodes"`
	}{plain: (*plain)(o)}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&aux); err != nil {
		return err
	}
	if aux.PollIntervalSec == nil {
		o.PollIntervalSec = DefaultArrPollIntervalSec
	} else {
		o.PollIntervalSec = *aux.PollIntervalSec
	}
	if aux.HideUnmonitoredEpisodes == nil {
		o.HideUnmonitoredEpisodes = true
	} else {
		o.HideUnmonitoredEpisodes = *aux.HideUnmonitoredEpisodes
	}
	return nil
}

// ArrConnection is one Radarr or Sonarr instance. The API key is deliberately
// absent: it lives in the encrypted secrets store and only a masked suffix is
// derived when the API lists connections.
type ArrConnection struct {
	// Kind is "radarr" or "sonarr"; it is also the identity of the instance.
	Kind    string `json:"kind"`
	BaseURL string `json:"base_url"`
	Enabled bool   `json:"enabled"`
}

// ArrConnections is the arr.connections section: at most one instance per kind.
type ArrConnections struct {
	Instances []ArrConnection `json:"instances"`
}

// The shipped vault naming patterns (#47). They are the arr-style names the
// settings UI's "Arr style (recommended)" preset fills in, and the values the
// plan documents byte for byte.
const (
	DefaultMovieTemplate   = "{Title} ({Year}) [{Variant} {Codec} {Channels}]"
	DefaultEpisodeTemplate = "{Title} - S{Season:00}E{Episode:00} - {Episode Title} [{Variant} {Codec} {Channels}]"
)

// VaultNaming is the vault.naming section: the patterns that decide the *stem*
// of an archived track inside the folder Dubarr already owns.
//
// The templates never carry the extension — every vault file ends in
// ".<iso2>.mka" (internal/naming.VaultPath appends it) — which is why
// {Language} is refused here with the documented message rather than stored and
// later contradicted by the suffix.
//
// Nothing in this section renames anything: an apply is always an explicit
// operator action against a fresh preview.
type VaultNaming struct {
	MovieTemplate   string `json:"movie_template"`
	EpisodeTemplate string `json:"episode_template"`
}

// VaultOptions is the vault.options section.
//
// CompressReferences decides whether a reference-only track — a language kept
// only for sync timing, never a mux source — is encoded once, at ingest, to
// Opus, and only when the size guard says that encode saves at least both 5%
// and 256 KiB (a smaller saving keeps the lossless file and records no
// provenance). It defaults to false and applies to new ingests; an existing
// vault track is never rewritten automatically, and compressing archived
// references is the explicit, previewed Vault action instead.
type VaultOptions struct {
	CompressReferences bool `json:"compress_references"`
}

// UnmarshalJSON refuses the retired season_folder by name before the strict
// decode: the vault folder now follows the arr library, whose path already
// carries "Season 01", so a second knob could only disagree with it.
//
// The plain decode still runs with DisallowUnknownFields, because an
// UnmarshalJSON method on the field type would otherwise let every other
// unknown key through.
func (v *VaultNaming) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	for name := range fields {
		if strings.EqualFold(name, "season_folder") {
			return errors.New("season_folder is no longer a setting: the vault folder now follows the arr library, whose path already carries the season; remove the key")
		}
	}
	type plain VaultNaming
	aux := struct{ *plain }{plain: (*plain)(v)}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode(&aux)
}

// Store reads and writes settings sections on the shared database handle.
type Store struct {
	db *sql.DB

	// hookMu guards onWrite: writes may run concurrently with the composition
	// root registering the hook, and the hook itself must run without this
	// lock held (it reads settings back).
	hookMu  sync.RWMutex
	onWrite func(keys []string)
}

// New wraps an open database handle. It does not seed; call Seed once at
// startup.
func New(db *sql.DB) *Store { return &Store{db: db} }

// OnWrite registers fn to run after every successful write (Set or Apply) with
// the section keys written. cmd/dubarr uses it to start subsystems whose
// settings became complete after boot (#53), so a wizard save takes effect
// without a restart. Passing nil removes the hook.
//
// fn runs after the write commits and without any store lock held, so it may
// read settings; it must not write them, which would recurse. It runs on the
// writing goroutine, so it must stay cheap: register it before the API starts
// serving.
func (s *Store) OnWrite(fn func(keys []string)) {
	s.hookMu.Lock()
	s.onWrite = fn
	s.hookMu.Unlock()
}

// notifyWrite runs the registered write hook, if any.
func (s *Store) notifyWrite(keys ...string) {
	s.hookMu.RLock()
	fn := s.onWrite
	s.hookMu.RUnlock()
	if fn != nil {
		fn(keys)
	}
}

// DB exposes the underlying handle (used by the API layer for browse roots).
func (s *Store) DB() *sql.DB { return s.db }

// Defaults returns the settled first-run configuration. dataDir supplies the
// default temp folder (<DATA_DIR>/temp), so the staging root resolves without
// an operator setting and never shares the data volume's top level with the
// database and logs; the other paths are deliberately empty so the wizard
// forces an explicit choice.
func Defaults(dataDir string) map[string]any {
	workDir := ""
	if dataDir != "" {
		workDir = filepath.Join(dataDir, "temp")
	}
	return map[string]any{
		KeyStoragePaths: StoragePaths{
			WorkDir: workDir,
		},
		KeyLanguagesPolicy: DefaultLanguagesPolicy(),
		KeyTargetTagFilter: TargetTagFilter{
			// ADR-0012: a fresh install ships no required tag, so the gate
			// blocks nothing until the operator configures a criterion.
			RequiredFilenameTags: []string{},
			TagMatchMode:         "ANY",
			TagCaseSensitive:     false,
			ExcludedFilenameTags: []string{},
			EnforceTagFilter:     true,
			SourceMode:           SourceModeFilename,
			RequiredArrTags:      []string{},
			ExcludedArrTags:      []string{},
			RootFolderPaths:      []string{},
		},
		KeySyncDefaults: SyncDefaults{
			MaxOffsetSec:           180,
			CheckpointPositionsPct: []int{10, 25, 40, 55, 70, 85},
			CheckpointWindowSec:    150,
			PreviewPositionsPct:    []int{10, 25, 50, 75, 90},
			ParallelCheckpoints:    DefaultParallelCheckpoints,
			AnalysisSource:         DefaultAnalysisSource,
			LowpassFilter:          syncband.Default,
		},
		KeySecurityOptions: SecurityOptions{
			AllowForceTagOverride: false,
			TrustedProxies:        []string{},
		},
		KeyMuxOptions: MuxOptions{
			OutputMode:  MuxOutputReplace,
			ProcessMode: MuxProcessManual,
		},
		KeyWatchOptions: WatchOptions{
			ScanIntervalSec:           60,
			StabilityCheckIntervalSec: 4,
			// The first-run default. Seed writes Manual instead on a database
			// that already holds operator data.
			ProcessMode: WatchProcessAutomatic,
		},
		KeyArrRadarrOptions: ArrRadarrOptions{
			PollIntervalSec:       DefaultArrPollIntervalSec,
			HideUnmonitoredMovies: true,
		},
		KeyArrSonarrOptions: ArrSonarrOptions{
			PollIntervalSec:         DefaultArrPollIntervalSec,
			HideUnmonitoredEpisodes: true,
		},
		KeyArrConnections: ArrConnections{
			Instances: []ArrConnection{},
		},
		KeyAudioOptions: AudioOptions{
			// Shipped default: no rules, no transcoding (ADR-0010).
			Rules: []transcode.Rule{},
		},
		// Shipped default: the maximum-accuracy preset — waveform on every
		// checkpoint, then MFCC where that answer was weak, with the piecewise
		// block switched on so the whole film is sampled. Seed writes the
		// legacy balanced/off section instead on an existing install.
		KeySyncStrategy: StrategyOptions(Preset(analyze.PresetMaximumAccuracy)),
		KeyVaultNaming: VaultNaming{
			MovieTemplate:   DefaultMovieTemplate,
			EpisodeTemplate: DefaultEpisodeTemplate,
		},
		KeyVaultOptions: VaultOptions{
			CompressReferences: false,
		},
	}
}

// Seed inserts defaults with INSERT OR IGNORE, so it is safe on every startup
// and never overwrites a value the user has edited.
//
// The first-run and upgrade cases differ in two seeded values. watch.options.
// process_mode: a fresh database gets Automatic; one that already carries
// durable user data gets Manual, so an upgrade never starts auto-approving
// donors. sync.strategy: a fresh database gets the shipped maximum-accuracy
// preset; an install with no stored strategy row gets the legacy balanced/off
// section, so an upgrade never starts re-encoding dub copies. The distinction
// is decided inside the seed transaction, before the first INSERT, by
// [hasExistingInstall].
//
// The two per-product options keys are the exception when a pre-0.9 install
// still carries the retired arr.options row: seeding their defaults would
// create a row that shadows the legacy interval, so the read-time seed could
// never honour it. They are left absent in that case; Get/All fill them from
// the legacy row until the operator saves either card.
func (s *Store) Seed(ctx context.Context, dataDir string) error {
	defaults := Defaults(dataDir)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("settings: begin seed: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	legacyArr, err := hasLegacyArrOptions(ctx, tx)
	if err != nil {
		return err
	}
	existing, err := hasExistingInstall(ctx, tx, legacyArr)
	if err != nil {
		// An unreadable install state is not a licence to auto-approve: the
		// safe reading of "cannot tell" is the upgrade one.
		slog.Warn("settings: cannot tell a fresh install from an upgrade; seeding watch.options manual",
			"error", err)
		existing = true
	}
	if existing {
		watch := defaults[KeyWatchOptions].(WatchOptions)
		watch.ProcessMode = WatchProcessManual
		defaults[KeyWatchOptions] = watch
		// An install that never stored a strategy keeps the legacy reading:
		// new installs only, so an upgrade does not start re-encoding dub
		// copies. This is INSERT OR IGNORE, so a saved row is left untouched.
		defaults[KeySyncStrategy] = StrategyOptions(analyze.DefaultStrategy())
	}
	for _, key := range knownKeys {
		if legacyArr && isArrProductOptionsKey(key) {
			continue
		}
		raw, err := json.Marshal(defaults[key])
		if err != nil {
			return fmt.Errorf("settings: marshal default %s: %w", key, err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO settings (key, value, updated_at) VALUES (?, ?, ?)`,
			key, string(raw), time.Now().UTC().Format("2006-01-02 15:04:05")); err != nil {
			return fmt.Errorf("settings: seed %s: %w", key, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("settings: commit seed: %w", err)
	}
	return nil
}

// Get returns the stored JSON for a writable section key.
//
// A row that is not valid JSON is returned as stored rather than reported as
// absent: absence means "never configured", and a corrupt row must not be
// mistaken for that. Callers that decode get a real error, and the settings
// read route names the section instead of serving bytes no encoder can take.
func (s *Store) Get(ctx context.Context, key string) (json.RawMessage, bool, error) {
	if s == nil || s.db == nil {
		return nil, false, ErrStoreUnavailable
	}
	if !isKnownKey(key) {
		return nil, false, fmt.Errorf("settings: %q is not a settings section: %w", key, ErrUnknownKey)
	}
	var value string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		// A per-product options key with no row of its own reads the retired
		// arr.options interval, so an upgraded install keeps its chosen
		// cadence. The seed is read-only: no row is written here.
		if seeded, ok := s.legacyArrOptionsSeed(ctx, key); ok {
			return seeded, true, nil
		}
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("settings: read %s: %w", key, err)
	}
	return serveable(key, value), true, nil
}

// GetWithUpdatedAt returns a section's stored JSON together with the time of its
// last write. It exists for callers that need to know when a posture took
// effect, not just what it says: ADR-0026's auto-approve boundary is the instant
// automatic mode was last written (watch.options.updated_at).
//
// The time is zero when the row is missing (ok is false) or its updated_at is
// not a timestamp this build can read. A caller must treat a zero time as
// unknown and fail closed, never as "since forever".
func (s *Store) GetWithUpdatedAt(ctx context.Context, key string) (json.RawMessage, time.Time, bool, error) {
	if s == nil || s.db == nil {
		return nil, time.Time{}, false, ErrStoreUnavailable
	}
	if !isKnownKey(key) {
		return nil, time.Time{}, false, fmt.Errorf("settings: %q is not a settings section: %w", key, ErrUnknownKey)
	}
	var value string
	var updatedAt sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT value, COALESCE(updated_at, '') FROM settings WHERE key = ?`, key).Scan(&value, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, time.Time{}, false, nil
	}
	if err != nil {
		return nil, time.Time{}, false, fmt.Errorf("settings: read %s: %w", key, err)
	}
	written, _ := store.ParseTimestamp(updatedAt.String)
	return serveable(key, value), written, true, nil
}

// isArrProductOptionsKey reports whether key is one of the two per-product
// options sections.
func isArrProductOptionsKey(key string) bool {
	return key == KeyArrRadarrOptions || key == KeyArrSonarrOptions
}

// hasLegacyArrOptions reports whether the retired arr.options row exists.
func hasLegacyArrOptions(ctx context.Context, tx *sql.Tx) (bool, error) {
	var n int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM settings WHERE key = ?`, keyArrOptionsLegacy).Scan(&n); err != nil {
		return false, fmt.Errorf("settings: read %s: %w", keyArrOptionsLegacy, err)
	}
	return n > 0, nil
}

// userDataTables are the tables only an operator's install writes. One row in
// any of them means the database has been used, whatever the settings table
// says. secrets and schema_migrations are deliberately absent: secrets.Open and
// store.Open fill them on a fresh boot too, so neither is a signal.
var userDataTables = []string{
	"users", "api_tokens", "sessions", "arr_instances", "arr_library_cache",
	"import_queue", "vault_media", "audio_tracks", "sync_mux_jobs",
}

// hasExistingInstall reports whether tx already carries durable user data: a
// row in one of userDataTables, any known settings section, or the retired
// arr.options row a pre-0.9 install left behind. It must run inside the seed
// transaction and before any INSERT, so the answer describes the database as
// it was found.
func hasExistingInstall(ctx context.Context, tx *sql.Tx, legacyArr bool) (bool, error) {
	for _, table := range userDataTables {
		var n int
		if err := tx.QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM `+table+`)`).Scan(&n); err != nil {
			return false, fmt.Errorf("settings: probe %s: %w", table, err)
		}
		if n != 0 {
			return true, nil
		}
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(knownKeys)), ",")
	args := make([]any, len(knownKeys))
	for i, key := range knownKeys {
		args[i] = key
	}
	var n int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM settings WHERE key IN (`+placeholders+`)`, args...).Scan(&n); err != nil {
		return false, fmt.Errorf("settings: probe stored sections: %w", err)
	}
	return n > 0 || legacyArr, nil
}

// legacyArrOptionsSeed builds the value for one per-product options key that
// has no row of its own, from the retired arr.options row: its stored
// poll_interval_sec plus the product's toggle default true.
//
// This is the only reader of arr.options, and it never writes: the seed
// disappears the moment the operator saves either new key, after which only the
// new rows are read. A missing, malformed or interval-less legacy row yields no
// seed, and the section stays absent like every never-configured section.
func (s *Store) legacyArrOptionsSeed(ctx context.Context, key string) (json.RawMessage, bool) {
	if !isArrProductOptionsKey(key) {
		return nil, false
	}
	var value string
	if err := s.db.QueryRowContext(ctx,
		`SELECT value FROM settings WHERE key = ?`, keyArrOptionsLegacy).Scan(&value); err != nil {
		return nil, false
	}
	var legacy struct {
		PollIntervalSec *int `json:"poll_interval_sec"`
	}
	if err := json.Unmarshal([]byte(value), &legacy); err != nil || legacy.PollIntervalSec == nil {
		return nil, false
	}
	var seed any
	switch key {
	case KeyArrRadarrOptions:
		seed = ArrRadarrOptions{
			PollIntervalSec:       *legacy.PollIntervalSec,
			HideUnmonitoredMovies: true,
		}
	case KeyArrSonarrOptions:
		seed = ArrSonarrOptions{
			PollIntervalSec:         *legacy.PollIntervalSec,
			HideUnmonitoredEpisodes: true,
		}
	default:
		return nil, false
	}
	blob, err := json.Marshal(seed)
	if err != nil {
		return nil, false
	}
	return blob, true
}

// serveable applies load-time defaults to a stored section before it reaches a
// caller. It exists for languages.policy, mux.options, sync.defaults,
// target.tag_filter and watch.options: legacy rows predate prefer_original_language
// / output_mode / parallel_checkpoints / analysis_source / lowpass_filter /
// source_mode / process_mode, and the UI/API/export all decode the served JSON
// directly, so absence has to be materialized as the agreed default here too.
//
// It also canonicalises sections that lost a field: storage.paths,
// languages.policy, security.options, mux.options, vault.naming and
// sync.defaults must not keep serving a retired key from a row stored before it
// was deleted.
func serveable(key, value string) json.RawMessage {
	raw := json.RawMessage(value)
	switch key {
	case KeyLanguagesPolicy:
		// A row written before the three-group policy still carries
		// target_import_languages / extra_reference_languages. Translate the
		// retired names to the new ones, materialise donor_languages when the
		// row has none (so the mapped target/reference sets stay a subset and
		// the row is still saveable), and re-marshal the current schema. The
		// stored row is left untouched.
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return raw // a malformed legacy row keeps its raw bytes
		}
		translateLegacyLanguagesPolicy(fields)
		// A row written before exclude_commentary was retired still carries it
		// (commentary and untagged tracks are always refused now), and one
		// written before export_mode was retired carries that too. The strict
		// decode below would reject either row and serve it raw. Drop both
		// keys under every spelling; the stored row is left untouched.
		for name := range fields {
			if strings.EqualFold(name, retiredPolicyKeyCommentary) ||
				strings.EqualFold(name, retiredPolicyKeyExportMode) {
				delete(fields, name)
			}
		}
		if !hasPolicyKey(fields, policyKeyDonorLanguages) {
			donor := materialisedDonorLanguages(fields)
			blob, err := json.Marshal(donor)
			if err != nil {
				return raw
			}
			fields[policyKeyDonorLanguages] = blob
		}
		cleaned, err := json.Marshal(fields)
		if err != nil {
			return raw
		}
		var p LanguagesPolicy
		if err := json.Unmarshal(cleaned, &p); err != nil {
			return raw
		}
		blob, err := json.Marshal(p)
		if err != nil {
			return raw
		}
		return blob
	case KeyMuxOptions:
		// A row written before keep_bak or track_title_in_mkv was retired
		// still carries it, and MuxOptions.UnmarshalJSON is strict about
		// unknown fields, so the keys are dropped before decoding.
		// Re-marshalling the current schema then guarantees the API never
		// serves a setting that no longer exists. The stored row is left
		// untouched.
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return raw // a malformed legacy row keeps its raw bytes
		}
		// encoding/json matches object keys to struct fields case-insensitively,
		// so Keep_Bak/KEEP_BAK are just as "known" to the decoder as keep_bak is
		// unknown to it. Every spelling has to go, otherwise the strict decode
		// below rejects the row and it is served raw with the retired key in it.
		for name := range fields {
			for _, retired := range []string{"keep_bak", "track_title_in_mkv"} {
				if strings.EqualFold(name, retired) {
					delete(fields, name)
				}
			}
		}
		cleaned, err := json.Marshal(fields)
		if err != nil {
			return raw
		}
		var p MuxOptions
		if err := json.Unmarshal(cleaned, &p); err != nil {
			return raw
		}
		blob, err := json.Marshal(p)
		if err != nil {
			return raw
		}
		return blob
	case KeyVaultNaming:
		// A row written before season_folder was retired still carries it,
		// and VaultNaming.UnmarshalJSON refuses it by name, so the key is
		// dropped before decoding. Re-marshalling the current schema then
		// guarantees the API never serves a setting that no longer exists.
		// The stored row is left untouched.
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return raw // a malformed legacy row keeps its raw bytes
		}
		for name := range fields {
			if strings.EqualFold(name, "season_folder") {
				delete(fields, name)
			}
		}
		cleaned, err := json.Marshal(fields)
		if err != nil {
			return raw
		}
		var p VaultNaming
		if err := json.Unmarshal(cleaned, &p); err != nil {
			return raw
		}
		blob, err := json.Marshal(p)
		if err != nil {
			return raw
		}
		return blob
	case KeyTargetTagFilter:
		var p TargetTagFilter
		if err := json.Unmarshal(raw, &p); err != nil {
			return raw
		}
		blob, err := json.Marshal(p)
		if err != nil {
			return raw
		}
		return blob
	case KeySyncDefaults:
		// A row written before analysis_source (and parallel_checkpoints)
		// existed carries neither key; one written before lowpass_filter
		// carries none of the three. Decoding into the current schema
		// resolves them to the compiled defaults and re-marshalling serves
		// the complete section, so the API never hands the UI a section whose
		// missing key it would then persist back as "".
		//
		// A row written before preview_window_sec was retired (ADR-0030) still
		// carries it, and SyncDefaults.UnmarshalJSON refuses it by name, so the
		// key is dropped under every spelling before decoding. Re-marshalling
		// then guarantees the API never serves a setting that no longer
		// exists. The stored row is left untouched.
		//
		// A hand-edited or imported unknown lowpass_filter is served as the
		// shipped band: the SPA has no control to repair it, and every save
		// would otherwise be refused by validateSync. The write path still
		// rejects an unknown value, so this is a read-time repair only. The
		// stored row is left untouched.
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return raw // a malformed legacy row keeps its raw bytes
		}
		for name := range fields {
			if strings.EqualFold(name, "preview_window_sec") {
				delete(fields, name)
			}
		}
		cleaned, err := json.Marshal(fields)
		if err != nil {
			return raw
		}
		var p SyncDefaults
		if err := json.Unmarshal(cleaned, &p); err != nil {
			return raw // a malformed legacy row keeps its raw bytes
		}
		if _, ok := syncband.Expr(p.LowpassFilter); !ok {
			p.LowpassFilter = syncband.Default
		}
		blob, err := json.Marshal(p)
		if err != nil {
			return raw
		}
		return blob
	case KeyArrRadarrOptions:
		// A row written before the toggle existed carries only the interval.
		// Decoding through the section's UnmarshalJSON materialises the toggle
		// as true and re-marshalling serves the complete section, so the
		// absence of the field can never read as "show everything". The stored
		// row is left untouched.
		var p ArrRadarrOptions
		return serveArrOptions(raw, &p)
	case KeyArrSonarrOptions:
		var p ArrSonarrOptions
		return serveArrOptions(raw, &p)
	case KeyStoragePaths:
		// A row written before media_roots was retired (ADR-0025) still
		// carries it, and StoragePaths no longer has the field, so the key is
		// dropped under every spelling before the section is decoded.
		// Re-marshalling the current schema then guarantees the API never
		// serves a setting that no longer exists. The stored row is left
		// untouched.
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return raw // a malformed legacy row keeps its raw bytes
		}
		for name := range fields {
			if strings.EqualFold(name, "media_roots") {
				delete(fields, name)
			}
		}
		cleaned, err := json.Marshal(fields)
		if err != nil {
			return raw
		}
		var p StoragePaths
		if err := json.Unmarshal(cleaned, &p); err != nil {
			return raw
		}
		blob, err := json.Marshal(p)
		if err != nil {
			return raw
		}
		return blob
	case KeySecurityOptions:
		// A row written before vault_read_only was retired still carries it,
		// and one written before trusted_proxies existed has no such field.
		// Decoding into the current schema and re-marshalling drops the retired
		// key and materialises the empty proxy list, so the API never serves a
		// setting that no longer exists and never serves null where clients
		// expect an array. The stored row is left untouched.
		var p SecurityOptions
		if err := json.Unmarshal(raw, &p); err != nil {
			return raw
		}
		if p.TrustedProxies == nil {
			p.TrustedProxies = []string{}
		}
		blob, err := json.Marshal(p)
		if err != nil {
			return raw
		}
		return blob
	case KeyAudioOptions:
		// A legacy row without `rules` must serve an explicit empty list, so
		// Get/All/Export and the job path all agree that no transcode applies.
		var p AudioOptions
		if err := json.Unmarshal(raw, &p); err != nil {
			return raw
		}
		blob, err := json.Marshal(p)
		if err != nil {
			return raw
		}
		return blob
	case KeySyncStrategy:
		// A row written before 0.5.0 carries neither key, and a hand-edited
		// one may carry only some of them. Decoding into the current schema
		// resolves an absent list to the legacy balanced baseline and
		// re-marshalling serves a section that always has something to run. The
		// stored row is left untouched.
		var p StrategyOptions
		if err := json.Unmarshal(raw, &p); err != nil {
			return raw // a malformed legacy row keeps its raw bytes
		}
		blob, err := json.Marshal(p)
		if err != nil {
			return raw
		}
		return blob
	case KeyWatchOptions:
		// A row written before process_mode existed carries only the cadence.
		// Decoding into the current schema and materialising the settled
		// default lets Get/All/Export serve the complete section without
		// rewriting the stored row: the legacy install keeps scanning exactly
		// as before and reads Manual until the operator changes it.
		var p WatchOptions
		if err := json.Unmarshal(raw, &p); err != nil {
			return raw // a malformed legacy row keeps its raw bytes
		}
		if p.ProcessMode == "" {
			p.ProcessMode = WatchProcessManual
		}
		blob, err := json.Marshal(p)
		if err != nil {
			return raw
		}
		return blob
	default:
		return raw
	}
}

// serveArrOptions re-marshals one per-product options section through the
// current schema, materialising an absent toggle as true before it reaches the
// API. A malformed row keeps its raw bytes, like every other section.
func serveArrOptions(raw json.RawMessage, dst any) json.RawMessage {
	if err := json.Unmarshal(raw, dst); err != nil {
		return raw
	}
	blob, err := json.Marshal(dst)
	if err != nil {
		return raw
	}
	return blob
}

// languages.policy member names. The donor/target/reference spellings are the
// current payload; the two retired names survive only in the serveable
// translation, which reads them from a stored row and never writes them back.
const (
	policyKeyDonorLanguages     = "donor_languages"
	policyKeyTargetLanguages    = "target_languages"
	policyKeyReferenceLanguages = "reference_languages"
	legacyPolicyKeyTarget       = "target_import_languages"
	legacyPolicyKeyReference    = "extra_reference_languages"
	// retiredPolicyKeyCommentary was the commentary-exclusion toggle. Commentary
	// and untagged tracks are always refused, so the toggle read nothing and
	// left the payload. It is only ever read from a stored row.
	retiredPolicyKeyCommentary = "exclude_commentary"
	// retiredPolicyKeyExportMode selected "rule_based" or "all". Donor selection
	// is rule-based and no consumer ever read "all", so the knob left the
	// payload (ADR-0005). It is only ever read from a stored row.
	retiredPolicyKeyExportMode = "export_mode"
)

// defaultDonorLanguages is the donor group a fresh install ships. It is the
// base of the materialised donor set for a legacy row.
var defaultDonorLanguages = DefaultLanguagesPolicy().DonorLanguages

// translateLegacyLanguagesPolicy renames the retired members to their current
// names in place. A row carrying both spellings keeps the new one and drops the
// legacy one, so the retired name is never served again.
func translateLegacyLanguagesPolicy(fields map[string]json.RawMessage) {
	legacy := map[string]string{
		legacyPolicyKeyTarget:    policyKeyTargetLanguages,
		legacyPolicyKeyReference: policyKeyReferenceLanguages,
	}
	for name, raw := range fields {
		newName, ok := legacy[strings.ToLower(name)]
		if !ok {
			continue
		}
		if !hasPolicyKey(fields, newName) {
			fields[newName] = raw
		}
		delete(fields, name)
	}
}

// hasPolicyKey reports whether the raw section carries name. The lookup is
// case-insensitive because encoding/json matches object keys to struct tags
// that way, so "Donor_Languages" is just as known to the decoder.
func hasPolicyKey(fields map[string]json.RawMessage, name string) bool {
	_, ok := lookupPolicyKey(fields, name)
	return ok
}

func lookupPolicyKey(fields map[string]json.RawMessage, name string) (json.RawMessage, bool) {
	for key, raw := range fields {
		if strings.EqualFold(key, name) {
			return raw, true
		}
	}
	return nil, false
}

// materialisedDonorLanguages builds the donor group for a legacy row: the
// shipped donor defaults plus every concrete language (and `org`) the stored
// target/reference groups already name. Without it a legacy row's mapped
// target/reference set would violate the subset rule the moment it was saved;
// `all` is skipped because it is not a language the donor group may hold.
func materialisedDonorLanguages(fields map[string]json.RawMessage) []string {
	donor := append([]string(nil), defaultDonorLanguages...)
	seen := make(map[string]bool, len(donor))
	for _, code := range donor {
		seen[code] = true
	}
	add := func(raw string) {
		code, ok := normalisePolicyMember(raw)
		if !ok || code == langtoken.All {
			return
		}
		if seen[code] {
			return
		}
		seen[code] = true
		donor = append(donor, code)
	}
	for _, name := range []string{policyKeyTargetLanguages, policyKeyReferenceLanguages} {
		raw, ok := lookupPolicyKey(fields, name)
		if !ok {
			continue
		}
		var list []string
		if err := json.Unmarshal(raw, &list); err != nil {
			continue
		}
		for _, entry := range list {
			add(entry)
		}
	}
	return donor
}

// normalisePolicyMember canonicalises one configured language entry: a reserved
// token keeps its lowercase spelling, everything else is an ISO 639-1 code.
// It reports false for a spelling that resolves to nothing.
func normalisePolicyMember(raw string) (string, bool) {
	if tok, ok := langtoken.Token(raw); ok {
		return tok, true
	}
	return normaliseLanguage(raw)
}

// All returns every readable section, already stripped of non-section rows.
func (s *Store) All(ctx context.Context) (map[string]json.RawMessage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM settings`)
	if err != nil {
		return nil, fmt.Errorf("settings: list: %w", err)
	}
	defer rows.Close()

	out := make(map[string]json.RawMessage, len(knownKeys))
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, fmt.Errorf("settings: scan: %w", err)
		}
		if !isKnownKey(key) || IsSensitiveKey(key) {
			continue
		}
		served := serveable(key, value)
		if !json.Valid(served) {
			// Serve the bytes as stored: absence means "never configured", and a
			// corrupt row must not be mistaken for that. The settings read route
			// names the section instead of handing an encoder these bytes.
			slog.Warn("settings: stored section is not valid JSON", "key", key)
		}
		out[key] = served
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("settings: iterate: %w", err)
	}
	// A per-product options key with no row of its own is filled from the
	// retired arr.options row (same function Get uses). A new row always wins:
	// the seed is consulted only for a key the table does not carry.
	_ = rows.Close()
	for _, key := range []string{KeyArrRadarrOptions, KeyArrSonarrOptions} {
		if _, ok := out[key]; ok {
			continue
		}
		if seeded, ok := s.legacyArrOptionsSeed(ctx, key); ok {
			out[key] = seeded
		}
	}
	return out, nil
}

// Set validates raw against the section's schema and persists it.
//
// A languages.policy payload must already be the current shape: the retired
// target_import_languages / extra_reference_languages names are refused as
// unknown fields. Legacy rows are translated on read by serveable, and the HTTP
// PUT path writes through Apply, which holds the same new-shape-only contract.
func (s *Store) Set(ctx context.Context, key string, raw json.RawMessage) error {
	normalized, err := normalize(key, raw)
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, normalized, time.Now().UTC().Format("2006-01-02 15:04:05")); err != nil {
		return fmt.Errorf("settings: write %s: %w", key, err)
	}
	s.notifyWrite(key)
	return nil
}

// Apply validates every section in the payload before writing any of them, so a
// bad section cannot leave a half-applied update behind.
func (s *Store) Apply(ctx context.Context, updates map[string]json.RawMessage) error {
	keys := make([]string, 0, len(updates))
	for key := range updates {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	normalized := make(map[string]string, len(keys))
	for _, key := range keys {
		v, err := normalize(key, updates[key])
		if err != nil {
			return err
		}
		normalized[key] = v
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("settings: begin apply: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UTC().Format("2006-01-02 15:04:05")
	for _, key := range keys {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
			 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
			key, normalized[key], now); err != nil {
			return fmt.Errorf("settings: write %s: %w", key, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("settings: commit apply: %w", err)
	}
	s.notifyWrite(keys...)
	return nil
}

// Export is the sanitized configuration snapshot returned by
// GET /api/settings/export.
type Export struct {
	ExportedAt string                     `json:"exported_at"`
	Settings   map[string]json.RawMessage `json:"settings"`
}

// Export returns every non-sensitive row, with credential-looking fields masked.
// Rows whose key looks like a secret (auth.session_key, arr.api_key, .masterkey,
// password hashes, ...) are omitted entirely.
func (s *Store) Export(ctx context.Context) (Export, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM settings`)
	if err != nil {
		return Export{}, fmt.Errorf("settings: export: %w", err)
	}
	defer rows.Close()

	out := Export{
		ExportedAt: time.Now().UTC().Format(time.RFC3339),
		Settings:   map[string]json.RawMessage{},
	}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return Export{}, fmt.Errorf("settings: export scan: %w", err)
		}
		// Whitelist sections: an unknown (or future) row is not part of the
		// export contract, so it can never leak even under a benign-looking name.
		if !isKnownKey(key) || IsSensitiveKey(key) {
			continue
		}
		masked, err := maskFields(serveable(key, value))
		if err != nil {
			// A non-JSON legacy row must never leak verbatim; drop it.
			continue
		}
		out.Settings[key] = masked
	}
	if err := rows.Err(); err != nil {
		return Export{}, fmt.Errorf("settings: export iterate: %w", err)
	}
	return out, nil
}

// Errors returned by validation; API handlers map them to 400.
var (
	ErrUnknownKey   = errors.New("settings: unknown key")
	ErrProtectedKey = errors.New("settings: protected key")
	ErrInvalidKey   = errors.New("settings: invalid key")
	ErrInvalidValue = errors.New("settings: invalid value")
	// ErrWorkDirInVault reports a temp folder that is the vault root or a path
	// below it. A staged copy there would be reorganised by the next vault
	// pass, so the setting is refused instead of silently accepted.
	ErrWorkDirInVault = errors.New("settings: work_dir must not be the vault folder or inside it")
	// ErrStoreUnavailable reports a read against a Store that was never wired
	// to a database. A nil *Store satisfies every interface that embeds a Get
	// signature, so the typed-nil seam is stopped here instead of panicking in
	// whichever caller happened to reach it first.
	ErrStoreUnavailable = errors.New("settings: store is not configured")
)

var protectedKeys = map[string]struct{}{
	"auth.session_key":   {},
	"secrets.master_key": {},
}

var secretKeyPattern = regexp.MustCompile(`(?i)(secret|passw|api[-_.]?key|token|hash|master[-_.]?key|credential|private[-_.]?key|session[-_.]?key)`)

// IsSensitiveKey reports whether a settings row must never be served.
func IsSensitiveKey(key string) bool {
	if _, ok := protectedKeys[strings.ToLower(strings.TrimSpace(key))]; ok {
		return true
	}
	return secretKeyPattern.MatchString(key)
}

// IsProtectedKey reports whether writers may ever touch the key.
func IsProtectedKey(key string) bool { return IsSensitiveKey(key) }

func isKnownKey(key string) bool {
	for _, k := range knownKeys {
		if k == key {
			return true
		}
	}
	return false
}

// normaliseLanguage returns the canonical ISO 639-1 code for a configured
// language, accepting 639-1, 639-2/B, 639-2/T and the table's names, because an
// operator who types "pol" means pl and a bare "zzz" means nothing. Rejecting an
// unresolvable code is the only way that typo ever surfaces: it used to pass a
// shape check and then match no track.
func normaliseLanguage(raw string) (string, bool) {
	lang, ok := probe.ParseLanguage(raw)
	if !ok {
		return "", false
	}
	return lang.Code, true
}

// unknownLanguageError names the offending value and the accepted forms: a bare
// "not a language code" leaves the operator guessing which spellings work.
func unknownLanguageError(raw string) error {
	return fmt.Errorf("language %q is not recognised: use a code (pl, pol) or a language name (Polish)", raw)
}

// normalize validates a section payload and returns its canonical JSON.
func normalize(key string, raw json.RawMessage) (string, error) {
	// Reject padded keys instead of trimming: Set/Apply persist the key as given,
	// so " sync.defaults " would land as an orphan row All() never returns.
	if key == "" || key != strings.TrimSpace(key) {
		return "", fmt.Errorf("%w: %q must not be empty or padded with whitespace", ErrInvalidKey, key)
	}
	if IsProtectedKey(key) {
		return "", fmt.Errorf("%w: %s", ErrProtectedKey, key)
	}
	if !isKnownKey(key) {
		return "", fmt.Errorf("%w: %s", ErrUnknownKey, key)
	}
	if len(raw) == 0 {
		return "", fmt.Errorf("%w: %s: empty body", ErrInvalidValue, key)
	}
	// A JSON null token (or an array/scalar) decodes into a struct as a no-op,
	// which would persist an all-zero section: nulls must never reach a decoder.
	body := strings.TrimSpace(string(raw))
	if len(body) == 0 || body[0] != '{' {
		return "", fmt.Errorf("%w: %s: section payload must be a JSON object", ErrInvalidValue, key)
	}

	var (
		v   any
		err error
	)
	switch key {
	case KeyStoragePaths:
		var p StoragePaths
		err = strict(raw, &p)
		if err == nil {
			err = validateStorage(&p)
		}
		v = p
	case KeyLanguagesPolicy:
		var p LanguagesPolicy
		err = strict(raw, &p)
		if err == nil {
			err = validateLanguages(&p)
		}
		v = p
	case KeyTargetTagFilter:
		var p TargetTagFilter
		err = strict(raw, &p)
		if err == nil {
			err = validateTagFilter(&p)
		}
		v = p
	case KeySyncDefaults:
		var p SyncDefaults
		err = strict(raw, &p)
		if err == nil {
			err = validateSync(&p)
		}
		// "" is accepted by validateSync as "the compiled default", but it is
		// materialised here so the stored row never carries an empty mode: a
		// client that omits the field (or sends "") must not leave the DB with
		// a row every reader then has to interpret.
		if err == nil && p.AnalysisSource == "" {
			p.AnalysisSource = DefaultAnalysisSource
		}
		// Same contract for the named low-pass band: absent already resolved
		// in UnmarshalJSON, and a present "" becomes the shipped name here.
		if err == nil && p.LowpassFilter == "" {
			p.LowpassFilter = syncband.Default
		}
		v = p
	case KeySecurityOptions:
		var p SecurityOptions
		err = strict(raw, &p)
		if err == nil {
			err = validateSecurityOptions(&p)
		}
		v = p
	case KeyMuxOptions:
		var p MuxOptions
		err = strict(raw, &p)
		if err == nil {
			err = validateMuxOptions(&p)
		}
		v = p
	case KeyWatchOptions:
		var p WatchOptions
		err = strict(raw, &p)
		if err == nil && (p.ScanIntervalSec < 1 || p.ScanIntervalSec > 3600) {
			err = errors.New("scan_interval_sec must be 1..3600")
		}
		if err == nil && p.StabilityCheckIntervalSec < 4 {
			err = errors.New("stability_check_interval_sec must be >= 4")
		}
		if err == nil {
			err = validateWatchProcessMode(&p)
		}
		v = p
	case KeyArrRadarrOptions:
		var p ArrRadarrOptions
		err = strict(raw, &p)
		if err == nil {
			err = validateArrPollInterval(p.PollIntervalSec)
		}
		v = p
	case KeyArrSonarrOptions:
		var p ArrSonarrOptions
		err = strict(raw, &p)
		if err == nil {
			err = validateArrPollInterval(p.PollIntervalSec)
		}
		v = p
	case KeyArrConnections:
		var p ArrConnections
		err = strict(raw, &p)
		if err == nil {
			err = validateArrConnections(&p)
		}
		v = p
	case KeyAudioOptions:
		var p AudioOptions
		err = strict(raw, &p)
		if err == nil {
			err = transcode.ValidateOptions(&p)
		}
		v = p
	case KeySyncStrategy:
		var p StrategyOptions
		err = strict(raw, &p)
		if err == nil {
			err = validateStrategy(&p)
		}
		v = p
	case KeyVaultNaming:
		var p VaultNaming
		err = strict(raw, &p)
		if err == nil {
			err = validateVaultNaming(&p)
		}
		v = p
	case KeyVaultOptions:
		var p VaultOptions
		err = strict(raw, &p)
		v = p
	}
	if err != nil {
		return "", fmt.Errorf("%w: %s: %v", ErrInvalidValue, key, err)
	}
	blob, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("%w: %s: %v", ErrInvalidValue, key, err)
	}
	return string(blob), nil
}

// NormalizeSection validates one overridable section and returns its canonical
// JSON, exactly as a stored settings row would carry it. A job's session
// override is validated by the same code path as a saved setting, so a section
// accepted here is one the analysis can read back without a second schema.
func NormalizeSection(key string, raw json.RawMessage) (string, error) {
	return normalize(key, raw)
}

// DiffSection returns the leaf field paths (prefix key included) where override
// differs from automatic. Objects recurse so a piecewise block names its own
// field; arrays are leaves, because a checkpoint list is one decision. Equal
// sections return no paths, which is what drops a no-op override at creation.
func DiffSection(key string, override, automatic json.RawMessage) ([]string, error) {
	var have, want any
	if err := json.Unmarshal(override, &have); err != nil {
		return nil, fmt.Errorf("%s: override is not valid JSON: %w", key, err)
	}
	if err := json.Unmarshal(automatic, &want); err != nil {
		return nil, fmt.Errorf("%s: automatic section is not valid JSON: %w", key, err)
	}
	haveObj, ok := have.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: override must be a JSON object", key)
	}
	wantObj, ok := want.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: automatic section must be a JSON object", key)
	}
	var out []string
	diffFields(key, haveObj, wantObj, &out)
	return out, nil
}

// diffFields appends the differing leaf paths below prefix. Keys are visited in
// sorted order so the stored fields list is stable across runs.
func diffFields(prefix string, have, want map[string]any, out *[]string) {
	keys := make([]string, 0, len(have)+len(want))
	for k := range have {
		keys = append(keys, k)
	}
	for k := range want {
		if _, ok := have[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		h, haveOK := have[k]
		w, wantOK := want[k]
		path := prefix + "." + k
		hm, haveMap := h.(map[string]any)
		wm, wantMap := w.(map[string]any)
		// A nested object present on only one side is still a subtree: the
		// section's own encoder may omit the block entirely (Piecewise is
		// `omitzero`), so naming the parent would claim a field the operator
		// never set. Recurse with an empty map for the missing side so the
		// leaves are named.
		if wantMap && !haveOK {
			diffFields(path, map[string]any{}, wm, out)
			continue
		}
		if haveMap && !wantOK {
			diffFields(path, hm, map[string]any{}, out)
			continue
		}
		if !haveOK || !wantOK {
			*out = append(*out, path)
			continue
		}
		if haveMap && wantMap {
			diffFields(path, hm, wm, out)
			continue
		}
		if !reflect.DeepEqual(h, w) {
			*out = append(*out, path)
		}
	}
}

func strict(raw json.RawMessage, dst any) error {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data after JSON object")
	}
	return nil
}

func validateStorage(p *StoragePaths) error {
	for _, path := range []string{p.WatchDir, p.VaultDir, p.WorkDir, p.OutputDir} {
		if path != "" && !filepath.IsAbs(path) {
			return fmt.Errorf("path %q must be absolute", path)
		}
	}
	// ADR-0002: nothing is ever written into the Audio Vault. The mux worker
	// repeats this check on the EvalSymlinks-resolved paths; here a lexical
	// comparison catches the obvious misconfiguration at save time.
	if p.OutputDir != "" && p.VaultDir != "" {
		if pathWithin(filepath.Clean(p.VaultDir), filepath.Clean(p.OutputDir)) {
			return errors.New("output_dir must not be the vault folder or inside it")
		}
	}
	// The temp folder is written constantly while a job runs. Inside the vault
	// those staged copies would be reorganised by the next vault pass and the
	// job would read a path that no longer exists, so it is refused here too.
	if p.WorkDir != "" && p.VaultDir != "" {
		if err := CheckWorkDirOutsideVault(p.WorkDir, p.VaultDir); err != nil {
			return err
		}
	}
	// #513: the scanner reads watch_dir, so a separate-mode mux that writes
	// into it re-ingests dubarr's own output as a fresh source. The mux worker
	// re-checks output_dir against the watch tree on the EvalSymlinks-resolved
	// paths; this lexical comparison catches the obvious misconfiguration at
	// save time.
	if p.WatchDir != "" && p.OutputDir != "" {
		if pathWithin(filepath.Clean(p.WatchDir), filepath.Clean(p.OutputDir)) {
			return errors.New("storage.paths.output_dir must not be the watch folder or inside it (storage.paths.watch_dir)")
		}
	}
	// The temp folder is the same hazard: staged copies under watch_dir become
	// import candidates mid-job.
	if p.WatchDir != "" && p.WorkDir != "" {
		if pathWithin(filepath.Clean(p.WatchDir), filepath.Clean(p.WorkDir)) {
			return errors.New("storage.paths.work_dir must not be the watch folder or inside it (storage.paths.watch_dir)")
		}
	}
	return nil
}

// validateSecurityOptions canonicalises the trusted-proxy list and refuses a
// malformed entry. Storing the canonical form means a bare address saved once is
// served as /32, a CIDR is served in network form, and the same network cannot
// appear twice under different spellings.
func validateSecurityOptions(p *SecurityOptions) error {
	nets, err := ParseTrustedProxies(p.TrustedProxies)
	if err != nil {
		return err
	}
	canonical := make([]string, 0, len(nets))
	for _, n := range nets {
		canonical = append(canonical, n.String())
	}
	p.TrustedProxies = canonical
	return nil
}

// CheckWorkDirOutsideVault reports ErrWorkDirInVault when workDir is the vault
// root or a path below it. The comparison is lexical on cleaned paths, so a
// temp folder that does not exist yet is still checked; boot calls it before
// creating anything so a bad mount cannot stage files into the vault.
func CheckWorkDirOutsideVault(workDir, vaultDir string) error {
	workDir, vaultDir = strings.TrimSpace(workDir), strings.TrimSpace(vaultDir)
	if workDir == "" || vaultDir == "" {
		return nil
	}
	if pathWithin(filepath.Clean(vaultDir), filepath.Clean(workDir)) {
		return fmt.Errorf("%w: %s", ErrWorkDirInVault, workDir)
	}
	return nil
}

// pathWithin reports whether target is root or below it. Both paths must
// already be cleaned (and, where they exist, EvalSymlinks-resolved).
func pathWithin(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func validateMuxOptions(p *MuxOptions) error {
	// An absent or empty mode keeps the historical in-place behaviour.
	if p.OutputMode == "" {
		p.OutputMode = MuxOutputReplace
	}
	switch p.OutputMode {
	case MuxOutputReplace, MuxOutputSeparate:
	default:
		return fmt.Errorf(`output_mode must be %q or %q`, MuxOutputReplace, MuxOutputSeparate)
	}
	// An absent or empty posture keeps Manual: nothing is muxed behind the
	// operator's back unless they chose Automatic.
	if p.ProcessMode == "" {
		p.ProcessMode = MuxProcessManual
	}
	p.ProcessMode = strings.ToLower(strings.TrimSpace(p.ProcessMode))
	switch p.ProcessMode {
	case MuxProcessManual, MuxProcessAutomatic:
		return nil
	default:
		return fmt.Errorf(`process_mode must be %q or %q`, MuxProcessManual, MuxProcessAutomatic)
	}
}

// validateWatchProcessMode normalises an absent/empty process_mode to the
// settled default and rejects anything outside the two-value vocabulary. It is
// a preference validator, not a transition: no status is written and no queue
// row changes because of it.
func validateWatchProcessMode(p *WatchOptions) error {
	if p.ProcessMode == "" {
		p.ProcessMode = WatchProcessManual
	}
	p.ProcessMode = strings.ToLower(strings.TrimSpace(p.ProcessMode))
	switch p.ProcessMode {
	case WatchProcessManual, WatchProcessAutomatic:
		return nil
	default:
		return fmt.Errorf(`process_mode must be %q or %q`, WatchProcessManual, WatchProcessAutomatic)
	}
}

// validateLanguages normalises the three groups to canonical ISO 639-1 codes,
// de-duplicates them in place and enforces the group rules: target and
// reference are subsets of donor, `all` belongs to reference only, and `org` is
// accepted everywhere. The stored value is what every consumer compares
// against, so a "pol" that survives a save would never match a "pl" track.
func validateLanguages(p *LanguagesPolicy) error {
	var err error
	if p.DonorLanguages, err = normalisePolicyGroup(p.DonorLanguages, "Donor", false); err != nil {
		return err
	}
	if p.TargetLanguages, err = normalisePolicyGroup(p.TargetLanguages, "Target", false); err != nil {
		return err
	}
	if p.ReferenceLanguages, err = normalisePolicyGroup(p.ReferenceLanguages, "Reference", true); err != nil {
		return err
	}

	donor := make(map[string]bool, len(p.DonorLanguages))
	for _, code := range p.DonorLanguages {
		donor[code] = true
	}
	for _, code := range p.TargetLanguages {
		if !donor[code] {
			return fmt.Errorf(`target language %q is not in donor_languages; add %q to Donor languages or remove it from Target languages`, code, code)
		}
	}
	for _, code := range p.ReferenceLanguages {
		// `all` expands only to languages the donor actually has, so it is
		// exempt from the subset check.
		if code == langtoken.All {
			continue
		}
		if !donor[code] {
			return fmt.Errorf(`reference language %q is not in donor_languages; add %q to Donor languages or remove it from Reference languages`, code, code)
		}
	}
	return nil
}

// normalisePolicyGroup canonicalises and de-duplicates one languages.policy
// group, keeping the operator's order. allowAll admits the `all` token, which
// is meaningful only in reference_languages; label is the display name used in
// the rejection message.
func normalisePolicyGroup(entries []string, label string, allowAll bool) ([]string, error) {
	if entries == nil {
		return []string{}, nil
	}
	out := make([]string, 0, len(entries))
	seen := make(map[string]bool, len(entries))
	for _, raw := range entries {
		candidate := strings.TrimSpace(strings.ToLower(raw))
		if candidate == langtoken.All && !allowAll {
			return nil, fmt.Errorf("%s language %q is only meaningful in Reference languages", strings.ToLower(label), raw)
		}
		code, ok := normalisePolicyMember(raw)
		if !ok {
			return nil, unknownLanguageError(raw)
		}
		if seen[code] {
			continue
		}
		seen[code] = true
		out = append(out, code)
	}
	return out, nil
}

// CompileTagPattern compiles one filename- or arr-tag criterion exactly as the
// Processing Gate runs it (#155): the entry is trimmed the way the gate trims
// its lists, and — unless the criterion is case-sensitive — prefixed with
// "(?i)". Settings validation and the gate's matcher both call this function,
// so "valid on save" and "runnable by the gate" cannot drift apart.
func CompileTagPattern(pattern string, caseSensitive bool) (*regexp.Regexp, error) {
	expr := strings.TrimSpace(pattern)
	if !caseSensitive {
		expr = "(?i)" + expr
	}
	return regexp.Compile(expr)
}

// TagPatternError words a compile failure the same way everywhere: the
// criterion the operator typed the pattern into, the pattern itself and the
// engine's own message. The settings form and the queue card therefore show
// one sentence, and it names the thing to fix.
func TagPatternError(criterion, pattern string, err error) error {
	return fmt.Errorf("%s tag pattern %q is not a valid regular expression: %v", criterion, pattern, err)
}

func validateTagFilter(p *TargetTagFilter) error {
	if p.RequiredFilenameTags == nil {
		p.RequiredFilenameTags = []string{}
	}
	if p.ExcludedFilenameTags == nil {
		p.ExcludedFilenameTags = []string{}
	}
	// SourceMode is caught here as well as in UnmarshalJSON: Set/Apply accept a
	// decoded struct from any caller, so the check cannot live only in JSON.
	if p.SourceMode == "" {
		p.SourceMode = SourceModeFilename
	}
	p.SourceMode = strings.ToLower(strings.TrimSpace(p.SourceMode))
	switch p.SourceMode {
	case SourceModeFilename, SourceModeArr, SourceModeBoth:
	default:
		return fmt.Errorf(`source_mode must be %q, %q or %q`, SourceModeFilename, SourceModeArr, SourceModeBoth)
	}
	switch strings.ToUpper(p.TagMatchMode) {
	case "ALL", "ANY", "REGEX":
		p.TagMatchMode = strings.ToUpper(p.TagMatchMode)
	default:
		return errors.New(`tag_match_mode must be ALL, ANY or REGEX`)
	}
	// REGEX entries are patterns to the gate, so one the engine cannot compile
	// could never match anything: allowing it would store a filter that waits
	// forever with no explanation (#155). ANY/ALL entries are literal substrings
	// and are never compiled.
	//
	// The filename criterion always runs: the watch path and the queue classify
	// with FilenameOnly, which forces the filename source whatever source_mode
	// says. Hence the filename lists are always compiled. Arr criteria only run
	// when source_mode includes arr, so an inert arr entry on a filename-only
	// filter is a label and refusing an unrelated save over it would be wrong
	// (#162).
	if p.TagMatchMode == "REGEX" {
		type criterionList struct {
			criterion string
			items     []string
		}
		lists := []criterionList{
			{"filename", p.RequiredFilenameTags},
			{"filename", p.ExcludedFilenameTags},
		}
		if p.SourceMode != SourceModeFilename {
			lists = append(lists,
				criterionList{"arr", p.RequiredArrTags},
				criterionList{"arr", p.ExcludedArrTags},
			)
		}
		for _, list := range lists {
			for _, pattern := range list.items {
				if strings.TrimSpace(pattern) == "" {
					continue
				}
				if _, err := CompileTagPattern(pattern, p.TagCaseSensitive); err != nil {
					return TagPatternError(list.criterion, pattern, err)
				}
			}
		}
	}
	if p.RequiredArrTags == nil {
		p.RequiredArrTags = []string{}
	}
	if p.ExcludedArrTags == nil {
		p.ExcludedArrTags = []string{}
	}
	for _, list := range []struct {
		name  string
		items []string
	}{
		{"required_arr_tags", p.RequiredArrTags},
		{"excluded_arr_tags", p.ExcludedArrTags},
	} {
		for i := range list.items {
			label := strings.TrimSpace(list.items[i])
			if label == "" {
				return fmt.Errorf("%s entries must not be empty", list.name)
			}
			// Reference-language tokens (org/all) belong to languages.policy;
			// they are not arr tag labels and would silently never match.
			if langtoken.IsReserved(label) {
				return fmt.Errorf("%s entry %q is a reference-language token, not an arr tag label", list.name, label)
			}
			list.items[i] = label
		}
	}
	if p.RootFolderPaths == nil {
		p.RootFolderPaths = []string{}
	}
	roots := make([]string, 0, len(p.RootFolderPaths))
	seenRoots := make(map[string]bool, len(p.RootFolderPaths))
	for _, raw := range p.RootFolderPaths {
		root, err := canonicalRootFolderPath(raw)
		if err != nil {
			return err
		}
		if seenRoots[root] {
			continue
		}
		seenRoots[root] = true
		roots = append(roots, root)
	}
	p.RootFolderPaths = roots
	// An enforced gate may legitimately have no criterion at all: ADR-0012
	// ships exactly that, and the gate treats an empty criterion as no-op.
	return nil
}

// canonicalRootFolderPath confines a configured root folder to a canonical
// absolute path. Radarr/Sonarr report absolute paths, so a relative or
// traversal-shaped entry can never match a cached root and is rejected instead
// of silently disabling the root criterion.
func canonicalRootFolderPath(raw string) (string, error) {
	path := strings.TrimSpace(raw)
	if path == "" {
		return "", errors.New("root_folder_paths entries must not be empty")
	}
	if strings.ContainsRune(path, 0) {
		return "", fmt.Errorf("root folder path %q contains a NUL byte", raw)
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("root folder path %q must be absolute", raw)
	}
	return filepath.Clean(path), nil
}

// validateArrPollInterval is the bound both per-product options sections share.
func validateArrPollInterval(sec int) error {
	if sec < 30 || sec > 86400 {
		return errors.New("poll_interval_sec must be 30..86400")
	}
	return nil
}

func validateArrConnections(p *ArrConnections) error {
	if p.Instances == nil {
		p.Instances = []ArrConnection{}
	}
	seen := make(map[string]bool, len(p.Instances))
	for i := range p.Instances {
		inst := &p.Instances[i]
		inst.Kind = strings.ToLower(strings.TrimSpace(inst.Kind))
		switch inst.Kind {
		case "radarr", "sonarr":
		default:
			return fmt.Errorf("instance %d: kind must be radarr or sonarr", i)
		}
		if seen[inst.Kind] {
			return fmt.Errorf("instance %d: duplicate kind %q", i, inst.Kind)
		}
		seen[inst.Kind] = true
		inst.BaseURL = strings.TrimSpace(inst.BaseURL)
		u, err := url.Parse(inst.BaseURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("instance %d: base_url must be an absolute http(s) URL", i)
		}
		inst.BaseURL = strings.TrimRight(inst.BaseURL, "/")
	}
	return nil
}

// validateVaultNaming is the one gate a naming pattern must pass, and it is the
// same gate every other invalid setting passes: a pattern that fails
// naming.Validate is refused here, with the section and field named, and the
// stored row is left untouched.
//
// Trimming is the only rewriting performed. The two patterns must be present
// and render something; the folder is not derived from a template any more.
func validateVaultNaming(p *VaultNaming) error {
	p.MovieTemplate = strings.TrimSpace(p.MovieTemplate)
	p.EpisodeTemplate = strings.TrimSpace(p.EpisodeTemplate)

	if err := naming.Validate(p.MovieTemplate); err != nil {
		return fmt.Errorf("movie_template: %w", err)
	}
	if err := naming.Validate(p.EpisodeTemplate); err != nil {
		return fmt.Errorf("episode_template: %w", err)
	}
	return nil
}

func validateSync(p *SyncDefaults) error {
	if p.MaxOffsetSec < 1 || p.MaxOffsetSec > 3600 {
		return errors.New("max_offset_sec must be 1..3600")
	}
	// The checkpoint list is the analyser's domain, not a second opinion:
	// settings accepts exactly what analyze.Config.validate accepts, so a
	// save can never store a list that fails the job that reads it.
	if err := analyze.ValidateCheckpointPositions(p.CheckpointPositionsPct); err != nil {
		return fmt.Errorf("checkpoint_positions_pct: %w", err)
	}
	// Preview positions are a different policy (the Sync Studio slices): they
	// stay 0..100 and only need to be non-empty.
	if len(p.PreviewPositionsPct) == 0 {
		return errors.New("preview positions must not be empty")
	}
	for _, pos := range p.PreviewPositionsPct {
		if pos < 0 || pos > 100 {
			return fmt.Errorf("position %d must be 0..100", pos)
		}
	}
	if p.CheckpointWindowSec < 1 || p.CheckpointWindowSec > 600 {
		return errors.New("checkpoint_window_sec must be 1..600")
	}
	// A present 0 is rejected rather than read as "absent": UnmarshalJSON only
	// defaults a value the row does not carry, and an operator who typed 0 must
	// be told it is out of range instead of silently getting 1.
	if p.ParallelCheckpoints < 1 || p.ParallelCheckpoints > analyze.MaxParallelCheckpoints {
		return fmt.Errorf("parallel_checkpoints must be 1..%d", analyze.MaxParallelCheckpoints)
	}
	// "" is the compiled default, not an error: a legacy row that reaches here
	// without the key (absent resolves in UnmarshalJSON) or a client that sends
	// an empty mode keeps working. Everything else must be one of the two
	// values, and case is NOT normalised: "Windows" is a typo the operator has
	// to fix, because silently lowercasing it would hide a broken client.
	switch p.AnalysisSource {
	case "", analyze.AnalysisSourceWindows, analyze.AnalysisSourceFull:
	default:
		return errors.New("analysis_source must be windows or full")
	}
	// The low-pass band has the same boundary: "" is the compiled default and
	// normalize materialises it. Every other value must be an exact name from
	// the syncband allowlist; raw ffmpeg text and a differently-cased name are
	// refused with the allowed set, not passed to a decode.
	if p.LowpassFilter != "" {
		if _, ok := syncband.Expr(p.LowpassFilter); !ok {
			return fmt.Errorf("lowpass_filter must be one of %s", strings.Join(syncband.Names(), ", "))
		}
	}
	return nil
}

// Preset is the one place a preset's contents exist. The server never expands a
// preset into a section at run time and the UI must not either: both read it
// from here, and a settings test asserts the SPA's
// DEFAULT_SETTINGS['sync.strategy'] is this value, so the two cannot drift.
//
// It returns the *whole* section — techniques and the piecewise block — because
// a preset is one statement about the job. Keeping the two halves in separate
// functions is what would let a preset mean two different things in two places,
// which is why this replaced PresetTechniques rather than sitting beside it.
//
// Only `maximum_accuracy` switches segmentation on (#329), and it does so
// because it is the section [Defaults] and [Store.Seed] ship on a fresh
// install: a new database samples the whole film and reports segments instead
// of publishing one compromise offset over a re-cut dub. Piecewise is the one
// setting that changes what a job *does* to the operator's dub copy — a re-cut
// file encoded once, instead of a mux with an offset — so `fast` and `balanced`
// leave it off: picking either of them must stop the re-encode, and a section
// that enables it while claiming one of those labels is `custom`. The canonical
// rule is unchanged: a stored `maximum_accuracy` with the block off no longer
// matches this preset, so it keeps running its old plan until the operator
// saves, and that save is stored `custom` rather than redefined under them.
//
// `custom` has no canonical section — it is what every other section is called —
// and returns the zero Strategy.
//
// `balanced` is the analyzer's zero-value section and the previous release's
// default; `maximum_accuracy` is the section [Defaults] and [Store.Seed] ship on
// a fresh install. Neither implies the other: an old or unconfigured database
// still reads `balanced`.
//
// D4a: `fast` keeps the waveform matcher and spends fewer checkpoints instead
// (3 rather than 6, a sync.defaults decision), so its list is `balanced`'s.
// MFCC is never a first or only preset step: its hop error is only acceptable as
// the second opinion `maximum_accuracy` runs where the waveform answer was weak.
//
// The σ gate is per technique. The waveform entry is gated by it — 5σ is the
// shipped "a human should look" line on the sample correlator's curve. The
// `maximum_accuracy` mfcc entry is not: its z lives on a different curve (a few
// thousand overlapping hop lags against ~8·10⁴ near-independent samples), so a
// correct answer scores 5.3 where the waveform scores 21-28 on the same pair and
// the 8σ band refused the answers MFCC exists for. That entry carries
// `min_match_z: 0` and is judged on quality alone; the z is still recorded in
// the attempt, as a diagnostic.
func Preset(name string) analyze.Strategy {
	switch name {
	case analyze.PresetFast:
		return Preset(analyze.PresetBalanced)
	case analyze.PresetBalanced:
		// A copy: the caller may edit the section it gets back (the editor
		// does), and the balanced section must not change with it. It stays the
		// analyzer's zero value and the previous release's default, not the
		// section a fresh install is seeded with.
		balanced := analyze.DefaultStrategy()
		balanced.Techniques = append([]analyze.Technique(nil), balanced.Techniques...)
		return balanced
	case analyze.PresetMaximumAccuracy:
		// Segmentation on: this is the shipped fresh-install section, and the
		// canonical rule above makes the block part of the preset, not an
		// unrelated default the operator has to discover.
		piecewise := analyze.DefaultPiecewisePolicy()
		piecewise.Enabled = true
		return analyze.Strategy{
			Preset: analyze.PresetMaximumAccuracy,
			Techniques: []analyze.Technique{
				{
					ID:            analyze.TechniqueWaveform,
					Enabled:       true,
					When:          analyze.WhenAlways,
					MinConfidence: analyze.LowQualityThreshold,
					MinMatchZ:     analyze.DefaultThresholds.MatchZMaybe,
					ZGate:         true,
				},
				{
					// A second opinion only where the waveform answer was weak:
					// every checkpoint would pay a decode for no gain.
					ID:            analyze.TechniqueMFCC,
					Enabled:       true,
					When:          analyze.WhenBelowConfidence,
					MinConfidence: 0.15,
					MinMatchZ:     0,
					ZGate:         false,
				},
			},
			// On, at the documented numbers: the shipped default samples the
			// whole film and reports segments. `fast` and `balanced` keep it
			// off (see above).
			Piecewise: piecewise,
		}
	default:
		return analyze.Strategy{}
	}
}

// validateStrategy enforces the #82 table and the #84 piecewise ranges on the
// way in, and stores the preset name the section actually is.
//
// The label is only believed where it matches its own canonical section: a
// client that posts preset "maximum accuracy" with the balanced list — or with
// segmentation switched off — gets "custom" stored, never "balanced", and a
// hand-edited section is "custom" too. Only an unknown label and an unsound
// section are errors.
//
// The piecewise numbers are materialised before validation, so an absent block
// is stored as the documented defaults (off, 45/60/250/120/12) rather than as
// zeros the UI would have to guess at.
func validateStrategy(p *StrategyOptions) error {
	s := analyze.Strategy(*p)
	s.Piecewise = s.Piecewise.Normalised()
	s.Preset = resolvePreset(s)
	if err := s.Validate(); err != nil {
		return fmt.Errorf("%s: %w", KeySyncStrategy, err)
	}
	*p = StrategyOptions(s)
	return nil
}

// resolvePreset answers "which name is this section?".
//
// A known label whose section is that label's own canonical section is kept —
// `fast` and `balanced` share a section, so the label is the only thing that
// tells them apart, and it is what the operator picked. A known label whose
// section differs is `custom`: an edited preset is never silently promoted to a
// different preset, even when the edit happens to reproduce that preset's
// section. An empty label is derived from the section (balanced, then
// maximum_accuracy), and an unknown label is passed through untouched so
// [analyze.Strategy.Validate] rejects it instead of quietly renaming the
// operator's choice.
func resolvePreset(s analyze.Strategy) string {
	switch s.Preset {
	case analyze.PresetFast, analyze.PresetBalanced, analyze.PresetMaximumAccuracy:
		if sameStrategy(s, Preset(s.Preset)) {
			return s.Preset
		}
		return analyze.PresetCustom
	case analyze.PresetCustom:
		return analyze.PresetCustom
	case "":
	default:
		return s.Preset
	}
	for _, name := range []string{analyze.PresetBalanced, analyze.PresetMaximumAccuracy} {
		if sameStrategy(s, Preset(name)) {
			return name
		}
	}
	return analyze.PresetCustom
}

// sameStrategy compares two sections field by field, ignoring the label itself.
// Both sides come from the same JSON schema, so exact equality is the right
// test: a threshold the operator changed by one thousandth is a different
// strategy, and a segmentation knob that differs is a different preset.
func sameStrategy(a, b analyze.Strategy) bool {
	return sameTechniques(a.Techniques, b.Techniques) && a.Piecewise == b.Piecewise
}

// sameTechniques compares two lists element for element. Both sides come from
// the same JSON schema, so exact equality is the right test: a threshold the
// operator changed by one thousandth is a different strategy.
func sameTechniques(a, b []analyze.Technique) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// maskFields walks a JSON value and replaces the value of any
// credential-looking field with a masked placeholder, so an operator-supplied
// export cannot carry an embedded secret even inside a known section.
func maskFields(raw json.RawMessage) (json.RawMessage, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	masked := maskValue("", v)
	blob, err := json.Marshal(masked)
	if err != nil {
		return nil, err
	}
	return blob, nil
}

func maskValue(key string, v any) any {
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, child := range val {
			out[k] = maskValue(k, child)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, child := range val {
			out[i] = maskValue(key, child)
		}
		return out
	case string:
		if key != "" && secretKeyPattern.MatchString(key) && val != "" {
			return Mask(val)
		}
		return val
	default:
		return v
	}
}

// Mask renders a credential as a display-only placeholder, delegating to
// internal/secrets so exported values match the rest of the appliance.
func Mask(secret string) string { return secrets.Mask(secret) }
