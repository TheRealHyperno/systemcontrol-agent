package llm

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Budget of 3/min: the 4th request starts the cooldown and is refused.
func TestRateLimiterBudgetThenCooldown(t *testing.T) {
	rl := NewRateLimiter(RateLimitConfig{
		Enabled:           true,
		RequestsPerMinute: 3,
		CooldownSeconds:   600,
		MaxWaitSeconds:    0,
	})
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if err := rl.Acquire(ctx); err != nil {
			t.Fatalf("request %d should pass, got %v", i+1, err)
		}
	}
	err := rl.Acquire(ctx)
	var rle *RateLimitError
	if !errors.As(err, &rle) {
		t.Fatalf("4th request should be refused with RateLimitError, got %v", err)
	}
	if !rle.CooldownUntil.After(time.Now().Add(590 * time.Second)) {
		t.Fatalf("cooldown should be ~10 minutes, got %v", rle.CooldownUntil)
	}
	// Still cooling down: refused immediately (maxWait=0 → no blocking).
	start := time.Now()
	if err := rl.Acquire(ctx); err == nil {
		t.Fatal("request during cooldown should be refused")
	}
	if time.Since(start) > 100*time.Millisecond {
		t.Fatal("refusal during cooldown must be immediate, not blocking")
	}
	// The activation emitted exactly one notice.
	if n := len(rl.DrainNotices()); n != 1 {
		t.Fatalf("expected 1 cooldown notice, got %d", n)
	}
	if n := len(rl.DrainNotices()); n != 0 {
		t.Fatalf("notices should drain to empty, got %d", n)
	}
}

// A short cooldown (<= MaxWait) is waited out transparently, and a fresh
// budget is available afterwards.
func TestRateLimiterShortCooldownWaits(t *testing.T) {
	rl := NewRateLimiter(RateLimitConfig{
		Enabled:           true,
		RequestsPerMinute: 2,
		CooldownSeconds:   5,
		MaxWaitSeconds:    10,
	})
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if err := rl.Acquire(ctx); err != nil {
			t.Fatalf("request %d should pass, got %v", i+1, err)
		}
	}
	start := time.Now()
	if err := rl.Acquire(ctx); err != nil {
		t.Fatalf("short cooldown should be waited out, got %v", err)
	}
	if time.Since(start) < 4*time.Second {
		t.Fatal("acquire should have waited for the cooldown to pass")
	}
	// Fresh budget after the cooldown.
	if err := rl.Acquire(ctx); err != nil {
		t.Fatalf("fresh budget should allow the request, got %v", err)
	}
}

// A long cooldown fails fast even with a positive MaxWait.
func TestRateLimiterLongCooldownFailsFast(t *testing.T) {
	rl := NewRateLimiter(RateLimitConfig{
		Enabled:           true,
		RequestsPerMinute: 1,
		CooldownSeconds:   600,
		MaxWaitSeconds:    30,
	})
	ctx := context.Background()
	if err := rl.Acquire(ctx); err != nil {
		t.Fatalf("first request should pass, got %v", err)
	}
	start := time.Now()
	err := rl.Acquire(ctx)
	if err == nil {
		t.Fatal("long cooldown should refuse, not wait")
	}
	if time.Since(start) > time.Second {
		t.Fatal("long cooldown must fail fast")
	}
}

// Disabled / zero rpm = unlimited.
func TestRateLimiterUnlimited(t *testing.T) {
	rl := NewRateLimiter(RateLimitConfig{Enabled: false, RequestsPerMinute: 0})
	ctx := context.Background()
	for i := 0; i < 100; i++ {
		if err := rl.Acquire(ctx); err != nil {
			t.Fatalf("unlimited limiter refused request %d: %v", i+1, err)
		}
	}
}

// KeyPool: a failed key is parked and the next one takes over; the primary
// comes back after its cooldown.
func TestKeyPoolRotation(t *testing.T) {
	pool := NewKeyPool("test", []string{"keyA", "keyB"})
	idx, key, err := pool.Acquire()
	if err != nil || key != "keyA" {
		t.Fatalf("first acquire should be keyA, got idx=%d key=%s err=%v", idx, key, err)
	}
	pool.MarkBad(idx, 429)
	_, key, err = pool.Acquire()
	if err != nil || key != "keyB" {
		t.Fatalf("after parking keyA, acquire should return keyB, got %s err=%v", key, err)
	}
	notices := pool.DrainNotices()
	if len(notices) != 1 {
		t.Fatalf("expected a key-switch notice, got %d", len(notices))
	}
	pool.MarkOK(0)
	if _, key, _ = pool.Acquire(); key != "keyA" {
		t.Fatalf("MarkOK should restore keyA, got %s", key)
	}
}
