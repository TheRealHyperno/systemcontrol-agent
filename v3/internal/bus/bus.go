// Package bus is the process-wide event stream. The engine publishes what it
// does (turns, tool calls, approvals, notices); every surface subscribes:
// the web UI streams it over SSE, the TUI polls it through the API, the
// updater of logs tails it.
package bus

import (
	"sync"
	"time"
)

// Event types published by the engine and frontends.
const (
	TurnStarted       = "turn_started"
	AssistantDelta    = "assistant_delta"
	AssistantDone     = "assistant_done"
	ToolStarted       = "tool_started"
	ToolFinished      = "tool_finished"
	ApprovalRequested = "approval_requested"
	ApprovalResolved  = "approval_resolved"
	ApprovalNotice    = "approval_notice" // e.g. cooldown notice text posted to a channel
	KeyNotice         = "key_notice"
	RateLimited       = "rate_limited"
	SubagentUpdate    = "subagent_update"
	TurnFinished      = "turn_finished"
	TurnFailed        = "turn_failed"
	SessionReset      = "session_reset"
	PlatformUp        = "platform_up"
	PlatformDown      = "platform_down"
	Log               = "log"
)

// Event is one thing that happened.
type Event struct {
	Type       string         `json:"type"`
	SessionKey string         `json:"session_key,omitempty"`
	TurnID     string         `json:"turn_id,omitempty"`
	Data       map[string]any `json:"data,omitempty"`
	At         time.Time      `json:"at"`
}

// Subscription receives events until Cancelled. Events are delivered to
// each subscriber's own channel; a slow subscriber drops old events rather
// than blocking the engine (bounded buffer, oldest-first eviction).
type Subscription struct {
	ID     uint64
	ch     chan Event
	cancel func()
}

// C returns the receive channel.
func (s *Subscription) C() <-chan Event { return s.ch }

// Cancel stops the subscription.
func (s *Subscription) Cancel() { s.cancel() }

// Bus fans events out to subscribers and keeps a small history ring for
// late-joining UIs ("what happened while I was away").
type Bus struct {
	mu     sync.Mutex
	nextID uint64
	subs   map[uint64]*Subscription
	ring   []Event
}

// RingSize is how many past events new subscribers see immediately.
const RingSize = 256

// New creates a bus.
func New() *Bus {
	return &Bus{subs: map[uint64]*Subscription{}, ring: make([]Event, 0, RingSize)}
}

// Publish fans one event out. Never blocks the publisher.
func (b *Bus) Publish(ev Event) {
	if ev.At.IsZero() {
		ev.At = time.Now()
	}
	b.mu.Lock()
	b.ring = append(b.ring, ev)
	if len(b.ring) > RingSize {
		b.ring = b.ring[len(b.ring)-RingSize:]
	}
	for _, sub := range b.subs {
		select {
		case sub.ch <- ev:
		default:
			// Subscriber is slow: drop the oldest buffered event.
			select {
			case <-sub.ch:
			default:
			}
			select {
			case sub.ch <- ev:
			default:
			}
		}
	}
	b.mu.Unlock()
}

// Subscribe registers a listener with a bounded buffer. The returned
// subscription starts with the recent history ring so a UI opening mid-turn
// still sees the turn start.
func (b *Bus) Subscribe(buffer int) *Subscription {
	if buffer < 16 {
		buffer = 16
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.nextID++
	sub := &Subscription{ID: b.nextID, ch: make(chan Event, buffer)}
	sub.cancel = func() {
		b.mu.Lock()
		delete(b.subs, sub.ID)
		b.mu.Unlock()
	}
	b.subs[sub.ID] = sub
	for _, ev := range b.ring {
		select {
		case sub.ch <- ev:
		default:
		}
	}
	return sub
}

// Recent returns up to n most recent events.
func (b *Bus) Recent(n int) []Event {
	b.mu.Lock()
	defer b.mu.Unlock()
	if n > len(b.ring) {
		n = len(b.ring)
	}
	out := make([]Event, n)
	copy(out, b.ring[len(b.ring)-n:])
	return out
}
