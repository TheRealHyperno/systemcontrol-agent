package tools

import (
	"os"
	"os/exec"
	"regexp"
	"syscall"

	"github.com/creack/pty"
)

var (
	ansiRe = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
	oscRe  = regexp.MustCompile(`\x1b\][^\x07]*\x07`)
)

// pythonExe is resolved once at startup.
var pythonExe = findPython()

func findPython() string {
	for _, candidate := range []string{"python3", "python"} {
		if path, err := exec.LookPath(candidate); err == nil {
			return path
		}
	}
	return "/usr/bin/python3"
}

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
