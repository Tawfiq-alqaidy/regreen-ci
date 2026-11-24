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
		if err == nil || !strings.Contains(err.Error(), "outside the repository") {
			t.Fatalf("gitIsFile=%v: err = %v, want outside-the-repository error", gitIsFile, err)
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
	if repo["claims"].(map[string]any)["abc"] == nil || repo["rejections"].(map[string]any)["root1"] != float64(1) {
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

	// Any write prunes; o/old had no fresh claim at its own write time either.
	if ok, _ := s.IsClaimed("o/old", "a"); ok {
		t.Fatal("expired claim still visible")
	}
	if ok, _ := s.IsClaimed("o/mixed", "a"); ok {
		t.Fatal("expired claim in mixed repo still visible")
	}
	if ok, _ := s.IsClaimed("o/mixed", "b"); !ok {
		t.Fatal("fresh claim lost")
	}
	if n, _ := s.Rejections("o/mixed", "r"); n != 1 {
		t.Fatalf("rejections lost for repo with claims: %d", n)
	}

	// Time passes: the last claim expires, the repo (and its counts) go on next write.
	now = now.Add(2 * 24 * time.Hour)
	must(s.Claim("o/other", "z", Claim{ClaimedAt: now}))
	if n, _ := s.Rejections("o/mixed", "r"); n != 0 {
		t.Fatalf("repo with no claims left must be dropped, rejections = %d", n)
	}
	b, _ := os.ReadFile(s.Path())
	if strings.Contains(string(b), "o/mixed") || strings.Contains(string(b), "o/old") {
		t.Fatalf("stale repos still on disk: %s", b)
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
	// Valid types, hostile content: nulls, negative and huge counts.
	content := `{"version":1,"repos":{"o/r":{"claims":{"a":null,"b":{"claimed_at":"` +
		time.Now().UTC().Format(time.RFC3339) + `"}},"rejections":{"r":-5,"q":null}},"x":null,"y":{}}}`
	if err := os.WriteFile(s.Path(), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Rejections("o/r", "r"); err != nil || n != 0 {
		t.Fatalf("negative count = %d, %v; want 0", n, err)
	}
	if n, err := s.AddRejection("o/r", "r"); err != nil || n != 1 {
		t.Fatalf("AddRejection after negative = %d, %v; want 1", n, err)
	}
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
