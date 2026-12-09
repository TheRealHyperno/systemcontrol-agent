package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TheRealHyperno/systemc/internal/approvals"
	"github.com/TheRealHyperno/systemc/internal/bus"
	"github.com/TheRealHyperno/systemc/internal/config"
	"github.com/TheRealHyperno/systemc/internal/llm"
	"github.com/TheRealHyperno/systemc/internal/memory"
	"github.com/TheRealHyperno/systemc/internal/platform"
	"github.com/TheRealHyperno/systemc/internal/session"
	"github.com/TheRealHyperno/systemc/internal/tools"
)

// ── test fakes ───────────────────────────────────────────────────────────────

// fakeProvider returns scripted assistant messages in order.
type fakeProvider struct {
	mu     sync.Mutex
	steps  []llm.Message
	calls  int
	sawSys string
}

func (f *fakeProvider) Name() string  { return "fake" }
func (f *fakeProvider) Model() string { return "fake-model" }

func (f *fakeProvider) Models(ctx context.Context) ([]string, error) {
	return []string{"fake-model"}, nil
}

func (f *fakeProvider) Step(ctx context.Context, req llm.StepRequest) (llm.StepResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.sawSys = req.System
	if len(f.steps) == 0 {
		return llm.StepResult{}, context.DeadlineExceeded
	}
	msg := f.steps[0]
	f.steps = f.steps[1:]
	return llm.StepResult{Message: msg}, nil
}

// fakeChannel records sends.
type fakeChannel struct {
	mu   sync.Mutex
	sent []string
}

func (c *fakeChannel) Platform() string { return "test" }
func (c *fakeChannel) ID() string       { return "chan1" }
func (c *fakeChannel) Key() string      { return "test:chan1" }
func (c *fakeChannel) Label() string    { return "#test" }

func (c *fakeChannel) Send(_ context.Context, text string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sent = append(c.sent, text)
	return nil
}

func (c *fakeChannel) SendFile(_ context.Context, path, caption string) error { return nil }

func (c *fakeChannel) History(_ context.Context, limit int) ([]platform.Incoming, error) {
	return nil, nil
}

// autoApprover records approval prompts and answers immediately.
type autoApprover struct {
	mu       sync.Mutex
	asked    []string
	decision bool
	apprs    *approvals.Manager
}

func (a *autoApprover) Name() string { return "auto" }

func (a *autoApprover) Prompt(ctx context.Context, req *approvals.Request, timeout time.Duration) {
	a.mu.Lock()
	a.asked = append(a.asked, req.Tool+": "+req.Summary)
	a.mu.Unlock()
	a.apprs.Decide(req.ID, a.decision, "auto")
}

// ── helpers ──────────────────────────────────────────────────────────────────

func testEnv(t *testing.T) (workdir string, store *session.Store, mem *memory.Store) {
	t.Helper()
	dir := t.TempDir()
	store, err := session.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	mem = memory.New(filepath.Join(dir, "memory"), config.Default().Memory)
	return filepath.Join(dir, "workspace"), store, mem
}

func newTestAgent(t *testing.T, provider llm.Provider, workdir string, store *session.Store, mem *memory.Store) (*Agent, *approvals.Manager) {
	t.Helper()
	cfg := config.Default()
	cfg.Providers.RateLimit.Enabled = false // deterministic tests
	eventBus := bus.New()
	class := approvals.NewClassifier(nil)
	apprs := approvals.NewManager(cfg.Approvals, store, eventBus, class)
	registry := tools.NewRegistry(cfg, apprs, class)
	registry.Register(tools.NewReadTool())
	registry.Register(tools.NewWriteTool())
	registry.Register(tools.NewListTool())
	registry.Register(tools.NewShellTool(5, 2000))
	registry.Register(tools.NewPythonTool(5, 2000))
	registry.Register(tools.NewRememberTool())
	agent := New(cfg, provider, nil, registry, apprs, store, mem, eventBus, nil, workdir)
	return agent, apprs
}

func incoming(text string) platform.Incoming {
	return platform.Incoming{ID: "m1", Author: "tester", AuthorID: "u1", Content: text}
}

// ── tests ────────────────────────────────────────────────────────────────────

// A simple turn: model replies with text, no tools. Session persists.
func TestTurnPlainReply(t *testing.T) {
	workdir, store, mem := testEnv(t)
	provider := &fakeProvider{steps: []llm.Message{
		{Role: llm.RoleAssistant, Content: "hello!"},
	}}
	agent, _ := newTestAgent(t, provider, workdir, store, mem)
	ch := &fakeChannel{}

	final, err := agent.RunTurn(context.Background(), TurnRequest{Channel: ch, Msg: incoming("hi")})
	if err != nil {
		t.Fatal(err)
	}
	if final != "hello!" {
		t.Fatalf("final = %q", final)
	}
	if len(ch.sent) != 1 || ch.sent[0] != "hello!" {
		t.Fatalf("channel sends = %v", ch.sent)
	}
	hist, _ := store.History("test:chan1")
	if len(hist) != 2 {
		t.Fatalf("stored %d messages, want 2", len(hist))
	}
	if !strings.Contains(hist[0].Content, "[from:") {
		t.Fatalf("user message missing from-tag: %q", hist[0].Content)
	}
	if !strings.Contains(provider.sawSys, "SystemC") {
		t.Fatalf("system prompt missing identity")
	}
}

// Tool use: model asks for a workspace file write, then finishes.
func TestTurnWithToolCall(t *testing.T) {
	workdir, store, mem := testEnv(t)
	provider := &fakeProvider{steps: []llm.Message{
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{
			ID: "call1", Name: "write_file",
			Args: map[string]any{"path": "notes.txt", "content": "test content"},
		}}},
		{Role: llm.RoleAssistant, Content: "done writing"},
	}}
	agent, _ := newTestAgent(t, provider, workdir, store, mem)
	ch := &fakeChannel{}
	final, err := agent.RunTurn(context.Background(), TurnRequest{Channel: ch, Msg: incoming("write a file")})
	if err != nil {
		t.Fatal(err)
	}
	if final != "done writing" {
		t.Fatalf("final = %q", final)
	}
	raw, err := os.ReadFile(filepath.Join(workdir, "notes.txt"))
	if err != nil {
		t.Fatal("file not written:", err)
	}
	if string(raw) != "test content" {
		t.Fatalf("file content = %q", raw)
	}
	hist, _ := store.History("test:chan1")
	if len(hist) != 4 {
		t.Fatalf("stored %d messages, want 4 (user, assistant, tool, assistant)", len(hist))
	}
	if hist[2].Role != llm.RoleTool {
		t.Fatalf("expected tool result at position 2, got %s", hist[2].Role)
	}
}

// THE v2 BYPASS FIX: run_python with os.system must require approval,
// and a denial must reach the model as a tool result.
func TestPythonBypassClosed(t *testing.T) {
	workdir, store, mem := testEnv(t)
	provider := &fakeProvider{steps: []llm.Message{
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{
			ID: "call1", Name: "run_python",
			Args: map[string]any{"code": "import os\nos.system('rm -rf /tmp/somewhere')"},
		}}},
		{Role: llm.RoleAssistant, Content: "ok"},
	}}
	agent, apprs := newTestAgent(t, provider, workdir, store, mem)
	asker := &autoApprover{decision: false, apprs: apprs}
	apprs.AddPrompter(asker)

	ch := &fakeChannel{}
	if _, err := agent.RunTurn(context.Background(), TurnRequest{Channel: ch, Msg: incoming("run some python")}); err != nil {
		t.Fatal(err)
	}
	if len(asker.asked) == 0 {
		t.Fatal("run_python with os.system must require approval (the v2 bypass is closed)")
	}
	hist, _ := store.History("test:chan1")
	denied := false
	for _, m := range hist {
		if m.Role == llm.RoleTool && strings.Contains(m.Content, "denied") {
			denied = true
		}
	}
	if !denied {
		t.Fatalf("tool result should report the denial")
	}
}

// Benign python runs without approval.
func TestPythonBenignNoApproval(t *testing.T) {
	workdir, store, mem := testEnv(t)
	provider := &fakeProvider{steps: []llm.Message{
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{
			ID: "call1", Name: "run_python",
			Args: map[string]any{"code": "print(2 + 2)"},
		}}},
		{Role: llm.RoleAssistant, Content: "it is 4"},
	}}
	agent, apprs := newTestAgent(t, provider, workdir, store, mem)
	asker := &autoApprover{decision: true, apprs: apprs}
	apprs.AddPrompter(asker)
	ch := &fakeChannel{}
	if _, err := agent.RunTurn(context.Background(), TurnRequest{Channel: ch, Msg: incoming("what is 2+2")}); err != nil {
		t.Fatal(err)
	}
	if len(asker.asked) != 0 {
		t.Fatalf("benign python should not ask for approval, asked: %v", asker.asked)
	}
}

// Absolute-path writes outside the workspace require approval.
func TestWriteOutsideWorkspaceAsks(t *testing.T) {
	workdir, store, mem := testEnv(t)
	outside := filepath.Join(t.TempDir(), "outside.txt")
	provider := &fakeProvider{steps: []llm.Message{
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{
			ID: "call1", Name: "write_file",
			Args: map[string]any{"path": outside, "content": "x"},
		}}},
		{Role: llm.RoleAssistant, Content: "ok"},
	}}
	agent, apprs := newTestAgent(t, provider, workdir, store, mem)
	asker := &autoApprover{decision: true, apprs: apprs}
	apprs.AddPrompter(asker)
	ch := &fakeChannel{}
	if _, err := agent.RunTurn(context.Background(), TurnRequest{Channel: ch, Msg: incoming("write outside")}); err != nil {
		t.Fatal(err)
	}
	if len(asker.asked) == 0 {
		t.Fatal("outside-workspace write must ask for approval")
	}
}

// A destructive shell command asks; a benign one does not.
func TestShellClassifier(t *testing.T) {
	workdir, store, mem := testEnv(t)
	provider := &fakeProvider{steps: []llm.Message{
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{
			ID: "c1", Name: "run_shell", Args: map[string]any{"command": "echo rm done"},
		}}},
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{
			ID: "c2", Name: "run_shell", Args: map[string]any{"command": "rm -rf /tmp/definitely-gone"},
		}}},
		{Role: llm.RoleAssistant, Content: "done"},
	}}
	agent, apprs := newTestAgent(t, provider, workdir, store, mem)
	asker := &autoApprover{decision: true, apprs: apprs}
	apprs.AddPrompter(asker)
	ch := &fakeChannel{}
	if _, err := agent.RunTurn(context.Background(), TurnRequest{Channel: ch, Msg: incoming("run things")}); err != nil {
		t.Fatal(err)
	}
	if len(asker.asked) != 1 {
		t.Fatalf("exactly one command should ask (the rm), asked: %v", asker.asked)
	}
	if !strings.Contains(asker.asked[0], "rm -rf") {
		t.Fatalf("the wrong command asked for approval: %q", asker.asked[0])
	}
}

// Memory: the turn lands in the daily log and the context injection.
func TestMemoryLogged(t *testing.T) {
	workdir, store, mem := testEnv(t)
	provider := &fakeProvider{steps: []llm.Message{
		{Role: llm.RoleAssistant, Content: "first reply"},
	}}
	agent, _ := newTestAgent(t, provider, workdir, store, mem)
	ch := &fakeChannel{}
	if _, err := agent.RunTurn(context.Background(), TurnRequest{Channel: ch, Msg: incoming("hello")}); err != nil {
		t.Fatal(err)
	}
	if ctx := mem.LoadContext(); !strings.Contains(ctx, "first reply") {
		t.Fatalf("daily log should contain the turn, context: %q", ctx)
	}
}

// The remember tool writes to MEMORY.md, which is injected next turn.
func TestRememberTool(t *testing.T) {
	workdir, store, mem := testEnv(t)
	provider := &fakeProvider{steps: []llm.Message{
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{
			ID: "call1", Name: "remember",
			Args: map[string]any{"fact": "the owner likes tea"},
		}}},
		{Role: llm.RoleAssistant, Content: "noted!"},
	}}
	agent, apprs := newTestAgent(t, provider, workdir, store, mem)
	_ = apprs
	ch := &fakeChannel{}
	if _, err := agent.RunTurn(context.Background(), TurnRequest{Channel: ch, Msg: incoming("remember this")}); err != nil {
		t.Fatal(err)
	}
	if ctx := mem.LoadContext(); !strings.Contains(ctx, "the owner likes tea") {
		t.Fatalf("MEMORY.md should contain the fact, context: %q", ctx)
	}
}

// A rate-limited provider surfaces a clear, calm message to the chat.
func TestRateLimitSurfaces(t *testing.T) {
	workdir, store, mem := testEnv(t)
	provider := &rateLimitedProvider{}
	agent, _ := newTestAgent(t, provider, workdir, store, mem)
	ch := &fakeChannel{}
	_, err := agent.RunTurn(context.Background(), TurnRequest{Channel: ch, Msg: incoming("hi")})
	if err == nil {
		t.Fatal("expected error")
	}
	if len(ch.sent) != 1 || !strings.Contains(ch.sent[0], "cooling down") {
		t.Fatalf("chat should explain the cooldown, got %v", ch.sent)
	}
}

type rateLimitedProvider struct{}

func (p *rateLimitedProvider) Name() string  { return "limited" }
func (p *rateLimitedProvider) Model() string { return "m" }

func (p *rateLimitedProvider) Models(ctx context.Context) ([]string, error) { return nil, nil }

func (p *rateLimitedProvider) Step(ctx context.Context, req llm.StepRequest) (llm.StepResult, error) {
	return llm.StepResult{}, &llm.RateLimitError{
		RequestsPerMinute: 39,
		CooldownUntil:     time.Now().Add(10 * time.Minute),
	}
}
