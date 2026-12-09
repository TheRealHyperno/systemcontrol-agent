package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// OpenAICompatible covers every OpenAI-shaped /chat/completions endpoint:
// NVIDIA NIM, LM Studio, vLLM, llama.cpp server, OpenAI itself.
type OpenAICompatible struct {
	name    string
	model   string
	host    string
	keys    []string
	pool    *KeyPool
	rate    *RateLimiter
	maxToks int
	client  *http.Client
}

// NewOpenAICompatible builds an OpenAI-compatible provider. rate may be nil
// (no local limit); keys may be empty (no auth).
func NewOpenAICompatible(name, model, host string, keys []string, maxToks int, rate *RateLimiter) *OpenAICompatible {
	pool := NewKeyPool(name, keys)
	return &OpenAICompatible{
		name:    name,
		model:   model,
		host:    strings.TrimRight(host, "/"),
		keys:    keys,
		pool:    pool,
		rate:    rate,
		maxToks: maxToks,
		client:  defaultHTTPClient(5 * time.Minute),
	}
}

func (o *OpenAICompatible) Name() string  { return o.name }
func (o *OpenAICompatible) Model() string { return o.model }

// Notices drains key-pool and rate-limiter notices.
func (o *OpenAICompatible) Notices() []KeyNotice {
	out := o.pool.DrainNotices()
	if o.rate != nil {
		out = append(out, o.rate.DrainNotices()...)
	}
	return out
}

// RateStatus exposes the shared limiter state for dashboards.
func (o *OpenAICompatible) RateStatus() *RateLimitStatus {
	if o.rate == nil {
		return nil
	}
	st := o.rate.Status()
	return &st
}

type oaTool struct {
	Type     string         `json:"type"`
	Function oaToolFunction `json:"function"`
}

type oaToolFunction struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

type oaMessage struct {
	Role       string   `json:"role"`
	Content    any      `json:"content,omitempty"` // string or null
	ToolCalls  []oaCall `json:"tool_calls,omitempty"`
	ToolCallID string   `json:"tool_call_id,omitempty"`
	Name       string   `json:"name,omitempty"`
}

type oaCall struct {
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Index    int    `json:"index,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments,omitempty"`
	} `json:"function"`
}

func (o *OpenAICompatible) toNative(req StepRequest) []oaMessage {
	out := []oaMessage{{Role: "system", Content: req.System}}
	for _, m := range req.History {
		switch m.Role {
		case RoleUser:
			out = append(out, oaMessage{Role: "user", Content: m.Content})
		case RoleAssistant:
			msg := oaMessage{Role: "assistant", Content: m.Content}
			if m.Content == "" {
				msg.Content = nil
			}
			for _, tc := range m.ToolCalls {
				raw, _ := json.Marshal(tc.Args)
				c := oaCall{ID: tc.ID, Type: "function"}
				c.Function.Name = tc.Name
				c.Function.Arguments = string(raw)
				msg.ToolCalls = append(msg.ToolCalls, c)
			}
			out = append(out, msg)
		case RoleTool:
			out = append(out, oaMessage{Role: "tool", Content: m.Content, ToolCallID: m.ToolCallID})
		}
	}
	return out
}

func (o *OpenAICompatible) toOATools(tools []ToolSchema) []oaTool {
	out := make([]oaTool, 0, len(tools))
	for _, t := range tools {
		out = append(out, oaTool{
			Type: "function",
			Function: oaToolFunction{
				Name:        t.Name,
				Description: t.Description,
				Parameters:  t.Parameters,
			},
		})
	}
	return out
}

type oaResponse struct {
	Choices []struct {
		Message struct {
			Content   string   `json:"content"`
			ToolCalls []oaCall `json:"tool_calls"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
	Error any `json:"error"`
}

// Models lists model ids from GET /models.
func (o *OpenAICompatible) Models(ctx context.Context) ([]string, error) {
	_, key, err := o.acquire(ctx)
	if err != nil {
		return nil, err
	}
	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	headers := map[string]string{}
	if key != "" {
		headers["Authorization"] = "Bearer " + key
	}
	if err := httpJSON(ctx, o.client, http.MethodGet, o.host+"/models", headers, nil, &out); err != nil {
		return nil, err
	}
	models := make([]string, 0, len(out.Data))
	for _, m := range out.Data {
		if m.ID != "" {
			models = append(models, m.ID)
		}
	}
	return models, nil
}

func (o *OpenAICompatible) acquire(ctx context.Context) (int, string, error) {
	// Local budget first: it is the cheapest check and keeps our own
	// bursts from turning into provider-side 429s.
	if o.rate != nil {
		if err := o.rate.Acquire(ctx); err != nil {
			return 0, "", err
		}
	}
	if len(o.keys) == 0 {
		return -1, "", nil
	}
	idx, key, err := o.pool.Acquire()
	if err != nil {
		return 0, "", fmt.Errorf("%s: %w", o.pool.Exhausted(), err)
	}
	return idx, key, nil
}

// Step runs one chat completion (non-streaming; deltas are not worth the
// complexity on OpenAI-compatible endpoints where tool calls dominate).
func (o *OpenAICompatible) Step(ctx context.Context, req StepRequest) (StepResult, error) {
	idx, key, err := o.acquire(ctx)
	if err != nil {
		return StepResult{}, err
	}
	maxToks := o.maxToks
	if req.MaxTokens > 0 {
		maxToks = req.MaxTokens
	}
	body := map[string]any{
		"model":      o.model,
		"messages":   o.toNative(req),
		"max_tokens": maxToks,
	}
	if len(req.Tools) > 0 {
		body["tools"] = o.toOATools(req.Tools)
	}
	var resp oaResponse
	headers := map[string]string{}
	if key != "" {
		headers["Authorization"] = "Bearer " + key
	}
	err = httpJSON(ctx, o.client, http.MethodPost, o.host+"/chat/completions", headers, body, &resp)
	if err != nil {
		if he, ok := err.(*HTTPError); ok && o.pool != nil && isCooldownable(he.Code) {
			o.pool.MarkBad(idx, he.Code)
			// One immediate retry on the next key; the pool raises if all are parked.
			return o.Step(ctx, req)
		}
		return StepResult{}, err
	}
	if o.pool != nil {
		o.pool.MarkOK(idx)
	}
	if len(resp.Choices) == 0 {
		return StepResult{}, fmt.Errorf("%s: response had no choices", o.name)
	}
	msg := resp.Choices[0].Message
	calls := []ToolCall{}
	for _, c := range msg.ToolCalls {
		args := map[string]any{}
		if strings.TrimSpace(c.Function.Arguments) != "" {
			_ = json.Unmarshal([]byte(c.Function.Arguments), &args)
		}
		calls = append(calls, ToolCall{
			ID:   c.ID,
			Name: c.Function.Name,
			Args: args,
		})
	}
	return StepResult{
		Message: Message{
			Role:      RoleAssistant,
			Content:   msg.Content,
			ToolCalls: calls,
		},
		Usage: Usage{InputTokens: resp.Usage.PromptTokens, OutputTokens: resp.Usage.CompletionTokens},
	}, nil
}

func isCooldownable(code int) bool {
	_, ok := cooldowns[code]
	return ok
}
