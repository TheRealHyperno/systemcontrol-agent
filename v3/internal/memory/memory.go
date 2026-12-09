// Package memory is the markdown-first long-term memory, deliberately kept
// simple like v2's design (which was right): plain files are the source of
// truth, no vector database, everything human-readable and git-friendly.
//
//	<profile>/memory/MEMORY.md         curated long-term facts (the remember tool)
//	<profile>/memory/daily/YYYY-MM-DD.md  append-only daily log, written each turn
//
// Injection rule: today's + the last DailyDays-1 day files plus MEMORY.md go
// into the system prompt every turn.
package memory

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/TheRealHyperno/systemc/internal/config"
)

// Store is the markdown memory for one profile.
type Store struct {
	dir string
	cfg config.Memory
}

// New creates a memory store rooted at dir, making sure the directories
// exist (the store is usable standalone, not only after paths.Ensure).
func New(dir string, cfg config.Memory) *Store {
	_ = os.MkdirAll(filepath.Join(dir, "daily"), 0o755)
	return &Store{dir: dir, cfg: cfg}
}

// Dir exposes the root for UIs.
func (s *Store) Dir() string { return s.dir }

func (s *Store) dailyPath(date time.Time) string {
	return filepath.Join(s.dir, "daily", date.Format("2006-01-02")+".md")
}

func (s *Store) longTermPath() string {
	return filepath.Join(s.dir, "MEMORY.md")
}

func readCapped(path string, cap int) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	text := strings.TrimSpace(string(raw))
	if len(text) > cap {
		text = "...[truncated, older lines cut]...\n" + text[len(text)-cap:]
	}
	return text
}

// LoadContext renders the memory block appended to the system prompt each
// turn. Empty when nothing has been recorded yet.
func (s *Store) LoadContext() string {
	now := time.Now()
	parts := []string{}
	longTerm := readCapped(s.longTermPath(), s.cfg.MaxLongTermChars)
	if longTerm != "" {
		parts = append(parts, "### Long-term notes\n"+longTerm)
	}
	for i := 0; i < s.cfg.DailyDays; i++ {
		day := now.AddDate(0, 0, -i)
		log := readCapped(s.dailyPath(day), s.cfg.MaxDailyChars)
		if log != "" {
			label := "Today's log"
			if i > 0 {
				label = fmt.Sprintf("Log from %s", day.Format("2006-01-02"))
			}
			parts = append(parts, fmt.Sprintf("### %s (%s)\n%s", label, day.Format("2006-01-02"), log))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "## Memory\nNotes carried over from previous sessions/days. Use them for context; " +
		"don't recite them back verbatim unless asked.\n\n" + strings.Join(parts, "\n\n")
}

// LogTurn appends a short entry to today's daily log. Best-effort: a logging
// failure must never break the actual reply.
func (s *Store) LogTurn(channelLabel, userText, assistantText string) {
	defer func() { _ = recover() }() // best-effort by contract
	entry := strings.Builder{}
	ts := time.Now().Format("15:04")
	entry.WriteString(fmt.Sprintf("\n## %s — %s\n", ts, channelLabel))
	entry.WriteString("- user: " + trimLine(userText, s.cfg.MaxEntryChars) + "\n")
	if strings.TrimSpace(assistantText) != "" {
		entry.WriteString("- agent: " + trimLine(assistantText, s.cfg.MaxEntryChars) + "\n")
	}
	f, err := os.OpenFile(s.dailyPath(time.Now()), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(entry.String())
}

func trimLine(text string, limit int) string {
	text = strings.Join(strings.Fields(text), " ")
	if limit > 0 && len(text) > limit {
		return text[:limit] + "…"
	}
	return text
}

// Remember appends a curated fact to MEMORY.md (the remember tool).
func (s *Store) Remember(fact string) (string, error) {
	fact = strings.TrimSpace(fact)
	if fact == "" {
		return "", fmt.Errorf("empty fact — nothing to remember")
	}
	fact = strings.Join(strings.Fields(fact), " ")
	line := fmt.Sprintf("- [%s] %s\n", time.Now().Format("2006-01-02"), fact)
	f, err := os.OpenFile(s.longTermPath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := f.WriteString(line); err != nil {
		return "", err
	}
	return fact, nil
}

// LongTerm returns the full MEMORY.md content (for the web UI editor).
func (s *Store) LongTerm() string {
	raw, err := os.ReadFile(s.longTermPath())
	if err != nil {
		return ""
	}
	return string(raw)
}

// WriteLongTerm replaces MEMORY.md (for the web UI editor).
func (s *Store) WriteLongTerm(content string) error {
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(s.longTermPath(), []byte(content), 0o644)
}

// DailyFiles lists the daily logs, newest first.
func (s *Store) DailyFiles() []string {
	entries, err := os.ReadDir(filepath.Join(s.dir, "daily"))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".md") {
			out = append(out, strings.TrimSuffix(e.Name(), ".md"))
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(out)))
	return out
}

// Daily returns one day's log content.
func (s *Store) Daily(date string) string {
	if len(date) != 10 || date[4] != '-' || date[7] != '-' {
		return ""
	}
	return readCapped(s.dailyPath(mustParse(date)), s.cfg.MaxDailyChars*4)
}

func mustParse(date string) time.Time {
	t, err := time.Parse("2006-01-02", date)
	if err != nil {
		return time.Now()
	}
	return t
}
