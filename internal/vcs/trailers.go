package vcs

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// Commit trailer keys regreen writes on its own commits.
const (
	TrailerFix     = "Regreen-Fix"
	TrailerAttempt = "Regreen-Attempt"
	TrailerAutofix = "Regreen-Autofix"
)

// Commit is one commit with the regreen trailers git found in it.
type Commit struct {
	Hash    string
	Parents []string
	Fix     string // value of the last Regreen-Fix trailer, "" if none or empty
	HasFix  bool   // has a Regreen-Fix trailer, even with an empty value; this decides chain membership
	Attempt bool   // has a Regreen-Attempt trailer
	Autofix string // value of Regreen-Autofix, "" if none
}

// maxChainWalk is how many commits Chain looks at before giving up.
const maxChainWalk = 1000

// logFields is how many NUL-separated fields logFormat prints per commit.
const logFields = 6

// logFormat prints six fields per commit separated by NUL (with -z the
// commit terminator is NUL too, so the output is a flat list of fields). A NUL
// cannot occur inside a commit message, so a crafted message cannot shift the
// fields. The trailers come from git's own trailer parser, which only reads
// the last paragraph of the message, and git matches the keys without regard
// to case. The presence fields for Fix and Attempt are printed without
// valueonly so that a trailer with an empty value still counts as present.
var logFormat = "--format=%H%x00%P%x00" +
	"%(trailers:key=" + TrailerFix + ",valueonly,unfold,separator=%x1e)%x00" +
	"%(trailers:key=" + TrailerFix + ",unfold,separator=%x1e)%x00" +
	"%(trailers:key=" + TrailerAttempt + ",unfold,separator=%x1e)%x00" +
	"%(trailers:key=" + TrailerAutofix + ",valueonly,unfold,separator=%x1e)"

// Log returns up to limit commits reachable from the commit from, following
// first parents, newest first. from must be a full hex commit name.
func (r *Repo) Log(ctx context.Context, from string, limit int) ([]Commit, error) {
	if err := requireHex("commit", from); err != nil {
		return nil, err
	}
	if limit < 1 {
		return nil, fmt.Errorf("log: limit must be at least 1, got %d", limit)
	}
	// trailer.separators is read from configuration the agent can write; a
	// value without ":" would hide every trailer, so it is pinned.
	out, err := r.git(ctx, "-c", "trailer.separators=:", "log", "--first-parent", "-z", "--max-count="+strconv.Itoa(limit),
		logFormat, "--end-of-options", from, "--")
	if err != nil {
		return nil, err
	}
	return parseLog(string(out))
}

// historyCap bounds the output HistoryHasFix reads: a commit's line is about
// 150 bytes, so the cap holds well over 100,000 commits.
const historyCap = 32 << 20

// HistoryHasFix reports whether any commit reachable from head (every parent
// is followed, not only first parents) carries a Regreen-Fix trailer, read
// the way Log reads it. More than limit reachable commits is an error, never
// a "no": a walk over part of the history cannot say there is no fix commit
// in it. head must be a full hex name.
func (r *Repo) HistoryHasFix(ctx context.Context, head string, limit int) (bool, error) {
	if err := requireHex("head", head); err != nil {
		return false, err
	}
	if limit < 1 {
		return false, fmt.Errorf("history: limit must be at least 1, got %d", limit)
	}
	out, over, err := r.gitLimit(ctx, historyCap, "-c", "trailer.separators=:", "log", "-z",
		"--max-count="+strconv.Itoa(limit+1), logFormat, "--end-of-options", head, "--")
	if err != nil {
		return false, err
	}
	if over {
		return false, fmt.Errorf("git log: the history of %s is larger than %d bytes", head, int64(historyCap))
	}
	commits, err := parseLog(string(out))
	if err != nil {
		return false, err
	}
	if len(commits) > limit {
		return false, fmt.Errorf("the history of %s has more than %d commits", head, limit)
	}
	for _, c := range commits {
		if c.HasFix {
			return true, nil
		}
	}
	return false, nil
}

func parseLog(out string) ([]Commit, error) {
	if out == "" {
		return nil, nil
	}
	fields := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	if len(fields)%logFields != 0 {
		return nil, fmt.Errorf("git log: unexpected output: %d fields is not a multiple of %d", len(fields), logFields)
	}
	commits := make([]Commit, 0, len(fields)/logFields)
	for i := 0; i < len(fields); i += logFields {
		c := Commit{
			Hash:    fields[i],
			Parents: strings.Fields(fields[i+1]),
			Fix:     lastValue(fields[i+2]),
			HasFix:  strings.TrimSpace(fields[i+3]) != "",
			Attempt: strings.TrimSpace(fields[i+4]) != "",
			Autofix: lastValue(fields[i+5]),
		}
		if !isFullHex(c.Hash) {
			return nil, fmt.Errorf("git log: unexpected commit name %q", c.Hash)
		}
		commits = append(commits, c)
	}
	return commits, nil
}

// lastValue returns the last of the values git printed for one key.
func lastValue(s string) string {
	if s == "" {
		return ""
	}
	parts := strings.Split(s, "\x1e")
	return strings.TrimSpace(parts[len(parts)-1])
}

// Chain describes the run of regreen fix commits ending at a commit.
type Chain struct {
	Root     string   // newest commit at or below `from` without a Regreen-Fix trailer
	Attempts int      // commits in from..Root (exclusive) with Regreen-Attempt
	Commits  []Commit // the regreen commits, newest first
}

// Chain walks first parents from the commit from. A commit belongs to the
// chain while it has a Regreen-Fix trailer (presence decides, not the value); the first one without it is the
// Root. Hitting the walk cap of 1000 commits, or the start of history with
// every commit still in the chain, is an error.
func (r *Repo) Chain(ctx context.Context, from string) (Chain, error) {
	commits, err := r.Log(ctx, from, maxChainWalk+1)
	if err != nil {
		return Chain{}, err
	}
	var ch Chain
	for i, c := range commits {
		if i == maxChainWalk {
			break
		}
		if !c.HasFix {
			ch.Root = c.Hash
			return ch, nil
		}
		ch.Commits = append(ch.Commits, c)
		if c.Attempt {
			ch.Attempts++
		}
	}
	if len(commits) > maxChainWalk {
		return Chain{}, fmt.Errorf("chain from %s is longer than %d commits", from, maxChainWalk)
	}
	return Chain{}, fmt.Errorf("chain from %s has no root: every commit carries %s", from, TrailerFix)
}
