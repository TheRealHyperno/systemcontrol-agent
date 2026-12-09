package llm

import (
	"fmt"
	"sync"
	"time"
)

// Cooldowns: how long a key is skipped after failing with a given status.
var cooldowns = map[int]time.Duration{
	429: 15 * time.Minute, // usage / rate limit
	402: 60 * time.Minute, // out of credits
	401: 24 * time.Hour,   // key rejected
	403: 24 * time.Hour,
}

var cooldownReasons = map[int]string{
	429: "hit its usage limit (429)",
	402: "has no usage left (402)",
	401: "was rejected (401)",
	403: "was rejected (403)",
}

// KeyNotice is a human-readable key-pool event for the chat and activity feed.
type KeyNotice struct {
	Text string
	At   time.Time
}

// KeyPool is a priority-ordered API key rotation with cooldowns. The first
// key that is not cooling down is used; a key that fails with 402/429/401/403
// is parked while the next takes over. Safe for concurrent use.
type KeyPool struct {
	kind string // provider label for notices, e.g. "ollama", "nvidia nim"

	mu      sync.Mutex
	keys    []string
	until   map[int]time.Time
	notices []KeyNotice
}

// NewKeyPool builds a pool; kind only affects notice wording.
func NewKeyPool(kind string, keys []string) *KeyPool {
	return &KeyPool{
		kind:  kind,
		keys:  append([]string(nil), keys...),
		until: map[int]time.Time{},
	}
}

// Acquire returns the index and key to use, or an error when every key is
// cooling down (with per-key wait times).
func (p *KeyPool) Acquire() (int, string, error) {
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, k := range p.keys {
		if until, ok := p.until[i]; !ok || !until.After(now) {
			return i, k, nil
		}
	}
	msg := fmt.Sprintf("all %d %s API keys are cooling down; retry later", len(p.keys), p.kind)
	return 0, "", &HTTPError{Code: 429, Detail: msg}
}

// MarkOK clears any cooldown on the key.
func (p *KeyPool) MarkOK(idx int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.until, idx)
}

// MarkBad parks a key for the status-appropriate cooldown and records a
// notice naming the next usable key.
func (p *KeyPool) MarkBad(idx int, code int) {
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	if until, ok := p.until[idx]; ok && until.After(now) {
		return // another caller already parked this key
	}
	cool := cooldowns[code]
	if cool == 0 {
		cool = 15 * time.Minute
	}
	p.until[idx] = now.Add(cool)

	reason := cooldownReasons[code]
	if reason == "" {
		reason = fmt.Sprintf("failed (HTTP %d)", code)
	}
	next := -1
	for i := range p.keys {
		if i == idx {
			continue
		}
		if until, ok := p.until[i]; !ok || !until.After(now) {
			next = i
			break
		}
	}
	var text string
	if next >= 0 {
		text = fmt.Sprintf("🔑 %s API key #%d (%s) %s — switching to key #%d (%s).",
			p.kind, idx+1, mask(p.keys[idx]), reason, next+1, mask(p.keys[next]))
	} else {
		text = fmt.Sprintf("🔑 %s API key #%d (%s) %s. No other keys available.",
			p.kind, idx+1, mask(p.keys[idx]), reason)
	}
	p.notices = append(p.notices, KeyNotice{Text: text, At: now})
}

// DrainNotices returns and clears pending notices.
func (p *KeyPool) DrainNotices() []KeyNotice {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := p.notices
	p.notices = nil
	return out
}

// Exhausted explains why no key is usable right now.
func (p *KeyPool) Exhausted() string {
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	parts := []string{}
	for i, k := range p.keys {
		if until, ok := p.until[i]; ok && until.After(now) {
			mins := int(time.Until(until).Minutes())
			if mins < 1 {
				mins = 1
			}
			parts = append(parts, fmt.Sprintf("#%d (%s) retry in ~%d min", i+1, mask(k), mins))
		}
	}
	if len(parts) == 0 {
		return fmt.Sprintf("no %s API keys are configured", p.kind)
	}
	return fmt.Sprintf("all %d %s API keys are unavailable: %s", len(p.keys), p.kind, joinSemicolons(parts))
}

func mask(key string) string {
	if len(key) > 4 {
		return "…" + key[len(key)-4:]
	}
	return "…"
}

func joinSemicolons(parts []string) string {
	out := ""
	for i, s := range parts {
		if i > 0 {
			out += "; "
		}
		out += s
	}
	return out
}
