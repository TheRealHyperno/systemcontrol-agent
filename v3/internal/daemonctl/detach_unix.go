//go:build !windows

package daemonctl

import "syscall"

// detachAttr makes the daemon survive the front-end exiting (new session,
// so it is not killed when the terminal or window closes).
func detachAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}
