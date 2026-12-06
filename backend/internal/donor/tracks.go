package donor

import (
	"github.com/Subject412/dubarr/backend/internal/langtoken"
	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
)

// Reason is why a donor track is or is not wanted. The set is closed: the UI
// labels every track from it, so a new reason is a new label, never a raw
// sentence built somewhere else.
type Reason string

const (
	// ReasonWantedTargetAndVault: the target and the vault both lack the
	// language, so the track is extracted and muxed.
	ReasonWantedTargetAndVault Reason = "wanted_target_and_vault"
	// ReasonWantedTargetOnly: the target lacks the language and the vault
	// already holds it; the existing vault track is reused and muxed, so the
	// donor is not extracted again (write-once).
	ReasonWantedTargetOnly Reason = "wanted_target_only"
	// ReasonWantedVaultOnly: the target already has the language and the vault
	// does not; the track is archived only and never muxed.
	ReasonWantedVaultOnly Reason = "wanted_vault_only"
	// ReasonWantedMuxLater: the target needs the language, but another wanted
	// track wins this approval's one mux slot. The track is archived now and
	// muxed in a later run from the vault.
	ReasonWantedMuxLater Reason = "wanted_mux_later"
	// ReasonTargetAndVaultHaveIt: both already hold the language; nothing to do.
	ReasonTargetAndVaultHaveIt Reason = "target_and_vault_have_it"
	// ReasonAlreadyInVaultNotTarget: the vault holds it and the language is not
	// a target language, so it is not wanted again.
	ReasonAlreadyInVaultNotTarget Reason = "already_in_vault_not_target"
	// ReasonNotInDonorLanguages: the language is outside donor_languages.
	ReasonNotInDonorLanguages Reason = "not_in_donor_languages"
	// ReasonCommentary: the track is flagged or titled as commentary.
	ReasonCommentary Reason = "commentary"
	// ReasonUntagged: the track carries no usable language tag.
	ReasonUntagged Reason = "untagged"
	// ReasonDuplicateLanguage: another track of the same language is better and
	// was kept; this one is not selected. It keeps the vault's
	// base.<lang>.mka write-once collision from happening.
	ReasonDuplicateLanguage Reason = "duplicate_language"
)

// TrackDecision is the set-difference verdict for one probed donor track.
//
// TargetHas and VaultHas are filled only for a track that reached the set
// difference (a tagged, non-commentary track whose language is in
// donor_languages): for a track the policy never considers they stay false, so
// the page cannot report the target as "holding" a language the decision never
// compared. TargetHas is false when the target's audio languages are unknown:
// the selection then assumes the target lacks everything, and the response's
// target_languages_known flag says so.
type TrackDecision struct {
	Track    probe.AudioTrack
	Language string // normalised ISO 639-1, "" when untagged
	Wanted   bool
	Mux      bool
	// ReuseVaultTrackID is the existing audio_tracks.id to reuse instead of
	// extracting this language again; 0 when there is nothing to reuse.
	ReuseVaultTrackID int64
	TargetHas         bool
	VaultHas          bool
	Reason            Reason
	// Role is the archived track's role (ADR-0031). A language in
	// target_languages is archival and keeps the byte copy; one reachable only
	// as a reference language is reference and may be compressed at ingest. A
	// shared language is archival, and a decision outside the set difference
	// keeps the zero value, which Effective maps to archival.
	Role store.TrackRole
}

// Decide is the donor selection: a set difference over the donor's probed
// tracks. The donor's tracks are returned in container order, one decision each,
// including the ones that are not wanted (the UI shows them with their reason).
//
// A track is wanted when
//
//	its language is in donor_languages AND
//	(the vault lacks it OR (the target lacks it AND it is in target_languages))
//
// `org` expands to original everywhere it is configured; `all` is not a donor
// language and expands to nothing. targetKnown=false means the mirror reported
// no audio languages: the target is treated as lacking every language for
// selection, and the operator can untick. A language the donor does not have is
// simply absent — never an error, never a blocker.
func Decide(tracks []probe.AudioTrack, policy settings.LanguagesPolicy, original string, targetLangs []string, targetKnown bool, vault map[string]int64) []TrackDecision {
	return DecideWithAssignment(tracks, nil, policy, original, targetLangs, targetKnown, vault)
}

// DecideWithAssignment is Decide with operator-assigned languages: assigned maps
// a probed track's stream index to the ISO 639-1 language the operator says it
// holds. The assignment replaces the probed language before the switch, so an
// `und` track the operator names takes part in the set difference exactly like a
// tagged one, and two tracks assigned one language resolve to one by the same
// duplicate rule. Everything else is Decide: the assignment is a relabel, never a
// new verdict, and a track with no entry keeps the probed language.
func DecideWithAssignment(tracks []probe.AudioTrack, assigned map[int]string, policy settings.LanguagesPolicy, original string, targetLangs []string, targetKnown bool, vault map[string]int64) []TrackDecision {
	donorLangs := expandLanguages(policy.DonorLanguages, original)
	targetCodes := expandLanguages(policy.TargetLanguages, original)
	referenceCodes := expandLanguages(policy.ReferenceLanguages, original)
	// `all` does not expand through expandLanguages: it means every admitted
	// non-target donor language, and the default branch below has already
	// required donorLangs[lang].
	hasAll := false
	for _, raw := range policy.ReferenceLanguages {
		if tok, ok := langtoken.Token(raw); ok && tok == langtoken.All {
			hasAll = true
			break
		}
	}
	targetHas := make(map[string]bool, len(targetLangs))
	if targetKnown {
		for _, raw := range targetLangs {
			if code := probe.ISO639_1(raw); code != "" {
				targetHas[code] = true
			}
		}
	}

	out := make([]TrackDecision, len(tracks))
	wantedAt := make(map[string]int)
	for i, track := range tracks {
		lang := trackLanguage(track)
		if raw, ok := assigned[track.Index]; ok {
			// An unresolvable assignment yields "": the track counts as
			// untagged, which is what approve refuses it on.
			lang = probe.ISO639_1(raw)
		}
		d := TrackDecision{Track: track, Language: lang}

		switch {
		case track.IsCommentary():
			d.Reason = ReasonCommentary
		case lang == "":
			d.Reason = ReasonUntagged
		case !donorLangs[lang]:
			d.Reason = ReasonNotInDonorLanguages
		default:
			// Only a track the donor policy admits reaches the set
			// difference, so only it carries the title's facts.
			d.TargetHas = targetHas[lang]
			if id, ok := vault[lang]; ok {
				d.VaultHas = true
				d.ReuseVaultTrackID = id // provisional; only a wanted track keeps it
			}

			// The role is a property of the archived track, not of this job:
			// target_languages wins, so a shared language stays archival.
			if !targetCodes[lang] && (referenceCodes[lang] || hasAll) {
				d.Role = store.TrackRoleReference
			} else {
				d.Role = store.TrackRoleArchival
			}

			targetNeed := targetCodes[lang] && (!targetKnown || !d.TargetHas)
			vaultNeed := !d.VaultHas
			switch {
			case vaultNeed && targetNeed:
				d.Wanted, d.Mux = true, true
				d.ReuseVaultTrackID = 0
				d.Reason = ReasonWantedTargetAndVault
			case targetNeed:
				// The vault already holds it: reuse the existing track instead
				// of extracting the donor again.
				d.Wanted, d.Mux = true, true
				d.Reason = ReasonWantedTargetOnly
			case vaultNeed:
				d.Wanted = true
				d.ReuseVaultTrackID = 0
				d.Reason = ReasonWantedVaultOnly
			case d.TargetHas:
				d.ReuseVaultTrackID = 0
				d.Reason = ReasonTargetAndVaultHaveIt
			default:
				d.ReuseVaultTrackID = 0
				d.Reason = ReasonAlreadyInVaultNotTarget
			}
			if d.Wanted {
				if best, ok := wantedAt[lang]; !ok || betterTrack(track, tracks[best]) {
					wantedAt[lang] = i
				}
			}
		}
		out[i] = d
	}

	// Two surviving tracks of one language would collide on the vault's
	// write-once base.<lang>.mka: keep the best and demote the rest.
	for i := range out {
		if !out[i].Wanted {
			continue
		}
		if wantedAt[out[i].Language] == i {
			continue
		}
		out[i].Wanted = false
		out[i].Mux = false
		out[i].ReuseVaultTrackID = 0
		out[i].Reason = ReasonDuplicateLanguage
	}
	return out
}

// MuxTrack returns the stream index that becomes an approval's one mux track:
// the first entry of selected whose decision still needs the target. selected
// is the selection order — the operator's request order at approve, and
// container order for the listing, which is the page's default selection. It is
// the one winner rule approve and the listing share, so the track the page
// labels "mux" is the track approve records as the mux. A target-needing track
// that does not win is archived now and muxed in a later run.
func MuxTrack(selected []int, decisions []TrackDecision) (int, bool) {
	muxable := make(map[int]bool, len(decisions))
	for _, decision := range decisions {
		if decision.Mux {
			muxable[decision.Track.Index] = true
		}
	}
	for _, index := range selected {
		if muxable[index] {
			return index, true
		}
	}
	return 0, false
}

// betterTrack reports whether a is the better track of its language: more
// channels, then a higher bitrate, then the lower container stream index.
func betterTrack(a, b probe.AudioTrack) bool {
	if a.Channels != b.Channels {
		return a.Channels > b.Channels
	}
	if a.BitrateBPS != b.BitrateBPS {
		return a.BitrateBPS > b.BitrateBPS
	}
	return a.Index < b.Index
}

// expandLanguages turns configured policy entries into the set of concrete
// ISO 639-1 codes they mean. `org` expands to the arr original; `all` is not a
// donor or target language and expands to nothing here. Unknown and empty
// entries are skipped: a policy typo can never become a match.
func expandLanguages(entries []string, original string) map[string]bool {
	out := make(map[string]bool, len(entries)+1)
	for _, raw := range entries {
		if tok, ok := langtoken.Token(raw); ok {
			if tok == langtoken.Org {
				if code := probe.ISO639_1(original); code != "" {
					out[code] = true
				}
			}
			continue
		}
		if code := probe.ISO639_1(raw); code != "" {
			out[code] = true
		}
	}
	return out
}

// trackLanguage is the track's normalised ISO 639-1 code, preferring the
// already-normalised field and falling back to the raw tag.
func trackLanguage(track probe.AudioTrack) string {
	if code := probe.ISO639_1(track.LanguageISO1); code != "" {
		return code
	}
	return probe.ISO639_1(track.Language)
}
