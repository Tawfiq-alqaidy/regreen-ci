package verify

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/vcs"
)

// Limits on the pre-push input.
const (
	maxPrePushLines = 1000
	maxPrePushBytes = 1 << 20
)

// maxHistoryCommits bounds the walk over a pushed history that has no base
// to compare against. A longer history fails closed.
const maxHistoryCommits = 100_000

// Why a push has no base branch to read the policy from.
const (
	whyURL       = "the push goes to a URL, not to a configured remote"
	whyNoDefault = "the remote has no default branch"
)

// PrePush is the whole of "regreen verify --pre-push <remote> <url>": it
// reads the refs git writes on stdin, judges every ref the push updates
// (deletes need nothing), and writes one report per ref to stdout, each
// after a line naming the ref. ok is true only when every ref passed. A
// non-nil error means some ref could not be verified; the other refs are
// still judged and reported, so one run names every problem.
//
// remoteArg is the hook's first argument: a configured remote's name, or,
// for `git push <url>`, the URL itself. The base is the remote's default
// branch, never the ref's old remote tip, which the pusher wrote with an
// earlier push. When there is no such base (remoteArg is not a configured
// remote, or the remote has no default branch, as on the first push to a new
// remote), the push passes only if no commit reachable from the pushed head
// carries a Regreen-Fix trailer: a fix commit needs a protected base to be
// judged against, and a hook that blocked every ordinary push to a new
// remote would only teach developers --no-verify. Any other failure to ask
// the remote is an error. o.Remote is ignored; remoteArg takes its place.
// Nothing is asked of the remote, the provider or o.CIRepo when the push
// updates no ref.
func PrePush(ctx context.Context, o Options, remoteArg string, stdin io.Reader, stdout io.Writer) (ok bool, err error) {
	return prePush(ctx, o, remoteArg, stdin, stdout, maxHistoryCommits)
}

// prePush is PrePush with the history bound as a parameter, for tests.
func prePush(ctx context.Context, o Options, remoteArg string, stdin io.Reader, stdout io.Writer, historyLimit int) (bool, error) {
	if o.Repo == nil {
		return false, errors.New("verify: no repository")
	}
	refs, err := ParsePrePush(stdin)
	if err != nil {
		return false, fmt.Errorf("read the pushed refs: %w", err)
	}
	var updates []PushedRef
	for _, ref := range refs {
		if !ref.Deletes() {
			updates = append(updates, ref)
		}
	}
	if len(updates) == 0 {
		return true, nil
	}
	configured, err := o.Repo.HasRemote(ctx, remoteArg)
	if err != nil {
		return false, fmt.Errorf("list the configured remotes: %w", err)
	}
	o.Remote = remoteArg

	ok := true
	var errs []error
	for _, ref := range updates {
		var res Result
		var err error
		if configured {
			res, err = Run(ctx, o, Request{Head: ref.LocalSHA})
			if errors.Is(err, vcs.ErrNoDefaultBranch) {
				res, err = withoutBase(ctx, o.Repo, ref.LocalSHA, whyNoDefault, historyLimit)
			}
		} else {
			res, err = withoutBase(ctx, o.Repo, ref.LocalSHA, whyURL, historyLimit)
		}
		label := "regreen verify: ref " + strconv.Quote(ref.RemoteRef) + "\n"
		if err != nil {
			ok = false
			errs = append(errs, fmt.Errorf("ref %q: %w", ref.RemoteRef, err))
			continue
		}
		_, _ = io.WriteString(stdout, label)
		Text(stdout, res)
		ok = ok && res.OK
	}
	return ok, errors.Join(errs...)
}

// withoutBase decides a pushed ref that has no base branch to read the
// policy from: it passes when no commit reachable from head carries a
// Regreen-Fix trailer, and is an error otherwise. Without a base there is no
// telling which commits are new, so the whole history counts.
func withoutBase(ctx context.Context, repo *vcs.Repo, head, why string, limit int) (Result, error) {
	head, err := resolve(ctx, repo, "head", head)
	if err != nil {
		return Result{}, err
	}
	// In a shallow clone the walk stops at the boundary and would miss a fix
	// commit below it.
	shallow, err := repo.IsShallow(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("check for a shallow clone: %w", err)
	}
	if shallow {
		return Result{}, fmt.Errorf("%s, and the history cannot be checked for regreen fix commits: %s", why, fullHistoryHint)
	}
	has, err := repo.HistoryHasFix(ctx, head, limit)
	if err != nil {
		return Result{}, fmt.Errorf("%s, and the history could not be checked for regreen fix commits: %w", why, err)
	}
	if has {
		return Result{}, fmt.Errorf("this history contains regreen fix commits, but %s, so there are no rules to judge them by. "+
			"If those fix commits are already merged on the project's main remote, they were judged there, and the developer may push once "+
			"with `git push --no-verify`. An agent must not use `--no-verify`: it must stop and ask the developer", why)
	}
	return Result{OK: true, Head: head,
		Message: "no regreen fix commits in this push (" + why + "; checked the pushed history)"}, nil
}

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
