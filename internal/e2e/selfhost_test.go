package e2e_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/config"
)

// The repository's own regreen.yml (self-hosting) is a valid configuration.
func TestRepositoryRegreenYmlParses(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", config.RepoFileName))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.ParseRepo(data)
	if err != nil {
		t.Fatalf("regreen.yml: %v", err)
	}
	names := make([]string, len(cfg.Checks))
	for i, c := range cfg.Checks {
		names[i] = c.Name
	}
	if !slices.Equal(names, []string{"vet", "lint"}) {
		t.Fatalf("checks = %v, want vet and lint", names)
	}
	for _, p := range []string{".claude/settings.json", ".codex/rules/**", ".mcp.json"} {
		if !slices.Contains(cfg.Policy.ProtectedFiles, p) {
			t.Errorf("protected_files = %v, missing %s", cfg.Policy.ProtectedFiles, p)
		}
	}
}
