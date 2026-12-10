package frontend

import (
	"context"
	"fmt"
	"io"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/TheRealHyperno/systemc/internal/approvals"
	"github.com/TheRealHyperno/systemc/internal/bus"
	"github.com/TheRealHyperno/systemc/internal/config"
	"github.com/TheRealHyperno/systemc/internal/platform"

	"github.com/bwmarrin/discordgo"
)

// Discord is the Discord frontend.
type Discord struct {
	cfg    config.Discord
	bus    *bus.Bus
	router *Router

	dg        *discordgo.Session
	labelOnce sync.Once
	labels    map[string]string // channel id -> name cache

	promptMu  sync.Mutex
	promptMsg map[string]string // approval id -> discord message id
}

// NewDiscord builds (but does not start) the Discord frontend.
func NewDiscord(cfg config.Discord, eventBus *bus.Bus, router *Router) *Discord {
	return &Discord{cfg: cfg, bus: eventBus, router: router,
		labels: map[string]string{}, promptMsg: map[string]string{}}
}

// Start connects to Discord and begins serving messages. It returns after
// the connection is live; the session runs on Discord's own goroutines.
func (f *Discord) Start(ctx context.Context) error {
	dg, err := discordgo.New("Bot " + f.cfg.Token)
	if err != nil {
		return err
	}
	dg.Identify.Intents = discordgo.IntentsGuildMessages |
		discordgo.IntentsDirectMessages |
		discordgo.IntentsMessageContent
	f.dg = dg

	dg.AddHandler(f.onMessage)
	dg.AddHandler(f.onReaction)

	if err := dg.Open(); err != nil {
		return err
	}
	f.bus.Publish(bus.Event{Type: bus.PlatformUp, Data: map[string]any{"platform": "discord"}})
	go func() {
		<-ctx.Done()
		dg.Close()
		f.bus.Publish(bus.Event{Type: bus.PlatformDown, Data: map[string]any{"platform": "discord"}})
	}()
	return nil
}

// allowed reports whether the channel may talk to the agent.
func (f *Discord) allowed(channelID string) bool {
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

func (f *Discord) onMessage(_ *discordgo.Session, m *discordgo.MessageCreate) {
	if m.Author == nil || m.Author.Bot {
		return
	}
	if !f.allowed(m.ChannelID) {
		return
	}
	botID := ""
	if f.dg.State != nil && f.dg.State.User != nil {
		botID = f.dg.State.User.ID
	}

	isDM := m.GuildID == ""

	// Resolve the referenced message once (snapshot if present, else REST):
	// it decides both the trigger (replying to the bot) and the context note.
	var referenced *discordgo.Message
	if m.MessageReference != nil && m.MessageReference.MessageID != "" {
		referenced = m.ReferencedMessage
		if referenced == nil {
			if fetched, err := f.fetchMessage(m.MessageReference.ChannelID, m.MessageReference.MessageID); err == nil {
				referenced = fetched
			}
		}
	}
	replyToBot := referenced != nil && referenced.Author != nil && referenced.Author.ID == botID

	mode := parseMode(f.cfg.Mode)
	content := m.Content
	if !isDM && !shouldRespond(mode, content, f.cfg.WakeWord, botID, replyToBot) {
		return
	}
	content = cleanTriggerText(content, f.cfg.WakeWord, botID)

	// Deliver what was being replied to: replying to the bot's message (or
	// quoting anyone else's while mentioning the bot) carries that message
	// into the prompt.
	if m.MessageReference != nil {
		if note := replyContext(referenced, m.MessageReference, botID, nil); note != "" {
			content = strings.TrimSpace(content + "\n" + note)
		}
	}
	if content == "" && len(m.Attachments) == 0 {
		return
	}

	incoming := platform.Incoming{
		ID:       m.ID,
		Author:   m.Author.DisplayName(),
		AuthorID: m.Author.ID,
		Content:  content,
		At:       m.Timestamp,
	}

	ch := f.channel(m.ChannelID)

	// Save attachments into the workspace.
	if f.router != nil && f.router.Agent != nil {
		workdir := f.router.Agent.Workdir
		for _, att := range m.Attachments {
			data, err := fetchURL(att.URL)
			if err != nil {
				continue
			}
			path, err := saveAttachment(workdir, m.ID, att.Filename, data)
			if err != nil {
				continue
			}
			incoming.Attachments = append(incoming.Attachments, platform.Attachment{Filename: att.Filename, Path: path})
		}
	}

	go f.typingLoop(m.ChannelID)
	f.router.Handle(context.Background(), ch, incoming)
}

// fetchMessage retrieves one message for reply-context resolution.
func (f *Discord) fetchMessage(channelID, messageID string) (*discordgo.Message, error) {
	return f.dg.ChannelMessage(channelID, messageID)
}

// typingLoop keeps the typing indicator alive while a turn runs.
func (f *Discord) typingLoop(channelID string) {
	for i := 0; i < 30; i++ { // ~5 minutes max
		_ = f.dg.ChannelTyping(channelID)
		select {
		case <-time.After(9 * time.Second):
		default:
			return
		}
	}
}

// channel wraps a Discord channel id in the platform.Channel interface.
func (f *Discord) channel(id string) *DiscordChannel {
	return &DiscordChannel{f: f, id: id}
}

// fetchURL downloads an attachment.
func fetchURL(url string) ([]byte, error) {
	resp, err := httpGet(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(io.LimitReader(resp.Body, 100*1024*1024))
}

// ── DiscordChannel ───────────────────────────────────────────────────────────

// DiscordChannel implements platform.Channel for one Discord channel.
type DiscordChannel struct {
	f  *Discord
	id string
}

func (c *DiscordChannel) Platform() string { return "discord" }
func (c *DiscordChannel) ID() string       { return c.id }
func (c *DiscordChannel) Key() string      { return platform.MakeKey("discord", c.id) }

func (c *DiscordChannel) Label() string {
	c.f.labelOnce.Do(func() {})
	c.f.promptMu.Lock()
	name, ok := c.f.labels[c.id]
	c.f.promptMu.Unlock()
	if ok {
		return "#" + name
	}
	if ch, err := c.f.dg.State.Channel(c.id); err == nil && ch.Name != "" {
		c.f.promptMu.Lock()
		c.f.labels[c.id] = ch.Name
		c.f.promptMu.Unlock()
		return "#" + ch.Name
	}
	return "discord:" + c.id
}

func (c *DiscordChannel) Send(ctx context.Context, text string) error {
	for _, part := range chunk(text, 1900) {
		if _, err := c.f.dg.ChannelMessageSend(c.id, part); err != nil {
			return err
		}
	}
	return nil
}

func (c *DiscordChannel) SendFile(ctx context.Context, path, caption string) error {
	file, err := openFile(path)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = c.f.dg.ChannelMessageSendComplex(c.id, &discordgo.MessageSend{
		Content: caption,
		Files: []*discordgo.File{{
			Name:        baseName(path),
			ContentType: "application/octet-stream",
			Reader:      file,
		}},
	})
	return err
}

func (c *DiscordChannel) History(ctx context.Context, limit int) ([]platform.Incoming, error) {
	if limit > 100 {
		limit = 100
	}
	msgs, err := c.f.dg.ChannelMessages(c.id, limit, "", "", "")
	if err != nil {
		return nil, err
	}
	// Discord returns newest-first; normalise to oldest-first.
	out := make([]platform.Incoming, 0, len(msgs))
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		author := "unknown"
		authorID := ""
		if m.Author != nil {
			author = m.Author.DisplayName()
			authorID = m.Author.ID
		}
		out = append(out, platform.Incoming{
			ID: m.ID, Author: author, AuthorID: authorID,
			Content: m.Content, At: m.Timestamp,
		})
	}
	return out, nil
}

// ── approval prompter ────────────────────────────────────────────────────────

// Prompter presents approval requests as reaction embeds.
type DiscordPrompter struct {
	f *Discord
}

// NewPrompter returns the Discord approval prompter.
func (f *Discord) NewPrompter() approvals.Prompter { return &DiscordPrompter{f: f} }

func (p *DiscordPrompter) Name() string { return "discord" }

func (p *DiscordPrompter) Prompt(ctx context.Context, req *approvals.Request, timeout time.Duration) {
	// Only prompt on Discord for turns that came from Discord.
	platformName, id, ok := splitKey(req.SessionKey)
	if !ok || platformName != "discord" {
		return
	}
	embed := &discordgo.MessageEmbed{
		Title:       "⚠️ Approval required",
		Description: "```\n" + truncateStr(req.Summary, 1000) + "\n```",
		Color:       0xE67E22,
		Footer: &discordgo.MessageEmbedFooter{
			Text: fmt.Sprintf("React ✅ / ❌ here (%ds), or approve from the panel", int(timeout.Seconds())),
		},
	}
	msg, err := p.f.dg.ChannelMessageSendEmbed(id, embed)
	if err != nil {
		log.Printf("[discord] approval prompt failed: %v", err)
		return
	}
	_ = p.f.dg.MessageReactionAdd(msg.ChannelID, msg.ID, "✅")
	_ = p.f.dg.MessageReactionAdd(msg.ChannelID, msg.ID, "❌")

	p.f.promptMu.Lock()
	p.f.promptMsg[req.ID] = msg.ID
	p.f.promptMu.Unlock()

	// Reflect the decision on the embed once it arrives.
	sub := p.f.bus.Subscribe(8)
	go func() {
		defer sub.Cancel()
		deadline := time.After(timeout + 5*time.Second)
		for {
			select {
			case <-deadline:
				return
			case ev := <-sub.C():
				if ev.Type != bus.ApprovalResolved {
					continue
				}
				if evID, _ := ev.Data["id"].(string); evID != req.ID {
					continue
				}
				decision, _ := ev.Data["decision"].(string)
				p.f.promptMu.Lock()
				msgID, ok := p.f.promptMsg[req.ID]
				delete(p.f.promptMsg, req.ID)
				p.f.promptMu.Unlock()
				if !ok || msgID != msg.ID {
					return
				}
				done := &discordgo.MessageEmbed{
					Title:       decisionTitle(decision),
					Description: "```\n" + truncateStr(req.Summary, 1000) + "\n```",
					Color:       decisionColor(decision),
				}
				_, _ = p.f.dg.ChannelMessageEditEmbed(id, msg.ID, done)
				return
			}
		}
	}()
}

// onReaction routes ✅/❌ on approval embeds to the manager.
func (f *Discord) onReaction(_ *discordgo.Session, r *discordgo.MessageReactionAdd) {
	if r.UserID == f.dg.State.User.ID {
		return
	}
	f.promptMu.Lock()
	approvalID := ""
	for id, msgID := range f.promptMsg {
		if msgID == r.MessageID {
			approvalID = id
			break
		}
	}
	f.promptMu.Unlock()
	if approvalID == "" {
		return
	}
	switch r.MessageReaction.Emoji.Name {
	case "✅":
		f.router.Agent.Approvals.Decide(approvalID, true, "discord")
	case "❌":
		f.router.Agent.Approvals.Decide(approvalID, false, "discord")
	}
}

func decisionTitle(decision string) string {
	switch decision {
	case approvals.Approved:
		return "✅ Approved"
	case approvals.Denied:
		return "❌ Denied"
	default:
		return "⏱️ Timed out — cancelled"
	}
}

func decisionColor(decision string) int {
	switch decision {
	case approvals.Approved:
		return 0x2ECC71
	case approvals.Denied:
		return 0xE74C3C
	default:
		return 0x95A5A6
	}
}

func truncateStr(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

func splitKey(key string) (platformName, id string, ok bool) {
	platformName, id, found := strings.Cut(key, ":")
	return platformName, id, found
}
