// Package toolout turns a media tool's combined output into the bounded tail a
// job error needs.
//
// ffmpeg writes its diagnosis after a long banner and a stream dump, so the
// first line of a failed run is `Input #0, …` and carries no cause. [Tail]
// keeps the recent lines that do: the last window of non-empty lines, anchored
// at the first line that reads like a failure, bounded in lines and bytes, and
// marked with `…` when earlier output was dropped. The result is display text,
// not a parse target: callers flatten it when one line is required.
package toolout

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	// maxLines bounds one excerpt so a stack of ffmpeg frames cannot bloat the
	// stored error.
	maxLines = 8
	// maxBytes bounds the rendered excerpt, including the `…` marker.
	maxBytes = 600
	// window is how many recent non-empty lines the search looks at: ffmpeg
	// prints its cause lines just before `Conversion failed!`, which is
	// usually the last line.
	window = 10
	// ellipsis marks dropped leading output.
	ellipsis = "…"
)

// reInteresting is the failure vocabulary of ffmpeg, ffprobe and mkvmerge.
var reInteresting = regexp.MustCompile(`(?i)(error|invalid|failed|failure|not supported|unsupported|cannot|could not|unable|no such|unknown encoder|unknown format|conversion failed)`)

// Tail returns the meaningful end of out: the last non-empty lines, starting up
// to one line before the first failure-looking line in the recent window, at
// most maxLines lines and maxBytes bytes. Earlier output is replaced by a `…`
// prefix; output with nothing on it yields "".
func Tail(out []byte) string {
	lines := nonEmptyLines(out)
	if len(lines) == 0 {
		return ""
	}

	trimmed := false
	if len(lines) > window {
		lines = lines[len(lines)-window:]
		trimmed = true
	}
	// The line cap is applied before the anchor so the anchor cannot be
	// trimmed away by the cap itself: both bounds keep the recent end.
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
		trimmed = true
	}
	start := 0
	for i, line := range lines {
		if reInteresting.MatchString(line) {
			if i > 0 {
				start = i - 1
			}
			break
		}
	}
	lines = lines[start:]

	// Reserve the marker up front so every rendered result, trimmed or not,
	// stays under one budget.
	prefix := ellipsis + "\n"
	budget := maxBytes - len(prefix)

	kept := 0
	size := 0
	for i := len(lines) - 1; i >= 0; i-- {
		add := len(lines[i])
		if kept > 0 {
			add++ // the newline separator
		}
		if size+add > budget {
			break
		}
		size += add
		kept++
	}
	if kept == 0 {
		// One line alone is longer than the budget: keep its tail, cut on a
		// rune boundary so the excerpt stays valid UTF-8.
		return prefix + tailBytes(lines[len(lines)-1], budget)
	}
	if kept < len(lines) {
		trimmed = true
	}
	body := strings.Join(lines[len(lines)-kept:], "\n")
	if trimmed {
		return prefix + body
	}
	return body
}

// nonEmptyLines normalises CRLF, trims the right of each line and drops blank
// ones.
func nonEmptyLines(out []byte) []string {
	s := strings.ReplaceAll(string(out), "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	var lines []string
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimRight(line, " \t")
		if strings.TrimSpace(line) == "" {
			continue
		}
		lines = append(lines, line)
	}
	return lines
}

// tailBytes returns the last n bytes of s without splitting a rune.
func tailBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[len(s)-n:]
	for len(s) > 0 && !utf8.RuneStart(s[0]) {
		s = s[1:]
	}
	return s
}
