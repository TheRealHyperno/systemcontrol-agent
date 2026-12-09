// Package tools is the agent's tool set: a typed registry, the built-in
// tools, and the approval gate applied uniformly to every call.
package tools

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/TheRealHyperno/systemc/internal/approvals"
	"github.com/TheRealHyperno/systemc/internal/config"
	"github.com/TheRealHyperno/systemc/internal/llm"
	"github.com/TheRealHyperno/systemc/internal/memory"
	"github.com/TheRealHyperno/systemc/internal/platform"
	"github.com/TheRealHyperno/systemc/internal/session"
)

// DefaultPolicies are the built-in per-tool policies (overridable per tool
// in config: approvals.policies.<name> = allow | ask | deny).
const (
	PolicyAllow = "allow" // runs without asking
	PolicyAsk   = "ask"   // always asks (in ask mode)
	PolicyGate  = "gate"  // asks only when the classifier flags the input
)

// ToolContext is everything a tool may touch for one call.
type ToolContext struct {
	Cfg      *config.Config
	Channel  platform.Channel // the chat this turn came from (nil on background turns)
	Workdir  string
	Memory   *memory.Store
	Sessions *session.Store
	Spawner  SubagentSpawner // nil when subagents are disabled
	AuthorID string          // platform-verified sender of the current message
	TurnID   string
}

// SubagentTask is one delegated task.
type SubagentTask struct {
	Name string `json:"name"`
	Task string `json:"task"`
}

// SubagentResult is one subagent's report.
type SubagentResult struct {
	Name   string `json:"name"`
	Status string `json:"status"` // ok | incomplete | timeout | error
	Turns  int    `json:"turns"`
	Report string `json:"report"`
}

// SubagentSpawner is implemented by the engine (keeps tools decoupled).
type SubagentSpawner interface {
	Spawn(ctx context.Context, tasks []SubagentTask) []SubagentResult
}

// Tool is one capability.
type Tool interface {
	Name() string
	Schema() llm.ToolSchema
	Policy() string // PolicyAllow | PolicyAsk | PolicyGate
	Exec(ctx context.Context, args map[string]any, tc *ToolContext) (any, error)
}

// Registry holds tools and applies the approval gate.
type Registry struct {
	cfg   *config.Config
	apprs *approvals.Manager
	class *approvals.Classifier
	tools map[string]Tool
	order []string
}

// NewRegistry creates an empty registry.
func NewRegistry(cfg *config.Config, apprs *approvals.Manager, class *approvals.Classifier) *Registry {
	return &Registry{
		cfg:   cfg,
		apprs: apprs,
		class: class,
		tools: map[string]Tool{},
	}
}

// Register adds a tool; later registrations of the same name are ignored
// (built-ins own their names, integrations can't shadow them).
func (r *Registry) Register(t Tool) {
	if _, exists := r.tools[t.Name()]; exists {
		return
	}
	r.tools[t.Name()] = t
	r.order = append(r.order, t.Name())
}

// Get returns a tool by name.
func (r *Registry) Get(name string) (Tool, bool) {
	t, ok := r.tools[name]
	return t, ok
}

// Names lists registered tool names.
func (r *Registry) Names() []string {
	out := append([]string(nil), r.order...)
	sort.Strings(out)
	return out
}

// Schemas returns the JSON schemas of all registered tools.
func (r *Registry) Schemas() []llm.ToolSchema {
	out := make([]llm.ToolSchema, 0, len(r.tools))
	for _, name := range r.order {
		out = append(out, r.tools[name].Schema())
	}
	return out
}

// classify applies the input-sensitive rules for gate-policy tools.
// Returns (risk, needsApproval).
func (r *Registry) classify(t Tool, args map[string]any, tc *ToolContext) (string, bool) {
	switch t.Name() {
	case "run_shell", "run_shell_elevated":
		command, _ := args["command"].(string)
		risk := r.class.ClassifyShell(command)
		if t.Name() == "run_shell_elevated" {
			return approvals.RiskHigh, true // sudo always asks, no exceptions
		}
		return risk, risk != approvals.RiskLow
	case "run_python":
		code, _ := args["code"].(string)
		risk := r.class.ClassifyPython(code)
		return risk, risk != approvals.RiskLow
	case "write_file":
		path, _ := args["path"].(string)
		risk := r.class.ClassifyFileWrite(path, tc.Workdir)
		return risk, risk != approvals.RiskLow
	default:
		return approvals.RiskLow, false
	}
}

// Exec runs one tool call through the policy layer.
func (r *Registry) Exec(ctx context.Context, name string, args map[string]any, tc *ToolContext) (any, error) {
	tool, ok := r.tools[name]
	if !ok {
		return nil, fmt.Errorf("unknown tool: %s", name)
	}
	if args == nil {
		args = map[string]any{}
	}

	policy := r.apprs.PolicyFor(name)
	if policy == "" {
		policy = tool.Policy()
	}
	risk := approvals.RiskLow
	needs := false
	if policy == PolicyGate || policy == "" {
		risk, needs = r.classify(tool, args, tc)
	}

	summary := Describe(name, args)
	if needs {
		decision := r.apprs.Request(ctx, "", name, summary, detailOf(name, args), risk, sessionKeyOf(tc))
		switch decision {
		case approvals.Approved:
			// proceed
		case approvals.Denied:
			return map[string]any{"error": "the owner denied this action", "denied": true}, nil
		default: // timeout
			return map[string]any{
				"error": fmt.Sprintf("approval timed out after %ds — the action was not run",
					r.cfg.Approvals.TimeoutSeconds),
				"timed_out": true,
			}, nil
		}
	}

	result, err := tool.Exec(ctx, args, tc)
	if err != nil {
		return map[string]any{"error": err.Error()}, nil
	}
	return result, nil
}

// Describe renders a one-line human summary of a call for approval prompts.
func Describe(name string, args map[string]any) string {
	switch name {
	case "run_shell", "run_shell_elevated":
		command, _ := args["command"].(string)
		return truncate(strings.TrimSpace(command), 300)
	case "run_python":
		code, _ := args["code"].(string)
		return truncate(strings.TrimSpace(code), 300)
	case "write_file":
		path, _ := args["path"].(string)
		content, _ := args["content"].(string)
		return fmt.Sprintf("write %s (%d bytes)", path, len(content))
	case "spawn_subagent":
		task, _ := args["task"].(string)
		return "spawn subagent: " + truncate(task, 200)
	case "spawn_subagents":
		return "spawn multiple subagents"
	case "reset_session":
		s, _ := args["session"].(string)
		if s == "" {
			return "reset the current session's conversation history"
		}
		return "reset session " + s
	default:
		return name
	}
}

func detailOf(name string, args map[string]any) string {
	if name == "run_python" {
		code, _ := args["code"].(string)
		return code
	}
	if name == "write_file" {
		path, _ := args["path"].(string)
		content, _ := args["content"].(string)
		return "path: " + path + "\ncontent:\n" + truncate(content, 2000)
	}
	return Describe(name, args)
}

func sessionKeyOf(tc *ToolContext) string {
	if tc == nil || tc.Channel == nil {
		return ""
	}
	return tc.Channel.Key()
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}
