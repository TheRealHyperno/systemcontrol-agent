package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/TheRealHyperno/systemc/internal/config"
	"github.com/TheRealHyperno/systemc/internal/paths"
	"github.com/spf13/cobra"
)

// cmdStop shuts a running daemon down cleanly (same as the panel's Stop
// button; under systemd, Restart=on-failure treats it as a clean stop).
func cmdStop() *cobra.Command {
	return &cobra.Command{
		Use:   "stop",
		Short: "Stop the running SystemC daemon",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := loadConfig(profileFlag(cmd))
			if err != nil {
				return err
			}
			base := "http://" + c.Web.Listen
			if !daemonUp(base, c.Web.Token) {
				return fmt.Errorf("the daemon is not running on %s", base)
			}
			if err := stopDaemon(base, c.Web.Token); err != nil {
				return err
			}
			// Wait briefly for it to actually go away.
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) && daemonUp(base, c.Web.Token) {
				time.Sleep(200 * time.Millisecond)
			}
			if daemonUp(base, c.Web.Token) {
				return fmt.Errorf("the daemon did not stop — check %s", paths.DaemonLog())
			}
			fmt.Println("daemon stopped")
			return nil
		},
	}
}

// cmdGUI opens the control panel as a local desktop window: a chromeless
// Chromium "--app" window when a Chromium-family browser is available
// (looks and behaves like a native panel), otherwise the default browser.
// When the daemon is not running, it is started first, detached — so
// `systemc gui` is the one command that takes you from nothing to panel.
func cmdGUI() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "gui",
		Short: "Open the control panel as a desktop app window",
		Long: "Opens the web control panel in a chromeless app window (Chromium-family " +
			"browsers) or your default browser. Starts the daemon first if it is not " +
			"running. The panel can also stop the daemon from the Dashboard.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := loadConfig(profileFlag(cmd))
			if err != nil {
				return err
			}
			asTab, _ := cmd.Flags().GetBool("tab")
			noStart, _ := cmd.Flags().GetBool("no-start")

			base := "http://" + c.Web.Listen

			if !noStart && !daemonUp(base, c.Web.Token) {
				if err := startDaemonDetached(); err != nil {
					fmt.Println("could not start the daemon automatically:", err)
					fmt.Println("start it manually with:  systemc run")
				} else if err := waitDaemon(base, c.Web.Token, 12*time.Second); err != nil {
					fmt.Println("daemon did not come up yet — opening the panel anyway")
				} else {
					fmt.Println("daemon started")
				}
			}

			url := base
			if c.Web.Token != "" {
				url += "/#token=" + c.Web.Token
			}

			if !asTab {
				if browser := findAppBrowser(); browser != "" {
					fmt.Println("opening panel window:", base)
					return launchAppWindow(browser, url)
				}
			}
			fmt.Println("opening panel in the default browser:", base)
			return openDefaultBrowser(url)
		},
	}
	cmd.Flags().Bool("tab", false, "open a normal browser tab instead of an app window")
	cmd.Flags().Bool("no-start", false, "do not start the daemon if it is not running")
	addProfileFlag(cmd)
	return cmd
}

// daemonUp reports whether the control panel answers on base. Both 200 and
// 401 mean "a SystemC daemon lives here" (401 = reachable, auth required).
func daemonUp(base, token string) bool {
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

// waitDaemon polls until the daemon answers or the timeout elapses.
func waitDaemon(base, token string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if daemonUp(base, token) {
			return nil
		}
		time.Sleep(400 * time.Millisecond)
	}
	return fmt.Errorf("timeout waiting for %s", base)
}

// startDaemonDetached spawns `systemc run` as a background process that
// survives this command exiting. Output goes to <home>/daemon.log.
func startDaemonDetached() error {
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
	fmt.Fprintf(logFile, "\n=== daemon started by `systemc gui` at %s ===\n", time.Now().Format("2006-01-02 15:04:05"))

	cmd := exec.Command(exe, "run")
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = detachAttr()
	if err := cmd.Start(); err != nil {
		return err
	}
	// Do not wait: the daemon outlives the gui command by design.
	go func() { _ = cmd.Process.Release() }()
	return nil
}

// ── browser discovery ────────────────────────────────────────────────────────

// chromiumCandidates lists executable names/paths of browsers that support
// Chromium's --app= chromeless window mode, in preference order.
func chromiumCandidates() []string {
	switch runtime.GOOS {
	case "darwin":
		return []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
			"/Applications/Brave Browser.app/Contents/MacOS/Brave Browser",
			"/Applications/Vivaldi.app/Contents/MacOS/Vivaldi",
		}
	case "windows":
		return []string{
			// Edge ships with Windows 10/11, so it is the reliable default.
			`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
			`C:\Program Files\Microsoft\Edge\Application\msedge.exe`,
			`C:\Program Files\Google\Chrome\Application\chrome.exe`,
			`C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`,
		}
	default: // linux and the rest
		return []string{
			"chromium", "chromium-browser", "google-chrome", "google-chrome-stable",
			"brave-browser", "microsoft-edge", "microsoft-edge-stable", "vivaldi",
			"thorium-browser",
		}
	}
}

// findAppBrowser returns the path/name of a Chromium-family browser that can
// open an --app= window, or "" when none is installed.
func findAppBrowser() string {
	lookPath := appBrowserLookup
	for _, candidate := range chromiumCandidates() {
		if strings.ContainsRune(candidate, os.PathSeparator) {
			if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
				return candidate
			}
			continue
		}
		if path, err := lookPath(candidate); err == nil && path != "" {
			return path
		}
	}
	return ""
}

// appBrowserLookup is indirected for tests.
var appBrowserLookup = exec.LookPath

// launchAppWindow opens url in a chromeless --app window. The browser
// outlives this process, so the command returns immediately.
func launchAppWindow(browserExe, url string) error {
	cmd := exec.Command(browserExe, "--app="+url, "--window-size=1120,780")
	if err := cmd.Start(); err != nil {
		return openDefaultBrowser(url) // fallback: default browser
	}
	go func() { _ = cmd.Process.Release() }()
	return nil
}

// openDefaultBrowser opens url with the platform default browser.
func openDefaultBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	if err := cmd.Start(); err != nil {
		fmt.Println("could not open a browser automatically — go to:", url)
		return nil
	}
	_ = cmd.Process.Release()
	return nil
}

// stopDaemon asks the running daemon to exit cleanly.
func stopDaemon(base, token string) error {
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
	return nil
}

var _ = context.Background
var _ = config.Config{}
