//go:build windows

package fix

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

// taskkillTimeout bounds one taskkill run.
const taskkillTimeout = 5 * time.Second

// shellCommand runs command with cmd.exe in a new process group. The command
// line is passed verbatim (/S /C "<command>"), because Go's argument escaping
// follows the C runtime rules, which cmd.exe does not use.
func shellCommand(ctx context.Context, command string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, systemTool("cmd.exe")) //nolint:gosec // G204: running the configured check command is the point
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine:       `cmd /S /C "` + command + `"`,
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP,
	}
	return cmd
}

// killTree kills the command's process tree with taskkill, since Windows
// has no process-group signal. While the shell still runs, killing it
// directly is the fallback when taskkill fails.
//
// After the shell has exited it does nothing: its pid may already belong to
// an unrelated process, and taskkill /T /F would kill that process's whole
// tree. Children a command leaves running after a normal exit therefore
// survive on Windows; reaching them needs a job object, which is not done
// yet.
func killTree(cmd *exec.Cmd, exited bool) error {
	if exited {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), taskkillTimeout)
	defer cancel()
	kill := exec.CommandContext(ctx, systemTool("taskkill.exe"), "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid)) //nolint:gosec // G204: fixed tool, numeric pid
	if err := kill.Run(); err != nil {
		return cmd.Process.Kill()
	}
	return nil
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
