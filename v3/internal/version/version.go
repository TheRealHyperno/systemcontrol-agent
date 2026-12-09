// Package version holds the release identity of the binary. One place to
// change at release time, exactly like version.py used to be — but typed.
package version

import "runtime/debug"

// Release values. These are the assigned variables for a release; the
// embedded fallbacks keep a plain `go build` honest.
var (
	Version  = "3.0.0"
	Codename = "Foundry"
	Commit   = ""
)

// Short renders "3.0.0 (Foundry)" — the display form used in prompts and UIs.
func Short() string {
	return Version + " (" + Codename + ")"
}

// Long renders version + commit, for `systemc version` and the web dashboard.
func Long() string {
	c := Commit
	if c == "" {
		if bi, ok := debug.ReadBuildInfo(); ok {
			for _, s := range bi.Settings {
				if s.Key == "vcs.revision" && len(s.Value) >= 8 {
					c = s.Value[:8]
				}
			}
		}
	}
	if c == "" {
		return Short()
	}
	return Short() + " " + c
}
