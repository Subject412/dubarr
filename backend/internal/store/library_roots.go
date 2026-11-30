// Library roots read surface (#194): the root folders the mirror recorded on its
// rows, and how many titles each one holds.
//
// These are the arr's own roots as of the last sync, kept on
// arr_library_cache.root_folder_path (migration 0004). Reading them here is what
// lets the Library tabs and the vault projection work with no network call, so a
// root list does not fail when the arr is down. The reads are grouped queries —
// never one query per root — because the tab count is a handful at most but the
// row count is the whole library.
package store

import (
	"context"
	"fmt"
)

// RootFolderCount is one root folder with the number of titles the mirror holds
// under it. Path "" is the bucket for rows whose sync matched no configured root
// (root_folder_path is NULL or empty); it is counted rather than dropped, so an
// item can never disappear from every tab.
type RootFolderCount struct {
	Path   string
	Titles int
}

// rootFolderCountQuery picks the per-kind counting query. A Radarr title is one
// movie row; a Sonarr title is a series, however many episode rows it has, so
// the episode query counts distinct series — the number the tab badge names.
// !includeUnmonitored adds the movie visibility predicate: a hidden movie is not
// a title in that tab. The Sonarr count never takes it, because every series is
// listed whatever its episodes' flags say.
func rootFolderCountQuery(mediaType string, includeUnmonitored bool) (string, error) {
	switch mediaType {
	case "movie":
		monitored := ""
		if !includeUnmonitored {
			monitored = " AND c.monitored = 1"
		}
		return `SELECT COALESCE(c.root_folder_path, ''), COUNT(*)
		          FROM arr_library_cache c
		         WHERE c.media_type = 'movie'` + monitored + `
		         GROUP BY COALESCE(c.root_folder_path, '')
		         ORDER BY COALESCE(c.root_folder_path, '')`, nil
	case "episode":
		return `SELECT COALESCE(c.root_folder_path, ''), COUNT(DISTINCT c.series_id)
		          FROM arr_library_cache c
		         WHERE c.media_type = 'episode'
		         GROUP BY COALESCE(c.root_folder_path, '')
		         ORDER BY COALESCE(c.root_folder_path, '')`, nil
	default:
		return "", fmt.Errorf("%w: media type %q", ErrInvalidLibraryFilter, mediaType)
	}
}

// RootFolderCounts counts the mirror's titles under every recorded root folder
// for one media type ("movie" for Radarr, "episode" for Sonarr), in one grouped
// query. The "" bucket is included, so a row whose sync matched no root still
// has a count to show. Unmonitored rows are counted.
func (s *Store) RootFolderCounts(ctx context.Context, mediaType string) ([]RootFolderCount, error) {
	return s.RootFolderCountsFiltered(ctx, mediaType, true)
}

// RootFolderCountsFiltered is RootFolderCounts with the visibility setting
// applied: includeUnmonitored=false drops unmonitored movies from their root's
// title count (a movie the list hides is not a title in that tab). The episode
// count is unaffected either way — every series is still listed.
func (s *Store) RootFolderCountsFiltered(ctx context.Context, mediaType string, includeUnmonitored bool) ([]RootFolderCount, error) {
	query, err := rootFolderCountQuery(mediaType, includeUnmonitored)
	if err != nil {
		return nil, err
	}
	rows, err := s.DB.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("store: count %s root folders: %w", mediaType, err)
	}
	defer rows.Close()

	out := []RootFolderCount{}
	for rows.Next() {
		var row RootFolderCount
		if err := rows.Scan(&row.Path, &row.Titles); err != nil {
			return nil, fmt.Errorf("store: scan %s root folder count: %w", mediaType, err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate %s root folder counts: %w", mediaType, err)
	}
	return out, nil
}

// DistinctLibraryRoots lists the root folders the mirror recorded, deduped and
// sorted, with the "" bucket excluded: a projection boundary of "no root" is not
// a folder a file can be archived under. It is the vault projection's root list
// (ADR-0025), read from the DB so archiving never waits on a network call.
func (s *Store) DistinctLibraryRoots(ctx context.Context) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT DISTINCT c.root_folder_path
		   FROM arr_library_cache c
		  WHERE c.root_folder_path IS NOT NULL AND c.root_folder_path <> ''
		  ORDER BY c.root_folder_path`)
	if err != nil {
		return nil, fmt.Errorf("store: read distinct library roots: %w", err)
	}
	defer rows.Close()

	out := []string{}
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return nil, fmt.Errorf("store: scan library root: %w", err)
		}
		out = append(out, path)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate library roots: %w", err)
	}
	return out, nil
}
