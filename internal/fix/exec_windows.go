//go:build windows

package fix

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
)

// shellCommand runs command with cmd.exe in a new process group. The command
// line is passed verbatim (/S /C "<command>"), because Go's argument escaping
// follows the C runtime rules, which cmd.exe does not use. A timeout kills
// the whole tree with taskkill, since Windows has no process-group signal.
func shellCommand(ctx context.Context, command string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, systemTool("cmd.exe")) //nolint:gosec // G204: running the configured check command is the point
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine:       `cmd /S /C "` + command + `"`,
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP,
	}
	cmd.Cancel = func() error {
		kill := exec.Command(systemTool("taskkill.exe"), "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid)) //nolint:gosec // G204: fixed tool, numeric pid
		_ = kill.Run()
		// taskkill can fail (the process just exited, or access was denied);
		// killing the shell itself is the fallback.
		return cmd.Process.Kill()
	}
	return cmd
}

// systemTool returns the absolute path of a program in the Windows system
// directory, so that a file of the same name in the working directory or
// earlier on PATH is never run instead.
func systemTool(name string) string {
	if root := os.Getenv("SystemRoot"); root != "" {
		return filepath.Join(root, "System32", name)
	}
	return name
}
