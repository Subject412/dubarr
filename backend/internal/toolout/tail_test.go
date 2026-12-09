package toolout

import (
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTail(t *testing.T) {
	tests := []struct {
		name string
		out  string
		want string
		// contains/absent keep the table readable where an exact string would
		// repeat a dozen banner lines just to differ in one.
		contains []string
		absent   []string
	}{
		{
			name: "empty output",
			out:  "",
			want: "",
		},
		{
			name: "whitespace only",
			out:  " \n\t\n\r\n  \n",
			want: "",
		},
		{
			name: "short output is kept whole",
			out:  "one\ntwo\nthree",
			want: "one\ntwo\nthree",
		},
		{
			name: "ffmpeg failure surfaces the cause not the banner",
			out: strings.Join([]string{
				"Input #0, matroska,webm, from 'in.mka':",
				"  Duration: 01:00:00.00, start: 0.000000, bitrate: 1536 kb/s",
				"  Stream #0:0(pol): Audio: pcm_s24le, 48000 Hz, 5.1(side), s32 (24 bit)",
				"Stream mapping:",
				"  Stream #0:0 -> #0:0 (pcm_s24le (native) -> opus (libopus))",
				"Press [q] to stop, [?] for help",
				"[aost#0:0/libopus] [enc:libopus] Could not open encoder before EOF",
				"[aost#0:0/libopus] Task finished with error code: -22 (Invalid argument)",
				"[aost#0:0/libopus] Terminating thread with return code -22 (Invalid argument)",
				"Conversion failed!",
			}, "\n"),
			contains: []string{
				"Could not open encoder before EOF",
				"Invalid argument",
				"Conversion failed!",
			},
			absent: []string{"Input #0", "Duration: 01:00:00"},
		},
		{
			name: "mkvmerge failure keeps its trailing Error line",
			out: strings.Join([]string{
				"mkvmerge v104.0 ('A better way') 64-bit",
				"'in.mkv': Using the demultiplexer for the format 'Matroska'.",
				"mkvmerge: Error: 'audio.flac' cannot be read: No such file or directory",
			}, "\n"),
			contains: []string{"mkvmerge: Error: 'audio.flac' cannot be read: No such file or directory"},
		},
		{
			name: "no keyword keeps the last lines",
			out:  "line 1\nline 2\nline 3\nline 4",
			want: "line 1\nline 2\nline 3\nline 4",
		},
		{
			name: "no keyword and too many lines keeps the most recent eight",
			out:  numberedLines(20),
			contains: []string{
				"line 13", "line 14", "line 15", "line 16", "…",
				"line 17", "line 18", "line 19", "line 20",
			},
			absent: []string{"line 1\n", "line 12\n"},
		},
		{
			name: "CRLF is normalised",
			out:  "one\r\ntwo\r\nError: bad\r\n",
			want: "two\nError: bad",
		},
		{
			name: "blank lines between entries are dropped",
			out:  "first\n\n\nError: boom\n\n",
			want: "first\nError: boom",
		},
		{
			name: "error anchor starts one line before the first match",
			out:  "alpha\nbeta\ngamma\nError: boom\ndelta",
			want: "gamma\nError: boom\ndelta",
		},
		{
			name: "case-insensitive match",
			out:  "start\nCOULD NOT OPEN ENCODER\nend",
			want: "start\nCOULD NOT OPEN ENCODER\nend",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Tail([]byte(tc.out))
			if tc.want != "" || tc.contains == nil {
				if got != tc.want {
					t.Fatalf("Tail() = %q, want %q", got, tc.want)
				}
			}
			for _, want := range tc.contains {
				if !strings.Contains(got, want) {
					t.Errorf("Tail() = %q, want it to contain %q", got, want)
				}
			}
			for _, absent := range tc.absent {
				if strings.Contains(got, absent) {
					t.Errorf("Tail() = %q, do not want %q", got, absent)
				}
			}
			if !utf8.ValidString(got) {
				t.Errorf("Tail() = %q, not valid UTF-8", got)
			}
			if len(got) > maxBytes {
				t.Errorf("Tail() is %d bytes, want at most %d", len(got), maxBytes)
			}
			body := strings.TrimPrefix(got, ellipsis+"\n")
			if body != "" && strings.Count(body, "\n")+1 > maxLines {
				t.Errorf("Tail() has more than %d lines: %q", maxLines, got)
			}
		})
	}
}

func TestTailByteCap(t *testing.T) {
	// Twenty lines of ~100 bytes each: only a handful fit under the cap, and
	// the kept lines must be whole recent ones, not a partial first line.
	var lines []string
	for i := 0; i < 20; i++ {
		lines = append(lines, strings.Repeat(string(rune('a'+i%26)), 96))
	}
	out := strings.Join(lines, "\n")

	got := Tail([]byte(out))
	if len(got) > maxBytes {
		t.Fatalf("Tail() is %d bytes, want at most %d", len(got), maxBytes)
	}
	if !strings.HasPrefix(got, "…") {
		t.Fatalf("Tail() = %q, want a trimmed marker", got)
	}
	for _, line := range strings.Split(got, "\n") {
		if line == "…" {
			continue
		}
		if len(line) != 96 || strings.Trim(line, line[:1]) != "" {
			t.Fatalf("Tail() kept a partial line %q", line)
		}
	}
	// The most recent line is the one worth keeping.
	if !strings.HasSuffix(got, lines[len(lines)-1]) {
		t.Fatalf("Tail() = %q, want it to end with the last line", got)
	}
}

func TestTailLongSingleLine(t *testing.T) {
	// A single line past the cap: keep its tail, on a rune boundary.
	out := strings.Repeat("é", 400) // 800 bytes
	got := Tail([]byte(out))
	if len(got) > maxBytes {
		t.Fatalf("Tail() is %d bytes, want at most %d", len(got), maxBytes)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("Tail() = %q, not valid UTF-8", got)
	}
	if !strings.HasPrefix(got, "…") {
		t.Fatalf("Tail() = %q, want a trimmed marker", got)
	}
	if !strings.HasSuffix(got, "é") {
		t.Fatalf("Tail() = %q, want the end of the line", got)
	}
}

func TestTailLongMultibyteLines(t *testing.T) {
	var lines []string
	for i := 0; i < 10; i++ {
		lines = append(lines, strings.Repeat("é", 60)) // 120 bytes each
	}
	got := Tail([]byte(strings.Join(lines, "\n")))
	if len(got) > maxBytes {
		t.Fatalf("Tail() is %d bytes, want at most %d", len(got), maxBytes)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("Tail() = %q, not valid UTF-8", got)
	}
}

func numberedLines(n int) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		if i > 1 {
			b.WriteByte('\n')
		}
		b.WriteString("line ")
		b.WriteString(strconv.Itoa(i))
	}
	return b.String()
}
