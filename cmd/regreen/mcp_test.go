package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPHelp(t *testing.T) {
	for _, flag := range []string{"-h", "--help"} {
		var stdout, stderr bytes.Buffer
		if code := run([]string{"mcp", flag}, strings.NewReader(""), &stdout, &stderr); code != exitOK {
			t.Errorf("%s: exit code %d", flag, code)
		}
		if got := stdout.String(); got != mcpUsage || !strings.Contains(got, `"mcpServers"`) {
			t.Errorf("%s: stdout = %q", flag, got)
		}
		if stderr.Len() != 0 {
			t.Errorf("%s: stderr = %q", flag, stderr.String())
		}
	}
}

func TestMCPRejectsArguments(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"mcp", "extra"}, strings.NewReader(""), &stdout, &stderr); code != exitUsage {
		t.Errorf("exit code %d, want %d", code, exitUsage)
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), `unexpected argument "extra"`) {
		t.Errorf("stdout = %q, stderr = %q", stdout.String(), stderr.String())
	}
}

func TestMCPOutsideARepository(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("REGREEN_STATE_DIR", t.TempDir())
	var stdout, stderr bytes.Buffer
	if code := run([]string{"mcp"}, strings.NewReader(""), &stdout, &stderr); code != exitError {
		t.Errorf("exit code %d, want %d", code, exitError)
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), "git repository") {
		t.Errorf("stdout = %q, stderr = %q", stdout.String(), stderr.String())
	}
}

// "regreen mcp" in a repository serves the four tools over its standard
// streams, writes only protocol messages to stdout and exits 0 when the
// client closes stdin.
func TestMCPServes(t *testing.T) {
	repo := t.TempDir()
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil { //nolint:gosec // G204: test runs git in its own temp directory
		t.Fatalf("git init: %v\n%s", err, out)
	}
	t.Chdir(repo)
	t.Setenv("REGREEN_STATE_DIR", t.TempDir())
	// Keep git away from the developer's own configuration.
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", empty)
	t.Setenv("GIT_CONFIG_SYSTEM", empty)

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	var stderr bytes.Buffer
	code := make(chan int, 1)
	go func() {
		code <- run([]string{"mcp"}, inR, outW, &stderr)
		_ = outW.Close()
	}()

	var seen bytes.Buffer
	ctx := context.Background()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).
		Connect(ctx, &mcp.IOTransport{Reader: io.NopCloser(io.TeeReader(outR, &seen)), Writer: inW}, nil)
	if err != nil {
		t.Fatalf("connect: %v\n%s", err, stderr.String())
	}
	tools, err := cs.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 4 {
		t.Fatalf("tools = %v, err = %v", tools, err)
	}
	_ = cs.Close()
	if c := <-code; c != exitOK {
		t.Fatalf("exit code %d\n%s", c, stderr.String())
	}
	sc := bufio.NewScanner(&seen)
	n := 0
	for sc.Scan() {
		n++
		var m struct {
			JSONRPC string `json:"jsonrpc"`
		}
		if json.Unmarshal(sc.Bytes(), &m) != nil || m.JSONRPC != "2.0" {
			t.Fatalf("stdout line %q is not a JSON-RPC message", sc.Text())
		}
	}
	if n == 0 {
		t.Fatal("nothing on stdout")
	}
}
