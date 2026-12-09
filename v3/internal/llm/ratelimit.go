package llm

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// RateLimiter is a process-local request budget for model calls.
//
// Semantics:
//   - Requests are counted in fixed 60-second windows, up to
//     RequestsPerMinute (0 = unlimited).
//   - The first request that would exceed the budget starts a cooldown of
//     CooldownSeconds and is refused; the window resets when the cooldown
//     ends, so a fresh budget is available afterwards.
//   - While cooling down, a caller whose remaining wait is at most
//     MaxWaitSeconds blocks (transparently waiting out a short cooldown).
//     Longer cooldowns fail fast with a RateLimitError naming the retry
//     time, so a chat turn reports "cooling down until 12:34" instead of
//     hanging for ten minutes.
//
// One limiter is shared by the main agent and every subagent, because
// parallel subagent fan-out is exactly the kind of burst that trips
// provider-side rate limits. This one stops them before the provider does.
type RateLimiter struct {
	mu            sync.Mutex
	windowStart   time.Time
	count         int
	cooldownUntil time.Time

	rpm      int           // 0 = unlimited
	cooldown time.Duration // how long to stop after the budget is exhausted
	maxWait  time.Duration // refuse (don't block) beyond this remaining wait
	notices  []KeyNotice
}

// RateLimitConfig is the assigned configuration for a RateLimiter.
type RateLimitConfig struct {
	Enabled           bool
	RequestsPerMinute int // 0 = unlimited
	CooldownSeconds   int // stop calling for this long after the budget is hit
	MaxWaitSeconds    int // wait out cooldowns up to this long, refuse beyond
}

// NewRateLimiter builds a limiter from config values (already validated).
func NewRateLimiter(cfg RateLimitConfig) *RateLimiter {
	cooldown := cfg.CooldownSeconds
	if cooldown < 5 {
		cooldown = 600
	}
	maxWait := cfg.MaxWaitSeconds
	if maxWait < 0 {
		maxWait = 30
	}
	return &RateLimiter{
		windowStart: time.Now(),
		rpm:         cfg.RequestsPerMinute,
		cooldown:    time.Duration(cooldown) * time.Second,
		maxWait:     time.Duration(maxWait) * time.Second,
	}
}

// RateLimitError reports a refused request. RetryAt is when calling may
// resume; the engine surfaces it to the chat as a human-readable message.
type RateLimitError struct {
	RequestsPerMinute int
	CooldownUntil     time.Time
}

func (e *RateLimitError) Error() string {
	return fmt.Sprintf("local rate limit reached (%d req/min) — cooling down until %s",
		e.RequestsPerMinute, e.CooldownUntil.Format("15:04:05"))
}

// StatusCode lets the error path detect it like an HTTP 429.
func (e *RateLimitError) StatusCode() int { return 429 }

// Acquire blocks until one request is allowed, the context is cancelled, or
// the applicable cooldown exceeds MaxWait (then it returns *RateLimitError).
// A request that trips the budget behaves like any other during a cooldown:
// short cooldowns are waited out, long ones fail fast.
func (r *RateLimiter) Acquire(ctx context.Context) error {
	for {
		r.mu.Lock()
		now := time.Now()

		// Cooldown active?
		if r.cooldownUntil.After(now) {
			if err := r.duringCooldown(ctx, now); err != nil {
				return err
			}
			continue // cooldown passed; re-evaluate
		}

		// Roll the window.
		if now.Sub(r.windowStart) >= time.Minute {
			r.windowStart = now
			r.count = 0
		}

		if r.rpm > 0 && r.count >= r.rpm {
			// Budget exhausted: start the cooldown, announce it, and then
			// treat this request exactly like one arriving mid-cooldown.
			r.cooldownUntil = now.Add(r.cooldown)
			r.windowStart = now
			r.count = 0
			until := r.cooldownUntil
			rpm := r.rpm
			r.notices = append(r.notices, KeyNotice{
				Text: fmt.Sprintf("🚦 local rate limit reached (%d req/min) — pausing model calls until %s.",
					rpm, until.Format("15:04:05")),
				At: now,
			})
			if err := r.duringCooldown(ctx, now); err != nil {
				return err
			}
			continue
		}

		r.count++
		r.mu.Unlock()
		return nil
	}
}

// duringCooldown decides wait-vs-refuse. The mutex is HELD on entry and is
// released on every return path (caller must not unlock).
func (r *RateLimiter) duringCooldown(ctx context.Context, now time.Time) error {
	remain := r.cooldownUntil.Sub(now)
	rpm := r.rpm
	if remain > r.maxWait {
		until := r.cooldownUntil
		r.mu.Unlock()
		return &RateLimitError{RequestsPerMinute: rpm, CooldownUntil: until}
	}
	r.mu.Unlock()
	timer := time.NewTimer(remain)
	select {
	case <-ctx.Done():
		timer.Stop()
		return ctx.Err()
	case <-timer.C:
	}
	return nil
}

// Status is a snapshot for dashboards and `systemc status`.
type RateLimitStatus struct {
	Enabled           bool      `json:"enabled"`
	RequestsPerMinute int       `json:"requests_per_minute"`
	UsedThisWindow    int       `json:"used_this_window"`
	WindowResetAt     time.Time `json:"window_reset_at"`
	CooldownUntil     time.Time `json:"cooldown_until"`
}

// Status reports the current limiter state.
func (r *RateLimiter) Status() RateLimitStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	st := RateLimitStatus{
		Enabled:           r.rpm > 0,
		RequestsPerMinute: r.rpm,
		UsedThisWindow:    r.count,
		WindowResetAt:     r.windowStart.Add(time.Minute),
		CooldownUntil:     r.cooldownUntil,
	}
	if r.cooldownUntil.After(now) {
		st.UsedThisWindow = 0
	}
	return st
}

// DrainNotices returns and clears cooldown-activation notices.
func (r *RateLimiter) DrainNotices() []KeyNotice {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.notices
	r.notices = nil
	return out
}
