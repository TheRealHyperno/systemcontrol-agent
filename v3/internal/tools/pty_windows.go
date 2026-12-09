//go:build windows

package tools

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// openPTY is unavailable on Windows; the shell tool falls back to pipes.
func openPTY() (*os.File, *os.File, error) {
	return nil, nil, errors.New("pty is not supported on windows")
}

// setSessionID returns no special attributes on Windows (process-tree
// cleanup is handled by CommandContext cancellation in the plain path).
func setSessionID() *syscall.SysProcAttr {
	return nil
}

// killGroup terminates the single process (Windows trees are handled by
// CommandContext cancellation in the plain-subprocess path).
func killGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
