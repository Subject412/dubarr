package vaultpath

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Subject412/dubarr/backend/internal/naming"
)

// TestFolderDerivesTheProjectedFolder is the derivation table: the media root's
// own folder name plus the path inside it, never the arr naming settings.
func TestFolderDerivesTheProjectedFolder(t *testing.T) {
	tests := []struct {
		name    string
		vault   string
		target  string
		media   string
		roots   []string
		folder  string
		title   string
		failure Failure
	}{
		{
			name:   "movie root",
			target: "/content/movies/Shrek (2001)/f.mkv",
			roots:  []string{"/content/movies"},
			folder: "movies/Shrek (2001)",
			title:  "movies/Shrek (2001)",
		},
		{
			name:   "parent root prefixes its own folder name",
			target: "/content/movies/Shrek (2001)/f.mkv",
			roots:  []string{"/content"},
			folder: "content/movies/Shrek (2001)",
			title:  "content/movies/Shrek (2001)",
		},
		{
			name:   "episode keeps the season segment the arr path carries",
			target: "/content/tvseries/Show/Season 01/e.mkv",
			media:  "/content/tvseries/Show",
			roots:  []string{"/content/tvseries"},
			folder: "tvseries/Show/Season 01",
			title:  "tvseries/Show",
		},
		{
			name:   "anime movie root",
			target: "/content/animemovies/Akira (1988)/f.mkv",
			roots:  []string{"/content/animemovies"},
			folder: "animemovies/Akira (1988)",
			title:  "animemovies/Akira (1988)",
		},
		{
			name:   "a file directly in the root maps to the root's folder name",
			target: "/content/movies/f.mkv",
			roots:  []string{"/content/movies"},
			folder: "movies",
			title:  "movies",
		},
		{
			name:    "a target outside every root cannot be projected",
			target:  "/content/movies/f.mkv",
			roots:   []string{"/media/movies"},
			failure: FailureOutsideRoots,
		},
		{
			name:   "the longest matching root wins",
			vault:  "/vault",
			target: "/content/movies/4K/f.mkv",
			roots:  []string{"/content/movies", "/content/movies/4K"},
			folder: "4K",
			title:  "4K",
		},
		{
			// #192.1: a skipped root must not disturb the longest-match rule
			// for the roots that remain.
			name:   "a root nested with the vault does not disturb the longest match",
			vault:  "/vault",
			target: "/content/movies/4K/f.mkv",
			roots:  []string{"/content/movies", "/content/movies/4K", "/vault/library"},
			folder: "4K",
			title:  "4K",
		},
		{
			name:    "a root inside the vault is skipped",
			vault:   "/vault",
			target:  "/vault/library/Shrek (2001)/f.mkv",
			roots:   []string{"/vault/library"},
			failure: FailureOutsideRoots,
		},
		{
			name:    "a root that is the vault is skipped",
			vault:   "/vault",
			target:  "/vault/Shrek (2001)/f.mkv",
			roots:   []string{"/vault/"},
			failure: FailureOutsideRoots,
		},
		{
			name:    "a root that contains the vault is skipped",
			vault:   "/content/vault",
			target:  "/content/movies/Shrek (2001)/f.mkv",
			roots:   []string{"/content"},
			failure: FailureOutsideRoots,
		},
		{
			name:   "the valid root wins when a nested one is skipped",
			vault:  "/vault",
			target: "/content/movies/Shrek (2001)/f.mkv",
			roots:  []string{"/vault/library", "/content/movies"},
			folder: "movies/Shrek (2001)",
			title:  "movies/Shrek (2001)",
		},
		{
			// The vault itself sits under one configured root and equals the
			// other: every candidate overlaps it, so there is no projection.
			name:    "every root overlapping the vault leaves nothing to project",
			vault:   "/content/movies/4K",
			target:  "/content/movies/Shrek (2001)/f.mkv",
			roots:   []string{"/content/movies", "/content/movies/4K"},
			failure: FailureOutsideRoots,
		},
		{
			name:   "an unset vault drops nothing",
			vault:  "",
			target: "/content/movies/Shrek (2001)/f.mkv",
			roots:  []string{"/content/movies"},
			folder: "movies/Shrek (2001)",
			title:  "movies/Shrek (2001)",
		},
		{
			name:   "a vault sibling sharing a prefix drops nothing",
			vault:  "/vaulted",
			target: "/content/movies/Shrek (2001)/f.mkv",
			roots:  []string{"/content/movies"},
			folder: "movies/Shrek (2001)",
			title:  "movies/Shrek (2001)",
		},
		{
			name:    "an empty target has no arr target",
			target:  "",
			roots:   []string{"/content/movies"},
			failure: FailureNoTarget,
		},
		{
			name:    "a whitespace target has no arr target",
			target:  "   ",
			roots:   []string{"/content/movies"},
			failure: FailureNoTarget,
		},
		{
			name:    "a relative target is never resolved against the CWD",
			target:  "content/movies/f.mkv",
			roots:   []string{"/content/movies"},
			failure: FailureOutsideRoots,
		},
		{
			name:    "a sibling whose name shares a prefix is outside the root",
			target:  "/content/movies2/f.mkv",
			roots:   []string{"/content/movies"},
			failure: FailureOutsideRoots,
		},
		{
			name:    "a root of / has no usable folder name",
			target:  "/content/movies/f.mkv",
			roots:   []string{"/"},
			failure: FailureOutsideRoots,
		},
		{
			name:    "an empty root is skipped",
			target:  "/content/movies/f.mkv",
			roots:   []string{""},
			failure: FailureOutsideRoots,
		},
		{
			name:    "no configured roots cannot project anything",
			target:  "/content/movies/f.mkv",
			roots:   nil,
			failure: FailureOutsideRoots,
		},
		{
			name:   "trailing and doubled slashes clean up",
			target: "/content/movies//Shrek (2001)/f.mkv",
			roots:  []string{"/content/movies/"},
			folder: "movies/Shrek (2001)",
			title:  "movies/Shrek (2001)",
		},
		{
			name:   "a root with a dot-dot component is cleaned before matching",
			target: "/content/movies/f.mkv",
			roots:  []string{"/content/../content/movies"},
			folder: "movies",
			title:  "movies",
		},
		{
			name:   "duplicate roots are stable",
			target: "/content/movies/Shrek (2001)/f.mkv",
			roots:  []string{"/content/movies", "/content/movies/"},
			folder: "movies/Shrek (2001)",
			title:  "movies/Shrek (2001)",
		},
		{
			name:    "a target escaping its root with dot-dot is refused",
			target:  "/content/movies/../../etc/passwd",
			roots:   []string{"/content/movies"},
			failure: FailureOutsideRoots,
		},
		{
			name:   "a target path around the root is trimmed first",
			target: "  /content/movies/Shrek (2001)/f.mkv  ",
			roots:  []string{"/content/movies"},
			folder: "movies/Shrek (2001)",
			title:  "movies/Shrek (2001)",
		},
		{
			name:   "a series title folder falls back when the show folder is outside the roots",
			target: "/content/tvseries/Show/Season 01/e.mkv",
			media:  "/elsewhere/Show",
			roots:  []string{"/content/tvseries"},
			folder: "tvseries/Show/Season 01",
			title:  "tvseries/Show/Season 01",
		},
		{
			name:   "an empty media folder falls back to the episode folder",
			target: "/content/tvseries/Show/Season 01/e.mkv",
			roots:  []string{"/content/tvseries"},
			folder: "tvseries/Show/Season 01",
			title:  "tvseries/Show/Season 01",
		},
		{
			name:   "a relative media folder is not resolved against the CWD",
			target: "/content/tvseries/Show/Season 01/e.mkv",
			media:  "tvseries/Show",
			roots:  []string{"/content/tvseries"},
			folder: "tvseries/Show/Season 01",
			title:  "tvseries/Show/Season 01",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, failure := Folder(tc.vault, tc.target, tc.media, tc.roots)
			if failure != tc.failure {
				t.Fatalf("Folder(%q) failure = %q, want %q", tc.target, failure, tc.failure)
			}
			if tc.failure != FailureNone {
				if got != (Projection{}) {
					t.Fatalf("failed projection = %+v, want the zero value", got)
				}
				return
			}
			if got.Folder != tc.folder {
				t.Errorf("Folder = %q, want %q", got.Folder, tc.folder)
			}
			if got.TitleFolder != tc.title {
				t.Errorf("TitleFolder = %q, want %q", got.TitleFolder, tc.title)
			}
		})
	}
}

// TestFolderDerivedFoldersNeverEscape pins the belt-and-braces guard on the
// derived value, not just on the relative path it came from.
func TestFolderDerivedFoldersNeverEscape(t *testing.T) {
	_, failure := Folder("", "/content/movies/f.mkv", "", []string{"/content/movies/../../.."})
	// The root cleans to "/" and is unusable, so nothing is derived at all.
	if failure != FailureOutsideRoots {
		t.Fatalf("failure = %q, want %q", failure, FailureOutsideRoots)
	}
}

func mustTemplate(t *testing.T, raw string) naming.Template {
	t.Helper()
	tmpl, err := naming.Parse(raw)
	if err != nil {
		t.Fatalf("Parse(%q): %v", raw, err)
	}
	return tmpl
}

func TestExpectedRendersTheTemplateStemInsideTheProjectedFolder(t *testing.T) {
	movie := mustTemplate(t, "{Title} ({Year}) [{Variant} {Codec} {Channels}]")
	episode := mustTemplate(t, "{Title} - S{Season:00}E{Episode:00} - {Episode Title}")

	movieTrack := naming.Track{
		Title: "Shrek", Year: 2001, Variant: "dubbing", Codec: "eac3",
		Channels: "5.1", LangISO2: "pl",
	}
	episodeTrack := naming.Track{
		Title: "The Office", Year: 2005, Season: 2, Episode: 3,
		EpisodeTitle: "Office Olympics", LangISO2: "pl",
	}

	got, err := Expected(movieTrack, "movie", Projection{Folder: "movies/Shrek (2001)"}, movie, episode)
	if err != nil {
		t.Fatalf("Expected(movie): %v", err)
	}
	if want := "movies/Shrek (2001)/Shrek (2001) [Dubbing EAC3 5.1].pl.mka"; got != want {
		t.Fatalf("movie path = %q, want %q", got, want)
	}

	got, err = Expected(episodeTrack, "series", Projection{Folder: "tvseries/Show/Season 01"}, movie, episode)
	if err != nil {
		t.Fatalf("Expected(series): %v", err)
	}
	if want := "tvseries/Show/Season 01/The Office - S02E03 - Office Olympics.pl.mka"; got != want {
		t.Fatalf("episode path = %q, want %q", got, want)
	}

	// An empty folder means the vault root: the stem is the whole path.
	got, err = Expected(movieTrack, "movie", Projection{}, movie, episode)
	if err != nil {
		t.Fatalf("Expected(root): %v", err)
	}
	if want := "Shrek (2001) [Dubbing EAC3 5.1].pl.mka"; got != want {
		t.Fatalf("root path = %q, want %q", got, want)
	}

	// Anything that is not "series" renders the movie template.
	if _, err := Expected(movieTrack, "", Projection{Folder: "movies"}, movie, episode); err != nil {
		t.Fatalf("Expected(unknown media type): %v", err)
	}
}

func TestExpectedRefusesOverLongPathsAndInvalidStems(t *testing.T) {
	movie := mustTemplate(t, "{Title}")
	episode := mustTemplate(t, "{Title}")

	_, err := Expected(
		naming.Track{Title: "Shrek", LangISO2: "pl"},
		"movie",
		Projection{Folder: strings.Repeat("d", naming.MaxPathBytes)},
		movie, episode,
	)
	if err == nil {
		t.Fatal("an over-long path was accepted")
	}
	if !strings.Contains(err.Error(), "limit") {
		t.Fatalf("error = %v, want the byte limit", err)
	}

	_, err = Expected(
		naming.Track{Title: strings.Repeat("a", naming.MaxStemBytes+1), LangISO2: "pl"},
		"movie",
		Projection{Folder: "movies"},
		movie, episode,
	)
	if err == nil {
		t.Fatal("an invalid stem was accepted")
	}
}

// TestResolveRefusesRelativePathsThatEscapeTheVault is the containment table:
// ".." at the start, ".." in the middle, and ".." after a symlinked component.
// The last case is why the check resolves the filesystem instead of only
// cleaning the string: filepath.Clean would erase the escape.
func TestResolveRefusesRelativePathsThatEscapeTheVault(t *testing.T) {
	vault := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(vault, "escape")); err != nil {
		t.Fatalf("symlink escape: %v", err)
	}

	tests := []struct {
		name   string
		stored string
	}{
		{"dot-dot at the start", "../outside/f.pl.mka"},
		{"dot-dot in the middle", "movies/../../outside/f.pl.mka"},
		{"dot-dot after a symlink", "escape/../outside/f.pl.mka"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := Resolve(vault, tc.stored); got != "" {
				t.Fatalf("Resolve(%q) = %q, want the empty escape marker", tc.stored, got)
			}
			if got, ok := ResolveWithin(vault, tc.stored); ok || got != "" {
				t.Fatalf("ResolveWithin(%q) = (%q, %v), want (\"\", false)", tc.stored, got, ok)
			}
		})
	}

	// Control: a normal relative path still resolves under the vault.
	resolved, ok := ResolveWithin(vault, "movies/Shrek (2001)/f.pl.mka")
	if !ok {
		t.Fatal("ResolveWithin refused an ordinary relative path")
	}
	if want := filepath.Join(vault, "movies/Shrek (2001)/f.pl.mka"); resolved != want {
		t.Fatalf("ResolveWithin = %q, want %q", resolved, want)
	}
}

func TestResolveAcceptsBothStoredShapes(t *testing.T) {
	tests := []struct {
		name   string
		vault  string
		stored string
		want   string
	}{
		{"relative", "/vault", "movies/Shrek (2001)/f.pl.mka", "/vault/movies/Shrek (2001)/f.pl.mka"},
		{"relative with a trailing vault slash", "/vault/", "movies/f.pl.mka", "/vault/movies/f.pl.mka"},
		{"legacy absolute", "/vault", "/media/dubarr/vault/movies/f.pl.mka", "/media/dubarr/vault/movies/f.pl.mka"},
		{"legacy absolute is cleaned", "/vault", "/media//dubarr/./vault/movies/f.pl.mka", "/media/dubarr/vault/movies/f.pl.mka"},
		{"empty means unknown, not the vault root", "/vault", "", ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := Resolve(tc.vault, tc.stored); got != tc.want {
				t.Fatalf("Resolve(%q, %q) = %q, want %q", tc.vault, tc.stored, got, tc.want)
			}
		})
	}
}
