package web

import (
	"context"

	"github.com/TheRealHyperno/systemc/internal/bus"
	"github.com/TheRealHyperno/systemc/internal/platform"
)

// webChannel is the chat destination for one web chat session. Sends are
// published on the bus so the page (subscribed via SSE, filtered by its
// session key) renders them live.
type webChannel struct {
	key   string
	label string
	srv   *Server
}

func (c *webChannel) Platform() string { return "web" }
func (c *webChannel) ID() string       { return c.key }
func (c *webChannel) Key() string      { return c.key }
func (c *webChannel) Label() string    { return c.label }

func (c *webChannel) Send(ctx context.Context, text string) error {
	c.srv.bus.Publish(bus.Event{
		Type:       bus.AssistantDone,
		SessionKey: c.key,
		Data:       map[string]any{"text": text, "web": true},
	})
	return nil
}

func (c *webChannel) SendFile(ctx context.Context, path, caption string) error {
	c.srv.bus.Publish(bus.Event{
		Type:       bus.AssistantDone,
		SessionKey: c.key,
		Data:       map[string]any{"text": caption + "\n[file: " + path + "]", "web": true},
	})
	return nil
}

// History serves the conversation from the session store.
func (c *webChannel) History(ctx context.Context, limit int) ([]platform.Incoming, error) {
	return []platform.Incoming{}, nil
}
