package donor

import (
	"reflect"
	"testing"

	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
)

// policy is the shipped three-group policy; individual cases override the parts
// they exercise.
func policy() settings.LanguagesPolicy {
	return settings.LanguagesPolicy{
		DonorLanguages:     []string{"pl", "en", "org"},
		TargetLanguages:    []string{"pl", "org"},
		ReferenceLanguages: []string{"en", "org"},
		ExportMode:         "rule_based",
	}
}

// track builds a realistic probed track: the raw tag is the ISO 639-2/B form
// ffprobe usually reports, the normalised field is present, and "" is an
// untagged stream.
func track(index int, lang string, channels, bitrate int) probe.AudioTrack {
	return probe.AudioTrack{
		Index:         index,
		Language:      probe.ISO639_2B(lang),
		LanguageISO1:  probe.ISO639_1(lang),
		Channels:      channels,
		BitrateBPS:    bitrate,
		ChannelLayout: "5.1",
	}
}

type trackWant struct {
	lang      string
	wanted    bool
	mux       bool
	reuse     int64
	reason    Reason
	targetHas bool
	vaultHas  bool
}

func checkDecisions(t *testing.T, got []TrackDecision, want []trackWant) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("decisions = %d, want %d", len(got), len(want))
	}
	for i, w := range want {
		g := got[i]
		if g.Language != w.lang || g.Wanted != w.wanted || g.Mux != w.mux || g.ReuseVaultTrackID != w.reuse ||
			g.Reason != w.reason || g.TargetHas != w.targetHas || g.VaultHas != w.vaultHas {
			t.Errorf("decision %d (stream %d) = {lang:%q wanted:%v mux:%v reuse:%d reason:%q target_has:%v vault_has:%v}, want {lang:%q wanted:%v mux:%v reuse:%d reason:%q target_has:%v vault_has:%v}",
				i, g.Track.Index, g.Language, g.Wanted, g.Mux, g.ReuseVaultTrackID, g.Reason, g.TargetHas, g.VaultHas,
				w.lang, w.wanted, w.mux, w.reuse, w.reason, w.targetHas, w.vaultHas)
		}
	}
}

func TestDecide(t *testing.T) {
	tests := []struct {
		name        string
		tracks      []probe.AudioTrack
		policy      settings.LanguagesPolicy
		original    string
		targetLangs []string
		targetKnown bool
		vault       map[string]int64
		want        []trackWant
	}{
		{
			name:        "target and vault both lack: extract and mux",
			tracks:      []probe.AudioTrack{track(1, "pl", 6, 640_000)},
			policy:      policy(),
			original:    "pl",
			targetLangs: []string{"en"},
			targetKnown: true,
			want: []trackWant{
				{lang: "pl", wanted: true, mux: true, reason: ReasonWantedTargetAndVault},
			},
		},
		{
			name:        "target has it, vault lacks: archive only",
			tracks:      []probe.AudioTrack{track(1, "pl", 6, 640_000)},
			policy:      policy(),
			original:    "pl",
			targetLangs: []string{"pl", "en"},
			targetKnown: true,
			want: []trackWant{
				{lang: "pl", wanted: true, mux: false, reason: ReasonWantedVaultOnly, targetHas: true},
			},
		},
		{
			name:        "target lacks it, vault has it: reuse and mux",
			tracks:      []probe.AudioTrack{track(1, "pl", 6, 640_000)},
			policy:      policy(),
			original:    "pl",
			targetLangs: []string{"en"},
			targetKnown: true,
			vault:       map[string]int64{"pl": 42},
			want: []trackWant{
				{lang: "pl", wanted: true, mux: true, reuse: 42, reason: ReasonWantedTargetOnly, vaultHas: true},
			},
		},
		{
			name:        "target and vault have it: not wanted",
			tracks:      []probe.AudioTrack{track(1, "pl", 6, 640_000)},
			policy:      policy(),
			original:    "pl",
			targetLangs: []string{"pl"},
			targetKnown: true,
			vault:       map[string]int64{"pl": 7},
			want: []trackWant{
				{lang: "pl", reason: ReasonTargetAndVaultHaveIt, targetHas: true, vaultHas: true},
			},
		},
		{
			name:        "outside target languages but already in vault: not wanted",
			tracks:      []probe.AudioTrack{track(1, "en", 2, 192_000)},
			policy:      policy(),
			original:    "pl",
			targetLangs: []string{"pl"},
			targetKnown: true,
			vault:       map[string]int64{"en": 9},
			want: []trackWant{
				{lang: "en", reason: ReasonAlreadyInVaultNotTarget, vaultHas: true},
			},
		},
		{
			name:        "outside target languages and absent from vault: archive only",
			tracks:      []probe.AudioTrack{track(1, "en", 2, 192_000)},
			policy:      policy(),
			original:    "pl",
			targetLangs: []string{"pl"},
			targetKnown: true,
			want: []trackWant{
				{lang: "en", wanted: true, mux: false, reason: ReasonWantedVaultOnly},
			},
		},
		{
			name:        "language outside the donor group: never wanted",
			tracks:      []probe.AudioTrack{track(1, "ja", 2, 192_000)},
			policy:      policy(),
			original:    "pl",
			targetLangs: []string{"ja"},
			targetKnown: true,
			want: []trackWant{
				{lang: "ja", reason: ReasonNotInDonorLanguages},
			},
		},
		{
			name: "commentary and untagged tracks are never wanted",
			tracks: []probe.AudioTrack{
				{Index: 1, Language: "pol", LanguageISO1: "pl", Channels: 2, Title: "Director's commentary"},
				track(2, "", 2, 192_000),
			},
			policy:      policy(),
			original:    "pl",
			targetLangs: []string{"pl"},
			targetKnown: true,
			want: []trackWant{
				{lang: "pl", reason: ReasonCommentary},
				{lang: "", reason: ReasonUntagged},
			},
		},
		{
			name: "commentary disposition wins over a wanted language",
			tracks: []probe.AudioTrack{
				{Index: 1, Language: "pol", LanguageISO1: "pl", Channels: 6, Disposition: probe.Disposition{Comment: true}},
			},
			policy:      policy(),
			original:    "pl",
			targetLangs: []string{"en"},
			targetKnown: true,
			want: []trackWant{
				{lang: "pl", reason: ReasonCommentary},
			},
		},
		{
			name: "duplicate language keeps the most channels",
			tracks: []probe.AudioTrack{
				track(1, "pl", 2, 640_000),
				track(2, "pl", 6, 192_000),
			},
			policy:      policy(),
			original:    "pl",
			targetLangs: []string{"en"},
			targetKnown: true,
			want: []trackWant{
				{lang: "pl", reason: ReasonDuplicateLanguage},
				{lang: "pl", wanted: true, mux: true, reason: ReasonWantedTargetAndVault},
			},
		},
		{
			name: "duplicate language tie on channels breaks on bitrate",
			tracks: []probe.AudioTrack{
				track(1, "pl", 2, 384_000),
				track(2, "pl", 2, 640_000),
			},
			policy:      policy(),
			original:    "pl",
			targetLangs: []string{"en"},
			targetKnown: true,
			want: []trackWant{
				{lang: "pl", reason: ReasonDuplicateLanguage},
				{lang: "pl", wanted: true, mux: true, reason: ReasonWantedTargetAndVault},
			},
		},
		{
			name: "duplicate language tie breaks on the lower stream index",
			tracks: []probe.AudioTrack{
				track(3, "pl", 2, 640_000),
				track(1, "pl", 2, 640_000),
			},
			policy:      policy(),
			original:    "pl",
			targetLangs: []string{"en"},
			targetKnown: true,
			want: []trackWant{
				{lang: "pl", reason: ReasonDuplicateLanguage},
				{lang: "pl", wanted: true, mux: true, reason: ReasonWantedTargetAndVault},
			},
		},
		{
			name:        "org expands to the arr original",
			tracks:      []probe.AudioTrack{track(1, "ja", 6, 640_000)},
			policy:      settings.LanguagesPolicy{DonorLanguages: []string{"org"}, TargetLanguages: []string{"org"}},
			original:    "Japanese",
			targetLangs: []string{"pl"},
			targetKnown: true,
			want: []trackWant{
				{lang: "ja", wanted: true, mux: true, reason: ReasonWantedTargetAndVault},
			},
		},
		{
			name:        "org without an arr original matches nothing",
			tracks:      []probe.AudioTrack{track(1, "ja", 6, 640_000)},
			policy:      settings.LanguagesPolicy{DonorLanguages: []string{"org"}, TargetLanguages: []string{"org"}},
			original:    "",
			targetLangs: []string{"ja"},
			targetKnown: true,
			want: []trackWant{
				{lang: "ja", reason: ReasonNotInDonorLanguages},
			},
		},
		{
			name:        "all is not a donor language",
			tracks:      []probe.AudioTrack{track(1, "pl", 2, 192_000)},
			policy:      settings.LanguagesPolicy{DonorLanguages: []string{"all"}, TargetLanguages: []string{}},
			original:    "pl",
			targetLangs: []string{"pl"},
			targetKnown: true,
			want: []trackWant{
				{lang: "pl", reason: ReasonNotInDonorLanguages},
			},
		},
		{
			name:        "unknown target languages assume the target lacks everything",
			tracks:      []probe.AudioTrack{track(1, "pl", 6, 640_000)},
			policy:      policy(),
			original:    "pl",
			targetLangs: nil,
			targetKnown: false,
			want: []trackWant{
				{lang: "pl", wanted: true, mux: true, reason: ReasonWantedTargetAndVault},
			},
		},
		{
			name:        "unknown target languages still respect target_languages membership",
			tracks:      []probe.AudioTrack{track(1, "en", 2, 192_000)},
			policy:      policy(),
			original:    "pl",
			targetLangs: nil,
			targetKnown: false,
			want: []trackWant{
				{lang: "en", wanted: true, mux: false, reason: ReasonWantedVaultOnly},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Decide(tt.tracks, tt.policy, tt.original, tt.targetLangs, tt.targetKnown, tt.vault)
			checkDecisions(t, got, tt.want)
		})
	}
}

// TestDecideWithAssignmentNamesAnUntaggedTrack: an operator's language is the
// track's language for the whole decision, so an untagged AC3 stream takes part
// in the set difference exactly like a tagged one.
func TestDecideWithAssignmentNamesAnUntaggedTrack(t *testing.T) {
	tracks := []probe.AudioTrack{
		{Index: 1, Codec: "ac3", Language: "und", Channels: 2},
	}
	got := DecideWithAssignment(tracks, map[int]string{1: "pl"}, policy(), "pl", []string{"en"}, true, nil)
	checkDecisions(t, got, []trackWant{
		{lang: "pl", wanted: true, mux: true, reason: ReasonWantedTargetAndVault},
	})
}

// TestDecideWithAssignment pins that the assignment is a relabel only: every
// verdict downstream is the shared one, so a language outside donor_languages,
// a duplicate, and an already-held vault language come out exactly as they would
// for a probed track. An index with no entry keeps the probed language.
func TestDecideWithAssignment(t *testing.T) {
	tests := []struct {
		name        string
		tracks      []probe.AudioTrack
		assigned    map[int]string
		policy      settings.LanguagesPolicy
		original    string
		targetLangs []string
		targetKnown bool
		vault       map[string]int64
		want        []trackWant
	}{
		{
			name:        "assignment outside donor_languages is never wanted",
			tracks:      []probe.AudioTrack{{Index: 1, Codec: "ac3", Language: "und", Channels: 2}},
			assigned:    map[int]string{1: "ja"},
			policy:      policy(),
			original:    "pl",
			targetLangs: []string{"ja"},
			targetKnown: true,
			want: []trackWant{
				{lang: "ja", reason: ReasonNotInDonorLanguages},
			},
		},
		{
			name: "two tracks assigned one language keep the better one",
			tracks: []probe.AudioTrack{
				track(1, "en", 6, 640_000),
				track(2, "pl", 2, 192_000),
			},
			assigned:    map[int]string{1: "pl"},
			policy:      policy(),
			original:    "pl",
			targetLangs: []string{"en"},
			targetKnown: true,
			want: []trackWant{
				{lang: "pl", wanted: true, mux: true, reason: ReasonWantedTargetAndVault},
				{lang: "pl", reason: ReasonDuplicateLanguage},
			},
		},
		{
			name:        "assigned language the vault holds is reused, not extracted",
			tracks:      []probe.AudioTrack{{Index: 1, Codec: "ac3", Language: "und", Channels: 2}},
			assigned:    map[int]string{1: "pl"},
			policy:      policy(),
			original:    "pl",
			targetLangs: []string{"en"},
			targetKnown: true,
			vault:       map[string]int64{"pl": 42},
			want: []trackWant{
				{lang: "pl", wanted: true, mux: true, reuse: 42, reason: ReasonWantedTargetOnly, vaultHas: true},
			},
		},
		{
			name:        "assigned language the target has is archived only",
			tracks:      []probe.AudioTrack{{Index: 1, Codec: "ac3", Language: "und", Channels: 2}},
			assigned:    map[int]string{1: "pl"},
			policy:      policy(),
			original:    "pl",
			targetLangs: []string{"pl"},
			targetKnown: true,
			want: []trackWant{
				{lang: "pl", wanted: true, mux: false, reason: ReasonWantedVaultOnly, targetHas: true},
			},
		},
		{
			name:        "an assignment for another stream leaves the track as probed",
			tracks:      []probe.AudioTrack{{Index: 1, Codec: "ac3", Language: "und", Channels: 2}},
			assigned:    map[int]string{9: "pl"},
			policy:      policy(),
			original:    "pl",
			targetLangs: []string{"pl"},
			targetKnown: true,
			want: []trackWant{
				{lang: "", reason: ReasonUntagged},
			},
		},
		{
			name:        "an unresolvable assignment leaves the track untagged",
			tracks:      []probe.AudioTrack{{Index: 1, Codec: "ac3", Language: "und", Channels: 2}},
			assigned:    map[int]string{1: "zz"},
			policy:      policy(),
			original:    "pl",
			targetLangs: []string{"en"},
			targetKnown: true,
			want: []trackWant{
				{lang: "", reason: ReasonUntagged},
			},
		},
		{
			name:        "an assignment by language name resolves to the canonical code",
			tracks:      []probe.AudioTrack{{Index: 1, Codec: "ac3", Language: "und", Channels: 2}},
			assigned:    map[int]string{1: "Polish"},
			policy:      policy(),
			original:    "pl",
			targetLangs: []string{"en"},
			targetKnown: true,
			want: []trackWant{
				{lang: "pl", wanted: true, mux: true, reason: ReasonWantedTargetAndVault},
			},
		},
		{
			name:        "an assignment by ISO 639-2/B code resolves to the canonical code",
			tracks:      []probe.AudioTrack{{Index: 1, Codec: "ac3", Language: "und", Channels: 2}},
			assigned:    map[int]string{1: "pol"},
			policy:      policy(),
			original:    "pl",
			targetLangs: []string{"en"},
			targetKnown: true,
			want: []trackWant{
				{lang: "pl", wanted: true, mux: true, reason: ReasonWantedTargetAndVault},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := DecideWithAssignment(tt.tracks, tt.assigned, tt.policy, tt.original, tt.targetLangs, tt.targetKnown, tt.vault)
			checkDecisions(t, got, tt.want)
		})
	}
}

// TestDecideAssignsTrackRole pins the ingest role (ADR-0031): a language in
// target_languages is archival and keeps the byte copy; a language reachable
// only as a reference language is reference. A shared language is archival (the
// stronger role wins), `org` expands to the arr original and `all` means every
// admitted non-target donor language. A decision outside the set difference
// keeps the zero role, which Effective maps to archival, and a Mux decision is
// always archival.
func TestDecideAssignsTrackRole(t *testing.T) {
	tests := []struct {
		name        string
		tracks      []probe.AudioTrack
		policy      settings.LanguagesPolicy
		original    string
		targetLangs []string
		targetKnown bool
		vault       map[string]int64
		want        []store.TrackRole
	}{
		{
			name:        "target language is archival",
			tracks:      []probe.AudioTrack{track(1, "pl", 6, 640_000)},
			policy:      settings.LanguagesPolicy{DonorLanguages: []string{"pl"}, TargetLanguages: []string{"pl"}, ReferenceLanguages: []string{"en"}},
			original:    "pl",
			targetLangs: []string{"en"},
			targetKnown: true,
			want:        []store.TrackRole{store.TrackRoleArchival},
		},
		{
			name:        "reference-only language is reference",
			tracks:      []probe.AudioTrack{track(1, "en", 2, 192_000)},
			policy:      settings.LanguagesPolicy{DonorLanguages: []string{"pl", "en"}, TargetLanguages: []string{"pl"}, ReferenceLanguages: []string{"en"}},
			original:    "pl",
			targetLangs: []string{"pl"},
			targetKnown: true,
			want:        []store.TrackRole{store.TrackRoleReference},
		},
		{
			name:        "shared language is archival",
			tracks:      []probe.AudioTrack{track(1, "en", 2, 192_000)},
			policy:      settings.LanguagesPolicy{DonorLanguages: []string{"en"}, TargetLanguages: []string{"en"}, ReferenceLanguages: []string{"en"}},
			original:    "pl",
			targetLangs: []string{"pl"},
			targetKnown: true,
			want:        []store.TrackRole{store.TrackRoleArchival},
		},
		{
			name:        "org in references only is reference",
			tracks:      []probe.AudioTrack{track(1, "ja", 6, 640_000)},
			policy:      settings.LanguagesPolicy{DonorLanguages: []string{"org"}, ReferenceLanguages: []string{"org"}},
			original:    "ja",
			targetLangs: []string{"pl"},
			targetKnown: true,
			want:        []store.TrackRole{store.TrackRoleReference},
		},
		{
			name:        "org in targets is archival",
			tracks:      []probe.AudioTrack{track(1, "pl", 6, 640_000)},
			policy:      settings.LanguagesPolicy{DonorLanguages: []string{"org"}, TargetLanguages: []string{"org"}, ReferenceLanguages: []string{"en"}},
			original:    "pl",
			targetLangs: []string{"en"},
			targetKnown: true,
			want:        []store.TrackRole{store.TrackRoleArchival},
		},
		{
			name:        "all makes every non-target donor language a reference",
			tracks:      []probe.AudioTrack{track(1, "en", 2, 192_000), track(2, "fr", 2, 192_000), track(3, "pl", 6, 640_000)},
			policy:      settings.LanguagesPolicy{DonorLanguages: []string{"en", "fr", "pl"}, TargetLanguages: []string{"pl"}, ReferenceLanguages: []string{"all"}},
			original:    "pl",
			targetLangs: []string{"pl"},
			targetKnown: true,
			want:        []store.TrackRole{store.TrackRoleReference, store.TrackRoleReference, store.TrackRoleArchival},
		},
		{
			name:        "empty reference list archives every wanted track",
			tracks:      []probe.AudioTrack{track(1, "en", 2, 192_000), track(2, "pl", 6, 640_000)},
			policy:      settings.LanguagesPolicy{DonorLanguages: []string{"en", "pl"}, TargetLanguages: []string{"pl"}},
			original:    "pl",
			targetLangs: []string{"pl"},
			targetKnown: true,
			want:        []store.TrackRole{store.TrackRoleArchival, store.TrackRoleArchival},
		},
		{
			name:        "donor-only language in neither list is archival",
			tracks:      []probe.AudioTrack{track(1, "fr", 2, 192_000)},
			policy:      settings.LanguagesPolicy{DonorLanguages: []string{"fr"}, TargetLanguages: []string{"pl"}, ReferenceLanguages: []string{"en"}},
			original:    "pl",
			targetLangs: []string{"pl"},
			targetKnown: true,
			want:        []store.TrackRole{store.TrackRoleArchival},
		},
		{
			name: "commentary and untagged keep the zero role",
			tracks: []probe.AudioTrack{
				{Index: 1, Language: "pol", LanguageISO1: "pl", Channels: 2, Title: "Director's commentary"},
				track(2, "", 2, 192_000),
			},
			policy:      settings.LanguagesPolicy{DonorLanguages: []string{"pl"}, TargetLanguages: []string{"pl"}, ReferenceLanguages: []string{"pl"}},
			original:    "pl",
			targetLangs: []string{"en"},
			targetKnown: true,
			want:        []store.TrackRole{"", ""},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Decide(tt.tracks, tt.policy, tt.original, tt.targetLangs, tt.targetKnown, tt.vault)
			if len(got) != len(tt.want) {
				t.Fatalf("decisions = %d, want %d", len(got), len(tt.want))
			}
			for i := range tt.want {
				if got[i].Role != tt.want[i] {
					t.Errorf("decision %d (stream %d, %q) role = %q, want %q",
						i, got[i].Track.Index, got[i].Language, got[i].Role, tt.want[i])
				}
				if got[i].Role == "" && got[i].Role.Effective() != store.TrackRoleArchival {
					t.Errorf("decision %d zero role effectively = %q, want archival", i, got[i].Role.Effective())
				}
				if got[i].Mux && got[i].Role != store.TrackRoleArchival {
					t.Errorf("decision %d (stream %d) is a mux with role %q, want archival",
						i, got[i].Track.Index, got[i].Role)
				}
			}
		})
	}
}

// The donor's decisions keep container order and one entry per probed track,
// wanted or not, so the listing can render every track.
func TestDecideKeepsEveryTrackInOrder(t *testing.T) {
	tracks := []probe.AudioTrack{
		track(1, "en", 2, 192_000),
		track(2, "ja", 2, 192_000),
		track(3, "pl", 6, 640_000),
	}
	got := Decide(tracks, policy(), "pl", []string{"pl"}, true, nil)
	if len(got) != len(tracks) {
		t.Fatalf("decisions = %d, want %d", len(got), len(tracks))
	}
	for i := range tracks {
		if !reflect.DeepEqual(got[i].Track, tracks[i]) {
			t.Errorf("decision %d carries stream %d, want %d", i, got[i].Track.Index, tracks[i].Index)
		}
	}
	if got[0].Reason != ReasonAlreadyInVaultNotTarget && got[0].Reason != ReasonWantedVaultOnly {
		t.Errorf("en (vault empty, target has pl) = %q, want an archive reason", got[0].Reason)
	}
	if got[1].Reason != ReasonNotInDonorLanguages {
		t.Errorf("ja = %q, want %q", got[1].Reason, ReasonNotInDonorLanguages)
	}
	if !got[2].Wanted || got[2].Mux || got[2].Reason != ReasonWantedVaultOnly {
		t.Errorf("pl = %+v, want archive-only wanted_vault_only (the target already has it)", got[2])
	}
}

// TestMuxTrackIsTheFirstSelectedTargetNeed pins the one winner rule: of the
// tracks that still need the target, the first in selection order is the mux.
// The listing passes container order, approve the operator's request order.
func TestMuxTrackIsTheFirstSelectedTargetNeed(t *testing.T) {
	decisions := []TrackDecision{
		{Track: probe.AudioTrack{Index: 1}, Wanted: true, Mux: true},
		{Track: probe.AudioTrack{Index: 2}, Wanted: true, Mux: true},
		{Track: probe.AudioTrack{Index: 3}, Wanted: true, Mux: false},
	}
	tests := []struct {
		name     string
		selected []int
		want     int
		ok       bool
	}{
		{name: "container order picks the first", selected: []int{1, 2, 3}, want: 1, ok: true},
		{name: "request order decides", selected: []int{3, 2, 1}, want: 2, ok: true},
		{name: "archive-only selection has no mux", selected: []int{3}, ok: false},
		{name: "empty selection has no mux", selected: nil, ok: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := MuxTrack(tt.selected, decisions)
			if got != tt.want || ok != tt.ok {
				t.Errorf("MuxTrack(%v) = (%d, %v), want (%d, %v)", tt.selected, got, ok, tt.want, tt.ok)
			}
		})
	}
}
