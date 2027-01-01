package messaging

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/llm"
)

// Per-provider circuit breaker (plan §9). A provider that keeps failing is
// paused for a short cooldown, so fallback moves on at once instead of
// waiting out another timeout on every request. After the cooldown one trial
// call goes through: success closes the breaker, failure reopens it.
//
// Only outage-shaped failures count: transport errors, 5xx and 429. A 4xx
// such as a bad request or a rejected key says the provider is up, and a
// caller cancelling its own request says nothing about the provider.

const (
	providerBreakerThreshold = 5
	providerBreakerCooldown  = 30 * time.Second
)

// Breaker states, matching the MCP connector guard.
const (
	BreakerClosed   = "closed"
	BreakerOpen     = "open"
	BreakerHalfOpen = "half-open"
)

// ErrProviderPaused is returned (wrapped) when a provider's breaker is open.
var ErrProviderPaused = errors.New("provider paused")

// ProviderHealth is one provider's breaker state for the API and both UIs.
type ProviderHealth struct {
	Name      string    `json:"name"`
	Host      string    `json:"host,omitempty"` // endpoint host only; never the full URL
	Breaker   string    `json:"breaker"`
	Failures  int       `json:"consecutive_failures"`
	OpenUntil time.Time `json:"open_until,omitempty"`
	LastError string    `json:"last_error,omitempty"`
}

type providerState struct {
	name, host string
	failures   int
	openUntil  time.Time
	trial      bool
	lastErr    string
}

type providerBreakers struct {
	mu  sync.Mutex
	m   map[string]*providerState
	now func() time.Time
}

func newProviderBreakers(now func() time.Time) *providerBreakers {
	if now == nil {
		now = time.Now
	}
	return &providerBreakers{m: map[string]*providerState{}, now: now}
}

// breakerKey groups calls by provider and endpoint: two keys for the same
// provider share an outage, a self-hosted endpoint does not.
func breakerKey(p AIProvider) (key, host string) {
	if p.Endpoint != "" {
		if u, err := url.Parse(p.Endpoint); err == nil && u.Host != "" {
			host = u.Host
		}
	}
	return p.Name + "@" + host, host
}

func (b *providerBreakers) state(p AIProvider) *providerState {
	key, host := breakerKey(p)
	s := b.m[key]
	if s == nil {
		s = &providerState{name: p.Name, host: host}
		b.m[key] = s
	}
	return s
}

// allow reports whether a call to p may go out now. When the cooldown has
// passed it lets exactly one trial call through.
func (b *providerBreakers) allow(p AIProvider) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.state(p)
	if s.openUntil.IsZero() {
		return nil
	}
	now := b.now()
	if now.Before(s.openUntil) {
		return fmt.Errorf("messaging: %s %w after %d failures in a row; trying again in %s",
			p.Name, ErrProviderPaused, s.failures, s.openUntil.Sub(now).Round(time.Second))
	}
	if s.trial {
		return fmt.Errorf("messaging: %s %w; a trial call is in progress", p.Name, ErrProviderPaused)
	}
	s.trial = true
	return nil
}

// done records the outcome of a call that allow let through.
func (b *providerBreakers) done(ctx context.Context, p AIProvider, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.state(p)
	if err == nil {
		s.failures, s.openUntil, s.trial, s.lastErr = 0, time.Time{}, false, ""
		return
	}
	if !countsAsOutage(ctx, err) {
		// The provider answered; it is up. A trial that ends this way
		// still proves that, so close the breaker.
		if s.trial {
			s.failures, s.openUntil = 0, time.Time{}
		}
		s.trial = false
		return
	}
	s.failures++
	s.lastErr = shortErr(err)
	if s.trial || s.failures >= providerBreakerThreshold {
		s.openUntil = b.now().Add(providerBreakerCooldown)
		slog.Warn("AI provider paused after repeated failures", "provider", s.name, "host", s.host,
			"failures", s.failures, "retry_in", providerBreakerCooldown)
	}
	s.trial = false
}

func (b *providerBreakers) status() []ProviderHealth {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	out := make([]ProviderHealth, 0, len(b.m))
	for _, s := range b.m {
		h := ProviderHealth{Name: s.name, Host: s.host, Breaker: BreakerClosed, Failures: s.failures, LastError: s.lastErr}
		switch {
		case !s.openUntil.IsZero() && now.Before(s.openUntil):
			h.Breaker, h.OpenUntil = BreakerOpen, s.openUntil
		case !s.openUntil.IsZero():
			h.Breaker = BreakerHalfOpen
		}
		out = append(out, h)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Host < out[j].Host
	})
	return out
}

var statusRE = regexp.MustCompile(`status (\d{3})`)

// countsAsOutage reports whether err says the provider is unavailable.
func countsAsOutage(ctx context.Context, err error) bool {
	if errors.Is(err, ErrProviderPaused) {
		return false
	}
	if ctx.Err() != nil {
		return false // the caller gave up, not the provider
	}
	if m := statusRE.FindStringSubmatch(err.Error()); m != nil {
		code, _ := strconv.Atoi(m[1])
		return code == 429 || code >= 500
	}
	return true // transport error, timeout, broken stream
}

// shortErr keeps the start of an error for display. Provider error bodies can
// be long; they never contain the key, which travels only in headers.
func shortErr(err error) string {
	s := llm.RecordableError(err).Error() // no provider message (R11-8)
	if len(s) > 160 {
		s = s[:160] + "…"
	}
	return s
}

// guarded runs one provider call under its breaker.
func (g *AIGateway) guarded(ctx context.Context, p AIProvider, call func() (string, int, error)) (string, int, error) {
	type out struct {
		text   string
		tokens int
	}
	r, err := guardedCall(ctx, g, p, func() (out, error) {
		t, n, err := call()
		return out{t, n}, err
	})
	return r.text, r.tokens, err
}

// guardedCall is guarded for any result type (the tool-calling path).
func guardedCall[T any](ctx context.Context, g *AIGateway, p AIProvider, call func() (T, error)) (T, error) {
	if g.breakers == nil { // a gateway built without NewAIGateway (tests)
		return call()
	}
	if err := g.breakers.allow(p); err != nil {
		var zero T
		return zero, err
	}
	res, err := call()
	g.breakers.done(ctx, p, err)
	return res, err
}

// ProviderHealth returns each provider's breaker state, for providers that
// have been called since the server started.
func (g *AIGateway) ProviderHealth() []ProviderHealth {
	if g.breakers == nil {
		return []ProviderHealth{}
	}
	return g.breakers.status()
}
