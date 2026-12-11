package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/spf13/cobra"
)

// cmdPanel launches the native desktop panel app (systemc-panel, a real Gio
// window). The panel ships as its own binary because it needs CGO on
// Linux/macOS, while the core daemon stays dependency-free.
func cmdPanel() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "panel",
		Short: "Open the native desktop control panel (Gio app)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			panel := findPanelBinary()
			if panel == "" {
				fmt.Println("The native panel (systemc-panel) is not installed.")
				fmt.Println("  get it from the release assets:  systemc-panel-" + runtime.GOOS + "-" + runtime.GOARCH + assetSuffix())
				fmt.Println("  or build it:                     cd v3 && make panel")
				fmt.Println("Falling back to the app-window panel.")
				return guiRun(cmd, false, false)
			}
			extra := []string{}
			if p := profileFlag(cmd); p != "" {
				extra = append(extra, "--profile", p)
			}
			if tab, _ := cmd.Flags().GetString("tab"); tab != "" {
				extra = append(extra, "--tab", tab)
			}
			proc := exec.Command(panel, extra...)
			proc.Stdout = os.Stdout
			proc.Stderr = os.Stderr
			return proc.Run()
		},
	}
	cmd.Flags().String("tab", "", "initial view: dashboard | approvals | sessions | log")
	addProfileFlag(cmd)
	return cmd
}

// findPanelBinary looks for systemc-panel next to this binary and on PATH.
func findPanelBinary() string {
	name := "systemc-panel"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if exe, err := os.Executable(); err == nil {
		sibling := filepath.Join(filepath.Dir(exe), name)
		if st, err := os.Stat(sibling); err == nil && !st.IsDir() {
			return sibling
		}
	}
	if path, err := exec.LookPath(name); err == nil {
		return path
	}
	return ""
}

func assetSuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

// runPanelDefault is the bare `systemc` behaviour: open the panel.
func runPanelDefault(cmd *cobra.Command) error {
	if findPanelBinary() != "" {
		return cmdPanel().RunE(cmd, nil)
	}
	// No native panel installed: fall back to the app-window panel so bare
	// `systemc` still opens something useful.
	return guiRun(cmd, false, false)
}
