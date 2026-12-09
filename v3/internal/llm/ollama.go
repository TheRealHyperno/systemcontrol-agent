package llm

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Ollama talks to a local Ollama server or Ollama Cloud (ollama.com) using
// the native /api/chat protocol, with streaming deltas and tool calls.
type Ollama struct {
	model  string
	host   string
	keys   []string
	pool   *KeyPool
	rate   *RateLimiter
	client *http.Client
}

// NewOllama builds an Ollama provider. keys empty = local server, no auth.
func NewOllama(model, host string, keys []string, rate *RateLimiter) *Ollama {
	return &Ollama{
		model:  model,
		host:   strings.TrimRight(host, "/"),
		keys:   keys,
		pool:   NewKeyPool("ollama", keys),
		rate:   rate,
		client: defaultHTTPClient(5 * time.Minute),
	}
}

func (o *Ollama) Name() string  { return "ollama" }
func (o *Ollama) Model() string { return o.model }

// Notices drains key-pool and rate-limiter notices.
func (o *Ollama) Notices() []KeyNotice {
	out := o.pool.DrainNotices()
	if o.rate != nil {
		out = append(out, o.rate.DrainNotices()...)
	}
	return out
}

// RateStatus exposes the shared limiter state for dashboards.
func (o *Ollama) RateStatus() *RateLimitStatus {
	if o.rate == nil {
		return nil
	}
	st := o.rate.Status()
	return &st
}

type olTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string         `json:"name"`
		Description string         `json:"description"`
		Parameters  map[string]any `json:"parameters"`
	} `json:"function"`
}

type olMessage struct {
	Role      string   `json:"role"`
	Content   string   `json:"content"`
	ToolCalls []olCall `json:"tool_calls,omitempty"`
}

type olCall struct {
	Function struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	} `json:"function"`
}

func (o *Ollama) toNative(req StepRequest) []olMessage {
	out := []olMessage{{Role: "system", Content: req.System}}
	for _, m := range req.History {
		switch m.Role {
		case RoleUser:
			out = append(out, olMessage{Role: "user", Content: m.Content})
		case RoleAssistant:
			msg := olMessage{Role: "assistant", Content: m.Content}
			for _, tc := range m.ToolCalls {
				c := olCall{}
				c.Function.Name = tc.Name
				c.Function.Arguments = tc.Args
				msg.ToolCalls = append(msg.ToolCalls, c)
			}
			out = append(out, msg)
		case RoleTool:
			out = append(out, olMessage{Role: "tool", Content: m.Content})
		}
	}
	return out
}

type olResponse struct {
	Message olMessage `json:"message"`
	Error   string    `json:"error"`
}

// Models lists model ids from GET /api/tags.
func (o *Ollama) Models(ctx context.Context) ([]string, error) {
	idx, key, err := o.acquire(ctx)
	if err != nil {
		return nil, err
	}
	var out struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	headers := o.authHeaders(idx, key)
	if err := httpJSON(ctx, o.client, http.MethodGet, o.host+"/api/tags", headers, nil, &out); err != nil {
		return nil, err
	}
	models := make([]string, 0, len(out.Models))
	for _, m := range out.Models {
		if m.Name != "" {
			models = append(models, m.Name)
		}
	}
	return models, nil
}

func (o *Ollama) authHeaders(idx int, key string) map[string]string {
	headers := map[string]string{}
	if idx >= 0 && key != "" {
		headers["Authorization"] = "Bearer " + key
	}
	return headers
}

func (o *Ollama) acquire(ctx context.Context) (int, string, error) {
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

// Step runs one chat turn against /api/chat. Streaming is used whenever
// OnDelta is set; tool calls arrive with the finished message either way.
func (o *Ollama) Step(ctx context.Context, req StepRequest) (StepResult, error) {
	idx, key, err := o.acquire(ctx)
	if err != nil {
		return StepResult{}, err
	}
	body := map[string]any{
		"model":    o.model,
		"messages": o.toNative(req),
		"stream":   req.OnDelta != nil,
	}
	if len(req.Tools) > 0 {
		tools := make([]olTool, 0, len(req.Tools))
		for _, t := range req.Tools {
			ot := olTool{Type: "function"}
			ot.Function.Name = t.Name
			ot.Function.Description = t.Description
			ot.Function.Parameters = t.Parameters
			tools = append(tools, ot)
		}
		body["tools"] = tools
	}
	headers := o.authHeaders(idx, key)

	if req.OnDelta == nil {
		var resp olResponse
		if err := httpJSON(ctx, o.client, http.MethodPost, o.host+"/api/chat", headers, body, &resp); err != nil {
			return o.handleErr(ctx, req, idx, err)
		}
		o.pool.MarkOK(idx)
		return o.result(resp), nil
	}
	resp, err := o.stream(ctx, headers, body, req.OnDelta)
	if err != nil {
		return o.handleErr(ctx, req, idx, err)
	}
	o.pool.MarkOK(idx)
	return o.result(resp), nil
}

func (o *Ollama) handleErr(ctx context.Context, req StepRequest, idx int, err error) (StepResult, error) {
	if he, ok := err.(*HTTPError); ok && isCooldownable(he.Code) {
		o.pool.MarkBad(idx, he.Code)
		return o.Step(ctx, req) // retry on the next key
	}
	return StepResult{}, err
}

func (o *Ollama) result(resp olResponse) StepResult {
	calls := make([]ToolCall, 0, len(resp.Message.ToolCalls))
	for i, c := range resp.Message.ToolCalls {
		id := fmt.Sprintf("call_ollama_%d_%d", time.Now().UnixNano(), i)
		args := c.Function.Arguments
		if args == nil {
			args = map[string]any{}
		}
		calls = append(calls, ToolCall{ID: id, Name: c.Function.Name, Args: args})
	}
	return StepResult{
		Message: Message{
			Role:      RoleAssistant,
			Content:   resp.Message.Content,
			ToolCalls: calls,
		},
	}
}

// stream POSTs with stream=true and parses ndjson lines.
func (o *Ollama) stream(ctx context.Context, headers map[string]string, body map[string]any,
	onDelta func(string)) (olResponse, error) {

	raw, err := json.Marshal(body)
	if err != nil {
		return olResponse{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, o.host+"/api/chat", strings.NewReader(string(raw)))
	if err != nil {
		return olResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		httpReq.Header.Set(k, v)
	}
	resp, err := o.client.Do(httpReq)
	if err != nil {
		return olResponse{}, err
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
		return olResponse{}, decodeError(resp.StatusCode, data)
	}

	var final olResponse
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 256*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var chunk struct {
			Message olMessage `json:"message"`
			Done    bool      `json:"done"`
			Error   string    `json:"error"`
		}
		if err := json.Unmarshal([]byte(line), &chunk); err != nil {
			continue
		}
		if chunk.Error != "" {
			return olResponse{}, &HTTPError{Code: 500, Detail: chunk.Error}
		}
		if chunk.Message.Content != "" && onDelta != nil {
			onDelta(chunk.Message.Content)
		}
		if len(chunk.Message.ToolCalls) > 0 {
			final.Message.ToolCalls = append(final.Message.ToolCalls, chunk.Message.ToolCalls...)
		}
		final.Message.Content += chunk.Message.Content
		if chunk.Done {
			break
		}
	}
	return final, scanner.Err()
}
