// Package appopen opens URLs in browsers: app windows where supported,
// the platform default browser otherwise.
package appopen

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
)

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

// FindAppBrowser returns the path/name of a Chromium-family browser that can
// open an --app= window, or "" when none is installed.
func FindAppBrowser() string {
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

// LaunchAppWindow opens url in a chromeless --app window. The browser
// outlives this process, so the caller returns immediately. Falls back to
// the default browser when launching fails.
func LaunchAppWindow(browserExe, url string) error {
	cmd := exec.Command(browserExe, "--app="+url, "--window-size=1120,780")
	if err := cmd.Start(); err != nil {
		return OpenDefaultBrowser(url)
	}
	_ = cmd.Process.Release()
	return nil
}

// OpenDefaultBrowser opens url with the platform default browser.
func OpenDefaultBrowser(url string) error {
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
		return err
	}
	_ = cmd.Process.Release()
	return nil
}
