// Package paths resolves where SystemC keeps its files.
//
// Layout (all under one home so backup = copy one folder):
//
//	$SYSTEMC_HOME              everything in one place (portable mode)
//	  config.toml              main config
//	  profiles/<id>.toml       profile configs
//	  <profile>/state.db       sessions + approval audit (SQLite)
//	  <profile>/memory/        MEMORY.md + daily/ markdown logs
//	  <profile>/workspace/     the agent's working directory
//
// When SYSTEMC_HOME is unset, the XDG standard is used:
//
//	~/.config/systemc         config + profiles
//	~/.local/share/systemc    per-profile data
package paths

import (
	"os"
	"path/filepath"
)

// Home returns the SystemC home directory. In XDG mode this is the config
// dir; data lives in a sibling share dir. In portable mode ($SYSTEMC_HOME)
// everything lives under the home itself.
func Home() string {
	if h := os.Getenv("SYSTEMC_HOME"); h != "" {
		return h
	}
	cfg, _ := os.UserConfigDir() // $XDG_CONFIG_HOME or ~/.config
	return filepath.Join(cfg, "systemc")
}

// DataHome returns where per-profile data lives.
func DataHome() string {
	if h := os.Getenv("SYSTEMC_HOME"); h != "" {
		return h
	}
	share, err := os.UserHomeDir()
	if err == nil {
		return filepath.Join(share, ".local", "share", "systemc")
	}
	return Home()
}

// ConfigFile is the main config path.
func ConfigFile() string { return filepath.Join(Home(), "config.toml") }

// ProfilesDir holds per-profile config files.
func ProfilesDir() string { return filepath.Join(Home(), "profiles") }

// ProfileFile is the config file for one profile id.
func ProfileFile(id string) string { return filepath.Join(ProfilesDir(), id+".toml") }

// ActiveProfileFile records which profile the bare `systemc run` uses.
func ActiveProfileFile() string { return filepath.Join(Home(), "active_profile") }

// ProfileDir is the data directory for one profile (state.db, memory, workspace).
func ProfileDir(profile string) string {
	if p := os.Getenv("SYSTEMC_HOME"); p != "" {
		return filepath.Join(p, profile)
	}
	return filepath.Join(DataHome(), profile)
}

// StateDB is the SQLite database path for a profile.
func StateDB(profile string) string { return filepath.Join(ProfileDir(profile), "state.db") }

// MemoryDir is the markdown memory root for a profile.
func MemoryDir(profile string) string { return filepath.Join(ProfileDir(profile), "memory") }

// Workspace is the agent's shell working directory for a profile.
func Workspace(profile string) string { return filepath.Join(ProfileDir(profile), "workspace") }

// DaemonLog is where `systemc gui` collects daemon output when it starts
// the daemon detached.
func DaemonLog() string { return filepath.Join(Home(), "daemon.log") }

// IntegrationDirs lists the folders external tool packs are loaded from,
// in priority order (earlier wins on name conflicts).
func IntegrationDirs(profile string) []string {
	dirs := []string{}
	if h := os.Getenv("SYSTEMC_INTEGRATIONS"); h != "" {
		dirs = append(dirs, h)
	}
	dirs = append(dirs,
		filepath.Join(Home(), "integrations"),
		filepath.Join(ProfileDir(profile), "integrations"),
	)
	return dirs
}

// Ensure makes the standard directories for a profile exist.
func Ensure(profile string) error {
	for _, d := range []string{
		Home(), ProfilesDir(),
		ProfileDir(profile), MemoryDir(profile), Workspace(profile),
		filepath.Join(MemoryDir(profile), "daily"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	return nil
}
