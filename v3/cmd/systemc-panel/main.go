// Command systemc-panel is the native desktop control panel: a real Gio
// window, no HTML, no browser. It talks to the SystemC daemon over its
// local API — status, approvals, sessions and the live activity log — and
// can start or stop the daemon.
//
// Build: make panel (CGO is required on Linux and macOS; Windows is pure Go).
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/color"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/TheRealHyperno/systemc/internal/appopen"
	"github.com/TheRealHyperno/systemc/internal/config"
	"github.com/TheRealHyperno/systemc/internal/daemonctl"
	"github.com/TheRealHyperno/systemc/internal/paths"

	"gioui.org/app"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
)

// ── data model (refreshed by the poller, rendered by the UI) ────────────────

type statusInfo struct {
	Version       string
	Model         string
	Provider      string
	Source        string
	UptimeSeconds float64
	Sessions      int
	Tools         int
	Pending       int
	Workdir       string
	RateText      string
	RateCooling   bool
	Up            bool
}

type approvalRow struct {
	ID      string
	Tool    string
	Risk    string
	Summary string
}

type sessionRow struct {
	Key     string
	Label   string
	Turns   int
	Preview string
	When    string
}

type logRow struct {
	Time string
	Type string
	Text string
}

// panelState is everything the UI renders, guarded by mu.
type panelState struct {
	mu        sync.Mutex
	status    statusInfo
	approvals []approvalRow
	sessions  []sessionRow
	logs      []logRow
	rowsDirty bool // clickables need rebuilding

	err string // last client error, shown in the status bar
}

func (s *panelState) snapshot() (statusInfo, []approvalRow, []sessionRow, []logRow, bool, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status, s.approvals, s.sessions, s.logs, s.rowsDirty, s.err
}

func (s *panelState) clearDirty() {
	s.mu.Lock()
	s.rowsDirty = false
	s.mu.Unlock()
}

// ── API client ───────────────────────────────────────────────────────────────

type apiClient struct {
	base  string
	token string
	http  *http.Client
}

func (c *apiClient) get(path string, out any) error {
	req, err := http.NewRequest(http.MethodGet, strings.TrimRight(c.base, "/")+path, nil)
	if err != nil {
		return err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return errors.New("unauthorized: token mismatch with the daemon's [web] token")
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d from %s", resp.StatusCode, path)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (c *apiClient) post(path string, body any) error {
	raw, _ := json.Marshal(body)
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(c.base, "/")+path, strings.NewReader(string(raw)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d from %s", resp.StatusCode, path)
	}
	return nil
}

func (c *apiClient) refresh(s *panelState) {
	var status map[string]any
	if err := c.get("/api/status", &status); err != nil {
		s.mu.Lock()
		s.status.Up = false
		s.err = err.Error()
		s.mu.Unlock()
		return
	}
	st := statusInfo{Up: true}
	st.Version = asString(status["version"])
	st.Model = asString(status["model"])
	st.Provider = asString(status["provider"])
	st.Source = asString(status["source"])
	st.Workdir = asString(status["workdir"])
	if v, ok := status["uptime_seconds"].(float64); ok {
		st.UptimeSeconds = v
	}
	if v, ok := status["sessions"].(float64); ok {
		st.Sessions = int(v)
	}
	if v, ok := status["tools"].(float64); ok {
		st.Tools = int(v)
	}
	if v, ok := status["pending_approvals"].(float64); ok {
		st.Pending = int(v)
	}
	if rl, ok := status["rate_limit"].(map[string]any); ok {
		if enabled, _ := rl["enabled"].(bool); enabled {
			rpm := asFloat(rl["requests_per_minute"])
			used := asFloat(rl["used_this_window"])
			st.RateText = fmt.Sprintf("%d req/min · used %d this window", int(rpm), int(used))
			if until, ok := rl["cooldown_until"].(string); ok && strings.HasPrefix(until, "0001") == false {
				if t, err := time.Parse(time.RFC3339, until); err == nil && t.After(time.Now()) {
					st.RateCooling = true
					st.RateText += fmt.Sprintf(" · cooling until %s", t.Format("15:04:05"))
				}
			}
		} else {
			st.RateText = "disabled"
		}
	} else {
		st.RateText = "unknown"
	}

	var approvals struct {
		Pending []struct {
			ID      string `json:"id"`
			Tool    string `json:"tool"`
			Risk    string `json:"risk"`
			Summary string `json:"summary"`
		} `json:"pending"`
	}
	_ = c.get("/api/approvals", &approvals)
	rows := make([]approvalRow, 0, len(approvals.Pending))
	for _, p := range approvals.Pending {
		rows = append(rows, approvalRow{ID: p.ID, Tool: p.Tool, Risk: p.Risk, Summary: p.Summary})
	}

	var sessions struct {
		Sessions []struct {
			Key        string  `json:"key"`
			Label      string  `json:"label"`
			Turns      int     `json:"turns"`
			Preview    string  `json:"preview"`
			LastActive float64 `json:"last_active"`
		} `json:"sessions"`
	}
	sRows := []sessionRow{}
	if err := c.get("/api/sessions", &sessions); err == nil {
		for _, s := range sessions.Sessions {
			label := s.Label
			if label == "" {
				label = "-"
			}
			sRows = append(sRows, sessionRow{
				Key: s.Key, Label: label, Turns: s.Turns, Preview: s.Preview,
				When: time.Unix(int64(s.LastActive), 0).Format("01-02 15:04"),
			})
		}
	}

	var logs struct {
		Events []struct {
			Type string         `json:"type"`
			Data map[string]any `json:"data"`
			At   time.Time      `json:"at"`
		} `json:"events"`
	}
	lRows := []logRow{}
	if err := c.get("/api/logs", &logs); err == nil {
		for i := len(logs.Events) - 1; i >= 0 && len(lRows) < 200; i-- {
			ev := logs.Events[i]
			lRows = append(lRows, logRow{
				Time: ev.At.Format("15:04:05"),
				Type: ev.Type,
				Text: describeEvent(ev.Type, ev.Data),
			})
		}
	}

	s.mu.Lock()
	s.status = st
	s.approvals = rows
	s.sessions = sRows
	s.logs = lRows
	s.rowsDirty = true
	s.err = ""
	s.mu.Unlock()
}

func describeEvent(typ string, data map[string]any) string {
	switch typ {
	case "turn_started":
		return fmt.Sprint(data["author"], " → ", data["channel"])
	case "tool_started":
		return fmt.Sprint(data["tool"], ": ", data["summary"])
	case "tool_finished":
		return fmt.Sprint(data["tool"], " done")
	case "approval_requested":
		return fmt.Sprint("[", data["risk"], "] ", data["tool"], ": ", data["summary"])
	case "approval_resolved":
		return fmt.Sprint(data["id"], ": ", data["decision"])
	case "key_notice", "rate_limited":
		return fmt.Sprint(data["text"])
	case "turn_failed":
		return fmt.Sprint(data["error"])
	case "assistant_done":
		return truncate(fmt.Sprint(data["text"]), 90)
	case "platform_up", "platform_down":
		return fmt.Sprint(data["platform"], " ", strings.TrimPrefix(typ, "platform_"))
	default:
		return ""
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func asFloat(v any) float64 {
	if f, ok := v.(float64); ok {
		return f
	}
	return 0
}

// ── UI state (widgets live on the UI goroutine only) ────────────────────────

type tabKind int

const (
	tabDashboard tabKind = iota
	tabApprovals
	tabSessions
	tabLog
)

type appUI struct {
	state *panelState
	api   *apiClient
	win   *app.Window
	base  string
	token string

	th       material.Theme
	tabBtns  [4]widget.Clickable
	dashBtns struct {
		refresh   widget.Clickable
		stop      widget.Clickable
		start     widget.Clickable
		openPanel widget.Clickable
	}
	list      layout.List
	logList   layout.List
	approve   []widget.Clickable // one per approval row
	deny      []widget.Clickable // one per approval row
	reset     []widget.Clickable // one per session row
	lastRows  int
	lastSess  int
	dot       widget.Clickable // not clickable; reserved
	tab       tabKind
	busyMutex sync.Mutex
	busy      map[string]bool // in-flight action keys
}

func main() {
	profile := flag.String("profile", "", "profile to connect to (uses the active profile by default)")
	base := flag.String("base", "", "daemon base URL (default: from config)")
	startTab := flag.String("tab", "dashboard", "initial view: dashboard | approvals | sessions | log")
	flag.Parse()

	cfg, _, err := config.Load(configPathFor(*profile))
	if err != nil {
		fatal(err)
	}
	token := cfg.Web.Token
	b := *base
	if b == "" {
		b = "http://" + cfg.Web.Listen
	}
	client := &apiClient{base: b, token: token, http: &http.Client{Timeout: 5 * time.Second}}

	if !daemonctl.Ping(b, token) {
		fmt.Println("daemon is not running — starting it…")
		if _, err := daemonctl.EnsureRunning(b, token, 15*time.Second); err != nil {
			fmt.Println("warning:", err)
		}
	}

	ui := &appUI{
		state:   &panelState{},
		api:     client,
		base:    b,
		token:   token,
		busy:    map[string]bool{},
		list:    layout.List{Axis: layout.Vertical},
		logList: layout.List{Axis: layout.Vertical},
	}
	switch strings.ToLower(*startTab) {
	case "approvals":
		ui.tab = tabApprovals
	case "sessions":
		ui.tab = tabSessions
	case "log":
		ui.tab = tabLog
	default:
		ui.tab = tabDashboard
	}
	ui.th = *material.NewTheme()
	darken(&ui.th)

	// Poller: refresh every 2 seconds, wake the window.
	go func() {
		client.refresh(ui.state)
		ui.win.Invalidate()
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			client.refresh(ui.state)
			ui.win.Invalidate()
		}
	}()

	go func() {
		w := new(app.Window)
		w.Option(app.Title("SystemC — Control Panel"), app.Size(unit.Dp(1080), unit.Dp(720)))
		if err := ui.run(w); err != nil {
			fatal(err)
		}
		os.Exit(0)
	}()
	app.Main()
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	fmt.Fprintln(os.Stderr, "is the daemon running? try:  systemc run")
	os.Exit(1)
}

func configPathFor(profile string) string {
	if profile == "" {
		profile = config.ActiveProfile()
	}
	if profile != "" && profile != "default" {
		return paths.ProfileFile(profile)
	}
	return paths.ConfigFile()
}

// darken applies the panel's dark palette (matches the web panel).
func darken(th *material.Theme) {
	th.Palette = material.Palette{
		Bg:         color.NRGBA{R: 0x0e, G: 0x11, B: 0x16, A: 0xff},
		Fg:         color.NRGBA{R: 0xdb, G: 0xe2, B: 0xea, A: 0xff},
		ContrastBg: color.NRGBA{R: 0x5e, G: 0xb0, B: 0xff, A: 0xff},
		ContrastFg: color.NRGBA{R: 0x06, G: 0x12, B: 0x1f, A: 0xff},
	}
}

// run is the Gio event loop.
func (ui *appUI) run(w *app.Window) error {
	ui.win = w
	var ops op.Ops
	for {
		switch e := w.Event().(type) {
		case app.DestroyEvent:
			return e.Err
		case app.FrameEvent:
			gtx := app.NewContext(&ops, e)
			ui.handleActions(gtx)
			ui.layoutRoot(gtx)
			e.Frame(gtx.Ops)
		}
	}
}

// handleActions processes clicks and fires the matching API calls. Actions
// run in goroutines so the UI never blocks.
func (ui *appUI) handleActions(gtx layout.Context) {
	for i := range ui.tabBtns {
		if ui.tabBtns[i].Clicked(gtx) {
			ui.tab = tabKind(i)
		}
	}
	if ui.dashBtns.refresh.Clicked(gtx) {
		ui.fire("refresh", func() { ui.api.refresh(ui.state); ui.win.Invalidate() })
	}
	if ui.dashBtns.stop.Clicked(gtx) {
		ui.fire("stop", func() {
			_ = daemonctl.Stop(ui.base, ui.token)
			ui.api.refresh(ui.state)
			ui.win.Invalidate()
		})
	}
	if ui.dashBtns.start.Clicked(gtx) {
		ui.fire("start", func() {
			_, _ = daemonctl.EnsureRunning(ui.base, ui.token, 15*time.Second)
			ui.api.refresh(ui.state)
			ui.win.Invalidate()
		})
	}
	if ui.dashBtns.openPanel.Clicked(gtx) {
		url := ui.base
		if ui.token != "" {
			url += "/#token=" + ui.token
		}
		if browser := appopen.FindAppBrowser(); browser != "" {
			_ = appopen.LaunchAppWindow(browser, url)
		} else {
			_ = appopen.OpenDefaultBrowser(url)
		}
	}

	_, approvals, sessions, _, dirty, _ := ui.state.snapshot()
	if dirty || len(approvals) != ui.lastRows || len(sessions) != ui.lastSess {
		ui.approve = make([]widget.Clickable, len(approvals))
		ui.deny = make([]widget.Clickable, len(approvals))
		ui.reset = make([]widget.Clickable, len(sessions))
		ui.lastRows = len(approvals)
		ui.lastSess = len(sessions)
		ui.state.clearDirty()
	}
	for i := range approvals {
		i := i
		if ui.approve[i].Clicked(gtx) {
			ui.fire("approve:"+approvals[i].ID, func() {
				_ = ui.api.post("/api/approvals/decide", map[string]any{"id": approvals[i].ID, "approved": true})
				ui.api.refresh(ui.state)
				ui.win.Invalidate()
			})
		}
		if ui.deny[i].Clicked(gtx) {
			ui.fire("deny:"+approvals[i].ID, func() {
				_ = ui.api.post("/api/approvals/decide", map[string]any{"id": approvals[i].ID, "approved": false})
				ui.api.refresh(ui.state)
				ui.win.Invalidate()
			})
		}
	}
	for i := range sessions {
		i := i
		if ui.reset[i].Clicked(gtx) {
			ui.fire("reset:"+sessions[i].Key, func() {
				_ = ui.api.post("/api/sessions/reset", map[string]any{"key": sessions[i].Key})
				ui.api.refresh(ui.state)
				ui.win.Invalidate()
			})
		}
	}
}

// fire runs an action once (deduplicated while in flight).
func (ui *appUI) fire(key string, action func()) {
	ui.busyMutex.Lock()
	if ui.busy[key] {
		ui.busyMutex.Unlock()
		return
	}
	ui.busy[key] = true
	ui.busyMutex.Unlock()
	go func() {
		defer func() {
			ui.busyMutex.Lock()
			delete(ui.busy, key)
			ui.busyMutex.Unlock()
		}()
		action()
	}()
}

func (ui *appUI) isBusy(key string) bool {
	ui.busyMutex.Lock()
	defer ui.busyMutex.Unlock()
	return ui.busy[key]
}

// imageRect/imagePoint are tiny shorthands for the Gio geometry helpers.
func imageRect(x, y, w, h int) image.Rectangle {
	return image.Rect(x, y, x+w, y+h)
}

func imagePoint(x, y int) image.Point {
	return image.Point{X: x, Y: y}
}
