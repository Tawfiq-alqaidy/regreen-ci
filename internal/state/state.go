// Package state is the local store for claimed commits and a soft count of
// rejected fix submissions. It lives outside the repository, in the user's
// state directory.
//
// The file is not a security control: the supervised agent can delete or edit
// it. The store therefore never fails a tool call because of bad content (a
// file it cannot make sense of is moved aside and treated as empty), never
// trusts a value beyond its type, and never holds anything secret.
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"
)

const (
	fileName    = "state.json"
	fileVersion = 1
	// claimTTL bounds how long a claim blocks a commit. A claim older than this
	// is dropped on the next write and ignored on reads.
	claimTTL = 30 * 24 * time.Hour
	// futureSlack is how far ahead of now a timestamp may be before it counts
	// as forged: a far-future date would otherwise never expire.
	futureSlack = 24 * time.Hour
	// maxFileSize caps how much of the state file is read. The agent can write
	// to it, so an enormous file must not exhaust memory.
	maxFileSize = 4 << 20
)

// Claim records that regreen took on a failing commit.
type Claim struct {
	ClaimedAt time.Time `json:"claimed_at"`
	Remote    string    `json:"remote,omitempty"`
	Branch    string    `json:"branch,omitempty"`  // remote branch the fix is pushed to
	Workdir   string    `json:"workdir,omitempty"` // absolute; "" until a failure sets one up
	Mode      string    `json:"mode,omitempty"`    // "in_place" or "worktree"
}

// rejection is the soft count for one failure root. It ages on its own so a
// repo that was never claimed can still hit the cap.
type rejection struct {
	Count     int       `json:"count"`
	UpdatedAt time.Time `json:"updated_at"`
}

type repoState struct {
	Claims     map[string]Claim     `json:"claims,omitempty"`
	Rejections map[string]rejection `json:"rejections,omitempty"`
}

type fileState struct {
	Version int                  `json:"version"`
	Repos   map[string]repoState `json:"repos"`
}

// Store reads and writes the state file. It is safe for concurrent use within
// one process; there is no cross-process locking, which is acceptable for a
// best-effort store (the worst case is a lost update).
type Store struct {
	path string
	mu   sync.Mutex
	now  func() time.Time
}

// Dir returns the directory the state lives in: $REGREEN_STATE_DIR, else
// $XDG_STATE_HOME/regreen, else ~/.local/state/regreen on Linux, else
// <os.UserConfigDir()>/regreen.
func Dir() (string, error) {
	if d := os.Getenv("REGREEN_STATE_DIR"); d != "" {
		return d, nil
	}
	if d := os.Getenv("XDG_STATE_HOME"); d != "" {
		return filepath.Join(d, "regreen"), nil
	}
	if runtime.GOOS == "linux" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("find state directory: %w", err)
		}
		return filepath.Join(home, ".local", "state", "regreen"), nil
	}
	cfg, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("find state directory: %w", err)
	}
	return filepath.Join(cfg, "regreen"), nil
}

// Open prepares a Store in dir, creating the directory with mode 0700. It
// refuses a directory inside a git working tree, so state can never end up in
// a commit or under the agent's normal edits. It does not read the file.
func Open(dir string) (*Store, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve state directory: %w", err)
	}
	if err := makeDir(abs, dir); err != nil {
		return nil, err
	}
	return &Store{path: filepath.Join(abs, fileName), now: time.Now}, nil
}

// makeDir creates the state directory abs (named shown in errors) with mode
// 0700, after checking that it is not inside a git working tree.
func makeDir(abs, shown string) error {
	if root, found := findGit(resolveExisting(abs)); found {
		return fmt.Errorf("state must live outside the repository: %s is inside the git working tree rooted at %s (set REGREEN_STATE_DIR to use another location)", shown, root)
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return fmt.Errorf("create state directory: %w", err)
	}
	return nil
}

// resolveExisting resolves symlinks in the longest existing prefix of p and
// re-appends the part that does not exist yet. Without this, a symlinked temp
// directory (macOS /var -> /private/var) or a link into a repository would
// hide the real location from the .git walk.
func resolveExisting(p string) string {
	rest := ""
	cur := p
	for {
		if r, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

// findGit looks for a .git entry (directory, or file for worktrees and
// submodules) in dir and every parent.
func findGit(dir string) (string, bool) {
	for {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}

// Path returns the state file's path.
func (s *Store) Path() string { return s.path }

// Claim records c for commit in repo, replacing any earlier claim.
func (s *Store) Claim(repo, commit string, c Claim) error {
	return s.update(func(st *fileState) {
		if c.ClaimedAt.IsZero() {
			// A zero time would look 2000+ years old and be pruned at once.
			c.ClaimedAt = s.now()
		}
		r := st.Repos[repo]
		if r.Claims == nil {
			r.Claims = map[string]Claim{}
		}
		r.Claims[commit] = c
		st.Repos[repo] = r
	})
}

// Lookup returns the live claim for commit in repo, if any. A claim past its
// 30-day lifetime counts as absent even before a write removes it.
func (s *Store) Lookup(repo, commit string) (Claim, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load()
	if err != nil {
		return Claim{}, false, err
	}
	c, ok := st.Repos[repo].Claims[commit]
	if !ok || s.stale(c.ClaimedAt) {
		return Claim{}, false, nil
	}
	return c, true, nil
}

// IsClaimed reports whether commit in repo has a live claim. The watcher calls
// it to skip commits that are already being handled.
func (s *Store) IsClaimed(repo, commit string) (bool, error) {
	_, ok, err := s.Lookup(repo, commit)
	return ok, err
}

// AddRejection counts one rejected submission against the failure rooted at
// root and returns the new count. A count expires 30 days after its last
// increment, independently of claims.
func (s *Store) AddRejection(repo, root string) (int, error) {
	n := 0
	err := s.update(func(st *fileState) {
		r := st.Repos[repo]
		if r.Rejections == nil {
			r.Rejections = map[string]rejection{}
		}
		prev := r.Rejections[root]
		if s.stale(prev.UpdatedAt) {
			prev.Count = 0
		}
		n = max(prev.Count, 0) + 1
		r.Rejections[root] = rejection{Count: n, UpdatedAt: s.now()}
		st.Repos[repo] = r
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// Rejections returns the count for root in repo (0 if none).
func (s *Store) Rejections(repo, root string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load()
	if err != nil {
		return 0, err
	}
	r := st.Repos[repo].Rejections[root]
	if s.stale(r.UpdatedAt) {
		return 0, nil
	}
	return max(r.Count, 0), nil
}

// stale reports whether a timestamp is past its 30-day life or implausibly far
// in the future.
func (s *Store) stale(t time.Time) bool {
	now := s.now()
	return now.Sub(t) > claimTTL || t.After(now.Add(futureSlack))
}

// update applies fn to the current state, prunes, and writes it back
// atomically.
func (s *Store) update(fn func(*fileState)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load()
	if err != nil {
		return err
	}
	fn(&st)
	s.prune(&st)
	return s.write(st)
}

func (s *Store) prune(st *fileState) {
	for name, r := range st.Repos {
		for sha, c := range r.Claims {
			if s.stale(c.ClaimedAt) {
				delete(r.Claims, sha)
			}
		}
		for root, rej := range r.Rejections {
			if s.stale(rej.UpdatedAt) {
				delete(r.Rejections, root)
			}
		}
		if len(r.Claims) == 0 && len(r.Rejections) == 0 {
			delete(st.Repos, name)
		}
	}
}

// load treats a missing file as empty state. Content that cannot be used
// (unparsable, oversized, another version) is moved aside so it can be
// inspected, then treated as empty. A real read error (permissions, I/O) is
// returned and the file is left alone, since moving it would hide a problem
// the user can fix.
func (s *Store) load() (fileState, error) {
	empty := fileState{Version: fileVersion, Repos: map[string]repoState{}}
	f, err := os.Open(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return empty, nil
		}
		return empty, fmt.Errorf("read state: %w", err)
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, maxFileSize+1))
	if err != nil {
		return empty, fmt.Errorf("read state: %w", err)
	}
	var st fileState
	if len(b) > maxFileSize || json.Unmarshal(b, &st) != nil || st.Version != fileVersion {
		_ = f.Close() // Windows cannot rename an open file
		s.moveAside()
		return empty, nil
	}
	if st.Repos == nil {
		st.Repos = map[string]repoState{}
	}
	return st, nil
}

// moveAside is best effort. If the rename fails the next write replaces the
// bad file anyway.
func (s *Store) moveAside() {
	_ = os.Rename(s.path, s.path+".corrupt-"+strconv.FormatInt(s.now().Unix(), 10))
}

// write replaces the state file atomically: a temp file in the same directory
// (so the rename stays on one filesystem), synced before the rename.
func (s *Store) write(st fileState) error {
	b, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("encode state: %w", err)
	}
	// The directory may have been deleted since Open (the agent can do
	// that); it is created again, with the same check Open made, rather
	// than failing every write until the server restarts.
	dir := filepath.Dir(s.path)
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		if err := makeDir(dir, dir); err != nil {
			return err
		}
	}
	f, err := os.CreateTemp(dir, fileName+".tmp-*") // created 0600
	if err != nil {
		return fmt.Errorf("write state: %w", err)
	}
	tmp := f.Name()
	_, werr := f.Write(b)
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("write state: %w", werr)
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("replace state file: %w", err)
	}
	return nil
}
