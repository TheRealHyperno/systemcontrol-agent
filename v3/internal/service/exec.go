package service

import (
	"os"
	"os/exec"
)

// output runs a command and returns stdout+stderr text.
func output(argv []string) (string, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	return string(out), err
}

// LingerOn enables loginctl linger for the current user (units survive
// logout).
func LingerOn() error {
	user := os.Getenv("USER")
	if user == "" {
		return nil
	}
	return runAll([][]string{{"loginctl", "enable-linger", user}})
}
