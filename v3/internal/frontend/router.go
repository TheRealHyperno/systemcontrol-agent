// Package frontend contains the chat frontends (Discord, Stoat, CLI, web)
// and the router that hands incoming messages to the engine.
package frontend

import (
	"context"
	"log"
	"time"

	"github.com/TheRealHyperno/systemc/internal/bus"
	"github.com/TheRealHyperno/systemc/internal/engine"
	"github.com/TheRealHyperno/systemc/internal/platform"
)

// Router delivers incoming messages to the engine exactly once per message.
type Router struct {
	Agent *engine.Agent
	Bus   *bus.Bus
	seen  map[string]time.Time
}

// NewRouter creates a router with deduplication state.
func NewRouter(agent *engine.Agent, eventBus *bus.Bus) *Router {
	return &Router{Agent: agent, Bus: eventBus, seen: map[string]time.Time{}}
}

// Handle delivers one incoming message. Duplicate message ids (platform
// redeliveries) are dropped. Blocks until the turn finishes; frontends run
// it in their own goroutine.
func (r *Router) Handle(ctx context.Context, ch platform.Channel, msg platform.Incoming) {
	if msg.ID != "" {
		if _, dup := r.seen[msg.ID]; dup {
			return
		}
		r.seen[msg.ID] = time.Now()
		if len(r.seen) > 4096 {
			r.prune()
		}
	}
	final, err := r.Agent.RunTurn(ctx, engine.TurnRequest{Channel: ch, Msg: msg})
	if err != nil && final == "" {
		log.Printf("[router] %s: turn failed: %v", ch.Key(), err)
	}
}

// prune keeps the dedup map bounded: drop entries older than an hour.
func (r *Router) prune() {
	cutoff := time.Now().Add(-time.Hour)
	for id, at := range r.seen {
		if at.Before(cutoff) {
			delete(r.seen, id)
		}
	}
}

// chunk splits text for platforms with message length limits.
func chunk(text string, size int) []string {
	if len(text) <= size {
		return []string{text}
	}
	var out []string
	for len(text) > size {
		cut := size
		// Prefer breaking at a newline or space near the limit.
		if idx := lastAny(text[:size], []rune{'\n', ' '}); idx > size/2 {
			cut = idx + 1
		}
		out = append(out, text[:cut])
		text = text[cut:]
	}
	if len(text) > 0 {
		out = append(out, text)
	}
	return out
}

func lastAny(s string, of []rune) int {
	runes := []rune(s)
	for i := len(runes) - 1; i >= 0; i-- {
		for _, r := range of {
			if runes[i] == r {
				return i
			}
		}
	}
	return -1
}
