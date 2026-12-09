// Package llm speaks to model backends. One canonical message format, three
// provider families, streaming everywhere.
//
//	user message:       Message{Role: "user", Content: "..."}
//	assistant message:  Message{Role: "assistant", Content: "...", ToolCalls: [...]}
//	tool result:        Message{Role: "tool", ToolCallID: "...", Content: "..."}
package llm

import (
	"context"
	"fmt"
)

// Role is the canonical message role.
type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

// ToolCall is one requested tool invocation.
type ToolCall struct {
	ID   string         `json:"id"`
	Name string         `json:"name"`
	Args map[string]any `json:"args"`
}

// Message is the canonical conversation unit every provider converts to/from.
type Message struct {
	Role       Role       `json:"role"`
	Content    string     `json:"content,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Name       string     `json:"name,omitempty"`
}

// ToolSchema is the JSON-schema description of one tool.
type ToolSchema struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

// Usage counts tokens when a provider reports them.
type Usage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}

// StepRequest is one model step: system prompt + history + tools. OnDelta,
// when non-nil, receives assistant text deltas as they arrive (content only;
// tool calls arrive with the finished message).
type StepRequest struct {
	System    string
	History   []Message
	Tools     []ToolSchema
	MaxTokens int
	OnDelta   func(text string)
}

// StepResult is the finished assistant step.
type StepResult struct {
	Message Message
	Usage   Usage
}

// Provider is the interface every backend implements.
type Provider interface {
	Name() string
	Model() string
	Models(ctx context.Context) ([]string, error)
	Step(ctx context.Context, req StepRequest) (StepResult, error)
}

// HTTPError carries an HTTP status so the key pool can make policy decisions
// (cool down a rate-limited key, park a rejected one).
type HTTPError struct {
	Code   int
	Detail string
}

func (e *HTTPError) Error() string {
	if e.Detail == "" {
		return fmt.Sprintf("HTTP %d", e.Code)
	}
	return fmt.Sprintf("HTTP %d: %s", e.Code, e.Detail)
}

// StatusCode lets callers detect HTTP errors with errors.As.
func (e *HTTPError) StatusCode() int { return e.Code }
