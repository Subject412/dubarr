// Package mkvident runs mkvmerge's `-J` identification with the shared retry
// boundary and versioned failures used by extraction and the processing gate.
package mkvident

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// maxVersionToken bounds the version token copied into a stored failure reason;
// the banner is third-party output and must not make the label unbounded.
const maxVersionToken = 32

// Exec runs a tool and returns its stdout and stderr separately, so mkvmerge's
// warning lines never contaminate the identification JSON. Tests substitute it.
type Exec func(ctx context.Context, name string, args ...string) (stdout, stderr []byte, err error)

// Command is the production Exec.
func Command(ctx context.Context, name string, args ...string) (stdout, stderr []byte, err error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	err = cmd.Run()
	return out.Bytes(), errBuf.Bytes(), err
}

// Identify returns the identification document from `<bin> -J <path>`.
//
// decode runs on stdout only. A decode failure is retried exactly once with the
// same argv: the reported failure (#243) is non-deterministic output, not a bad
// donor. A non-zero exit, a signal or a cancelled context is never retried.
// prefix names the calling feature ("extract", "gate") in the error text.
func Identify(ctx context.Context, run Exec, bin, path, prefix string, decode func([]byte) error) ([]byte, error) {
	args := []string{"-J", path}
	stdout, stderr, err := run(ctx, bin, args...)
	if err != nil {
		return nil, identifyError(ctx, run, bin, path, prefix, err, stderr)
	}
	decodeErr := decode(stdout)
	if decodeErr == nil {
		return stdout, nil
	}
	// A cancelled context must not start a second run; the banner cannot be
	// read either, so name the tool without a version instead of exec'ing again.
	if ctx.Err() != nil {
		return nil, decodeError("mkvmerge (version unavailable)", path, prefix, stdout, decodeErr, 1)
	}
	stdout, stderr, err = run(ctx, bin, args...)
	if err != nil {
		return nil, identifyError(ctx, run, bin, path, prefix, err, stderr)
	}
	if decodeErr = decode(stdout); decodeErr != nil {
		return nil, decodeError(Label(ctx, run, bin), path, prefix, stdout, decodeErr, 2)
	}
	return stdout, nil
}

// identifyError reports a non-zero mkvmerge run, naming the tool, its version,
// the donor and the first stderr line for the row's stored reason.
func identifyError(ctx context.Context, run Exec, bin, path, prefix string, err error, stderr []byte) error {
	return fmt.Errorf("%s: %s identify %s: %w: %s", prefix, Label(ctx, run, bin), path, err, firstLine(stderr))
}

// decodeError reports an identification output that did not decode, with the
// attempt count and stdout size instead of the payload (the row stores a
// bounded reason). The decoder's own error follows.
func decodeError(label, path, prefix string, stdout []byte, decodeErr error, attempts int) error {
	noun := "attempts"
	if attempts == 1 {
		noun = "attempt"
	}
	return fmt.Errorf("%s: %s: identification of %s is not valid JSON after %d %s (%d bytes): %w",
		prefix, label, path, attempts, noun, len(stdout), decodeErr)
}

// Label renders the tool and its running version for a failure message, e.g.
// "mkvmerge v103.0". The banner runs lazily, only while building a failure, so
// a healthy identification stays at one exec.
func Label(ctx context.Context, run Exec, bin string) string {
	if version := version(ctx, run, bin); version != "" {
		return "mkvmerge " + version
	}
	return "mkvmerge (version unavailable)"
}

// version reads the second field of the banner's first line when it is a `v`
// token. Anything else is not a version: echoing the whole unexpected line
// would double the tool name or leave the label unbounded.
func version(ctx context.Context, run Exec, bin string) string {
	stdout, _, err := run(ctx, bin, "--version")
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(string(stdout))
	if idx := strings.IndexByte(line, '\n'); idx >= 0 {
		line = strings.TrimSpace(line[:idx])
	}
	fields := strings.Fields(line)
	if len(fields) < 2 || !strings.HasPrefix(fields[1], "v") {
		return ""
	}
	token := fields[1]
	if len(token) > maxVersionToken {
		token = token[:maxVersionToken]
	}
	return token
}

// firstLine keeps command diagnostics to one bounded line.
func firstLine(out []byte) string {
	text := strings.TrimSpace(string(out))
	if idx := strings.IndexByte(text, '\n'); idx >= 0 {
		text = text[:idx]
	}
	const limit = 500
	if len(text) > limit {
		text = text[:limit]
	}
	if text == "" {
		return "(no output)"
	}
	return text
}
