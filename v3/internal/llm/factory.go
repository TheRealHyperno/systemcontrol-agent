package llm

import (
	"context"
	"fmt"
	"strings"

	"github.com/TheRealHyperno/systemc/internal/config"
)

// Build creates the provider selected by cfg plus the shared local rate
// limiter. The limiter is returned so the engine can hand the same instance
// to subagent providers (fan-out bursts hit the same budget).
func Build(cfg *config.Config) (Provider, *RateLimiter, error) {
	rlCfg := cfg.Providers.RateLimit
	var rate *RateLimiter
	if rlCfg.Enabled && rlCfg.RequestsPerMinute > 0 {
		rate = NewRateLimiter(RateLimitConfig{
			Enabled:           true,
			RequestsPerMinute: rlCfg.RequestsPerMinute,
			CooldownSeconds:   rlCfg.CooldownSeconds,
			MaxWaitSeconds:    rlCfg.MaxWaitSeconds,
		})
	}

	switch cfg.ActiveProvider() {
	case "anthropic":
		p := cfg.Providers.Anthropic
		return NewAnthropic(p.Model, p.APIKey, p.MaxToks, rate), rate, nil
	case "nim":
		p := cfg.Providers.NIM
		return NewOpenAICompatible("nvidia nim", p.Model, p.Host, p.APIKeys, p.MaxToks, rate), rate, nil
	case "openai":
		p := cfg.Providers.OpenAI
		model := p.Model
		if model == "" {
			return nil, rate, fmt.Errorf("providers.openai.model is not set")
		}
		maxToks := p.MaxToks
		if maxToks < 256 {
			maxToks = 4096
		}
		return NewOpenAICompatible("openai", model, p.Host, []string{p.APIKey}, maxToks, rate), rate, nil
	case "ollama":
		o := cfg.Providers.Ollama
		host := o.Host
		if host == "" {
			if o.IsCloud() {
				host = "https://ollama.com"
			} else {
				host = "http://localhost:11434"
			}
		}
		// Cloud mode uses plain model ids; a "-cloud"/":cloud" suffix written
		// for local cloud pulls is stripped.
		model := o.Model
		for _, suffix := range []string{"-cloud", ":cloud"} {
			model = strings.TrimSuffix(model, suffix)
		}
		return NewOllama(model, host, o.APIKeys, rate), rate, nil
	default:
		return nil, rate, fmt.Errorf("unknown provider %q", cfg.ActiveProvider())
	}
}

// BuildSub creates a provider for subagents, sharing the main limiter so
// parallel subagents draw from the same local budget.
func BuildSub(cfg *config.Config, model string, rate *RateLimiter) (Provider, error) {
	switch cfg.ActiveProvider() {
	case "anthropic":
		p := cfg.Providers.Anthropic
		return NewAnthropic(model, p.APIKey, p.MaxToks, rate), nil
	case "nim":
		p := cfg.Providers.NIM
		return NewOpenAICompatible("nvidia nim", model, p.Host, p.APIKeys, p.MaxToks, rate), nil
	case "openai":
		p := cfg.Providers.OpenAI
		maxToks := p.MaxToks
		if maxToks < 256 {
			maxToks = 4096
		}
		return NewOpenAICompatible("openai", model, p.Host, []string{p.APIKey}, maxToks, rate), nil
	default:
		o := cfg.Providers.Ollama
		host := o.Host
		if host == "" {
			if o.IsCloud() {
				host = "https://ollama.com"
			} else {
				host = "http://localhost:11434"
			}
		}
		return NewOllama(model, host, o.APIKeys, rate), nil
	}
}

// Noticer is implemented by providers that queue human-readable notices
// (key switches, local rate-limit cooldowns) for the chat and activity feed.
type Noticer interface {
	Notices() []KeyNotice
}

// RateReporter is implemented by providers that share the process rate limiter.
type RateReporter interface {
	RateStatus() *RateLimitStatus
}

// DrainNotices pulls notices from any provider that has them.
func DrainNotices(p Provider) []KeyNotice {
	if n, ok := p.(Noticer); ok {
		return n.Notices()
	}
	return nil
}

// Compile-time interface checks.
var (
	_ Noticer         = (*OpenAICompatible)(nil)
	_ Noticer         = (*Ollama)(nil)
	_ Noticer         = (*Anthropic)(nil)
	_ RateReporter    = (*OpenAICompatible)(nil)
	_ RateReporter    = (*Ollama)(nil)
	_ RateReporter    = (*Anthropic)(nil)
	_ Provider        = (*OpenAICompatible)(nil)
	_ Provider        = (*Ollama)(nil)
	_ Provider        = (*Anthropic)(nil)
	_ context.Context // imported for method signatures
)
