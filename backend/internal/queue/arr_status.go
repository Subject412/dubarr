package queue

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"github.com/Subject412/dubarr/backend/internal/arr"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
)

// arrReadiness is the last recorded arr sync check for a not_identified row
// (may be stale until the next poll). It is a projection of
// settings.arr.connections plus arr_instances' last sync verdict; nothing here
// dials arr or writes a row.
type arrReadiness string

const (
	arrReachable        arrReadiness = "reachable"
	arrUnchecked        arrReadiness = "unchecked"
	arrNotConfigured    arrReadiness = "not_configured"
	arrConnectionFailed arrReadiness = "connection_failed"
	arrUnknown          arrReadiness = "unknown"
)

// arrAvailability is the read-time diagnosis carried by a not_identified row.
// It never leaves the listing as a donor state; it only chooses the sentence
// and the row's action.
type arrAvailability struct {
	Readiness arrReadiness
	// Kinds are the instances the sentence is about, in identifyKindOrder
	// (radarr, sonarr), so the wording is deterministic.
	Kinds []string
	// Cause is a fixed short clause for a single failed instance ("" when the
	// stored error is not one we classify, or when both kinds failed).
	Cause string
}

// arrAvailability answers, from settings and SQLite only, whether arr can be
// asked to identify a release. It performs one settings read and one
// arr_instances query per call; the listing calls it once, never per row.
func (s *Service) arrAvailability(ctx context.Context) arrAvailability {
	conns, err := arr.ConfiguredConnections(ctx, s.settings)
	if err != nil {
		slog.Default().Debug("queue: could not read the arr connections for a diagnosis",
			"component", "queue", "error", err)
		return arrAvailability{Readiness: arrUnknown}
	}
	if s.store == nil || s.store.DB == nil {
		return classifyArrAvailability(conns, nil)
	}
	rows, _, err := s.store.ArrLibraryHealth(ctx)
	if err != nil {
		slog.Default().Debug("queue: could not read the arr instance health for a diagnosis",
			"component", "queue", "error", err)
		// A configuration we can read still answers the question the row needs:
		// with nothing enabled it is not_configured, and an enabled instance we
		// could not check is unchecked, not unknown. The health row is a cache of
		// the last pass; failing to read it must not hide Identify while an
		// enabled connection may still answer.
		return classifyArrAvailability(conns, nil)
	}
	return classifyArrAvailability(conns, rows)
}

// classifyArrAvailability is the pure half: the configured connections and the
// stored arr_instances health become one diagnosis. Reachable wins over
// unchecked (arr has answered at least once), unchecked wins over failed (an
// instance we never asked may still work), and only when every enabled
// instance has failed does the row lose its Identify action. A configured but
// disabled instance is never reachable: settings decides enabled, not a stale
// green health row.
func classifyArrAvailability(conns []settings.ArrConnection, rows []store.ArrInstanceHealth) arrAvailability {
	configured := map[string]bool{}
	enabled := map[string]bool{}
	for _, conn := range conns {
		if conn.Kind == "" {
			continue
		}
		configured[conn.Kind] = true
		if conn.Enabled && strings.TrimSpace(conn.BaseURL) != "" {
			enabled[conn.Kind] = true
		}
	}
	ordered := func(set map[string]bool) []string {
		out := make([]string, 0, len(identifyKindOrder))
		for _, kind := range identifyKindOrder {
			if set[kind] {
				out = append(out, kind)
			}
		}
		return out
	}
	enabledKinds := ordered(enabled)
	if len(enabledKinds) == 0 {
		return arrAvailability{Readiness: arrNotConfigured, Kinds: ordered(configured)}
	}

	// arr_instances.type has no UNIQUE, so a kind can carry more than one row
	// (a replaced instance whose old row was not cleaned up). Settings still
	// decides whether the kind is enabled; the verdict then follows the same
	// precedence as a mixed install: a success answers, a never-attempted row
	// may still work, and only a kind whose every row failed is failed.
	health := make(map[string][]store.ArrInstanceHealth, len(rows))
	for _, row := range rows {
		health[row.Kind] = append(health[row.Kind], row)
	}

	var reachable, unchecked, failed []string
	for _, kind := range enabledKinds {
		rowsForKind := health[kind]
		var hasSuccess, hasUnchecked bool
		for _, row := range rowsForKind {
			switch {
			case !row.LastOK.Valid:
				hasUnchecked = true
			case row.LastOK.Bool:
				hasSuccess = true
			}
		}
		switch {
		case hasSuccess:
			reachable = append(reachable, kind)
		case len(rowsForKind) == 0 || hasUnchecked:
			unchecked = append(unchecked, kind)
		default:
			failed = append(failed, kind)
		}
	}

	switch {
	case len(reachable) > 0:
		return arrAvailability{Readiness: arrReachable}
	case len(unchecked) > 0:
		return arrAvailability{Readiness: arrUnchecked, Kinds: unchecked}
	default:
		avail := arrAvailability{Readiness: arrConnectionFailed, Kinds: failed}
		// A cause is only unambiguous when exactly one instance failed; two
		// causes would need two clauses and a second setting link.
		if len(failed) == 1 {
			for _, row := range health[failed[0]] {
				if cause := arrFailureCause(row.LastError.String); cause != "" {
					avail.Cause = cause
					break
				}
			}
		}
		return avail
	}
}

// kind names the one instance the sentence and the settings link are about,
// "" when both or neither apply.
func (a arrAvailability) kind() string {
	if len(a.Kinds) == 1 {
		return a.Kinds[0]
	}
	return ""
}

// arrFailureCause maps the already-scrubbed last_sync_error to one fixed
// clause. The stored text is never echoed: only these classifications leave
// the server, so a pathological error cannot leak a URL or a body.
func arrFailureCause(lastError string) string {
	lower := strings.ToLower(lastError)
	switch {
	case strings.Contains(lower, "authentication failed"),
		strings.Contains(lower, "http 401"),
		strings.Contains(lower, "http 403"):
		return "the API key was rejected"
	case strings.Contains(lower, "network error"):
		return "it could not be reached"
	case strings.Contains(lower, "does not serve /api/"):
		return "it does not serve the API version dubarr requires"
	case strings.Contains(lower, "has no api key"):
		return "its API key is missing"
	default:
		return ""
	}
}

// arrKindLabel is the product name the UI shows for an arr kind.
func arrKindLabel(kind string) string {
	switch kind {
	case string(arr.KindRadarr):
		return "Radarr"
	case string(arr.KindSonarr):
		return "Sonarr"
	}
	return kind
}

// arrKindsPhrase names the kinds in identifyKindOrder ("Radarr", "Sonarr" or
// "Radarr and Sonarr") so a two-instance sentence reads naturally.
func arrKindsPhrase(kinds []string) string {
	names := make([]string, 0, len(identifyKindOrder))
	for _, kind := range identifyKindOrder {
		if slices.Contains(kinds, kind) {
			names = append(names, arrKindLabel(kind))
		}
	}
	switch len(names) {
	case 1:
		return names[0]
	default:
		return "Radarr and Sonarr"
	}
}

// notIdentifiedReason is the only place a not_identified sentence is worded.
// The zero value means "not diagnosed" and keeps the neutral sentence, so the
// match response and the auto-match gate do not gain a diagnosis they did not
// take.
func (a arrAvailability) notIdentifiedReason() string {
	switch a.Readiness {
	case arrNotConfigured:
		return "No Radarr or Sonarr connection is set up or enabled; set one up or enable it in Settings → Radarr/Sonarr."
	case arrConnectionFailed:
		if len(a.Kinds) == 1 {
			label := arrKindLabel(a.Kinds[0])
			sentence := "The " + label + " connection failed"
			if a.Cause != "" {
				sentence += ": " + a.Cause
			}
			return sentence + ". Check the " + label + " card in Settings → Radarr/Sonarr."
		}
		return "The " + arrKindsPhrase(a.Kinds) + " connections failed. Check them in Settings → Radarr/Sonarr."
	case arrUnchecked:
		if len(a.Kinds) == 1 {
			return "The " + arrKindLabel(a.Kinds[0]) + " connection has not been checked yet; identify the release, or test it in Settings → Radarr/Sonarr."
		}
		return "The " + arrKindsPhrase(a.Kinds) + " connections have not been checked yet; identify the release, or test them in Settings → Radarr/Sonarr."
	case arrUnknown:
		return "dubarr could not read the arr connection state; check Settings → Radarr/Sonarr."
	default:
		return "arr has not proved a title; identify it or match it manually."
	}
}
