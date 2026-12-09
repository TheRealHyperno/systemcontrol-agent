package llm

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

const anthropicHost = "https://api.anthropic.com/v1"

// Anthropic talks to the native Messages API with tool use and SSE deltas.
type Anthropic struct {
	model   string
	key     string
	rate    *RateLimiter
	maxToks int
	client  *http.Client
}

// NewAnthropic builds an Anthropic provider.
func NewAnthropic(model, apiKey string, maxToks int, rate *RateLimiter) *Anthropic {
	if maxToks < 256 {
		maxToks = 4096
	}
	return &Anthropic{
		model:   model,
		key:     apiKey,
		rate:    rate,
		maxToks: maxToks,
		client:  defaultHTTPClient(5 * time.Minute),
	}
}

func (a *Anthropic) Name() string  { return "anthropic" }
func (a *Anthropic) Model() string { return a.model }

// Notices drains rate-limiter notices (no key pool: one key per config).
func (a *Anthropic) Notices() []KeyNotice {
	if a.rate == nil {
		return nil
	}
	return a.rate.DrainNotices()
}

// RateStatus exposes the shared limiter state for dashboards.
func (a *Anthropic) RateStatus() *RateLimitStatus {
	if a.rate == nil {
		return nil
	}
	st := a.rate.Status()
	return &st
}

type anBlock struct {
	Type  string `json:"type"`
	Text  string `json:"text,omitempty"`
	ID    string `json:"id,omitempty"`    // tool_use
	Name  string `json:"name,omitempty"`  // tool_use
	Input any    `json:"input,omitempty"` // tool_use
	// tool_result
	ToolUseID string `json:"tool_use_id,omitempty"`
	Content   string `json:"content,omitempty"`
}

type anMessage struct {
	Role    string    `json:"role"`
	Content []anBlock `json:"content"`
}

type anTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema"`
}

func (a *Anthropic) toNative(req StepRequest) []anMessage {
	var out []anMessage
	for _, m := range req.History {
		switch m.Role {
		case RoleUser:
			out = append(out, anMessage{Role: "user", Content: []anBlock{{Type: "text", Text: m.Content}}})
		case RoleAssistant:
			blocks := []anBlock{}
			if m.Content != "" {
				blocks = append(blocks, anBlock{Type: "text", Text: m.Content})
			}
			for _, tc := range m.ToolCalls {
				blocks = append(blocks, anBlock{Type: "tool_use", ID: tc.ID, Name: tc.Name, Input: tc.Args})
			}
			if len(blocks) > 0 {
				out = append(out, anMessage{Role: "assistant", Content: blocks})
			}
		case RoleTool:
			out = append(out, anMessage{Role: "user", Content: []anBlock{{
				Type:      "tool_result",
				ToolUseID: m.ToolCallID,
				Content:   m.Content,
			}}})
		}
	}
	return out
}

func (a *Anthropic) toTools(tools []ToolSchema) []anTool {
	out := make([]anTool, 0, len(tools))
	for _, t := range tools {
		out = append(out, anTool{Name: t.Name, Description: t.Description, InputSchema: t.Parameters})
	}
	return out
}

// Models is not offered by the Anthropic API; return the configured model.
func (a *Anthropic) Models(ctx context.Context) ([]string, error) {
	return []string{a.model}, nil
}

type anResponse struct {
	Content []anBlock `json:"content"`
	Usage   struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func (a *Anthropic) headers() map[string]string {
	return map[string]string{
		"x-api-key":         a.key,
		"anthropic-version": "2023-06-01",
	}
}

// Step runs one Messages API call, streaming text deltas when OnDelta is set.
func (a *Anthropic) Step(ctx context.Context, req StepRequest) (StepResult, error) {
	if a.rate != nil {
		if err := a.rate.Acquire(ctx); err != nil {
			return StepResult{}, err
		}
	}
	maxToks := a.maxToks
	if req.MaxTokens > 0 {
		maxToks = req.MaxTokens
	}
	body := map[string]any{
		"model":      a.model,
		"max_tokens": maxToks,
		"system":     req.System,
		"messages":   a.toNative(req),
	}
	if len(req.Tools) > 0 {
		body["tools"] = a.toTools(req.Tools)
	}

	if req.OnDelta == nil {
		var resp anResponse
		if err := httpJSON(ctx, a.client, http.MethodPost, anthropicHost+"/messages", a.headers(), body, &resp); err != nil {
			return StepResult{}, err
		}
		return a.result(resp), nil
	}
	resp, err := a.stream(ctx, body, req.OnDelta)
	if err != nil {
		return StepResult{}, err
	}
	return a.result(resp), nil
}

func (a *Anthropic) result(resp anResponse) StepResult {
	msg := Message{Role: RoleAssistant}
	for _, b := range resp.Content {
		switch b.Type {
		case "text":
			msg.Content += b.Text
		case "tool_use":
			args, _ := b.Input.(map[string]any)
			if args == nil {
				args = map[string]any{}
			}
			msg.ToolCalls = append(msg.ToolCalls, ToolCall{ID: b.ID, Name: b.Name, Args: args})
		}
	}
	return StepResult{
		Message: msg,
		Usage:   Usage{InputTokens: resp.Usage.InputTokens, OutputTokens: resp.Usage.OutputTokens},
	}
}

// stream POSTs and parses the SSE event stream for text deltas and the
// final content blocks.
func (a *Anthropic) stream(ctx context.Context, body map[string]any, onDelta func(string)) (anResponse, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return anResponse{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, anthropicHost+"/messages", strings.NewReader(string(raw)))
	if err != nil {
		return anResponse{}, err
	}
	for k, v := range a.headers() {
		httpReq.Header.Set(k, v)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	resp, err := a.client.Do(httpReq)
	if err != nil {
		return anResponse{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		data := make([]byte, 0, 4096)
		buf := make([]byte, 4096)
		for {
			n, readErr := resp.Body.Read(buf)
			data = append(data, buf[:n]...)
			if readErr != nil || len(data) > 8192 {
				break
			}
		}
		return anResponse{}, decodeError(resp.StatusCode, data)
	}

	var out anResponse
	var current struct {
		index  int
		isText bool
	}
	blocksByIndex := map[int]*anBlock{}
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 256*1024), 4*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data: "))
		if payload == "" || payload == "[DONE]" {
			continue
		}
		var ev struct {
			Type  string `json:"type"`
			Index *int   `json:"index"`
			Delta *struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"delta"`
			ContentBlock *anBlock    `json:"content_block"`
			Message      *anResponse `json:"message"`
			Error        *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(payload), &ev); err != nil {
			continue
		}
		switch ev.Type {
		case "error":
			if ev.Error != nil {
				return out, &HTTPError{Code: 500, Detail: ev.Error.Message}
			}
		case "content_block_start":
			if ev.Index != nil && ev.ContentBlock != nil {
				b := *ev.ContentBlock
				blocksByIndex[*ev.Index] = &b
				current.index = *ev.Index
				current.isText = b.Type == "text"
			}
		case "content_block_delta":
			if ev.Delta != nil && ev.Delta.Text != "" && current.isText {
				onDelta(ev.Delta.Text)
				if b, ok := blocksByIndex[current.index]; ok {
					b.Text += ev.Delta.Text
				}
			}
		case "message_start":
			if ev.Message != nil {
				out.Usage = ev.Message.Usage
			}
		}
	}
	for i := 0; i < len(blocksByIndex); i++ {
		if b, ok := blocksByIndex[i]; ok {
			out.Content = append(out.Content, *b)
		}
	}
	return out, scanner.Err()
}
