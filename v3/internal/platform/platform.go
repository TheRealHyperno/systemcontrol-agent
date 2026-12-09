// Package platform defines the channel abstraction every chat frontend
// implements and every engine component consumes. Keeping it dependency-free
// lets tools, engine and frontends share it without import cycles.
package platform

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// sanitizeName strips anything unsafe from an upload filename.
func sanitizeName(name string) string {
	name = filepath.Base(name)
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '.', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	if b.Len() == 0 {
		return "file"
	}
	return b.String()
}

// Attachment is a file that arrived with a message.
type Attachment struct {
	Filename string `json:"filename"`
	Path     string `json:"path"` // absolute, saved under the workspace
}

// SaveAttachmentPath stores attachment bytes under <workdir>/attachments
// with a sanitised, collision-free name and returns the absolute path.
func SaveAttachmentPath(workdir, messageID, filename string, data []byte) (string, error) {
	dir := filepath.Join(workdir, "attachments")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	dest := filepath.Join(dir, messageID+"_"+sanitizeName(filename))
	if err := os.WriteFile(dest, data, 0o644); err != nil {
		return "", err
	}
	return dest, nil
}

// Incoming is one message from any platform, normalised.
type Incoming struct {
	ID          string       `json:"id"`
	Author      string       `json:"author"`    // display name
	AuthorID    string       `json:"author_id"` // platform-stable id (never parsed from text)
	Content     string       `json:"content"`
	At          time.Time    `json:"at"`
	Attachments []Attachment `json:"attachments,omitempty"`
}

// FromTag is the "[from: ...]" prefix the engine prepends to user messages.
func (m Incoming) FromTag() string {
	name := m.Author
	if name == "" {
		name = "unknown"
	}
	tag := "[from: " + name
	if m.AuthorID != "" {
		tag += ", id " + m.AuthorID
	}
	return tag + "] "
}

// MakeKey builds a session key "platform:id".
func MakeKey(platformName, id string) string { return platformName + ":" + id }

// Channel is one chat destination. Frontends implement it; the engine and
// tools only ever see this interface.
type Channel interface {
	Platform() string // "discord" | "stoat" | "web" | "cli"
	ID() string       // channel id within the platform
	Key() string      // session key: platform:id
	Label() string    // human label, e.g. "#general"
	Send(ctx context.Context, text string) error
	SendFile(ctx context.Context, path, caption string) error
	History(ctx context.Context, limit int) ([]Incoming, error)
}
