// Package tui is the terminal control panel (Bubble Tea). It talks to the
// daemon's HTTP API — the same one the web panel uses — so it shows live
// state and can resolve approvals from any terminal, including over SSH.
package tui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/TheRealHyperno/systemc/internal/config"

	"github.com/charmbracelet/bubbles/table"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// Colors.
var (
	titleStyle    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("81"))
	tabStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
	activeTabSty  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("12")).Underline(true)
	dimStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	okStyle       = lipgloss.NewStyle().Foreground(lipgloss.Color("42"))
	warnStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("214"))
	errStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("203"))
	helpStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("241"))
	selectedStyle = lipgloss.NewStyle().Background(lipgloss.Color("236"))
)

type tickMsg time.Time

type model struct {
	client *client
	tab    int // 0 status, 1 approvals, 2 sessions, 3 log

	status    map[string]any
	approvals []approvalRow
	sessions  []sessionRow
	logLines  []logRow
	logCursor int

	tables  table.Model // approvals table (tab 1)
	sessTab table.Model // sessions table (tab 2)

	width, height int
	lastErr       string
}

type approvalRow struct {
	ID, Tool, Risk, Summary string
}
type sessionRow struct {
	Key, Label string
	Turns      int
	Preview    string
	Last       string
}
type logRow struct {
	Time, Type, Text string
}

type client struct {
	base  string
	token string
	http  *http.Client
}

func (c *client) get(path string, out any) error {
	req, err := http.NewRequest(http.MethodGet, strings.TrimRight(c.base, "/")+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, truncate(string(data), 200))
	}
	return json.Unmarshal(data, out)
}

func (c *client) post(path string, body any) error {
	raw, _ := json.Marshal(body)
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(c.base, "/")+path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, truncate(string(data), 200))
	}
	return nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

// Run starts the TUI. Returns an error when the daemon is unreachable.
func Run(cfg *config.Config) error {
	base := "http://" + cfg.Web.Listen
	c := &client{base: base, token: cfg.Web.Token, http: &http.Client{Timeout: 5 * time.Second}}

	m := &model{client: c}
	m.tables = table.New(
		table.WithColumns([]table.Column{
			{Title: "Risk", Width: 8}, {Title: "Tool", Width: 18},
			{Title: "Summary", Width: 70},
		}),
		table.WithFocused(true),
		table.WithHeight(12),
	)
	m.sessTab = table.New(
		table.WithColumns([]table.Column{
			{Title: "Session", Width: 26}, {Title: "Turns", Width: 6},
			{Title: "Last active", Width: 18}, {Title: "Preview", Width: 44},
		}),
		table.WithHeight(12),
	)

	if err := c.get("/api/status", &map[string]any{}); err != nil {
		return fmt.Errorf("cannot reach the daemon at %s (%v)\nStart it with:  systemc run", base, err)
	}

	p := tea.NewProgram(m, tea.WithAltScreen())
	_, err := p.Run()
	return err
}

func (m *model) Init() tea.Cmd {
	return tick()
}

func tick() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tickMsg:
		m.refresh()
		return m, tick()
	case tea.KeyMsg:
		switch msg.String() {
		case "q", "ctrl+c", "esc":
			return m, tea.Quit
		case "tab", "right", "l":
			m.tab = (m.tab + 1) % 4
		case "shift+tab", "left", "h":
			m.tab = (m.tab + 3) % 4
		case "a":
			m.decideFocused(true)
		case "d":
			m.decideFocused(false)
		case "r":
			m.resetFocusedSession()
		case "up", "k":
			if m.tab == 1 {
				m.tables, _ = m.tables.Update(msg)
			} else if m.tab == 2 {
				m.sessTab, _ = m.sessTab.Update(msg)
			} else if m.tab == 3 {
				if m.logCursor > 0 {
					m.logCursor--
				}
			}
		case "down", "j":
			if m.tab == 1 {
				m.tables, _ = m.tables.Update(msg)
			} else if m.tab == 2 {
				m.sessTab, _ = m.sessTab.Update(msg)
			} else if m.tab == 3 {
				if m.logCursor < len(m.logLines)-1 {
					m.logCursor++
				}
			}
		}
	}
	return m, nil
}

// refresh polls the API for the current tab's data.
func (m *model) refresh() {
	if m.tab == 0 || m.status == nil {
		status := map[string]any{}
		if err := m.client.get("/api/status", &status); err != nil {
			m.lastErr = err.Error()
			return
		}
		m.status = status
	}
	switch m.tab {
	case 1:
		var data struct {
			Pending []struct {
				ID      string `json:"id"`
				Tool    string `json:"tool"`
				Risk    string `json:"risk"`
				Summary string `json:"summary"`
			} `json:"pending"`
		}
		if err := m.client.get("/api/approvals", &data); err != nil {
			m.lastErr = err.Error()
			return
		}
		rows := []table.Row{}
		m.approvals = nil
		for _, p := range data.Pending {
			rows = append(rows, table.Row{p.Risk, p.Tool, truncate(p.Summary, 120)})
			m.approvals = append(m.approvals, approvalRow{p.ID, p.Tool, p.Risk, p.Summary})
		}
		m.tables.SetRows(rows)
	case 2:
		var data struct {
			Sessions []struct {
				Key        string  `json:"key"`
				Label      string  `json:"label"`
				Turns      int     `json:"turns"`
				LastActive float64 `json:"last_active"`
				Preview    string  `json:"preview"`
			} `json:"sessions"`
		}
		if err := m.client.get("/api/sessions", &data); err != nil {
			m.lastErr = err.Error()
			return
		}
		rows := []table.Row{}
		m.sessions = nil
		for _, s := range data.Sessions {
			when := time.Unix(int64(s.LastActive), 0).Format("01-02 15:04")
			rows = append(rows, table.Row{s.Key, fmt.Sprint(s.Turns), when, truncate(s.Preview, 60)})
			m.sessions = append(m.sessions, sessionRow{s.Key, s.Label, s.Turns, s.Preview, when})
		}
		m.sessTab.SetRows(rows)
	case 3:
		var data struct {
			Events []struct {
				Type string         `json:"type"`
				Data map[string]any `json:"data"`
				At   time.Time      `json:"at"`
			} `json:"events"`
		}
		if err := m.client.get("/api/logs", &data); err != nil {
			m.lastErr = err.Error()
			return
		}
		m.logLines = m.logLines[:0]
		for i := len(data.Events) - 1; i >= 0; i-- {
			ev := data.Events[i]
			m.logLines = append(m.logLines, logRow{
				Time: ev.At.Format("15:04:05"), Type: ev.Type, Text: describe(ev.Type, ev.Data),
			})
		}
		if m.logCursor >= len(m.logLines) {
			m.logCursor = len(m.logLines) - 1
		}
	}
	m.lastErr = ""
}

func describe(typ string, data map[string]any) string {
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
		return truncate(fmt.Sprint(data["text"]), 100)
	default:
		return ""
	}
}

func (m *model) decideFocused(approved bool) {
	if m.tab != 1 || len(m.approvals) == 0 {
		return
	}
	idx := m.tables.Cursor()
	if idx < 0 || idx >= len(m.approvals) {
		return
	}
	_ = m.client.post("/api/approvals/decide", map[string]any{
		"id": m.approvals[idx].ID, "approved": approved})
	m.refresh()
}

func (m *model) resetFocusedSession() {
	if m.tab != 2 || len(m.sessions) == 0 {
		return
	}
	idx := m.sessTab.Cursor()
	if idx < 0 || idx >= len(m.sessions) {
		return
	}
	_ = m.client.post("/api/sessions/reset", map[string]any{"key": m.sessions[idx].Key})
	m.refresh()
}

func (m *model) View() string {
	if m.width == 0 {
		return "loading…"
	}
	tabs := []string{"[S]tatus", "[A]pprovals", "Sessions", "[L]og"}
	rendered := []string{}
	for i, t := range tabs {
		if i == m.tab {
			rendered = append(rendered, activeTabSty.Render(t))
		} else {
			rendered = append(rendered, tabStyle.Render(t))
		}
	}
	head := titleStyle.Render("🎛️ SystemC") + "  " + strings.Join(rendered, "   ")
	body := m.viewTab()
	help := helpStyle.Render("tab: switch · r: reset session · a/d: approve/deny · ↑↓/jk: move · q: quit")
	if m.lastErr != "" {
		help = errStyle.Render(truncate(m.lastErr, 80)) + "  " + help
	}
	return head + "\n" + strings.Repeat("─", m.width) + "\n" + body + "\n" + strings.Repeat("─", m.width) + "\n" + help
}

func (m *model) viewTab() string {
	switch m.tab {
	case 0:
		return m.viewStatus()
	case 1:
		return m.tables.View() + "\n" + dimStyle.Render(fmt.Sprintf("%d pending", len(m.approvals)))
	case 2:
		return m.sessTab.View()
	case 3:
		return m.viewLog()
	}
	return ""
}

func (m *model) viewStatus() string {
	if m.status == nil {
		return dimStyle.Render("waiting for status…")
	}
	get := func(key string) string {
		if v, ok := m.status[key]; ok {
			return fmt.Sprint(v)
		}
		return "?"
	}
	rl := ""
	if raw, ok := m.status["rate_limit"].(map[string]any); ok {
		if enabled, _ := raw["enabled"].(bool); enabled {
			rl = fmt.Sprintf("%v req/min · used %v", raw["requests_per_minute"], raw["used_this_window"])
			if until, ok := raw["cooldown_until"].(string); ok && until != "" {
				if t, err := time.Parse(time.RFC3339, until); err == nil && t.After(time.Now()) {
					rl += " · " + warnStyle.Render("cooling down until "+t.Format("15:04:05"))
				}
			}
		} else {
			rl = "disabled"
		}
	}
	pending := get("pending_approvals")
	pendingLine := dimStyle.Render("pending approvals: ") + pending
	if pending != "0" {
		pendingLine = warnStyle.Render("⚠ " + pending + " approval(s) waiting — tab over to Approvals")
	}
	return strings.Join([]string{
		dimStyle.Render("version ") + get("version"),
		dimStyle.Render("model   ") + fmt.Sprintf("%s on %s (%s)", get("model"), get("source"), get("provider")),
		dimStyle.Render("uptime  ") + get("uptime_seconds") + "s",
		dimStyle.Render("tools   ") + get("tools") + dimStyle.Render("  sessions ") + get("sessions"),
		dimStyle.Render("rate    ") + rl,
		dimStyle.Render("workdir ") + get("workdir"),
		"",
		pendingLine,
	}, "\n")
}

func (m *model) viewLog() string {
	if len(m.logLines) == 0 {
		return dimStyle.Render("no events yet")
	}
	start := m.logCursor
	if start < 0 {
		start = 0
	}
	lines := []string{}
	visible := m.height - 8
	if visible < 5 {
		visible = 5
	}
	end := start + visible
	if end > len(m.logLines) {
		end = len(m.logLines)
		start = end - visible
		if start < 0 {
			start = 0
		}
	}
	for i := start; i < end; i++ {
		row := m.logLines[i]
		line := fmt.Sprintf("%s %-18s %s", dimStyle.Render(row.Time), tabStyle.Render(row.Type), row.Text)
		if i == m.logCursor {
			line = selectedStyle.Render(line)
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

var _ = os.Getenv
