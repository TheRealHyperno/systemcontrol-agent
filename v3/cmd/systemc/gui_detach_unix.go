//go:build !windows

package main

import "syscall"

// detachAttr makes the daemon survive the gui command exiting (new session,
// so it is not killed when the terminal or the window closes).
func detachAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}
