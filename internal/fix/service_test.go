package fix

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/ci"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/state"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/vcs"
)

func TestNewValidatesOptions(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	repo, err := vcs.Open(context.Background(), tr.Dir)
	if err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	prov := func(context.Context) (ci.Provider, error) { return newFakeProvider(), nil }
	valid := Options{Repo: repo, Provider: prov, State: store, WorktreeRoot: t.TempDir()}
	for name, mod := range map[string]func(*Options){
		"no repo":          func(o *Options) { o.Repo = nil },
		"no provider":      func(o *Options) { o.Provider = nil },
		"no state":         func(o *Options) { o.State = nil },
		"no worktree root": func(o *Options) { o.WorktreeRoot = "" },
	} {
		o := valid
		mod(&o)
		if _, err := New(o); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	s, err := New(valid)
	if err != nil {
		t.Fatal(err)
	}
	if s.o.WaitBudget != DefaultWaitBudget || s.o.PollInterval != DefaultPollInterval ||
		s.o.CommandTimeout != DefaultCommandTimeout || s.o.Logger == nil {
		t.Fatalf("defaults not applied: %+v", s.o)
	}
}

func TestNewMakesTheWorktreeRootAbsolute(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	repo, err := vcs.Open(context.Background(), tr.Dir)
	if err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(Options{Repo: repo, State: store, WorktreeRoot: "relative/wt",
		Provider: func(context.Context) (ci.Provider, error) { return newFakeProvider(), nil }})
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(s.o.WorktreeRoot) {
		t.Fatalf("worktree root %q", s.o.WorktreeRoot)
	}
}
