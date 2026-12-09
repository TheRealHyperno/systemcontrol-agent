package session

import (
	"path/filepath"
	"testing"

	"github.com/TheRealHyperno/systemc/internal/llm"
)

func openTest(t *testing.T) *Store {
	t.Helper()
	store, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func TestAppendAndHistory(t *testing.T) {
	s := openTest(t)
	key := "test:chan1"
	msgs := []llm.Message{
		{Role: llm.RoleUser, Content: "hello"},
		{Role: llm.RoleAssistant, Content: "hi!", ToolCalls: []llm.ToolCall{{
			ID: "c1", Name: "run_shell", Args: map[string]any{"command": "ls"},
		}}},
		{Role: llm.RoleTool, ToolCallID: "c1", Content: "out"},
		{Role: llm.RoleAssistant, Content: "done"},
	}
	for _, m := range msgs {
		if err := s.Append(key, m); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.History(key)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 {
		t.Fatalf("history = %d messages, want 4", len(got))
	}
	if got[1].ToolCalls[0].Name != "run_shell" {
		t.Fatal("tool calls did not survive the round-trip")
	}
	turns, err := s.Reset(key)
	if err != nil {
		t.Fatal(err)
	}
	if turns != 1 {
		t.Fatalf("turns = %d, want 1 (one user message)", turns)
	}
	hist, _ := s.History(key)
	if len(hist) != 0 {
		t.Fatal("reset should empty the session")
	}
}

func TestParseKey(t *testing.T) {
	if _, _, ok := ParseKey("discord:12345"); !ok {
		t.Fatal("discord:12345 should parse")
	}
	if _, _, ok := ParseKey("stoat:01ABC_def"); !ok {
		t.Fatal("stoat ids should parse")
	}
	for _, bad := range []string{"", "noseparator", "../etc/passwd", "discord:", "bad key:x", "platform:has space"} {
		if _, _, ok := ParseKey(bad); ok {
			t.Fatalf("%q should be rejected", bad)
		}
	}
}

func TestTrimKeepsRecent(t *testing.T) {
	s := openTest(t)
	key := "test:chan1"
	// 50 messages of ~1KB each, budget 10KB.
	blob := make([]byte, 1000)
	for i := range blob {
		blob[i] = 'x'
	}
	for i := 0; i < 50; i++ {
		_ = s.Append(key, llm.Message{Role: llm.RoleUser, Content: string(blob)})
	}
	dropped, err := s.Trim(key, 10*1024)
	if err != nil {
		t.Fatal(err)
	}
	if dropped == 0 {
		t.Fatal("trim should drop old messages")
	}
	hist, _ := s.History(key)
	if len(hist) < 10 {
		t.Fatalf("trim should keep recent rows, kept %d", len(hist))
	}
	total := 0
	for _, m := range hist {
		total += len(m.Content)
	}
	if total > 40*1024 { // loose bound: recent messages remain
		t.Fatalf("kept too much: %d chars", total)
	}
}

func TestLabelsAndList(t *testing.T) {
	s := openTest(t)
	key := "test:chan1"
	_ = s.Append(key, llm.Message{Role: llm.RoleUser, Content: "one"})
	_ = s.SetLabel(key, "#general")
	list, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Label != "#general" {
		t.Fatalf("list = %+v", list)
	}
	if got := s.Preview(key); got != "one" {
		t.Fatalf("preview = %q", got)
	}
}
