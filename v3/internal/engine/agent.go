// Package engine is the agent loop: one turn = user message → model steps →
// tool calls (approval-gated) → reply. Everything it does is published to
// the bus so every surface (chat, web, TUI, CLI) sees the same live state.
package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/TheRealHyperno/systemc/internal/approvals"
	"github.com/TheRealHyperno/systemc/internal/bus"
	"github.com/TheRealHyperno/systemc/internal/config"
	"github.com/TheRealHyperno/systemc/internal/identity"
	"github.com/TheRealHyperno/systemc/internal/integrations"
	"github.com/TheRealHyperno/systemc/internal/llm"
	"github.com/TheRealHyperno/systemc/internal/memory"
	"github.com/TheRealHyperno/systemc/internal/platform"
	"github.com/TheRealHyperno/systemc/internal/session"
	"github.com/TheRealHyperno/systemc/internal/tools"
)

// Agent wires the model, tools, memory, sessions and approvals together.
type Agent struct {
	Cfg       *config.Config
	Provider  llm.Provider
	Registry  *tools.Registry
	Approvals *approvals.Manager
	Sessions  *session.Store
	Memory    *memory.Store
	Bus       *bus.Bus
	Integrat  *integrations.Manager
	Workdir   string

	mainRateLimiter *llm.RateLimiter // shared with subagents

	subProvider llm.Provider // built lazily, shares the main rate limiter
	subMu       sync.Mutex

	lockMu sync.Mutex
	locks  map[string]*sync.Mutex // per-session turn serialization

	turnCounter int
	turnMu      sync.Mutex
}

// New assembles an agent from its parts.
func New(cfg *config.Config, provider llm.Provider, rate *llm.RateLimiter, registry *tools.Registry,
	apprs *approvals.Manager, sessions *session.Store, mem *memory.Store,
	eventBus *bus.Bus, integr *integrations.Manager, workdir string) *Agent {
	return &Agent{
		Cfg:             cfg,
		Provider:        provider,
		mainRateLimiter: rate,
		Registry:        registry,
		Approvals:       apprs,
		Sessions:        sessions,
		Memory:          mem,
		Bus:             eventBus,
		Integrat:        integr,
		Workdir:         workdir,
		locks:           map[string]*sync.Mutex{},
	}
}

func (a *Agent) lockFor(key string) *sync.Mutex {
	a.lockMu.Lock()
	defer a.lockMu.Unlock()
	l, ok := a.locks[key]
	if !ok {
		l = &sync.Mutex{}
		a.locks[key] = l
	}
	return l
}

func (a *Agent) nextTurnID() string {
	a.turnMu.Lock()
	defer a.turnMu.Unlock()
	a.turnCounter++
	return fmt.Sprintf("t%d-%d", time.Now().Unix()%100000, a.turnCounter)
}

// TurnRequest is one incoming message to process.
type TurnRequest struct {
	Channel platform.Channel
	Msg     platform.Incoming
}

// RunTurn processes one user message end-to-end and returns the final
// assistant text ("" when the turn failed before producing one).
func (a *Agent) RunTurn(ctx context.Context, req TurnRequest) (string, error) {
	key := req.Channel.Key()
	mu := a.lockFor(key)
	mu.Lock()
	defer mu.Unlock()

	turnID := a.nextTurnID()
	author := req.Msg.Author
	if author == "" {
		author = "unknown"
	}
	a.Bus.Publish(bus.Event{
		Type: bus.TurnStarted, SessionKey: key, TurnID: turnID,
		Data: map[string]any{"author": author, "author_id": req.Msg.AuthorID,
			"platform": req.Channel.Platform(), "channel": req.Channel.Label()},
	})
	started := time.Now()
	final, err := a.run(ctx, req, turnID)
	if err != nil {
		a.Bus.Publish(bus.Event{
			Type: bus.TurnFailed, SessionKey: key, TurnID: turnID,
			Data: map[string]any{"error": err.Error(), "seconds": time.Since(started).Seconds()},
		})
		return final, err
	}
	a.Bus.Publish(bus.Event{
		Type: bus.TurnFinished, SessionKey: key, TurnID: turnID,
		Data: map[string]any{"seconds": time.Since(started).Seconds()},
	})
	return final, nil
}

// run is the turn body, holding the session lock.
func (a *Agent) run(ctx context.Context, req TurnRequest, turnID string) (string, error) {
	key := req.Channel.Key()
	userText := strings.TrimSpace(req.Msg.Content)
	if userText == "" && len(req.Msg.Attachments) == 0 {
		return "", errors.New("empty message")
	}

	// Persist the user message (with from-tag + attachment note).
	storeText := req.Msg.FromTag() + userText
	if len(req.Msg.Attachments) > 0 {
		paths := make([]string, 0, len(req.Msg.Attachments))
		for _, att := range req.Msg.Attachments {
			paths = append(paths, att.Path)
		}
		storeText += "\n\n[attachments saved to the workspace: " + strings.Join(paths, ", ") + "]"
	}
	if err := a.Sessions.Append(key, llm.Message{Role: llm.RoleUser, Content: storeText}); err != nil {
		return "", fmt.Errorf("could not save message: %w", err)
	}

	history, err := a.Sessions.History(key)
	if err != nil {
		return "", err
	}
	if _, err := a.Sessions.Trim(key, a.Cfg.Sessions.MaxContextChars); err != nil {
		a.Bus.Publish(bus.Event{Type: bus.Log, Data: map[string]any{"line": "session trim failed: " + err.Error()}})
	}

	schemas := a.Registry.Schemas()
	if a.Integrat != nil {
		schemas = append(schemas, a.Integrat.Schemas()...)
	}
	system := a.systemPrompt()

	final := ""
	for turn := 0; turn < a.Cfg.Agent.MaxTurns; turn++ {
		stepReq := llm.StepRequest{
			System:  system,
			History: history,
			Tools:   schemas,
			OnDelta: func(text string) {
				a.Bus.Publish(bus.Event{
					Type: bus.AssistantDelta, SessionKey: key, TurnID: turnID,
					Data: map[string]any{"text": text},
				})
			},
		}
		result, err := a.Provider.Step(ctx, stepReq)
		a.drainNotices(req.Channel)
		if err != nil {
			msg := explainModelError(err)
			a.send(req.Channel, "⚠️ "+msg)
			return final, fmt.Errorf("model step failed: %w", err)
		}
		history = append(history, result.Message)
		_ = a.Sessions.Append(key, result.Message)

		if len(result.Message.ToolCalls) == 0 {
			final = strings.TrimSpace(result.Message.Content)
			if final != "" {
				a.send(req.Channel, final)
			}
			a.Bus.Publish(bus.Event{
				Type: bus.AssistantDone, SessionKey: key, TurnID: turnID,
				Data: map[string]any{"text": final},
			})
			break
		}

		for _, call := range result.Message.ToolCalls {
			resultText := a.execTool(ctx, req, turnID, call, schemas)
			history = append(history, llm.Message{
				Role: llm.RoleTool, ToolCallID: call.ID, Name: call.Name, Content: resultText,
			})
			_ = a.Sessions.Append(key, history[len(history)-1])
		}
		if ctx.Err() != nil {
			return final, ctx.Err()
		}
	}

	a.Memory.LogTurn(req.Channel.Label(), userText, final)
	return final, nil
}

// execTool runs one tool call (built-in or integration) and returns the
// JSON-ish result text for the model.
func (a *Agent) execTool(ctx context.Context, req TurnRequest, turnID string, call llm.ToolCall, schemas []llm.ToolSchema) string {
	key := req.Channel.Key()
	name := call.Name
	a.Bus.Publish(bus.Event{
		Type: bus.ToolStarted, SessionKey: key, TurnID: turnID,
		Data: map[string]any{"tool": name, "summary": tools.Describe(name, call.Args)},
	})
	started := time.Now()

	var result any
	var err error
	if a.Integrat != nil && a.Integrat.Owns(name) {
		result, err = a.Integrat.Call(ctx, name, call.Args)
	} else {
		tctx := &tools.ToolContext{
			Cfg:      a.Cfg,
			Channel:  req.Channel,
			Workdir:  a.Workdir,
			Memory:   a.Memory,
			Sessions: a.Sessions,
			Spawner:  a.subagentSpawner(),
			AuthorID: req.Msg.AuthorID,
			TurnID:   turnID,
		}
		result, err = a.Registry.Exec(ctx, name, call.Args, tctx)
	}

	seconds := time.Since(started).Seconds()
	a.Bus.Publish(bus.Event{
		Type: bus.ToolFinished, SessionKey: key, TurnID: turnID,
		Data: map[string]any{"tool": name, "seconds": seconds, "error": errString(err)},
	})
	if err != nil {
		return fmt.Sprintf(`{"error": %q}`, err.Error())
	}
	return marshalResult(result)
}

// systemPrompt assembles identity + integration prompts + memory.
func (a *Agent) systemPrompt() string {
	parts := []string{identity.SystemPrompt(a.Cfg)}
	if a.Integrat != nil {
		if p := a.Integrat.Prompt(); p != "" {
			parts = append(parts, p)
		}
	}
	if m := a.Memory.LoadContext(); m != "" {
		parts = append(parts, m)
	}
	if a.Cfg.Subagents.Enabled {
		parts = append(parts, subagentRules(a.Cfg))
	}
	return strings.Join(parts, "\n\n")
}

// send delivers a message to the channel, chunked per-platform by the
// frontend. Publishes to the bus so web/CLI mirrors show it.
func (a *Agent) send(ch platform.Channel, text string) {
	if err := ch.Send(context.Background(), text); err != nil {
		a.Bus.Publish(bus.Event{Type: bus.Log, Data: map[string]any{
			"line": fmt.Sprintf("send failed on %s: %v", ch.Key(), err)}})
	}
}

// drainNotices forwards provider notices (key switches, local rate-limit
// cooldowns) to the channel and the bus.
func (a *Agent) drainNotices(ch platform.Channel) {
	for _, n := range llm.DrainNotices(a.Provider) {
		a.Bus.Publish(bus.Event{Type: bus.KeyNotice, Data: map[string]any{"text": n.Text}})
		a.send(ch, n.Text)
	}
}

// explainModelError converts provider errors into human guidance.
func explainModelError(err error) string {
	var rle *llm.RateLimitError
	if errors.As(err, &rle) {
		return rle.Error() + " — your request was not sent."
	}
	var he *llm.HTTPError
	if errors.As(err, &he) {
		switch he.Code {
		case 401, 403:
			return "the API key was rejected (" + he.Error() + "). Check the provider key in config."
		case 402:
			return "this model is not covered by your plan (" + he.Error() + "). Pick another model."
		case 429:
			return "the provider rate-limited us (" + he.Error() + "). Cooling down; try again shortly."
		case 404:
			return "model not found (" + he.Error() + "). Run `systemc models` to list valid ids."
		}
	}
	if strings.Contains(err.Error(), "connection refused") ||
		strings.Contains(err.Error(), "no such host") ||
		strings.Contains(err.Error(), "dial tcp") {
		return "couldn't reach the model backend — is it running? `systemc doctor` checks the details."
	}
	return err.Error()
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
