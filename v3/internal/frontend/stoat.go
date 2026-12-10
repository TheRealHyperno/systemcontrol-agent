package frontend

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/TheRealHyperno/systemc/internal/approvals"
	"github.com/TheRealHyperno/systemc/internal/bus"
	"github.com/TheRealHyperno/systemc/internal/config"
	"github.com/TheRealHyperno/systemc/internal/platform"

	"github.com/gorilla/websocket"
)

// Stoat is the Stoat (Revolt-compatible) frontend: REST for sends/history,
// the Bonfire websocket for incoming events, Autumn for uploads.
type Stoat struct {
	cfg    config.Stoat
	bus    *bus.Bus
	router *Router

	http *http.Client
	ws   *websocket.Conn

	selfMu sync.RWMutex
	selfID string

	userMu    sync.Mutex
	userNames map[string]string

	pendingMu    sync.Mutex
	pendingAprv  map[string]string // channel id -> pending approval id (yes/no replies)
	promptedMsgs map[string]string // approval id -> message id (for edits)
}

// NewStoat builds (but does not start) the Stoat frontend.
func NewStoat(cfg config.Stoat, eventBus *bus.Bus, router *Router) *Stoat {
	return &Stoat{
		cfg: cfg, bus: eventBus, router: router,
		http:         &http.Client{Timeout: 60 * time.Second},
		userNames:    map[string]string{},
		pendingAprv:  map[string]string{},
		promptedMsgs: map[string]string{},
	}
}

// Start connects REST (identity check) and the event websocket.
func (f *Stoat) Start(ctx context.Context) error {
	me, err := f.api(ctx, http.MethodGet, "/users/@me", nil)
	if err != nil {
		return fmt.Errorf("stoat auth failed: %w", err)
	}
	f.selfMu.Lock()
	_ = json.Unmarshal(me, &struct {
		ID *string `json:"_id"`
	}{&f.selfID})
	f.selfMu.Unlock()

	f.bus.Publish(bus.Event{Type: bus.PlatformUp, Data: map[string]any{"platform": "stoat"}})
	go f.runEvents(ctx)
	return nil
}

// api performs one REST call and returns the raw JSON response.
func (f *Stoat) api(ctx context.Context, method, path string, body any) (json.RawMessage, error) {
	url := strings.TrimRight(f.cfg.APIBase, "/") + path
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Bot-Token", f.cfg.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := f.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("stoat API %s %s: HTTP %d: %s", method, path, resp.StatusCode, truncateStr(string(data), 200))
	}
	return json.RawMessage(data), nil
}

// runEvents maintains the websocket: authenticate, heartbeat, dispatch.
func (f *Stoat) runEvents(ctx context.Context) {
	backoff := 5 * time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		if err := f.connectEvents(ctx); err != nil {
			log.Printf("[stoat] events: %v; retrying in %s", err, backoff)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			if backoff < time.Minute {
				backoff *= 2
			}
			continue
		}
		backoff = 5 * time.Second
	}
}

func (f *Stoat) connectEvents(ctx context.Context) error {
	ws, _, err := websocket.DefaultDialer.DialContext(ctx, f.cfg.EventsURL+"?format=json&version=1", nil)
	if err != nil {
		return err
	}
	f.ws = ws
	defer ws.Close()

	_ = ws.WriteJSON(map[string]any{"type": "Authenticate", "token": f.cfg.Token})

	// Heartbeat: Bonfire expects a Ping roughly every 30s.
	heartbeatStop := make(chan struct{})
	defer close(heartbeatStop)
	go func() {
		ticker := time.NewTicker(25 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				_ = ws.WriteJSON(map[string]any{"type": "Ping", "data": time.Now().UnixMilli()})
			case <-heartbeatStop:
				return
			}
		}
	}()

	for {
		var ev struct {
			Type    string   `json:"type"`
			ID      string   `json:"id"`
			Channel string   `json:"channel"`
			Author  string   `json:"author"`
			Content string   `json:"content"`
			Replies []string `json:"replies"`
		}
		if err := ws.ReadJSON(&ev); err != nil {
			return err
		}
		if ev.Type != "MessageCreate" {
			continue
		}
		f.selfMu.RLock()
		self := f.selfID
		f.selfMu.RUnlock()
		if ev.Author == self || ev.Author == "" {
			continue
		}
		if !f.allowed(ev.Channel) {
			continue
		}
		// A pending approval in this channel? A bare yes/no resolves it and
		// is swallowed (not dispatched as a chat message).
		if f.maybeResolveApproval(ev.Channel, ev.Author, ev.Content) {
			continue
		}
		f.dispatch(ctx, ev.Channel, ev.ID, ev.Author, ev.Content, ev.Replies)
	}
}

// allowed checks the configured channel allowlist.
func (f *Stoat) allowed(channelID string) bool {
	if len(f.cfg.AllowedChannelIDs) == 0 {
		return true
	}
	for _, id := range f.cfg.AllowedChannelIDs {
		if id == channelID {
			return true
		}
	}
	return false
}

// dispatch resolves author names, attaches reply context, and hands the
// message to the router.
func (f *Stoat) dispatch(ctx context.Context, channelID, messageID, authorID, content string, replies []string) {
	incoming := platform.Incoming{
		ID: messageID, AuthorID: authorID, Content: content, At: time.Now(),
	}
	incoming.Author = f.userName(ctx, authorID)

	// Reply context: fetch the referenced messages and quote them, the way
	// the Discord frontend does. Best-effort — a failed fetch just means no
	// note.
	if len(replies) > 0 {
		if note := f.stoatReplyContext(ctx, channelID, replies, authorID); note != "" {
			incoming.Content = strings.TrimSpace(incoming.Content + "\n" + note)
		}
	}
	f.router.Handle(ctx, f.channel(channelID), incoming)
}

// stoatReplyContext resolves replied-to message ids into a quoted note.
func (f *Stoat) stoatReplyContext(ctx context.Context, channelID string, replies []string, selfAuthorID string) string {
	raw, err := f.api(ctx, http.MethodGet,
		fmt.Sprintf("/channels/%s/messages?limit=%d", channelID, replyHistoryLimit), nil)
	if err != nil {
		return ""
	}
	var msgs []struct {
		ID      string `json:"_id"`
		Author  string `json:"author"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(raw, &msgs); err != nil {
		return ""
	}
	byID := map[string]struct {
		author  string
		content string
	}{}
	for _, m := range msgs {
		byID[m.ID] = struct {
			author  string
			content string
		}{m.Author, m.Content}
	}
	f.selfMu.RLock()
	self := f.selfID
	f.selfMu.RUnlock()

	parts := []string{}
	for _, id := range replies {
		m, ok := byID[id]
		if !ok {
			continue
		}
		quoted := strings.TrimSpace(m.content)
		if len(quoted) > 400 {
			quoted = quoted[:399] + "…"
		}
		quoted = strings.ReplaceAll(quoted, "\"", "'")
		if m.author == self {
			parts = append(parts, fmt.Sprintf("[replying to your earlier message: \"%s\"]", quoted))
			continue
		}
		name := f.userName(ctx, m.author)
		parts = append(parts, fmt.Sprintf("[replying to %s's message: \"%s\"]", name, quoted))
	}
	return strings.Join(parts, "\n")
}

const replyHistoryLimit = 50

// userName resolves (and caches) a user id to a display name.
func (f *Stoat) userName(ctx context.Context, id string) string {
	f.userMu.Lock()
	if name, ok := f.userNames[id]; ok {
		f.userMu.Unlock()
		return name
	}
	f.userMu.Unlock()
	raw, err := f.api(ctx, http.MethodGet, "/users/"+id, nil)
	if err != nil {
		return id
	}
	var user struct {
		Username    string `json:"username"`
		DisplayName string `json:"display_name"`
	}
	_ = json.Unmarshal(raw, &user)
	name := user.DisplayName
	if name == "" {
		name = user.Username
	}
	if name == "" {
		name = id
	}
	f.userMu.Lock()
	f.userNames[id] = name
	f.userMu.Unlock()
	return name
}

// maybeResolveApproval checks whether this message answers a pending
// Stoat approval prompt. Returns true when the message was consumed.
func (f *Stoat) maybeResolveApproval(channelID, authorID, content string) bool {
	f.pendingMu.Lock()
	approvalID, ok := f.pendingAprv[channelID]
	f.pendingMu.Unlock()
	if !ok {
		return false
	}
	answer := strings.ToLower(strings.TrimSpace(content))
	switch answer {
	case "yes", "y":
		if f.router.Agent.Approvals.Decide(approvalID, true, "stoat") {
			f.clearPending(channelID, approvalID)
		}
		return true
	case "no", "n":
		if f.router.Agent.Approvals.Decide(approvalID, false, "stoat") {
			f.clearPending(channelID, approvalID)
		}
		return true
	}
	return false
}

func (f *Stoat) clearPending(channelID, approvalID string) {
	f.pendingMu.Lock()
	if f.pendingAprv[channelID] == approvalID {
		delete(f.pendingAprv, channelID)
	}
	f.pendingMu.Unlock()
}

// channel wraps a Stoat channel id.
func (f *Stoat) channel(id string) *StoatChannel { return &StoatChannel{f: f, id: id} }

// ── StoatChannel ─────────────────────────────────────────────────────────────

// StoatChannel implements platform.Channel for one Stoat channel.
type StoatChannel struct {
	f  *Stoat
	id string
}

func (c *StoatChannel) Platform() string { return "stoat" }
func (c *StoatChannel) ID() string       { return c.id }
func (c *StoatChannel) Key() string      { return platform.MakeKey("stoat", c.id) }
func (c *StoatChannel) Label() string    { return "stoat:" + c.id }

func (c *StoatChannel) Send(ctx context.Context, text string) error {
	for _, part := range chunk(text, 1900) {
		_, err := c.f.api(ctx, http.MethodPost, "/channels/"+c.id+"/messages", map[string]any{"content": part})
		if err != nil {
			return err
		}
	}
	return nil
}

// SendFile uploads via Autumn (the CDN) then posts a message with the id.
func (c *StoatChannel) SendFile(ctx context.Context, path, caption string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()

	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	part, err := writer.CreateFormFile("file", filepath.Base(path))
	if err != nil {
		return err
	}
	if _, err := io.Copy(part, file); err != nil {
		return err
	}
	if err := writer.Close(); err != nil {
		return err
	}

	uploadURL := strings.TrimRight(c.f.cfg.CDNBase, "/") + "/attachments"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, uploadURL, body)
	if err != nil {
		return err
	}
	req.Header.Set("X-Bot-Token", c.f.cfg.Token)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	resp, err := c.f.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("stoat upload: HTTP %d: %s", resp.StatusCode, truncateStr(string(data), 200))
	}
	var uploaded struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(data, &uploaded); err != nil || uploaded.ID == "" {
		return fmt.Errorf("stoat upload: no file id in response")
	}
	payload := map[string]any{"attachments": []string{uploaded.ID}}
	if caption != "" {
		payload["content"] = caption
	}
	_, err = c.f.api(ctx, http.MethodPost, "/channels/"+c.id+"/messages", payload)
	return err
}

// History reads recent messages (newest-first from the API; normalised).
func (c *StoatChannel) History(ctx context.Context, limit int) ([]platform.Incoming, error) {
	if limit > 100 {
		limit = 100
	}
	raw, err := c.f.api(ctx, http.MethodGet,
		fmt.Sprintf("/channels/%s/messages?limit=%d&sort=Latest", c.id, limit), nil)
	if err != nil {
		return nil, err
	}
	var msgs []struct {
		ID      string `json:"_id"`
		Author  string `json:"author"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(raw, &msgs); err != nil {
		return nil, err
	}
	out := make([]platform.Incoming, 0, len(msgs))
	for i := len(msgs) - 1; i >= 0; i-- { // API returns newest-first
		m := msgs[i]
		out = append(out, platform.Incoming{
			ID: m.ID, Author: c.f.userName(ctx, m.Author), AuthorID: m.Author,
			Content: m.Content, At: time.Now(),
		})
	}
	return out, nil
}

// ── approval prompter ────────────────────────────────────────────────────────

// StoatPrompter posts the request in chat and races a yes/no reply against
// the panel/other surfaces (the manager resolves whichever comes first).
type StoatPrompter struct {
	f *Stoat
}

// NewPrompter returns the Stoat approval prompter.
func (f *Stoat) NewPrompter() approvals.Prompter { return &StoatPrompter{f: f} }

func (p *StoatPrompter) Name() string { return "stoat" }

func (p *StoatPrompter) Prompt(ctx context.Context, req *approvals.Request, timeout time.Duration) {
	platformName, id, ok := splitKey(req.SessionKey)
	if !ok || platformName != "stoat" {
		return
	}
	text := fmt.Sprintf("**⚠️ Approval required**\n```\n%s\n```\nReply `yes` to run or `no` to cancel (%ds), or use the panel.",
		truncateStr(req.Summary, 1000), int(timeout.Seconds()))
	raw, err := p.f.api(ctx, http.MethodPost, "/channels/"+id+"/messages", map[string]any{"content": text})
	if err != nil {
		log.Printf("[stoat] approval prompt failed: %v", err)
		return
	}
	var sent struct {
		ID string `json:"_id"`
	}
	_ = json.Unmarshal(raw, &sent)

	// Register for yes/no replies and for resolution-by-panel edits.
	p.f.pendingMu.Lock()
	p.f.pendingAprv[id] = req.ID
	if sent.ID != "" {
		p.f.promptedMsgs[req.ID] = sent.ID
	}
	p.f.pendingMu.Unlock()

	sub := p.f.bus.Subscribe(8)
	go func() {
		defer sub.Cancel()
		deadline := time.After(timeout + 2*time.Second)
		for {
			select {
			case <-deadline:
				p.f.clearPending(id, req.ID)
				return
			case ev := <-sub.C():
				if ev.Type != bus.ApprovalResolved {
					continue
				}
				if evID, _ := ev.Data["id"].(string); evID != req.ID {
					continue
				}
				p.f.clearPending(id, req.ID)
				decision, _ := ev.Data["decision"].(string)
				p.f.pendingMu.Lock()
				msgID := p.f.promptedMsgs[req.ID]
				delete(p.f.promptedMsgs, req.ID)
				p.f.pendingMu.Unlock()
				if msgID != "" {
					_, _ = p.f.api(context.Background(), http.MethodPatch,
						"/channels/"+id+"/messages/"+msgID,
						map[string]any{"content": decisionText(decision) + "\n```\n" + truncateStr(req.Summary, 900) + "\n```"})
				}
				return
			}
		}
	}()
}

func decisionText(decision string) string {
	switch decision {
	case approvals.Approved:
		return "**✅ Approved**"
	case approvals.Denied:
		return "**❌ Denied**"
	default:
		return "**⏱️ Timed out — cancelled**"
	}
}
