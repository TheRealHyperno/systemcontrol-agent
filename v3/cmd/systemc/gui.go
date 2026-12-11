package main

import (
	"fmt"
	"time"

	"github.com/TheRealHyperno/systemc/internal/appopen"
	"github.com/TheRealHyperno/systemc/internal/daemonctl"
	"github.com/spf13/cobra"
)

// cmdGUI opens the web control panel as a local desktop app window. The
// native Gio panel (`systemc panel`) is preferred; this remains as the
// zero-dependency fallback and for people who want the browser version.
func cmdGUI() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "gui",
		Short: "Open the web control panel in an app window (fallback for the native panel)",
		Long: "Opens the web control panel in a chromeless app window (Chromium-family " +
			"browsers) or your default browser. Starts the daemon first if it is not " +
			"running. Prefer `systemc panel` for the native desktop app.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			asTab, _ := cmd.Flags().GetBool("tab")
			noStart, _ := cmd.Flags().GetBool("no-start")
			return guiRun(cmd, asTab, noStart)
		},
	}
	cmd.Flags().Bool("tab", false, "open a normal browser tab instead of an app window")
	cmd.Flags().Bool("no-start", false, "do not start the daemon if it is not running")
	addProfileFlag(cmd)
	return cmd
}

// guiRun is the shared implementation (used by cmdGUI and panel fallback).
func guiRun(cmd *cobra.Command, asTab, noStart bool) error {
	c, err := loadConfig(profileFlag(cmd))
	if err != nil {
		return err
	}

	base := "http://" + c.Web.Listen

	if !noStart && !daemonctl.Ping(base, c.Web.Token) {
		if _, err := daemonctl.EnsureRunning(base, c.Web.Token, 12*time.Second); err != nil {
			fmt.Println("warning:", err, "— opening the panel anyway")
		} else {
			fmt.Println("daemon started")
		}
	}

	url := base
	if c.Web.Token != "" {
		url += "/#token=" + c.Web.Token
	}

	if !asTab {
		if browser := appopen.FindAppBrowser(); browser != "" {
			fmt.Println("opening panel window:", base)
			return appopen.LaunchAppWindow(browser, url)
		}
	}
	fmt.Println("opening panel in the default browser:", base)
	return appopen.OpenDefaultBrowser(url)
}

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
			if !daemonctl.Ping(base, c.Web.Token) {
				return fmt.Errorf("the daemon is not running on %s", base)
			}
			if err := daemonctl.Stop(base, c.Web.Token); err != nil {
				return err
			}
			fmt.Println("daemon stopped")
			return nil
		},
	}
}
