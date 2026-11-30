package verify

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
)

// Limits on the pre-push input.
const (
	maxPrePushLines = 1000
	maxPrePushBytes = 1 << 20
)

// PushedRef is one line git gives a pre-push hook on stdin: a ref the push
// updates or deletes.
type PushedRef struct{ LocalRef, LocalSHA, RemoteRef, RemoteSHA string }

// Deletes reports whether the push deletes RemoteRef (LocalSHA is all
// zeros).
func (p PushedRef) Deletes() bool {
	return strings.Trim(p.LocalSHA, "0") == ""
}

// ParsePrePush parses what git writes to a pre-push hook's stdin:
//
//	<local ref> SP <local sha> SP <remote ref> SP <remote sha> LF
//
// It is strict, because whatever runs git push can also write this input:
// each line is exactly four fields separated by single spaces, both shas
// are lower-case hex of the same length (40 or 64; all zeros allowed), and
// the refs are non-empty with no space, control or format character. More than
// 1000 lines or 1 MiB, an empty line, or anything else is an error. The
// last line may lack its newline.
func ParsePrePush(r io.Reader) ([]PushedRef, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxPrePushBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read the pre-push input: %w", err)
	}
	if len(data) > maxPrePushBytes {
		return nil, fmt.Errorf("the pre-push input is larger than %d bytes", maxPrePushBytes)
	}
	if len(data) == 0 {
		return nil, nil
	}
	lines := bytes.Split(bytes.TrimSuffix(data, []byte("\n")), []byte("\n"))
	if len(lines) > maxPrePushLines {
		return nil, fmt.Errorf("the pre-push input has more than %d lines", maxPrePushLines)
	}
	refs := make([]PushedRef, 0, len(lines))
	for i, l := range lines {
		ref, err := parsePrePushLine(string(l))
		if err != nil {
			return nil, fmt.Errorf("pre-push input line %d: %w", i+1, err)
		}
		refs = append(refs, ref)
	}
	return refs, nil
}

// parsePrePushLine parses one line without its newline.
func parsePrePushLine(l string) (PushedRef, error) {
	f := strings.Split(l, " ")
	if len(f) != 4 {
		return PushedRef{}, fmt.Errorf("want 4 fields separated by single spaces, got %d", len(f))
	}
	p := PushedRef{LocalRef: f[0], LocalSHA: f[1], RemoteRef: f[2], RemoteSHA: f[3]}
	for _, ref := range []string{p.LocalRef, p.RemoteRef} {
		if err := checkRef(ref); err != nil {
			return PushedRef{}, err
		}
	}
	for _, sha := range []string{p.LocalSHA, p.RemoteSHA} {
		if !isHexSHA(sha) {
			return PushedRef{}, fmt.Errorf("%q is not a 40 or 64 digit lower-case hex object name", sha)
		}
	}
	if len(p.LocalSHA) != len(p.RemoteSHA) {
		return PushedRef{}, errors.New("the two object names have different lengths")
	}
	return p, nil
}

// checkRef rejects an empty ref or one with a space, control or format
// character.
func checkRef(ref string) error {
	if ref == "" {
		return errors.New("empty ref")
	}
	for _, r := range ref {
		// Format characters (bidi overrides, zero-width) make a ref print
		// as another name.
		if unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == unicode.ReplacementChar {
			return fmt.Errorf("ref %q has a space, control, format or invalid character", ref)
		}
	}
	return nil
}

// isHexSHA reports whether s is 40 or 64 lower-case hex digits.
func isHexSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
