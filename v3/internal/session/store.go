// Package session persists conversation history in SQLite.
//
// One database per profile, WAL mode. A session is one chat channel's saved
// history ("what did we just say to each other"), keyed "discord:<id>",
// "stoat:<id>", "web:<id>", "cli:<id>". Resets are plain DELETEs inside a
// transaction — v2's reset-marker files and polling are gone, because a
// transactional store makes the race structurally impossible.
package session

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/TheRealHyperno/systemc/internal/llm"

	_ "modernc.org/sqlite"
)

// Store is the conversation database.
type Store struct {
	db *sql.DB
}

// Info describes one session for listings.
type Info struct {
	Key        string  `json:"key"`
	Platform   string  `json:"platform"`
	ChannelID  string  `json:"channel_id"`
	Label      string  `json:"label"`
	Turns      int     `json:"turns"`
	Preview    string  `json:"preview"`
	LastActive float64 `json:"last_active"`
}

// Open opens (and migrates) the database at path.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // one writer; SQLite is happiest this way
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close releases the database.
func (s *Store) Close() error { return s.db.Close() }

// DB exposes the raw handle (used by the approvals audit log).
func (s *Store) DB() *sql.DB { return s.db }

// AuditEntry is one decided approval from the audit log.
type AuditEntry struct {
	ID        string  `json:"id"`
	Tool      string  `json:"tool"`
	Summary   string  `json:"summary"`
	Decision  string  `json:"decision"`
	Source    string  `json:"source"`
	CreatedAt float64 `json:"created_at"`
	DecidedAt float64 `json:"decided_at"`
}

// Audit returns recent approval decisions, newest first.
func (s *Store) Audit(limit int) ([]AuditEntry, error) {
	if limit < 1 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.Query(`SELECT id, tool, summary, decision, source, created_at, decided_at
		FROM approval_log ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AuditEntry{}
	for rows.Next() {
		var e AuditEntry
		if err := rows.Scan(&e.ID, &e.Tool, &e.Summary, &e.Decision, &e.Source, &e.CreatedAt, &e.DecidedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) migrate() error {
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS sessions (
	key         TEXT PRIMARY KEY,
	label       TEXT NOT NULL DEFAULT '',
	platform    TEXT NOT NULL DEFAULT '',
	channel_id  TEXT NOT NULL DEFAULT '',
	turns       INTEGER NOT NULL DEFAULT 0,
	updated_at  REAL NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS messages (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	session_key TEXT NOT NULL REFERENCES sessions(key) ON DELETE CASCADE,
	seq         INTEGER NOT NULL,
	role        TEXT NOT NULL,
	content     TEXT NOT NULL DEFAULT '',
	tool_calls  TEXT NOT NULL DEFAULT '',
	tool_call_id TEXT NOT NULL DEFAULT '',
	name        TEXT NOT NULL DEFAULT '',
	created_at  REAL NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_messages_session ON messages(session_key, seq);
CREATE TABLE IF NOT EXISTS approval_log (
	id          TEXT PRIMARY KEY,
	tool        TEXT NOT NULL,
	summary     TEXT NOT NULL,
	decision    TEXT NOT NULL,
	source      TEXT NOT NULL DEFAULT '',
	created_at  REAL NOT NULL,
	decided_at  REAL NOT NULL DEFAULT 0
);
`)
	return err
}

// MakeKey builds a session key; it ends up in URLs and logs, so it is strict.
func MakeKey(platform, channelID string) string {
	return platform + ":" + channelID
}

// ParseKey splits a session key, rejecting anything that is not
// platform:id with simple characters.
func ParseKey(key string) (platform, id string, ok bool) {
	platform, id, found := strings.Cut(key, ":")
	if !found || platform == "" || id == "" || len(platform) > 16 || len(id) > 128 {
		return "", "", false
	}
	for _, r := range key {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == ':' || r == '-' || r == '_' || r == '.':
		default:
			return "", "", false
		}
	}
	return platform, id, true
}

// Append stores one message and updates the session row. It creates the
// session on first use. User messages count as turns.
func (s *Store) Append(key string, msg llm.Message) error {
	platform, channelID, _ := ParseKey(key)
	now := time.Now().UnixMilli()
	isTurn := 0
	if msg.Role == llm.RoleUser {
		isTurn = 1
	}
	toolCalls := ""
	if len(msg.ToolCalls) > 0 {
		raw, err := json.Marshal(msg.ToolCalls)
		if err != nil {
			return err
		}
		toolCalls = string(raw)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.Exec(`INSERT INTO sessions(key, label, platform, channel_id, turns, updated_at)
		VALUES (?, '', ?, ?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET turns = turns + ?, updated_at = ?`,
		key, platform, channelID, isTurn, now, isTurn, now)
	if err != nil {
		return err
	}
	var maxSeq int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(seq), -1) FROM messages WHERE session_key = ?`, key).Scan(&maxSeq); err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO messages(session_key, seq, role, content, tool_calls, tool_call_id, name, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		key, maxSeq+1, string(msg.Role), msg.Content, toolCalls, msg.ToolCallID, msg.Name, now)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// History loads a session's messages in order.
func (s *Store) History(key string) ([]llm.Message, error) {
	rows, err := s.db.Query(`SELECT role, content, tool_calls, tool_call_id, name
		FROM messages WHERE session_key = ? ORDER BY seq ASC`, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []llm.Message
	for rows.Next() {
		var role, content, toolCalls, toolCallID, name string
		if err := rows.Scan(&role, &content, &toolCalls, &toolCallID, &name); err != nil {
			return nil, err
		}
		m := llm.Message{Role: llm.Role(role), Content: content, ToolCallID: toolCallID, Name: name}
		if toolCalls != "" {
			if err := json.Unmarshal([]byte(toolCalls), &m.ToolCalls); err != nil {
				return nil, fmt.Errorf("corrupt tool_calls in %s: %w", key, err)
			}
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// SetLabel names a session (shown instead of a raw channel id).
func (s *Store) SetLabel(key, label string) error {
	label = strings.Join(strings.Fields(label), " ")
	if len(label) > 80 {
		label = label[:80]
	}
	_, err := s.db.Exec(`UPDATE sessions SET label = ? WHERE key = ?`, label, key)
	return err
}

// Reset deletes a session's history and returns how many turns it had.
func (s *Store) Reset(key string) (int, error) {
	turns := 0
	err := s.db.QueryRow(`SELECT turns FROM sessions WHERE key = ?`, key).Scan(&turns)
	if err != nil && err != sql.ErrNoRows {
		return 0, err
	}
	if _, err := s.db.Exec(`DELETE FROM sessions WHERE key = ?`, key); err != nil {
		return 0, err
	}
	return turns, nil
}

// List returns every session, most recently active first.
func (s *Store) List() ([]Info, error) {
	rows, err := s.db.Query(`SELECT key, label, platform, channel_id, turns, updated_at
		FROM sessions ORDER BY updated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Info{}
	for rows.Next() {
		var info Info
		if err := rows.Scan(&info.Key, &info.Label, &info.Platform, &info.ChannelID, &info.Turns, &info.LastActive); err != nil {
			return nil, err
		}
		out = append(out, info)
	}
	return out, rows.Err()
}

// Preview returns the last user message, trimmed, for listings.
func (s *Store) Preview(key string) string {
	rows, err := s.db.Query(`SELECT content FROM messages
		WHERE session_key = ? AND role = 'user' ORDER BY seq DESC LIMIT 5`, key)
	if err != nil {
		return ""
	}
	defer rows.Close()
	for rows.Next() {
		var content string
		if err := rows.Scan(&content); err == nil && strings.TrimSpace(content) != "" {
			text := strings.Join(strings.Fields(content), " ")
			// Strip the [from: ...] prefix the frontends add.
			if strings.HasPrefix(text, "[from:") {
				if end := strings.Index(text, "]"); end >= 0 && end < len(text)-1 {
					text = strings.TrimSpace(text[end+1:])
				}
			}
			const width = 70
			if len(text) > width {
				text = text[:width-1] + "…"
			}
			return text
		}
	}
	return ""
}

// Trim drops oldest rows beyond a character budget so a long-lived channel
// cannot grow the prompt without bound. Returns how many rows were dropped.
func (s *Store) Trim(key string, maxChars int) (int, error) {
	var total int
	err := s.db.QueryRow(`SELECT COALESCE(SUM(LENGTH(content)), 0) FROM messages WHERE session_key = ?`, key).Scan(&total)
	if err != nil {
		return 0, err
	}
	if total <= maxChars {
		return 0, nil
	}
	// Walk from the newest backwards, accumulating until the budget is met;
	// everything older is deleted. Keep at least the last 10 rows.
	var ids []int64
	rows, err := s.db.Query(`SELECT id, LENGTH(content) FROM messages WHERE session_key = ? ORDER BY seq DESC`, key)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	kept := 0
	budget := maxChars
	for rows.Next() {
		var id int64
		var length int
		if err := rows.Scan(&id, &length); err != nil {
			return 0, err
		}
		kept++
		if kept > 10 && budget >= 0 {
			budget -= length
			if budget < 0 {
				ids = append(ids, id) // this row and every older one go
			}
		}
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	cut := ids[len(ids)-1] // oldest row to delete
	res, err := s.db.Exec(`DELETE FROM messages WHERE session_key = ? AND id <= ?`, key, cut)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// CountTurns returns the stored turn count for a session.
func (s *Store) CountTurns(key string) int {
	turns := 0
	_ = s.db.QueryRow(`SELECT turns FROM sessions WHERE key = ?`, key).Scan(&turns)
	return turns
}
