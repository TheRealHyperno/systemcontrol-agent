// Package daemonctl starts, probes and stops the SystemC daemon — shared by
// `systemc gui`, `systemc stop` and the desktop panel app.
package daemonctl

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/TheRealHyperno/systemc/internal/paths"
)

// Ping reports whether the control panel answers on base. Both 200 and 401
// mean "a SystemC daemon lives here" (401 = reachable, auth required).
func Ping(base, token string) bool {
	client := &http.Client{Timeout: 2 * time.Second}
	req, err := http.NewRequest(http.MethodGet, strings.TrimRight(base, "/")+"/api/status", nil)
	if err != nil {
		return false
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusUnauthorized
}

// WaitFor polls until the daemon answers or the timeout elapses.
func WaitFor(base, token string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if Ping(base, token) {
			return nil
		}
		time.Sleep(400 * time.Millisecond)
	}
	return fmt.Errorf("timeout waiting for %s", base)
}

// StartDetached spawns `systemc run` as a background process that survives
// the caller exiting. Output goes to <home>/daemon.log.
func StartDetached() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	exe, _ = filepath.Abs(exe)
	logFile, err := os.OpenFile(paths.DaemonLog(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer logFile.Close()
	fmt.Fprintf(logFile, "\n=== daemon started by %s at %s ===\n",
		firstNonEmpty(progName(), "a front-end"), time.Now().Format("2006-01-02 15:04:05"))

	cmd := exec.Command(exe, "run")
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = detachAttr()
	if err := cmd.Start(); err != nil {
		return err
	}
	_ = cmd.Process.Release()
	return nil
}

// EnsureRunning starts the daemon when it is not answering, then waits for
// readiness. Returns whether it had to start one.
func EnsureRunning(base, token string, timeout time.Duration) (started bool, err error) {
	if Ping(base, token) {
		return false, nil
	}
	if err := StartDetached(); err != nil {
		return false, err
	}
	if err := WaitFor(base, token, timeout); err != nil {
		return true, err
	}
	return true, nil
}

// Stop asks the running daemon to exit cleanly and waits for it to go away.
func Stop(base, token string) error {
	client := &http.Client{Timeout: 5 * time.Second}
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(base, "/")+"/api/shutdown", nil)
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !Ping(base, token) {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("the daemon did not stop — check %s", paths.DaemonLog())
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func progName() string {
	if len(os.Args) > 0 {
		return filepath.Base(os.Args[0])
	}
	return ""
}

var _ = runtime.GOOS
