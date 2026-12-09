package tools

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/TheRealHyperno/systemc/internal/llm"
)

// resolvePath maps a tool path argument to an absolute path: relative paths
// land inside the workspace; absolute paths are the owner's real machine.
func resolvePath(workdir, path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return workdir
	}
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Clean(filepath.Join(workdir, path))
}

// ── read_file ────────────────────────────────────────────────────────────────

// ReadTool reads a text file.
type ReadTool struct{}

// NewReadTool builds the read tool.
func NewReadTool() *ReadTool { return &ReadTool{} }

func (r *ReadTool) Name() string   { return "read_file" }
func (r *ReadTool) Policy() string { return PolicyAllow }

func (r *ReadTool) Schema() llm.ToolSchema {
	return llm.ToolSchema{
		Name:        "read_file",
		Description: "Read a text file. Paths are relative to the workspace; absolute paths reach the whole machine. Returns {content, path, truncated}.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path": map[string]any{"type": "string"},
			},
			"required": []string{"path"},
		},
	}
}

func (r *ReadTool) Exec(ctx context.Context, args map[string]any, tc *ToolContext) (any, error) {
	path, _ := args["path"].(string)
	full := resolvePath(tc.Workdir, path)
	const maxRead = 32 * 1024
	f, err := os.Open(full)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	buf := make([]byte, maxRead+1)
	n, _ := f.Read(buf)
	content := string(buf[:n])
	return map[string]any{
		"content":   content,
		"path":      full,
		"truncated": n > maxRead,
	}, nil
}

// ── write_file ───────────────────────────────────────────────────────────────

// WriteTool writes a text file. Outside-workspace writes ask (classifier).
type WriteTool struct{}

// NewWriteTool builds the write tool.
func NewWriteTool() *WriteTool { return &WriteTool{} }

func (w *WriteTool) Name() string   { return "write_file" }
func (w *WriteTool) Policy() string { return PolicyGate }

func (w *WriteTool) Schema() llm.ToolSchema {
	return llm.ToolSchema{
		Name:        "write_file",
		Description: "Write text to a file (overwrites). Paths are relative to the workspace; absolute paths reach the whole machine and need owner approval. Returns {written, path}.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path":    map[string]any{"type": "string"},
				"content": map[string]any{"type": "string"},
			},
			"required": []string{"path", "content"},
		},
	}
}

func (w *WriteTool) Exec(ctx context.Context, args map[string]any, tc *ToolContext) (any, error) {
	path, _ := args["path"].(string)
	content, _ := args["content"].(string)
	full := resolvePath(tc.Workdir, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		return nil, err
	}
	return map[string]any{"written": len(content), "path": full}, nil
}

// ── list_dir ─────────────────────────────────────────────────────────────────

// ListTool lists a directory.
type ListTool struct{}

// NewListTool builds the list tool.
func NewListTool() *ListTool { return &ListTool{} }

func (l *ListTool) Name() string   { return "list_dir" }
func (l *ListTool) Policy() string { return PolicyAllow }

func (l *ListTool) Schema() llm.ToolSchema {
	return llm.ToolSchema{
		Name:        "list_dir",
		Description: "List a directory's entries with type and size. Defaults to the workspace root.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path": map[string]any{"type": "string", "description": "Defaults to the workspace root"},
			},
		},
	}
}

func (l *ListTool) Exec(ctx context.Context, args map[string]any, tc *ToolContext) (any, error) {
	path, _ := args["path"].(string)
	full := resolvePath(tc.Workdir, path)
	entries, err := os.ReadDir(full)
	if err != nil {
		return nil, err
	}
	type entry struct {
		Name string `json:"name"`
		Type string `json:"type"`
		Size *int64 `json:"size"`
	}
	out := make([]entry, 0, len(entries))
	for _, e := range entries {
		kind := "file"
		if e.IsDir() {
			kind = "dir"
		}
		var size *int64
		if kind == "file" {
			if info, err := e.Info(); err == nil {
				s := info.Size()
				size = &s
			}
		}
		out = append(out, entry{Name: e.Name(), Type: kind, Size: size})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return map[string]any{"path": full, "entries": out}, nil
}

// SaveAttachment persists an incoming file attachment into the workspace.
func SaveAttachment(workdir, messageID, filename string, data []byte) (string, error) {
	dir := filepath.Join(workdir, "attachments")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	safe := sanitizeFilename(filename)
	dest := filepath.Join(dir, messageID+"_"+safe)
	if err := os.WriteFile(dest, data, 0o644); err != nil {
		return "", err
	}
	return dest, nil
}

func sanitizeFilename(name string) string {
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
