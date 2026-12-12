// Automatic matching of a donor drop when the release has exactly one exact
// library candidate.
//
// This is deliberately narrower than identify: identify offers ranked
// candidates and a human picks, while auto-match only acts when the parse
// proves one identity and no other candidate ties it. A tie, a fuzzy hit or a
// missing parse stays unmatched for the operator, and a manual pick is never
// overwritten.
//
// The exactness rule is a ladder: an id arr returned is the identity, so a
// verdict carrying one is looked up with store.MatchesByExternalID and never
// falls back to the title (ADR-0014: identifiers are borrowed, not re-derived).
// A verdict with no usable id falls to the id the *filename* carries in an arr
// naming token ({tmdb-808} / [imdb-tt0126029]), filtered to the kind's media
// type — a token names the series, so it also needs the parse's coordinates.
// Only when neither proves an id does store.ExactLibraryMatches run, whose rule
// is title+year for a movie and title+season/episode (with the parsed year
// absent or the series year) for an episode. Only when all three rungs miss
// does the arr's own title lookup run once (ADR-0026 as amended): it may supply
// an identity only when exactly one of its results is present in the mirror at
// the parsed coordinate. A result must also share an evidence token with the
// parsed title — arr answers nearest neighbours for a term it cannot spell — so
// a response whose results share no title token is ambiguous, never "absent from
// the library" (titleEvidence). Neither path uses the capped identify pool, so a
// competing exact row cannot be truncated away and read as uniqueness.
//
// Whatever arr proved is persisted as the row's identity outcome, whether or not
// it matched: not_in_library (a proved title absent from the synced mirror),
// ambiguous (a tie) or unparsed (arr parsed nothing). A parser that could not be
// asked records nothing, so a transient failure never overwrites a previous
// outcome. A filename token that resolves to no mirror row is not_in_library
// too, and never falls back to the title: the token is an id, not a spelling. A
// title-lookup failure likewise writes nothing, and a zero or tied lookup is
// not_in_library (the owner's rule, not ambiguous).
package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Subject412/dubarr/backend/internal/arr"
	"github.com/Subject412/dubarr/backend/internal/donor"
	"github.com/Subject412/dubarr/backend/internal/naming"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
)

// Match evidence vocabulary: the one place the five matched_by values are
// declared. A store reader only stores the string and the card only renders it;
// no other package retypes these spellings.
const (
	// MatchByTmdb is an automatic match proved by a TMDB id.
	MatchByTmdb = "tmdb"
	// MatchByImdb is an automatic match proved by an IMDb id after the TMDB
	// rung missed.
	MatchByImdb = "imdb"
	// MatchByTvdb is an automatic match proved by a TVDB id plus coordinates.
	MatchByTvdb = "tvdb"
	// MatchByTitleYear is an automatic match proved by the title path (a movie's
	// title+year, or an episode's title+coordinates) because no usable id was
	// present.
	MatchByTitleYear = "title_year"
	// MatchByLookup is an automatic match proved by the arr's own title lookup
	// resolving exactly one mirrored row at the parsed coordinate. It is the
	// last rung, reached only when no id and no title hit.
	MatchByLookup = "lookup"
)

// autoMatchRowCap bounds how many unmatched rows one retry pass visits. A
// library pass can leave a long backlog, and each row may cost one parse per
// configured kind, so the retry is deliberately a slice: the rest is visited by
// the next pass, and the skipped count is logged rather than silently dropped.
const autoMatchRowCap = 25

// AutoMatch tries to match one queue row automatically and does nothing when it
// cannot prove a single exact candidate.
//
// It serves two entries: ingest (AutoMatchPath/EnqueueAutoMatch) and the
// library-pass retry (RetryUnmatched). When this call writes a new exact match
// it offers the row to the auto-accept gate (autoAccept); the gate then applies
// ADR-0026, including the rule that a row queued before the current automatic
// mode took effect is backlog and stays the operator's, row by row (ADR-0026 as
// amended).
//
// Preconditions, all re-checked from the row itself so the ingest hook and the
// retry share one rule:
//
//	unknown row                     -> ErrImportCandidateNotFound
//	not pending_approval            -> no-op (approval is the gate)
//	already matched (manual)        -> no-op, never overwritten
//	no release name                 -> no-op
//	no usable arr kind              -> no-op, logged
//	parse/identity not exact        -> no-op
//	two or more exact hits (a tie)  -> no-op, logged
//	exactly one exact hit           -> persist it with parse_confidence = exact
//
// A kind whose parser could not be asked (disabled instance, missing key,
// network/auth failure) aborts the attempt with no match: uniqueness across the
// configured kinds cannot be claimed from a partial view. A store failure is
// returned so the caller can surface a real fault.
func (s *Service) AutoMatch(ctx context.Context, queueRowID int64) error {
	matched, err := s.matchCandidate(ctx, queueRowID)
	if err != nil || !matched {
		return err
	}
	s.autoAccept(ctx, queueRowID)
	return nil
}

// matchCandidate is the match half of AutoMatch: it writes at most one exact
// match and reports whether this call wrote it. The ingest path and the
// library-pass retry both go through AutoMatch, which offers the fresh match to
// the gate; a caller that must match without ever approving would use this
// directly, and none does.
func (s *Service) matchCandidate(ctx context.Context, queueRowID int64) (matched bool, err error) {
	if s.store == nil || s.store.DB == nil {
		return false, errors.New("queue: auto-match needs the queue store")
	}
	row, err := s.store.ImportCandidateIdentify(ctx, queueRowID)
	if err != nil {
		return false, err
	}
	if row.Status != string(store.ImportPendingApproval) || row.MatchedLibraryCacheID != 0 {
		return false, nil
	}
	title := strings.TrimSpace(strings.TrimSuffix(row.Filename, filepath.Ext(row.Filename)))
	if title == "" {
		return false, nil
	}

	kinds, err := s.autoMatchKinds(ctx, row)
	if err != nil {
		return false, err
	}
	if len(kinds) == 0 {
		slog.Default().Debug("queue auto-match: no usable arr kind",
			"component", "queue", "queue_id", queueRowID)
		return false, nil
	}

	hits := make([]store.LibraryCandidate, 0, 2)
	seen := make(map[int64]struct{}, 2)
	// filenameIDs is the release name's own arr id tokens, read once per row:
	// both kinds may ask, and a token speaks only for one of them.
	filenameIDs := naming.FilenameIDs(row.Filename)
	// evidence records how each hit was proved, so the winning hit's matched_by
	// is the ladder rung that produced it, not a guess after the fact.
	evidence := make(map[int64]string, 2)
	// hitParse records the verdict that produced each hit. The persisted
	// identity must describe the winning hit's kind, never whichever kind
	// happened to parse first: with both arrs configured, a movie parse that
	// found nothing must not describe an episode match.
	hitParse := make(map[int64]*parsedIdentity, 2)
	// bestParsed is the highest-ranked kind's verdict. Its verdict is what the
	// persisted identity records when the match is not unique; a tie or a title
	// absent from the mirror still has an identity to show, and an id-only
	// verdict records an empty title with its media type. Ties keep
	// identifyKindOrder (Radarr first), so the ranking never reorders equal
	// evidence.
	var bestParsed *parsedIdentity
	bestRank := rankNone
	// lookupMissCandidate is the one kind whose exact ladder missed and whose
	// parse may be handed to the arr's own title search. At most one per row:
	// an episode parse outranks a movie parse because coordinates are stronger
	// evidence, and the lookup runs at most once after the loop.
	var lookupMissCandidate *lookupMiss
	for _, kind := range kinds {
		parser, instanceID, reason, err := s.identifyParser(ctx, kind, row.InstanceID)
		if err != nil {
			return false, err
		}
		if reason != "" {
			slog.Default().Info("queue auto-match: kind not usable, leaving the row unmatched",
				"component", "queue", "queue_id", queueRowID, "kind", kind, "reason", reason)
			return false, nil
		}

		parseCtx, cancel := context.WithTimeout(ctx, s.identifyDeadline())
		parsed, parseErr := parser.Parse(parseCtx, title)
		cancel()
		if parseErr != nil {
			// The verdict is unknown, not empty, so no uniqueness can be
			// proven. Logged, never returned: auto-match is best-effort and a
			// down arr must not make ingest or the retry fail.
			slog.Default().Warn("queue auto-match: parse failed, leaving the row unmatched",
				"component", "queue", "queue_id", queueRowID, "kind", kind, "error", parseErr)
			return false, nil
		}
		mediaType := mediaTypeForKind(kind)
		// A multi-episode release names more than one episode, so neither rung
		// may resolve one coordinate from it: the id rung cannot name this
		// episode and the title rung must not match a single row for the set.
		// The parse is still persisted so the card can show every number.
		if parsed.MultiEpisode {
			ranked := &parsedIdentity{result: parsed, mediaType: mediaType}
			if rank := rankParse(parsed, mediaType, false); rank > bestRank {
				bestParsed, bestRank = ranked, rank
			}
			continue
		}
		// The lookup id is a three-rung ladder, per kind: the id arr resolved,
		// then the id the release filename carries in its own arr naming token,
		// then the title. The token rung is consulted only when the parse
		// carried no usable id for this kind, and it is filtered to the kind's
		// media type, because {tvdb-…} names no movie and {tmdb-…} no episode.
		id := identityFromParse(parsed, mediaType)
		arrIDProved := identityPresent(id)
		tokenProved := false
		if !arrIDProved {
			if tokenID, ok := filenameIdentity(filenameIDs, mediaType, parsed); ok {
				id, tokenProved = tokenID, true
			}
		}
		// An id-only verdict (Parsed false, id present) is still a proof, never
		// skipped, and a filename token is a proof in the same way.
		if !parsed.Parsed && !arrIDProved && !tokenProved {
			continue
		}
		// The verdict's rank is decided by what the rungs can use, not by the
		// order the kinds were asked: a coordinate-less episode must not
		// describe a movie identity the same row proves.
		ranked := &parsedIdentity{result: parsed, mediaType: mediaType}
		if rank := rankParse(parsed, mediaType, arrIDProved || tokenProved); rank > bestRank {
			bestParsed, bestRank = ranked, rank
		}

		var matches []store.LibraryCandidate
		if arrIDProved || tokenProved {
			// The same seam identify reads through: one identity lookup
			// implementation, one counter, so the two paths cannot drift on
			// which store query an arr id produces.
			matches, err = s.externalIDMatches(ctx, row.InstanceID, mediaType, id)
		} else if mediaType == "episode" {
			// An episode title lookup requires the same single pair the id
			// rungs require, refused here rather than leaning on the store's
			// 0/0 "no coordinate" convention: a coordinate-less parse names no
			// episode, so it must not reach a lookup that could match one.
			season, episode, ok := episodeCoordinate(parsed)
			if !ok {
				continue
			}
			matches, err = s.store.ExactLibraryMatches(ctx, row.InstanceID, mediaType,
				parsed.Title, parsed.Year, season, episode)
		} else {
			matches, err = s.store.ExactLibraryMatches(ctx, row.InstanceID, mediaType,
				parsed.Title, parsed.Year, parsed.SeasonNumber, parsed.EpisodeNumber)
		}
		if err != nil {
			return false, err
		}
		// The fourth rung: this kind's exact ladder proved no id and no row, so
		// the arr's own title search may identify it — but only from a title
		// plus usable coordinates and never from a multi-episode release. The
		// miss is collected, not run here, so the ladder still finishes across
		// kinds and the lookup happens at most once.
		if len(matches) == 0 && !arrIDProved && !tokenProved {
			if miss, ok := lookupMissFor(parser, instanceID, kind, mediaType, parsed); ok {
				if lookupMissCandidate == nil || mediaType == "episode" {
					lookupMissCandidate = &miss
				}
			}
		}
		for _, match := range matches {
			if _, ok := seen[match.ID]; ok {
				continue
			}
			seen[match.ID] = struct{}{}
			hits = append(hits, match)
			hitParse[match.ID] = &parsedIdentity{result: parsed, mediaType: mediaType}
			if arrIDProved || tokenProved {
				evidence[match.ID] = matchEvidence(id, mediaType, match)
			} else {
				evidence[match.ID] = MatchByTitleYear
			}
		}
	}

	if len(hits) == 0 && lookupMissCandidate != nil {
		return s.lookupMatch(ctx, queueRowID, *lookupMissCandidate)
	}

	switch len(hits) {
	case 1:
		// Record the winning hit's own parse before the match is written: the
		// identity guard only accepts an unmatched row, and a manual match or
		// approval that races this pass must win. bestParsed is only the
		// fallback for a hit the loop already saw under another kind.
		winner := hitParse[hits[0].ID]
		if winner == nil {
			winner = bestParsed
		}
		if err := s.recordIdentity(ctx, queueRowID, donor.IdentityExact, winner, evidence[hits[0].ID]); err != nil {
			return false, err
		}
		applied, err := s.store.SetImportCandidateExactMatch(ctx, queueRowID, hits[0].ID)
		if err != nil {
			return false, err
		}
		if applied {
			slog.Default().Info("queue auto-match: matched exactly one library candidate",
				"component", "queue", "queue_id", queueRowID, "library_cache_id", hits[0].ID,
				"title", hits[0].Title)
		}
		return applied, nil
	case 0:
		// A successful parse the rungs can use that proves no exact row is a
		// not-in-library rest; an id-only verdict is the same rest (its id never
		// matched); a parse that names no usable identity is unusable, not
		// "absent from the library"; no parse at all is unparsed. All are
		// recorded so a later library pass can heal the row, and none flaps a
		// transient arr failure (handled above by leaving the row untouched).
		outcome := donor.IdentityUnparsed
		switch bestRank {
		case rankUsable, rankIDOnly:
			outcome = donor.IdentityNotInLibrary
		case rankUnusable:
			outcome = donor.IdentityUnusable
		}
		if outcome == donor.IdentityNotInLibrary && bestParsed != nil {
			// The advice read: before telling the operator to add the title,
			// check whether the mirror already holds it at another coordinate.
			if err := s.attachNearest(ctx, bestParsed, row.InstanceID); err != nil {
				return false, err
			}
		}
		return false, s.recordIdentity(ctx, queueRowID, outcome, bestParsed, "")
	default:
		// A tie is a decision the operator owns: two exact rows, or one exact
		// row in each configured kind. Nothing is matched, but the tie is
		// recorded so identify is the offered next step.
		slog.Default().Info("queue auto-match: tie, leaving the row unmatched",
			"component", "queue", "queue_id", queueRowID, "candidates", len(hits))
		return false, s.recordIdentity(ctx, queueRowID, donor.IdentityAmbiguous, bestParsed, "")
	}
}

// identityRank orders one kind's parse verdict for persistence. The persisted
// identity must be the most informative verdict the configured kinds produced,
// not the first kind that parsed anything: with both products configured, a
// Sonarr verdict that named no usable coordinate must not describe the movie a
// Radarr verdict proved.
type identityRank int

const (
	// rankNone is a verdict that proved nothing at all: no title, no usable id.
	rankNone identityRank = iota
	// rankIDOnly is a verdict with no title but an arr id (or a filename token)
	// the ladder can still look up.
	rankIDOnly
	// rankUnusable is a parsed title the rungs cannot use: an episode with no
	// coordinate, a bare season with no episode and no multi classification, a
	// movie with no year, or coordinates dropped because they were a year.
	rankUnusable
	// rankUsable is a verdict the rungs can name one row from: a movie with a
	// year, or an episode with exactly one season+episode or a provable
	// multi-episode coordinate.
	rankUsable
)

// rankParse scores one kind's verdict. idPresent reports that the ladder has an
// id (an arr-returned one or a filename token) even when the parse named no
// title; it only matters for a verdict with no title.
func rankParse(parsed arr.ParseResult, mediaType string, idPresent bool) identityRank {
	if !parsed.Parsed {
		if idPresent {
			return rankIDOnly
		}
		return rankNone
	}
	switch mediaType {
	case "movie":
		if parsed.Year > 0 {
			return rankUsable
		}
	case "episode":
		if _, _, ok := episodeCoordinate(parsed); ok {
			return rankUsable
		}
		// A multi release is usable when it has at least one coordinate to show;
		// its own rungs stay skipped, but the verdict is not "unusable".
		if donor.ParksAsMulti(parsed.MultiEpisode, parsed.SeasonNumbers, parsed.EpisodeNumbers) {
			return rankUsable
		}
	}
	return rankUnusable
}

// nearestTitle is the not-in-library advice: the mirrored row with the same
// title whose year is closest to the parse's. It is a read, not a match — the
// exact predicate already missed, so the row exists only to word the card's
// "the library holds X, but not at this release's year" sentence.
func (s *Service) nearestTitle(ctx context.Context, instanceID int64, mediaType, title string, year int) (store.LibraryCandidate, bool, error) {
	rows, err := s.store.ExactTitleRows(ctx, instanceID, mediaType, title)
	if err != nil || len(rows) == 0 {
		return store.LibraryCandidate{}, false, err
	}
	best := rows[0]
	for _, candidate := range rows[1:] {
		if yearDistance(candidate.Year, year) < yearDistance(best.Year, year) {
			best = candidate
		}
	}
	return best, true, nil
}

// yearDistance is |candidate − year|, the tie-break the nearest row is ordered
// by. The store returns same-titled rows by id, so an exact distance tie keeps
// the lowest id.
func yearDistance(candidate, year int) int {
	if candidate > year {
		return candidate - year
	}
	return year - candidate
}

// attachNearest fills a not-in-library identity's advice fields with the nearest
// mirrored row, when one exists. It never changes the outcome: a row the exact
// predicate could not name is still absent at the parse's coordinate.
func (s *Service) attachNearest(ctx context.Context, identity *parsedIdentity, instanceID int64) error {
	if identity == nil || !identity.result.Parsed {
		return nil
	}
	nearest, ok, err := s.nearestTitle(ctx, instanceID, identity.mediaType, identity.result.Title, identity.result.Year)
	if err != nil {
		return err
	}
	if ok {
		identity.nearestTitle = nearest.Title
		identity.nearestYear = nearest.Year
	}
	return nil
}

// parsedIdentity is one kind's successful parse verdict, kept until the loop
// knows which single outcome to persist.
type parsedIdentity struct {
	result    arr.ParseResult
	mediaType string
	// nearestTitle and nearestYear are the not-in-library advice the outcome
	// read filled in. Empty for every other outcome.
	nearestTitle string
	nearestYear  int
}

// recordIdentity persists one parse outcome and, when the pass matched, the
// evidence that produced the match. A refused write (the row was matched or left
// pending_approval meanwhile) is not an error: the racing operator action is the
// truth.
func (s *Service) recordIdentity(ctx context.Context, queueRowID int64, outcome donor.IdentityOutcome, parsed *parsedIdentity, matchedBy string) error {
	if matchedBy != "" && outcome != donor.IdentityExact {
		return fmt.Errorf("queue: match evidence %q requires an exact outcome, got %q", matchedBy, outcome)
	}
	identity := store.ImportIdentity{Outcome: string(outcome), MatchedBy: matchedBy}
	if parsed != nil {
		identity.Title = parsed.result.Title
		identity.Year = parsed.result.Year
		identity.MediaType = parsed.mediaType
		identity.SeasonNumbers = parsed.result.SeasonNumbers
		identity.EpisodeNumbers = parsed.result.EpisodeNumbers
		identity.MultiEpisode = parsed.result.MultiEpisode
		identity.NearestTitle = parsed.nearestTitle
		identity.NearestYear = parsed.nearestYear
	}
	if _, err := s.store.RecordImportIdentity(ctx, queueRowID, identity); err != nil {
		return err
	}
	return nil
}

// filenameIdentity is the ladder's middle rung: the id a release filename
// carries in its own arr naming token, filtered to the media type whose library
// is being asked. A token names a media item, not a release, so a movie takes
// its tmdb then imdb token (the store keeps that order) and an episode takes its
// tvdb token plus the parse's single season+episode — the token cannot supply
// coordinates. A multi-episode donor is refused before the lookup: one of its
// coordinates is not this episode's identity.
func filenameIdentity(ids naming.ReleaseIDs, mediaType string, parsed arr.ParseResult) (store.LibraryExternalID, bool) {
	switch mediaType {
	case "movie":
		id := store.LibraryExternalID{TmdbID: ids.TMDBID, ImdbID: ids.IMDBID}
		if !identityPresent(id) {
			return store.LibraryExternalID{}, false
		}
		return id, true
	case "episode":
		if parsed.MultiEpisode || ids.TVDBID <= 0 {
			return store.LibraryExternalID{}, false
		}
		// The arrays are the coordinate authority, not the singular pair: a
		// season 0 in the array is a real specials season, while an absent
		// season array is "unreported". Exactly one season and one episode are
		// required, so an episode-only payload cannot be read as S00Exxx.
		season, episode, ok := episodeCoordinate(parsed)
		if !ok {
			return store.LibraryExternalID{}, false
		}
		return store.LibraryExternalID{
			TvdbID:  ids.TVDBID,
			Season:  season,
			Episode: episode,
		}, true
	default:
		return store.LibraryExternalID{}, false
	}
}

// episodeCoordinate returns the parsed single season and episode, and false
// unless the parse carried exactly one of each. Season 0 is a real coordinate
// (specials); an absent season array is not season 0.
func episodeCoordinate(parsed arr.ParseResult) (season, episode int, ok bool) {
	if len(parsed.SeasonNumbers) != 1 || len(parsed.EpisodeNumbers) != 1 {
		return 0, 0, false
	}
	return parsed.SeasonNumbers[0], parsed.EpisodeNumbers[0], true
}

// lookupMiss is the one kind a fallback title lookup may ask about: its client,
// the instance that answered, and the parse facts the mirror read needs.
type lookupMiss struct {
	parser     parser
	kind       string
	mediaType  string
	parsed     arr.ParseResult
	season     int
	episode    int
	instanceID int64
}

// lookupMissFor decides whether one kind's parse can be handed to the arr title
// lookup. A multi-episode release names no single coordinate, a blank title is
// not a search term, a movie needs a positive parsed year (a bare title is not
// worth guessing from; the mirrored arr id is the identity, not the year), and
// an episode needs exactly one season+episode. Season 0 is legal (specials).
func lookupMissFor(p parser, instanceID int64, kind, mediaType string, parsed arr.ParseResult) (lookupMiss, bool) {
	if parsed.MultiEpisode || strings.TrimSpace(parsed.Title) == "" {
		return lookupMiss{}, false
	}
	miss := lookupMiss{
		parser:     p,
		kind:       kind,
		mediaType:  mediaType,
		parsed:     parsed,
		instanceID: instanceID,
	}
	switch mediaType {
	case "movie":
		if parsed.Year <= 0 {
			return lookupMiss{}, false
		}
		miss.season, miss.episode = parsed.SeasonNumber, parsed.EpisodeNumber
	case "episode":
		season, episode, ok := episodeCoordinate(parsed)
		if !ok {
			return lookupMiss{}, false
		}
		miss.season, miss.episode = season, episode
	default:
		return lookupMiss{}, false
	}
	return miss, true
}

// lookupEvidenceStopwords are the words that appear in too many titles to
// distinguish one: a result sharing only `the` or `of` with the parsed title is
// not evidence for it.
var lookupEvidenceStopwords = map[string]struct{}{
	"the": {},
	"of":  {},
	"and": {},
	"a":   {},
	"an":  {},
}

// titleEvidence returns the tokens of title that can prove a match: its
// case-folded alphanumeric words of at least two characters, excluding pure
// numbers (a shared year is not a shared title: `Gumisie 1986` and a 1986 series
// are not the same release) and the stopwords above.
func titleEvidence(title string) map[string]struct{} {
	words := strings.FieldsFunc(strings.ToLower(title), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	tokens := make(map[string]struct{}, len(words))
	for _, word := range words {
		if utf8.RuneCountInString(word) < 2 {
			continue
		}
		if isAllDigits(word) {
			continue
		}
		if _, stop := lookupEvidenceStopwords[word]; stop {
			continue
		}
		tokens[word] = struct{}{}
	}
	return tokens
}

// isAllDigits reports whether every rune of word is a digit. A pure number is a
// year, a season or an episode, never a title token.
func isAllDigits(word string) bool {
	if word == "" {
		return false
	}
	for _, r := range word {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// sharesTitleEvidence reports whether resultTitle and parsedTitle have an
// evidence token in common. A parsed title with no evidence token admits no
// result at all: nothing in arr's answer could prove it, so the lookup must
// leave the row to the operator rather than guess.
func sharesTitleEvidence(parsedTitle, resultTitle string) bool {
	parsed := titleEvidence(parsedTitle)
	if len(parsed) == 0 {
		return false
	}
	for token := range titleEvidence(resultTitle) {
		if _, ok := parsed[token]; ok {
			return true
		}
	}
	return false
}

// lookupMatch is the match half of the fourth rung: one arr title search, then
// exactly one mirrored row at the parsed coordinate. It accepts only a single
// result, counted over mirror rows (a result absent from the cache contributes
// nothing) and bounded by store.LibraryLookupIDCap so an oversized response is
// refused rather than truncated into a false "exactly one".
//
// A result is evidence only when its title shares an evidence token with the
// parsed title (see titleEvidence): arr's lookup is a fuzzy search, so a term it
// cannot spell still returns its nearest neighbours. Lovers Under the Rain and
// Equinox answer `Gumisie 1986` because both are 1986 series; neither names this
// release. When every returned result is filtered out by that rule the outcome
// is ambiguous, never not_in_library: arr knows titles, the evidence is not
// ours, and the card must not advise adding a title the operator may already
// have under a localised name. The count is logged. Zero results and a tie of
// admissible rows are not_in_library, per the owner's rule; a lookup failure
// writes nothing at all.
func (s *Service) lookupMatch(ctx context.Context, queueRowID int64, miss lookupMiss) (bool, error) {
	identity := &parsedIdentity{result: miss.parsed, mediaType: miss.mediaType}
	lookupCtx, cancel := context.WithTimeout(ctx, s.identifyDeadline())
	results, err := miss.parser.Lookup(lookupCtx, miss.parsed.Title)
	cancel()
	if err != nil {
		// The verdict is unknown, not empty: no identity write, no match.
		slog.Default().Warn("queue auto-match: arr title lookup failed, leaving the row unmatched",
			"component", "queue", "queue_id", queueRowID, "kind", miss.kind, "error", err)
		return false, nil
	}

	// Filter first: an inadmissible result is not a candidate the mirror may
	// resolve, so it must never reach the id cap, the coordinate read or a tie.
	admissible := make([]arr.LookupResult, 0, len(results))
	for _, result := range results {
		if sharesTitleEvidence(miss.parsed.Title, result.Title) {
			admissible = append(admissible, result)
		}
	}
	if len(results) > 0 && len(admissible) == 0 {
		slog.Default().Info("queue auto-match: arr title lookup results share no title evidence, leaving the row to the operator",
			"component", "queue", "queue_id", queueRowID, "kind", miss.kind,
			"results", len(results), "term", miss.parsed.Title)
		return false, s.recordIdentity(ctx, queueRowID, donor.IdentityAmbiguous, identity, "")
	}

	ids := make([]int64, 0, len(admissible))
	for _, result := range admissible {
		ids = append(ids, result.ID)
	}
	ids, ok := store.LookupIDs(ids)
	if !ok || len(ids) == 0 {
		// An id of 0 means arr knows the title but does not hold it, so it is
		// dropped; an over-cap response cannot be proven unique. Both are
		// not_in_library, never a title match.
		if !ok {
			slog.Default().Warn("queue auto-match: arr title lookup returned more ids than can be proven unique, leaving the row unmatched",
				"component", "queue", "queue_id", queueRowID, "kind", miss.kind,
				"results", len(results), "cap", store.LibraryLookupIDCap)
		}
		if err := s.attachNearest(ctx, identity, miss.instanceID); err != nil {
			return false, err
		}
		return false, s.recordIdentity(ctx, queueRowID, donor.IdentityNotInLibrary, identity, "")
	}

	rows, err := s.store.LibraryMatchesByArrIDs(ctx, miss.instanceID, miss.mediaType, ids, miss.season, miss.episode)
	if err != nil {
		return false, err
	}
	if len(rows) != 1 {
		if len(rows) > 1 {
			slog.Default().Info("queue auto-match: arr title lookup tie, leaving the row unmatched",
				"component", "queue", "queue_id", queueRowID, "kind", miss.kind, "candidates", len(rows))
		}
		if err := s.attachNearest(ctx, identity, miss.instanceID); err != nil {
			return false, err
		}
		return false, s.recordIdentity(ctx, queueRowID, donor.IdentityNotInLibrary, identity, "")
	}

	if err := s.recordIdentity(ctx, queueRowID, donor.IdentityExact, identity, MatchByLookup); err != nil {
		return false, err
	}
	applied, err := s.store.SetImportCandidateExactMatch(ctx, queueRowID, rows[0].ID)
	if err != nil {
		return false, err
	}
	if applied {
		slog.Default().Info("queue auto-match: matched exactly one library candidate by arr title lookup",
			"component", "queue", "queue_id", queueRowID, "library_cache_id", rows[0].ID,
			"title", rows[0].Title)
	}
	return applied, nil
}

// matchEvidence names the ladder rung that produced one external-id hit, from
// whichever id was looked up — an arr-returned id or a filename token. The TMDB
// rung only answers when the hit carries the tmdb id that was looked up; an IMDb
// hit after a TMDB miss is therefore imdb, not tmdb. An episode hit is always
// tvdb, because that is the only identity rung an episode has.
func matchEvidence(id store.LibraryExternalID, mediaType string, hit store.LibraryCandidate) string {
	switch mediaType {
	case "movie":
		if id.TmdbID > 0 && hit.TMDBID == id.TmdbID {
			return MatchByTmdb
		}
		if imdb := strings.TrimSpace(id.ImdbID); imdb != "" &&
			strings.EqualFold(strings.TrimSpace(hit.IMDBID), imdb) {
			return MatchByImdb
		}
	case "episode":
		return MatchByTvdb
	}
	// An id lookup whose hit carries neither id cannot name its rung. Returning
	// title_year here would quietly weaken an evidence-bearing match, so the
	// unknown case stays empty.
	return ""
}

// AutoMatchPath resolves a newly recorded donor's queue row and auto-matches it.
// It is the shape the watch scanner's post-record hook needs: the hook has the
// source path, not the queue id.
func (s *Service) AutoMatchPath(ctx context.Context, sourcePath string) error {
	if s.store == nil || s.store.DB == nil {
		return errors.New("queue: auto-match needs the queue store")
	}
	id, found, err := s.store.ImportCandidateIDBySourcePath(ctx, sourcePath)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	return s.AutoMatch(ctx, id)
}

// autoMatchQueueCap bounds the ingest triggers waiting behind a running match.
// Files arrive at human rates, so the cap is a runaway guard rather than a
// throughput knob: past it, the trigger is logged and left to RetryUnmatched.
const autoMatchQueueCap = 64

// EnqueueAutoMatch runs AutoMatchPath as a single-flight background task and
// returns immediately, so the ingest hook (the watch scan loop) never waits on
// an arr parse: a slow instance would otherwise delay recording the next
// dropped file.
//
// At most one match runs at a time, but a trigger that arrives while one is
// running is queued, not dropped: a scan pass commonly records several files,
// and losing every trigger after the first would leave those rows without an
// identity until the next library pass — or for ever if the operator matched
// one manually in the meantime. The one worker drains the queue in order, so
// there is still no goroutine fan-out. Errors and panics are logged; they never
// reach the scanner.
//
// The worker runs on ctx as passed: the scan loop's context cancels it at
// shutdown, which is the desired lifetime for this best-effort work.
func (s *Service) EnqueueAutoMatch(ctx context.Context, sourcePath string) {
	s.autoMatchMu.Lock()
	if s.autoMatchRunning {
		if len(s.autoMatchQueue) >= autoMatchQueueCap {
			s.autoMatchMu.Unlock()
			slog.Default().Warn("queue auto-match: trigger queue full, leaving this row to the library-pass retry",
				"component", "queue", "source_path", sourcePath, "cap", autoMatchQueueCap)
			return
		}
		s.autoMatchQueue = append(s.autoMatchQueue, sourcePath)
		s.autoMatchMu.Unlock()
		return
	}
	s.autoMatchRunning = true
	s.autoMatchMu.Unlock()
	go s.drainAutoMatches(ctx, sourcePath)
}

// drainAutoMatches is the single worker behind EnqueueAutoMatch: it matches the
// path it was started with, then every trigger queued meanwhile. The mutex
// covers the running flag and the queue together, so a trigger either joins the
// queue or starts a new worker, never both and never neither.
func (s *Service) drainAutoMatches(ctx context.Context, sourcePath string) {
	defer func() {
		if r := recover(); r != nil {
			slog.Default().Warn("queue auto-match: background task panicked",
				"component", "queue", "source_path", sourcePath, "panic", r)
		}
		s.autoMatchMu.Lock()
		s.autoMatchRunning = false
		s.autoMatchMu.Unlock()
	}()
	for {
		if err := s.AutoMatchPath(ctx, sourcePath); err != nil {
			slog.Default().Warn("queue auto-match: background task failed",
				"component", "queue", "source_path", sourcePath, "error", err)
		}
		s.autoMatchMu.Lock()
		if len(s.autoMatchQueue) == 0 {
			s.autoMatchRunning = false
			s.autoMatchMu.Unlock()
			return
		}
		sourcePath = s.autoMatchQueue[0]
		s.autoMatchQueue = s.autoMatchQueue[1:]
		s.autoMatchMu.Unlock()
	}
}

// RetryUnmatched re-runs the matcher over one bounded window of pending rows that
// still have no match. It is called after a library pass (the moment the cache
// an earlier ingest could not match against may have gained the title) and is
// idempotent: a matched row is no longer selected, and the matcher no-ops on a
// row that gained a match meanwhile.
//
// It may auto-approve, but only a row queued at or after the current automatic
// mode took effect (ADR-0026 as amended): the boundary is the watch.options
// row's last write, compared with the row's created_at, so the pre-switch
// backlog stays the operator's to approve row by row. It calls AutoMatch, which
// offers the fresh match to the gate; the gate then applies that boundary along
// with every other clause.
//
// The window rotates. A process-local cursor remembers the last id visited, so
// a permanently unmatchable old row (or a slow arr) cannot monopolise the cap
// while later rows are never reached: the next pass continues after the cursor
// and wraps to the oldest row once the tail is exhausted. The cursor is not
// persisted — a restart starts from the oldest row again — and the cap remains,
// so one pass still visits at most autoMatchRowCap rows.
//
// Per-row failures are logged and joined: one bad row must not stop the retry,
// and the caller (the arr pass) logs the aggregate without failing the pass.
func (s *Service) RetryUnmatched(ctx context.Context) error {
	if s.store == nil || s.store.DB == nil {
		return errors.New("queue: auto-match needs the queue store")
	}
	after := s.retryCursor.Load()
	ids, err := s.store.ListUnmatchedPendingImportIDsAfter(ctx, after, autoMatchRowCap)
	if err != nil {
		return err
	}
	if len(ids) == 0 && after > 0 {
		// The tail is done: wrap to the oldest rows so the retry never stalls
		// just because the cursor reached the end of the backlog.
		ids, err = s.store.ListUnmatchedPendingImportIDsAfter(ctx, 0, autoMatchRowCap)
		if err != nil {
			return err
		}
	}
	if len(ids) == autoMatchRowCap {
		slog.Default().Info("queue auto-match: row window full, continuing after the last row next pass",
			"component", "queue", "cap", autoMatchRowCap, "after_id", ids[len(ids)-1])
	}
	var errs []error
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(errs, err)...)
		}
		if err := s.AutoMatch(ctx, id); err != nil {
			slog.Default().Warn("queue auto-match: retry failed",
				"component", "queue", "queue_id", id, "error", err)
			errs = append(errs, fmt.Errorf("auto-match %d: %w", id, err))
		}
		// Advance even when the row failed: the next pass must not retry a
		// broken row forever while the rest of the backlog waits.
		s.retryCursor.Store(id)
	}
	return errors.Join(errs...)
}

// autoMatchKinds lists the arr kinds auto-match may ask, strongest evidence
// first. A row that already proves a kind (a linked library row or instance) is
// asked on that kind alone; an unmatched release that proves nothing is asked
// on every enabled connection, because the release name is the only evidence
// and both libraries are legitimate.
func (s *Service) autoMatchKinds(ctx context.Context, row store.IdentifyCandidate) ([]string, error) {
	if proven := provenIdentifyKind(row); proven != "" {
		return []string{proven}, nil
	}
	conns, err := arr.ConfiguredConnections(ctx, s.settings)
	if err != nil {
		return nil, err
	}
	kinds := make([]string, 0, len(identifyKindOrder))
	for _, kind := range identifyKindOrder {
		for _, conn := range conns {
			if conn.Enabled && strings.TrimSpace(conn.BaseURL) != "" && conn.Kind == kind {
				kinds = append(kinds, kind)
				break
			}
		}
	}
	return kinds, nil
}

// perfectMatch is the auto-accept gate's decision: one pure function over the
// persisted row, the persisted identity outcome and the donor projection the
// listing renders. It says yes only when every clause of ADR-0026 holds, and a
// clause the gate cannot evaluate is a refusal, never a guess.
//
// mode is watch.options.process_mode. The predicate is deliberately narrower
// than "the row is approvable": an approval by the operator can overwrite a
// language or pick a track; an automatic approval fills a gap and nothing else.
func perfectMatch(row store.ImportCandidateSummary, identity donor.IdentityOutcome, view donorView, mode string) bool {
	if row.Status != string(store.ImportPendingApproval) {
		return false
	}
	if !row.Matched || row.MatchedLibraryCacheID <= 0 {
		return false
	}
	if row.ParseConfidence != "exact" {
		return false
	}
	if identity != donor.IdentityExact {
		return false
	}
	// A match with no evidence is a legacy row, not a licence to approve
	// (ADR-0026: the evidence is what makes the identity certain).
	if strings.TrimSpace(row.MatchedBy) == "" {
		return false
	}
	// Auto-accept is scoped to movies (ADR-0026): an exact episode match is the
	// operator's decision, and a multi-episode release never has one mux target.
	if row.MediaType != "movie" ||
		donor.ParksAsMulti(row.ParsedMultiEpisode, row.ParsedSeasonNumbers, row.ParsedEpisodeNumbers) {
		return false
	}
	// The target must be a real file: an approval for a gone target can only be
	// held.
	if !view.TargetExists {
		return false
	}
	// Unknown target audio refuses rather than reads as "lacks everything":
	// the gate cannot prove the gap it would fill.
	if !view.TargetLanguagesKnown {
		return false
	}
	if mode != settings.WatchProcessAutomatic {
		return false
	}
	// At least one wanted track, every wanted one filling both the target and
	// the vault. A second target-needed track (the listing demotes it to
	// wanted_mux_later) is refused because one approval carries one mux slot;
	// a vault-only or reuse track is an upgrade and stays the operator's.
	wanted := 0
	for _, track := range view.Tracks {
		if !track.Wanted {
			continue
		}
		wanted++
		if track.Reason != string(donor.ReasonWantedTargetAndVault) {
			return false
		}
	}
	return wanted > 0
}

// autoAccept offers one just-matched row to the gate. It is reached from two
// transitions that wrote the match: ingest (AutoMatch) and the post-switch
// retry (RetryUnmatched → AutoMatch). The pre-switch backlog is protected by the
// created_at/updated_at boundary below, not by keeping the retry away from the
// gate (ADR-0026 as amended).
//
// Every failure is logged and leaves the row pending_approval: a transient
// probe or store failure must not write an error into the row, and a gate that
// cannot prove its clauses does not approve. The store's guarded
// pending_approval UPDATE arbitrates a race with a manual match, reject or
// approve; the loser logs and stops.
func (s *Service) autoAccept(ctx context.Context, queueRowID int64) {
	if s.store == nil || s.store.DB == nil {
		return
	}
	summary, found, err := s.store.ImportCandidateSummaryByID(ctx, queueRowID)
	if err != nil {
		slog.Default().Warn("queue auto-accept: could not re-read the matched row",
			"component", "queue", "queue_id", queueRowID, "error", err)
		return
	}
	if !found {
		return
	}
	// The cheap half of the predicate first: no probe or vault read for a row
	// no clause could approve anyway. The movie-only, multi-episode and target
	// clauses are here too, so a matched episode or a target that is gone never
	// pays an ffprobe inside the single-flight ingest worker.
	if summary.Status != string(store.ImportPendingApproval) ||
		!summary.Matched || summary.MatchedLibraryCacheID <= 0 ||
		summary.ParseConfidence != "exact" ||
		donor.IdentityOutcome(summary.IdentityOutcome) != donor.IdentityExact ||
		strings.TrimSpace(summary.MatchedBy) == "" ||
		summary.MediaType != "movie" ||
		donor.ParksAsMulti(summary.ParsedMultiEpisode, summary.ParsedSeasonNumbers, summary.ParsedEpisodeNumbers) ||
		!isRegularFile(summary.TargetPath) || len(decodeLanguageList(summary.AudioLanguages)) == 0 {
		return
	}

	mode, since, known := s.watchProcessModeSince(ctx)
	if mode == settings.WatchProcessAutomatic {
		// #497: a row queued before automatic mode took effect is backlog, and
		// the backlog belongs to the operator even when the retry finds it a
		// perfect match. The boundary is watch.options' last write, which is the
		// best persisted evidence of when the mode became automatic.
		//
		// created_at has one-second resolution, so a row recorded in the same
		// second as the write is ambiguous. It is treated as post-switch
		// (`!created.Before`), because the alternative strands that same-second
		// ingest for ever: it would never be retried as eligible again. The
		// cost is that a backlog row created in the switch second can approve.
		// A non-automatic mode does not consult the boundary at all.
		created, ok := store.ParseTimestamp(summary.CreatedAt)
		if !ok || !known || created.Before(since) {
			slog.Default().Info("queue auto-accept: skipped, queued before automatic mode took effect",
				"component", "queue", "queue_id", queueRowID,
				"created_at", summary.CreatedAt, "mode_since", since.UTC().Format(time.RFC3339))
			return
		}
	}
	if mode != settings.WatchProcessAutomatic {
		slog.Default().Debug("queue auto-accept: skipped, process mode is not automatic",
			"component", "queue", "queue_id", queueRowID, "mode", mode)
		return
	}

	// The same cheap target resolution the HTTP approval runs, before the probe:
	// a vanished cache row, a non-movie target or a missing target refuses
	// without reading the donor.
	cacheID, target, err := s.approveTarget(ctx, summary, approveRequest{}, watchProbeTimeout)
	if err != nil {
		slog.Default().Debug("queue auto-accept: target refused, leaving the row pending",
			"component", "queue", "queue_id", queueRowID, "error", err)
		return
	}
	vault, err := s.store.VaultTracksForTarget(ctx, cacheID)
	if err != nil {
		slog.Default().Warn("queue auto-accept: could not read the vault tracks",
			"component", "queue", "queue_id", queueRowID, "error", err)
		return
	}
	// One probe: the projection and the approval both read the same media, so
	// the gate can never decide on one read and approve another. The gate is a
	// background projection, so it uses the listing's budget, not approve's.
	media, err := s.probeDonor(ctx, summary, watchProbeTimeout)
	if err != nil {
		slog.Default().Debug("queue auto-accept: donor could not be probed, leaving the row pending",
			"component", "queue", "queue_id", queueRowID, "error", err)
		return
	}
	// Re-read the posture after the probe: an operator switching to manual while
	// the donor is being read must not be approved. This narrows the window but
	// cannot close it: the mode is a settings fact, not a row fact, so the
	// guarded UPDATE (status and parse_confidence) cannot carry it. A flip
	// between this read and the write can still approve one row; the window is
	// the projection and the approval write, with no probe in it.
	mode = s.watchProcessMode(ctx)
	view := projectDonor(summary, donorObservationFor(summary), s.languagesPolicy(ctx), vault, nil, arrAvailability{}, media, nil)
	identity := donor.IdentityOutcome(summary.IdentityOutcome)
	if !perfectMatch(summary, identity, view, mode) {
		slog.Default().Debug("queue auto-accept: not a perfect match, leaving the row pending",
			"component", "queue", "queue_id", queueRowID, "state", view.State)
		return
	}

	req := approveRequest{Tracks: make([]approveTrack, 0, 1)}
	for _, track := range view.Tracks {
		if !track.Wanted {
			continue
		}
		req.Tracks = append(req.Tracks, approveTrack{
			StreamIndex: track.StreamIndex,
			// The probed language is the gate's fact, so nothing needs
			// confirming and no vault track is reused.
			LangISO2:          track.Language,
			LanguageConfirmed: false,
		})
	}
	if err := s.approveCandidate(ctx, summary, target, cacheID, media, req, approveOptions{
		AutoAccepted:      true,
		RequireExactMatch: true,
	}); err != nil {
		// The approval core's guarded write lost a race, or a read failed. The
		// row is whatever the winner made it; nothing is written here.
		slog.Default().Warn("queue auto-accept: approval refused, leaving the row as it is",
			"component", "queue", "queue_id", queueRowID, "error", err)
		return
	}
	slog.Default().Info("queue auto-accept: approved a perfect-match donor",
		"component", "queue", "queue_id", queueRowID, "library_cache_id", cacheID)
}

// watchProcessMode reads watch.options.process_mode. It is the thin wrapper for
// paths that only need the posture; the auto-accept boundary needs the write
// time too and calls watchProcessModeSince.
func (s *Service) watchProcessMode(ctx context.Context) string {
	mode, _, _ := s.watchProcessModeSince(ctx)
	return mode
}

// watchProcessModeSince reads watch.options.process_mode together with the time
// that row was last written. The time is the boundary ADR-0026's auto-approval
// compares a queue row's created_at against: a row queued earlier is backlog.
//
// A missing settings store, a read or decode failure and any value but
// "automatic" all answer manual with known=false: the fail-safe posture is never
// to auto-approve on a settings fault. An unreadable timestamp is known=false
// too, so a caller skips rather than treating "unknown" as "since forever".
func (s *Service) watchProcessModeSince(ctx context.Context) (mode string, since time.Time, known bool) {
	if s.settings == nil {
		return settings.WatchProcessManual, time.Time{}, false
	}
	raw, since, ok, err := s.settings.GetWithUpdatedAt(ctx, settings.KeyWatchOptions)
	if err != nil || !ok {
		return settings.WatchProcessManual, time.Time{}, false
	}
	var opts settings.WatchOptions
	if err := json.Unmarshal(raw, &opts); err != nil {
		return settings.WatchProcessManual, time.Time{}, false
	}
	known = !since.IsZero()
	if opts.ProcessMode == settings.WatchProcessAutomatic {
		return settings.WatchProcessAutomatic, since, known
	}
	return settings.WatchProcessManual, since, known
}
