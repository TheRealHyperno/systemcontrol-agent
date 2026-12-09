//go:build !windows

package tools

import (
	"os"
	"os/exec"
	"syscall"

	"github.com/creack/pty"
)

// openPTY opens a pseudo-terminal pair sized for readable output.
func openPTY() (master *os.File, slave *os.File, err error) {
	master, slave, err = pty.Open()
	if err != nil {
		return nil, nil, err
	}
	// 24 rows x 220 cols: wide enough that CLI tools don't wrap mid-token.
	_ = pty.Setsize(slave, &pty.Winsize{Rows: 24, Cols: 220})
	return master, slave, nil
}

// setSessionID puts the child in its own process group so a timeout can
// kill the whole tree, not just the shell.
func setSessionID() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

// killGroup terminates a started command's process group.
func killGroup(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	if pgid, err := os.FindProcess(-cmd.Process.Pid); err == nil {
		_ = pgid.Signal(syscall.SIGTERM)
		return
	}
	_ = cmd.Process.Kill()
}
