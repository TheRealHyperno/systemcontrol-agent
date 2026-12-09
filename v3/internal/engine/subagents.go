package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/TheRealHyperno/systemc/internal/bus"
	"github.com/TheRealHyperno/systemc/internal/config"
	"github.com/TheRealHyperno/systemc/internal/llm"
	"github.com/TheRealHyperno/systemc/internal/tools"
)

// Subagent rules appended to the system prompt when subagents are enabled.
func subagentRules(cfg *config.Config) string {
	return fmt.Sprintf(
		"## Delegating to subagents\n"+
			"- spawn_subagent(task, name?) runs ONE self-contained task; spawn_subagents(tasks) runs up to %d in parallel.\n"+
			"- A subagent cannot see this conversation: include all context, file paths, and exactly what to report back.\n"+
			"- Subagents have shell, python, file and web_search tools. They cannot message the user or spawn more subagents.\n"+
			"- You receive each one's final report. Check it, then answer the user yourself.\n"+
			"- Don't use subagents for simple tasks you can finish in a few steps.",
		cfg.Subagents.MaxTasks)
}

// marshalResult renders a tool result for the model: JSON when possible.
func marshalResult(result any) string {
	switch v := result.(type) {
	case nil:
		return "{}"
	case string:
		return v
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return fmt.Sprintf("%v", v)
		}
		return string(raw)
	}
}

// ── subagents ────────────────────────────────────────────────────────────────

// SpawnSubagentsTool asks for one or more delegated tasks.
type SpawnSubagentsTool struct {
	parallel bool
}

// NewSpawnTool builds the spawn tool (parallel=false → single task schema).
func NewSpawnTool(parallel bool) *SpawnSubagentsTool { return &SpawnSubagentsTool{parallel: parallel} }

func (t *SpawnSubagentsTool) Name() string {
	if t.parallel {
		return "spawn_subagents"
	}
	return "spawn_subagent"
}

func (t *SpawnSubagentsTool) Policy() string { return tools.PolicyAllow }

func (t *SpawnSubagentsTool) Schema() llm.ToolSchema {
	if t.parallel {
		return llm.ToolSchema{
			Name: "spawn_subagents",
			Description: "Run up to 5 independent tasks in PARALLEL, one subagent each. Every task must be " +
				"self-contained (a subagent cannot see this conversation). Returns all reports.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"tasks": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"task": map[string]any{"type": "string"},
								"name": map[string]any{"type": "string"},
							},
							"required": []string{"task"},
						},
					},
				},
				"required": []string{"tasks"},
			},
		}
	}
	return llm.ToolSchema{
		Name: "spawn_subagent",
		Description: "Delegate ONE self-contained task to a subagent (a fresh copy of you with its own " +
			"context, shell, python, files and web search). It cannot see this conversation, so include all " +
			"context and say exactly what to report back. Returns its final report.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"task": map[string]any{"type": "string", "description": "Complete, self-contained instructions"},
				"name": map[string]any{"type": "string", "description": "Short label, e.g. 'disk-audit'"},
			},
			"required": []string{"task"},
		},
	}
}

func (t *SpawnSubagentsTool) Exec(ctx context.Context, args map[string]any, tc *tools.ToolContext) (any, error) {
	var tasks []tools.SubagentTask
	if t.parallel {
		raw, _ := args["tasks"].([]any)
		for _, item := range raw {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			task, _ := m["task"].(string)
			if strings.TrimSpace(task) == "" {
				continue
			}
			name, _ := m["name"].(string)
			tasks = append(tasks, tools.SubagentTask{Name: name, Task: task})
		}
	} else {
		task, _ := args["task"].(string)
		if strings.TrimSpace(task) == "" {
			return nil, fmt.Errorf("task is required")
		}
		name, _ := args["name"].(string)
		tasks = []tools.SubagentTask{{Name: name, Task: task}}
	}
	if tc.Spawner == nil {
		return nil, fmt.Errorf("subagents are disabled in config")
	}
	if len(tasks) > maxSubTasks {
		tasks = tasks[:maxSubTasks]
	}
	results := tc.Spawner.Spawn(ctx, tasks)
	return map[string]any{"results": results}, nil
}

const maxSubTasks = 5

// subagentRunner implements tools.SubagentSpawner.
type subagentRunner struct {
	agent *Agent
}

// subagentSpawner returns the spawner when subagents are enabled.
func (a *Agent) subagentSpawner() tools.SubagentSpawner {
	if !a.Cfg.Subagents.Enabled {
		return nil
	}
	return &subagentRunner{agent: a}
}

// subTools are the only tools a subagent may use.
var subToolSet = map[string]bool{
	"run_shell": true, "run_python": true, "read_file": true,
	"write_file": true, "list_dir": true, "web_search": true,
}

// Spawn runs tasks concurrently, each with its own context, model history
// and restricted toolset. Timed out or failed subagents report their status.
func (r *subagentRunner) Spawn(ctx context.Context, tasks []tools.SubagentTask) []tools.SubagentResult {
	a := r.agent
	cfg := a.Cfg.Subagents

	provider, err := a.subProviderFor()
	if err != nil {
		return []tools.SubagentResult{{Status: "error", Report: err.Error()}}
	}

	sem := make(chan struct{}, cfg.MaxParallel)
	var wg sync.WaitGroup
	results := make([]tools.SubagentResult, len(tasks))
	for i := range tasks {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i] = a.runSubagent(ctx, provider, tasks[i])
		}(i)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Duration(cfg.TimeoutSeconds)*time.Second + 30*time.Second):
		// Per-subagent contexts enforce their own timeouts; this is the umbrella.
	}

	names := make([]string, 0, len(tasks))
	for _, r := range results {
		names = append(names, r.Name+" ("+r.Status+")")
	}
	a.Bus.Publish(bus.Event{Type: bus.SubagentUpdate, Data: map[string]any{"finished": strings.Join(names, ", ")}})
	sort.SliceStable(results, func(i, j int) bool { return results[i].Name < results[j].Name })
	return results
}

// runSubagent drives one delegated task to completion.
func (a *Agent) runSubagent(ctx context.Context, provider llm.Provider, task tools.SubagentTask) tools.SubagentResult {
	name := strings.TrimSpace(task.Name)
	if name == "" {
		name = "agent"
	}
	res := tools.SubagentResult{Name: name}

	cctx, cancel := context.WithTimeout(ctx, time.Duration(a.Cfg.Subagents.TimeoutSeconds)*time.Second)
	defer cancel()

	schemas := []llm.ToolSchema{}
	for _, s := range a.Registry.Schemas() {
		if subToolSet[s.Name] {
			schemas = append(schemas, s)
		}
	}
	history := []llm.Message{{Role: llm.RoleUser, Content: subagentPrompt(a) + "\n\nTask:\n" + task.Task}}

	lastText := ""
	for turn := 0; turn < a.Cfg.Subagents.MaxTurns; turn++ {
		result, err := provider.Step(cctx, llm.StepRequest{System: subagentPrompt(a), History: history, Tools: schemas})
		if err != nil {
			res.Status, res.Turns, res.Report = "error", turn, err.Error()
			return res
		}
		history = append(history, result.Message)
		if len(result.Message.ToolCalls) == 0 {
			lastText = strings.TrimSpace(result.Message.Content)
			res.Status, res.Turns, res.Report = "ok", turn+1, truncateRunes(lastText, 6000)
			return res
		}
		for _, call := range result.Message.ToolCalls {
			if !subToolSet[call.Name] {
				history = append(history, llm.Message{Role: llm.RoleTool, ToolCallID: call.ID,
					Content: fmt.Sprintf(`{"error": "subagents cannot use %s"}`, call.Name)})
				continue
			}
			tctx := &tools.ToolContext{Cfg: a.Cfg, Workdir: a.Workdir, Memory: a.Memory, Sessions: a.Sessions}
			out, err := a.Registry.Exec(cctx, call.Name, call.Args, tctx)
			text := marshalResult(out)
			if err != nil {
				text = fmt.Sprintf(`{"error": %q}`, err.Error())
			}
			history = append(history, llm.Message{Role: llm.RoleTool, ToolCallID: call.ID, Name: call.Name, Content: text})
		}
		if cctx.Err() != nil {
			break
		}
	}
	res.Status = "incomplete"
	if cctx.Err() != nil {
		res.Status = "timeout"
	}
	res.Turns = a.Cfg.Subagents.MaxTurns
	if lastText == "" {
		lastText = "hit the turn limit before finishing"
	}
	res.Report = truncateRunes(lastText, 6000)
	return res
}

// subagentPrompt is the subagent's system prompt.
func subagentPrompt(a *Agent) string {
	return "You are a subagent working for a parent agent on one focused task, directly on the " +
		"owner's computer with shell, python, file and web search access.\n\n" +
		"You cannot talk to the user or ask questions. Make reasonable assumptions, do the work, then " +
		"finish with a concise final report: findings, results, and paths of files you created. That " +
		"report is everything the parent sees.\n\n" +
		"- Check exit_code != 0 for errors; chain commands with && not ;\n" +
		"- Destructive commands need owner approval — don't retry if denied\n" +
		"- WORKDIR is your working directory; use relative paths inside it\n" +
		"- Anything outside WORKDIR is the owner's real data: don't delete or overwrite it\n" +
		"- Never claim you can't run something — try it and report the actual result."
}

func truncateRunes(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n]) + "…"
}

// subProviderFor lazily builds the subagent provider (shares the main limiter).
func (a *Agent) subProviderFor() (llm.Provider, error) {
	a.subMu.Lock()
	defer a.subMu.Unlock()
	if a.subProvider != nil {
		return a.subProvider, nil
	}
	model := a.Cfg.Subagents.Model
	if model == "" {
		model = a.Cfg.EffectiveModel()
	}
	p, err := llm.BuildSub(a.Cfg, model, a.mainRateLimiter)
	if err != nil {
		return nil, err
	}
	a.subProvider = p
	return p, nil
}
