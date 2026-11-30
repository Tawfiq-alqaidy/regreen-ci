package state

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func openTemp(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return s
}

func TestDirPrecedence(t *testing.T) {
	home := t.TempDir()
	tests := []struct {
		name string
		env  map[string]string
		want string // "" means: only check the suffix
	}{
		{"explicit dir wins", map[string]string{"REGREEN_STATE_DIR": "/x/y", "XDG_STATE_HOME": "/xdg"}, "/x/y"},
		{"xdg", map[string]string{"REGREEN_STATE_DIR": "", "XDG_STATE_HOME": "/xdg"}, filepath.Join("/xdg", "regreen")},
		{"platform default", map[string]string{"REGREEN_STATE_DIR": "", "XDG_STATE_HOME": ""}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Setenv("AppData", filepath.Join(home, "AppData"))
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			got, err := Dir()
			if err != nil {
				t.Fatalf("Dir: %v", err)
			}
			if tc.want != "" {
				if got != tc.want {
					t.Fatalf("Dir = %q, want %q", got, tc.want)
				}
				return
			}
			if filepath.Base(got) != "regreen" {
				t.Fatalf("Dir = %q, want it to end in regreen", got)
			}
			if runtime.GOOS == "linux" && got != filepath.Join(home, ".local", "state", "regreen") {
				t.Fatalf("Dir = %q, want ~/.local/state/regreen", got)
			}
		})
	}
}

func TestOpenCreatesPrivateDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "b")
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if s.Path() != filepath.Join(dir, "state.json") {
		t.Fatalf("Path = %q", s.Path())
	}
	fi, err := os.Stat(dir)
	if err != nil || !fi.IsDir() {
		t.Fatalf("dir not created: %v", err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode = %v, want 0700", fi.Mode().Perm())
	}
	if _, err := os.Stat(s.Path()); !os.IsNotExist(err) {
		t.Fatalf("Open must not create the state file, stat err = %v", err)
	}
}

func TestOpenRefusesGitWorkingTree(t *testing.T) {
	for _, gitIsFile := range []bool{false, true} {
		root := t.TempDir()
		if gitIsFile {
			if err := os.WriteFile(filepath.Join(root, ".git"), []byte("gitdir: elsewhere\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		} else if err := os.Mkdir(filepath.Join(root, ".git"), 0o700); err != nil {
			t.Fatal(err)
		}
		// The directory does not exist yet and sits two levels below the repo.
		_, err := Open(filepath.Join(root, "sub", "state"))
		if err == nil || !strings.Contains(err.Error(), "outside the repository") ||
			!strings.Contains(err.Error(), "REGREEN_STATE_DIR") || !strings.Contains(err.Error(), "rooted at") {
			t.Fatalf("gitIsFile=%v: err = %v, want outside-the-repository error naming the root and REGREEN_STATE_DIR", gitIsFile, err)
		}
		if _, statErr := os.Stat(filepath.Join(root, "sub")); !os.IsNotExist(statErr) {
			t.Fatalf("Open must not create directories inside a repository")
		}
	}
}

func TestOpenRefusesGitTreeBehindSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(filepath.Join(link, "state")); err == nil {
		t.Fatal("want error for a state dir reached through a symlink into a repository")
	}
}

func TestClaimLookupRoundTrip(t *testing.T) {
	s := openTemp(t)
	if ok, err := s.IsClaimed("o/r", "abc"); err != nil || ok {
		t.Fatalf("IsClaimed on empty = %v, %v", ok, err)
	}
	want := Claim{ClaimedAt: time.Now().UTC().Truncate(time.Second), Remote: "origin", Branch: "regreen/x", Workdir: "/w", Mode: "worktree"}
	if err := s.Claim("o/r", "abc", want); err != nil {
		t.Fatalf("Claim: %v", err)
	}
	got, ok, err := s.Lookup("o/r", "abc")
	if err != nil || !ok || got != want {
		t.Fatalf("Lookup = %+v, %v, %v; want %+v", got, ok, err, want)
	}
	if ok, _ := s.IsClaimed("o/r", "abc"); !ok {
		t.Fatal("IsClaimed = false")
	}
	if ok, _ := s.IsClaimed("o/r", "other"); ok {
		t.Fatal("other commit must not be claimed")
	}
	if ok, _ := s.IsClaimed("o/other", "abc"); ok {
		t.Fatal("other repo must not be claimed")
	}

	// Replace.
	want.Mode = "in_place"
	if err := s.Claim("o/r", "abc", want); err != nil {
		t.Fatal(err)
	}
	got, _, _ = s.Lookup("o/r", "abc")
	if got.Mode != "in_place" {
		t.Fatalf("claim not replaced: %+v", got)
	}

	// A second Store on the same dir sees it (state is on disk, not cached).
	s2, err := Open(filepath.Dir(s.Path()))
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := s2.IsClaimed("o/r", "abc"); !ok {
		t.Fatal("second store does not see the claim")
	}
}

func TestFileFormatAndMode(t *testing.T) {
	s := openTemp(t)
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	s.now = func() time.Time { return at }
	if err := s.Claim("o/r", "abc", Claim{ClaimedAt: at, Remote: "origin"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddRejection("o/r", "root1"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(s.Path())
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	if raw["version"] != float64(1) {
		t.Fatalf("version = %v", raw["version"])
	}
	repo := raw["repos"].(map[string]any)["o/r"].(map[string]any)
	if repo["claims"].(map[string]any)["abc"] == nil || repo["rejections"].(map[string]any)["root1"].(map[string]any)["count"] != float64(1) {
		t.Fatalf("unexpected layout: %s", b)
	}
	if runtime.GOOS != "windows" {
		fi, _ := os.Stat(s.Path())
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("file mode = %v, want 0600", fi.Mode().Perm())
		}
	}
	entries, _ := os.ReadDir(filepath.Dir(s.Path()))
	if len(entries) != 1 {
		t.Fatalf("temp files left behind: %v", entries)
	}
}

func TestRejections(t *testing.T) {
	s := openTemp(t)
	if n, err := s.Rejections("o/r", "r1"); err != nil || n != 0 {
		t.Fatalf("Rejections on empty = %d, %v", n, err)
	}
	if err := s.Claim("o/r", "abc", Claim{ClaimedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	for want := 1; want <= 3; want++ {
		n, err := s.AddRejection("o/r", "r1")
		if err != nil || n != want {
			t.Fatalf("AddRejection = %d, %v; want %d", n, err, want)
		}
	}
	if n, _ := s.AddRejection("o/r", "r2"); n != 1 {
		t.Fatalf("roots must be counted separately, got %d", n)
	}
	if n, _ := s.Rejections("o/r", "r1"); n != 3 {
		t.Fatalf("Rejections = %d, want 3", n)
	}
}

func TestPruneOldClaimsAndEmptyRepos(t *testing.T) {
	s := openTemp(t)
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	old := now.Add(-31 * 24 * time.Hour)
	fresh := now.Add(-29 * 24 * time.Hour)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.Claim("o/old", "a", Claim{ClaimedAt: old}))
	must(s.Claim("o/mixed", "a", Claim{ClaimedAt: old}))
	must(s.Claim("o/mixed", "b", Claim{ClaimedAt: fresh}))
	_, err := s.AddRejection("o/mixed", "r")
	must(err)

	// Check the file itself: reads ignore expired entries, so only the file
	// proves the write side pruned.
	st := readFile(t, s)
	if _, ok := st.Repos["o/old"]; ok {
		t.Fatal("repo with only an expired claim still on disk")
	}
	mixed := st.Repos["o/mixed"]
	if _, ok := mixed.Claims["a"]; ok {
		t.Fatal("expired claim still on disk")
	}
	if _, ok := mixed.Claims["b"]; !ok {
		t.Fatal("fresh claim lost")
	}
	if mixed.Rejections["r"].Count != 1 {
		t.Fatalf("live rejection lost: %+v", mixed.Rejections)
	}

	// Time passes until the last claim and the rejection have both expired.
	now = now.Add(31 * 24 * time.Hour)
	must(s.Claim("o/other", "z", Claim{ClaimedAt: now}))
	st = readFile(t, s)
	if _, ok := st.Repos["o/mixed"]; ok {
		t.Fatalf("repo with nothing live left still on disk: %+v", st.Repos["o/mixed"])
	}
	if _, ok := st.Repos["o/other"]; !ok {
		t.Fatal("new repo missing")
	}
}

func readFile(t *testing.T, s *Store) fileState {
	t.Helper()
	b, err := os.ReadFile(s.Path())
	if err != nil {
		t.Fatal(err)
	}
	var st fileState
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	return st
}

func noCorruptFiles(t *testing.T, s *Store) {
	t.Helper()
	m, _ := filepath.Glob(s.Path() + ".corrupt-*")
	if len(m) != 0 {
		t.Fatalf("file was moved aside: %v", m)
	}
}

func TestZeroClaimedAtIsStamped(t *testing.T) {
	s := openTemp(t)
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	if err := s.Claim("o/r", "a", Claim{Remote: "origin"}); err != nil {
		t.Fatal(err)
	}
	c, ok, err := s.Lookup("o/r", "a")
	if err != nil || !ok || !c.ClaimedAt.Equal(now) {
		t.Fatalf("Lookup = %+v, %v, %v; want ClaimedAt = now", c, ok, err)
	}
}

func TestRejectionWithoutClaimPersists(t *testing.T) {
	s := openTemp(t)
	if n, err := s.AddRejection("o/r", "root"); err != nil || n != 1 {
		t.Fatalf("AddRejection = %d, %v", n, err)
	}
	s2, err := Open(filepath.Dir(s.Path()))
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := s2.Rejections("o/r", "root"); n != 1 {
		t.Fatalf("Rejections after reopen = %d, want 1", n)
	}
	if n, _ := s2.AddRejection("o/r", "root"); n != 2 {
		t.Fatalf("second AddRejection = %d, want 2", n)
	}
}

func TestRejectionsExpireOnTheirOwn(t *testing.T) {
	s := openTemp(t)
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	for range 3 {
		if _, err := s.AddRejection("o/r", "root"); err != nil {
			t.Fatal(err)
		}
	}
	now = now.Add(29 * 24 * time.Hour)
	if n, _ := s.Rejections("o/r", "root"); n != 3 {
		t.Fatalf("live rejection = %d, want 3 (repo has no claims but must survive)", n)
	}
	now = now.Add(2 * 24 * time.Hour)
	if n, _ := s.Rejections("o/r", "root"); n != 0 {
		t.Fatalf("expired rejection = %d, want 0 on read", n)
	}
	if n, _ := s.AddRejection("o/r", "root"); n != 1 {
		t.Fatalf("count after expiry = %d, want a fresh 1", n)
	}
}

func TestFutureTimestampsExpire(t *testing.T) {
	s := openTemp(t)
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	future := now.Add(48 * time.Hour)
	content := `{"version":1,"repos":{"o/r":{"claims":{"a":{"claimed_at":"` + future.Format(time.RFC3339) +
		`"},"b":{"claimed_at":"` + now.Add(time.Hour).Format(time.RFC3339) + `"}},"rejections":{"r":{"count":9,"updated_at":"` +
		future.Format(time.RFC3339) + `"}}}}}`
	if err := os.WriteFile(s.Path(), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.IsClaimed("o/r", "a"); ok {
		t.Fatal("far-future claim must count as expired")
	}
	if ok, _ := s.IsClaimed("o/r", "b"); !ok {
		t.Fatal("claim within clock-skew slack must stay")
	}
	if n, _ := s.Rejections("o/r", "r"); n != 0 {
		t.Fatalf("far-future rejection = %d, want 0", n)
	}
}

func TestOversizedFileIsCorrupt(t *testing.T) {
	s := openTemp(t)
	big := `{"version":1,"repos":{},"pad":"` + strings.Repeat("x", maxFileSize) + `"}`
	if err := os.WriteFile(s.Path(), []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.IsClaimed("o/r", "a"); err != nil || ok {
		t.Fatalf("IsClaimed = %v, %v", ok, err)
	}
	if m, _ := filepath.Glob(s.Path() + ".corrupt-*"); len(m) != 1 {
		t.Fatalf("oversized file not moved aside: %v", m)
	}
}

func TestReadErrorIsReturnedNotMovedAside(t *testing.T) {
	s := openTemp(t)
	// A directory where the file should be: reading fails with a non-not-exist
	// error on every platform.
	if err := os.Mkdir(s.Path(), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.IsClaimed("o/r", "a"); err == nil {
		t.Fatal("want the read error back")
	}
	if err := s.Claim("o/r", "a", Claim{}); err == nil {
		t.Fatal("want the read error back from a write too")
	}
	noCorruptFiles(t, s)
	if fi, err := os.Stat(s.Path()); err != nil || !fi.IsDir() {
		t.Fatal("the unreadable entry must be left in place")
	}
}

func TestCorruptFileIsMovedAside(t *testing.T) {
	cases := map[string]string{
		"garbage":       "{not json",
		"wrong version": `{"version":2,"repos":{"o/r":{"claims":{"a":{"claimed_at":"2999-01-01T00:00:00Z"}}}}}`,
		"wrong types":   `{"version":1,"repos":{"o/r":{"claims":"nope","rejections":[1]}}}`,
		"empty":         ``,
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			s := openTemp(t)
			now := time.Unix(1_800_000_000, 0)
			s.now = func() time.Time { return now }
			if err := os.WriteFile(s.Path(), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if ok, err := s.IsClaimed("o/r", "a"); err != nil || ok {
				t.Fatalf("IsClaimed = %v, %v; want false, nil", ok, err)
			}
			moved := s.Path() + ".corrupt-1800000000"
			b, err := os.ReadFile(moved) //nolint:gosec // path built from the test temp dir
			if err != nil || string(b) != content {
				t.Fatalf("corrupt copy missing or changed: %v", err)
			}
			if _, err := os.Stat(s.Path()); !os.IsNotExist(err) {
				t.Fatal("original must be moved, not copied")
			}
			// Writes still work afterwards.
			if err := s.Claim("o/r", "a", Claim{ClaimedAt: now}); err != nil {
				t.Fatal(err)
			}
			if ok, _ := s.IsClaimed("o/r", "a"); !ok {
				t.Fatal("claim lost after recovery")
			}
		})
	}
}

func TestHostileValuesAreTolerated(t *testing.T) {
	s := openTemp(t)
	// Valid types, hostile content: nulls and a negative count next to a good
	// claim. The file must be used, not discarded as corrupt.
	ts := time.Now().UTC().Format(time.RFC3339)
	content := `{"version":1,"repos":{"o/r":{"claims":{"a":null,"b":{"claimed_at":"` + ts +
		`"}},"rejections":{"r":{"count":-5,"updated_at":"` + ts + `"},"q":null}},"x":null,"y":{}}}`
	if err := os.WriteFile(s.Path(), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.IsClaimed("o/r", "b"); err != nil || !ok {
		t.Fatalf("valid claim must survive hostile neighbours: %v, %v", ok, err)
	}
	noCorruptFiles(t, s)
	if n, err := s.Rejections("o/r", "r"); err != nil || n != 0 {
		t.Fatalf("negative count = %d, %v; want 0", n, err)
	}
	if n, err := s.AddRejection("o/r", "r"); err != nil || n != 1 {
		t.Fatalf("AddRejection after negative = %d, %v; want 1", n, err)
	}
	noCorruptFiles(t, s)
}

func TestAddRejectionConcurrent(t *testing.T) {
	s := openTemp(t)
	if err := s.Claim("o/r", "a", Claim{ClaimedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.AddRejection("o/r", "root"); err != nil {
				t.Errorf("AddRejection: %v", err)
			}
		}()
	}
	wg.Wait()
	if n, err := s.Rejections("o/r", "root"); err != nil || n != 50 {
		t.Fatalf("Rejections = %d, %v; want 50", n, err)
	}
}

// A state directory deleted while the store is in use (by the agent, or by
// a developer cleaning up) is created again, with mode 0700, on the next
// write, so tool calls keep working without a restart.
func TestWriteRecreatesDeletedDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "state")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Claim("r", "c1", Claim{Remote: "origin"}); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Dir(dir)); err != nil {
		t.Fatal(err)
	}
	if err := s.Claim("r", "c2", Claim{Remote: "origin"}); err != nil {
		t.Fatalf("Claim after the directory was deleted: %v", err)
	}
	if _, ok, err := s.Lookup("r", "c2"); err != nil || !ok {
		t.Fatalf("Lookup = %v, %v", ok, err)
	}
	if _, ok, _ := s.Lookup("r", "c1"); ok {
		t.Fatal("a claim from the deleted file came back")
	}
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode = %v, want 0700", fi.Mode().Perm())
	}
}

// When the deleted directory's place is now inside a git working tree, the
// write is refused and nothing is created, as Open would refuse it.
func TestWriteRefusesRecreatingInsideGitTree(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "sub", "state")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(root, "sub")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	err = s.Claim("r", "c", Claim{Remote: "origin"})
	if err == nil || !strings.Contains(err.Error(), "outside the repository") {
		t.Fatalf("err = %v, want the outside-the-repository refusal", err)
	}
	if _, statErr := os.Stat(filepath.Join(root, "sub")); !os.IsNotExist(statErr) {
		t.Fatal("a directory was created inside the repository")
	}
}
