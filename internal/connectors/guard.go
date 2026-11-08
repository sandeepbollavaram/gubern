package connectors

import (
	"fmt"
	"sync"
	"time"
)

// Per-connector protection (plan §9: circuit breaker and rate limiting for
// MCP servers). A connector that keeps failing is paused rather than
// hammered, and no connector can be called more than its per-minute budget,
// however a run behaves.

const (
	breakerThreshold = 5                // consecutive transport failures that open the breaker
	breakerCooldown  = 30 * time.Second // how long it stays open before one trial call
	defaultPerMinute = 60
)

// Breaker states.
const (
	BreakerClosed   = "closed"
	BreakerOpen     = "open"
	BreakerHalfOpen = "half-open"
)

// GuardStatus is shown in the API and both UIs.
type GuardStatus struct {
	Breaker   string    `json:"breaker"`
	OpenUntil time.Time `json:"open_until,omitempty"`
	Failures  int       `json:"consecutive_failures"`
	PerMinute int       `json:"per_minute"`
	LastMin   int       `json:"calls_last_minute"`
}

type guard struct {
	mu        sync.Mutex
	failures  int
	openUntil time.Time
	trial     bool // a half-open trial call is in flight
	calls     []time.Time
	perMinute int
	now       func() time.Time
}

func newGuard(perMinute int) *guard {
	if perMinute <= 0 {
		perMinute = defaultPerMinute
	}
	return &guard{perMinute: perMinute, now: time.Now}
}

// allow reports whether a call may go out now, and reserves it.
func (g *guard) allow(id string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	if !g.openUntil.IsZero() {
		if now.Before(g.openUntil) {
			return fmt.Errorf("MCP connector %s is paused after %d failures in a row; trying again in %s",
				id, g.failures, g.openUntil.Sub(now).Round(time.Second))
		}
		if g.trial {
			return fmt.Errorf("MCP connector %s is paused; a trial call is in progress", id)
		}
		g.trial = true // half-open: this call is the trial
	}
	cut := now.Add(-time.Minute)
	kept := g.calls[:0]
	for _, t := range g.calls {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	g.calls = kept
	if len(g.calls) >= g.perMinute {
		g.trial = false
		return fmt.Errorf("MCP connector %s: rate limit of %d calls a minute reached", id, g.perMinute)
	}
	g.calls = append(g.calls, now)
	return nil
}

// done records a call's outcome. Only transport failures count: a tool
// that answers with an error result is working.
func (g *guard) done(transportErr error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if transportErr == nil {
		g.failures, g.openUntil, g.trial = 0, time.Time{}, false
		return
	}
	g.failures++
	if g.trial || g.failures >= breakerThreshold {
		g.openUntil = g.now().Add(breakerCooldown)
	}
	g.trial = false
}

func (g *guard) status() GuardStatus {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	st := GuardStatus{Breaker: BreakerClosed, Failures: g.failures, PerMinute: g.perMinute}
	switch {
	case !g.openUntil.IsZero() && now.Before(g.openUntil):
		st.Breaker, st.OpenUntil = BreakerOpen, g.openUntil
	case !g.openUntil.IsZero():
		st.Breaker = BreakerHalfOpen
	}
	cut := now.Add(-time.Minute)
	for _, t := range g.calls {
		if t.After(cut) {
			st.LastMin++
		}
	}
	return st
}
