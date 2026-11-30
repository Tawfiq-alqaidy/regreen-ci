//go:build unix

package fix

import (
	"context"
	"errors"
	"os/exec"
	"syscall"
)

// shellCommand runs command with sh -c in a new process group, so that the
// shell and everything it started can be killed together.
func shellCommand(ctx context.Context, command string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command) //nolint:gosec // G204: running the configured check command is the point
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd
}

// killTree kills the command's process group. The group outlives the shell
// while any process in it runs, so this also reaches what a command left
// behind after it exited. A group that is already empty is not an error.
func killTree(cmd *exec.Cmd, _ bool) error {
	// A negative pid signals the whole process group.
	err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}
