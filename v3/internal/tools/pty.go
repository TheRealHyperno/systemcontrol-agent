package tools

import (
	"os/exec"
	"regexp"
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
