package approvals

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/TheRealHyperno/systemc/internal/bus"
	"github.com/TheRealHyperno/systemc/internal/config"
	"github.com/TheRealHyperno/systemc/internal/session"
)

// Decision values for a request.
const (
	Approved = "approved"
	Denied   = "denied"
	Timeout  = "timeout"
)

// Request is one pending approval.
type Request struct {
	ID         string    `json:"id"`
	Tool       string    `json:"tool"`
	Summary    string    `json:"summary"` // one human-readable line (the command, the path+action)
	Detail     string    `json:"detail"`  // longer body (code, path contents)
	Risk       string    `json:"risk"`    // low | medium | high
	SessionKey string    `json:"session_key"`
	CreatedAt  time.Time `json:"created_at"`

	mu       sync.Mutex
	decision string
	decided  chan struct{}
	source   string
}

// Decision returns the final decision, blocking until it exists.
func (r *Request) Decision() string {
	<-r.decided
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.decision
}

// DecidedBy reports which surface decided it.
func (r *Request) DecidedBy() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.source
}

// Prompter is one surface that can present an approval to a human: a
// Discord embed with reactions, a Stoat yes/no message, the web panel, the
// TUI. Implementations should Prompt asynchronously (they run in their own
// goroutine) and call Manager.Decide with the answer.
type Prompter interface {
	Name() string
	Prompt(ctx context.Context, req *Request, timeout time.Duration)
}

// Manager owns the approval flow.
type Manager struct {
	cfg   config.Approvals
	store *session.Store // audit log
	bus   *bus.Bus
	class *Classifier
	gen   counter

	mu        sync.Mutex
	pending   map[string]*Request
	prompters []Prompter
}

type counter struct {
	mu sync.Mutex
	n  uint64
}

func (c *counter) next() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
	now := time.Now()
	return fmt.Sprintf("%s-%04d", now.Format("150405"), c.n)
}

// NewManager builds the manager.
func NewManager(cfg config.Approvals, store *session.Store, eventBus *bus.Bus, class *Classifier) *Manager {
	if cfg.TimeoutSeconds < 5 {
		cfg.TimeoutSeconds = 60
	}
	return &Manager{
		cfg:     cfg,
		store:   store,
		bus:     eventBus,
		class:   class,
		pending: map[string]*Request{},
	}
}

// AddPrompter registers a surface. Later registrations decide later; the
// first decision of any surface wins.
func (m *Manager) AddPrompter(p Prompter) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.prompters = append(m.prompters, p)
}

// Mode reports the configured mode (ask / approve_all / deny_all).
func (m *Manager) Mode() string { return m.cfg.Mode }

// PolicyFor resolves the per-tool policy override, or "" when none.
func (m *Manager) PolicyFor(tool string) string {
	return m.cfg.Policies[tool]
}

// Request asks the owner to approve an action.
//
//	cfg   per-tool policy override; "" = the tool's own default policy
//	tool  tool name, for the audit log and policy lookup
//
// Returns the decision ("approved" | "denied" | "timeout").
// In approve_all mode everything passes; deny_all refuses everything;
// policy "allow" passes and "deny" refuses without prompting.
func (m *Manager) Request(ctx context.Context, policy, tool, summary, detail, risk, sessionKey string) string {
	switch m.cfg.Mode {
	case "approve_all":
		return Approved
	case "deny_all":
		return Denied
	}
	switch policy {
	case "allow":
		return Approved
	case "deny":
		return Denied
	}

	req := &Request{
		ID:         m.gen.next(),
		Tool:       tool,
		Summary:    summary,
		Detail:     detail,
		Risk:       risk,
		SessionKey: sessionKey,
		CreatedAt:  time.Now(),
		decided:    make(chan struct{}),
	}

	timeout := time.Duration(m.cfg.TimeoutSeconds) * time.Second

	m.mu.Lock()
	m.pending[req.ID] = req
	prompters := append([]Prompter(nil), m.prompters...)
	m.mu.Unlock()

	if m.bus != nil {
		m.bus.Publish(bus.Event{
			Type:       bus.ApprovalRequested,
			SessionKey: sessionKey,
			Data: map[string]any{
				"id": req.ID, "tool": req.Tool, "summary": req.Summary,
				"detail": req.Detail, "risk": req.Risk,
				"timeout_seconds": int(timeout.Seconds()),
			},
		})
	}
	for _, p := range prompters {
		go p.Prompt(ctx, req, timeout)
	}

	decision := Timeout
	select {
	case <-req.decided:
		decision = req.Decision()
	case <-time.After(timeout):
	case <-ctx.Done():
		decision = Denied // the turn was cancelled; deny so nothing lingers
	}

	m.mu.Lock()
	delete(m.pending, req.ID)
	m.mu.Unlock()

	m.audit(req, decision)
	if m.bus != nil {
		m.bus.Publish(bus.Event{
			Type:       bus.ApprovalResolved,
			SessionKey: sessionKey,
			Data: map[string]any{
				"id": req.ID, "tool": req.Tool, "summary": req.Summary,
				"decision": decision, "decided_by": req.DecidedBy(),
			},
		})
	}
	return decision
}

// Decide records a decision from a named surface. The first decision wins;
// later calls are no-ops. Safe to call from any goroutine.
func (m *Manager) Decide(id string, approved bool, source string) bool {
	m.mu.Lock()
	req, ok := m.pending[id]
	m.mu.Unlock()
	if !ok {
		return false
	}
	req.mu.Lock()
	defer req.mu.Unlock()
	if req.decision != "" {
		return false
	}
	if approved {
		req.decision = Approved
	} else {
		req.decision = Denied
	}
	req.source = source
	close(req.decided)
	return true
}

// Pending lists pending requests (for the web panel / TUI).
func (m *Manager) Pending() []*Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*Request, 0, len(m.pending))
	for _, r := range m.pending {
		out = append(out, r)
	}
	return out
}

// audit writes the decision to the SQLite audit log. Best-effort.
func (m *Manager) audit(req *Request, decision string) {
	if m.store == nil {
		return
	}
	_, _ = m.store.DB().Exec(
		`INSERT INTO approval_log(id, tool, summary, decision, source, created_at, decided_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		req.ID, req.Tool, req.Summary, decision, req.DecidedBy(),
		req.CreatedAt.Unix(), time.Now().Unix())
}
