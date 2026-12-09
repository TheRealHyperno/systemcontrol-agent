// Package service installs a systemd user unit so the daemon starts at
// login without the panel running.
package service

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/TheRealHyperno/systemc/internal/version"
)

// UnitName is the unit (and template prefix) for the service.
const UnitName = "systemc.service"

// unitPath is where systemd user units live.
func unitPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "systemd", "user", UnitName), nil
}

// Unit renders the unit file for a binary path and optional profile.
func Unit(exe, profile string, linger bool) string {
	profilePart := ""
	if profile != "" && profile != "default" {
		profilePart = " --profile " + profile
	}
	description := "SystemC agent (v" + version.Version + ")"
	if profile != "" && profile != "default" {
		description += " — profile " + profile
	}
	unit := fmt.Sprintf(`[Unit]
Description=%s
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=%s run%s
Restart=on-failure
RestartSec=5
# The agent owns its workspace; a clean environment avoids surprises.
Environment=SYSTEMC_NO_COLOR=1

[Install]
WantedBy=default.target
`, description, exe, profilePart)
	_ = linger // linger is enabled via loginctl, not the unit
	return unit
}

// Install writes the unit and reloads the user daemon.
func Install(exe, profile string) (string, error) {
	path, err := unitPath()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(Unit(exe, profile, false)), 0o644); err != nil {
		return "", err
	}
	return path, runAll([][]string{
		{"systemctl", "--user", "daemon-reload"},
		{"systemctl", "--user", "enable", "--now", UnitName},
	})
}

// Uninstall stops and removes the unit.
func Uninstall() (string, error) {
	path, err := unitPath()
	if err != nil {
		return "", err
	}
	_ = runAll([][]string{
		{"systemctl", "--user", "disable", "--now", UnitName},
	})
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return path, err
	}
	_ = runAll([][]string{{"systemctl", "--user", "daemon-reload"}})
	return path, nil
}

// Status returns `systemctl --user is-active` output.
func Status() string {
	out, err := output([]string{"systemctl", "--user", "is-active", UnitName})
	if err != nil {
		return "not installed"
	}
	return strings.TrimSpace(out)
}

func runAll(cmds [][]string) error {
	for _, c := range cmds {
		if out, err := output(c); err != nil {
			return fmt.Errorf("%s: %v (%s)", strings.Join(c, " "), err, strings.TrimSpace(out))
		}
	}
	return nil
}
