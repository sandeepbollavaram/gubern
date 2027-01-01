package connectors

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agents"
)

func TestGuard_BreakerOpensCoolsDownAndCloses(t *testing.T) {
	now := time.Unix(1000, 0)
	g := newGuard(1000)
	g.now = func() time.Time { return now }
	boom := errors.New("transport down")
	for i := 0; i < breakerThreshold; i++ {
		if err := g.allow("x"); err != nil {
			t.Fatalf("call %d refused before the breaker opened: %v", i, err)
		}
		g.done(boom)
	}
	if st := g.status(); st.Breaker != BreakerOpen || st.Failures != breakerThreshold {
		t.Fatalf("after %d failures: %+v", breakerThreshold, st)
	}
	if err := g.allow("x"); err == nil || !strings.Contains(err.Error(), "paused") {
		t.Errorf("open breaker let a call through: %v", err)
	}
	now = now.Add(breakerCooldown + time.Second)
	if g.status().Breaker != BreakerHalfOpen {
		t.Errorf("after the cooldown: %+v", g.status())
	}
	if err := g.allow("x"); err != nil {
		t.Fatalf("no trial call: %v", err)
	}
	if err := g.allow("x"); err == nil {
		t.Error("a second call went out during the trial")
	}
	g.done(boom) // the trial fails: open again
	if g.status().Breaker != BreakerOpen {
		t.Errorf("failed trial didn't reopen: %+v", g.status())
	}
	now = now.Add(breakerCooldown + time.Second)
	_ = g.allow("x")
	g.done(nil) // the trial succeeds: closed
	if st := g.status(); st.Breaker != BreakerClosed || st.Failures != 0 {
		t.Errorf("successful trial didn't close: %+v", st)
	}
}

func TestGuard_RateLimitPerMinute(t *testing.T) {
	now := time.Unix(1000, 0)
	g := newGuard(3)
	g.now = func() time.Time { return now }
	for i := 0; i < 3; i++ {
		if err := g.allow("x"); err != nil {
			t.Fatal(err)
		}
		g.done(nil)
	}
	if err := g.allow("x"); err == nil || !strings.Contains(err.Error(), "rate limit") {
		t.Errorf("4th call in a minute: %v", err)
	}
	now = now.Add(61 * time.Second)
	if err := g.allow("x"); err != nil {
		t.Errorf("after a minute: %v", err)
	}
}

// End to end: a connector whose calls keep timing out is paused, and the
// next call fails at once instead of waiting out another timeout.
func TestStdio_BreakerPausesAFailingConnector(t *testing.T) {
	m, st, al := newManager(t, nil, nil)
	m.cfg.CallTimeout = 300 * time.Millisecond
	addEnabled(t, st, stdioConnector(t, "fake"))
	if err := m.Connect(context.Background(), "fake"); err != nil {
		t.Fatal(err)
	}
	slow := toolByName(m.AgentTools(), "mcp__fake__slow").(agents.ApprovalGated)
	for i := 0; i < breakerThreshold; i++ {
		if _, err := slow.ExecuteApproved(context.Background(), map[string]any{}); err == nil {
			t.Fatalf("slow call %d didn't time out", i)
		}
	}
	if s := m.Status("fake"); s.Guard.Breaker != BreakerOpen {
		t.Fatalf("breaker = %+v", s.Guard)
	}
	start := time.Now()
	echo := toolByName(m.AgentTools(), "mcp__fake__echo").(agents.ApprovalGated)
	_, err := echo.ExecuteApproved(context.Background(), map[string]any{"text": "x"})
	if err == nil || !strings.Contains(err.Error(), "paused") || time.Since(start) > 100*time.Millisecond {
		t.Errorf("call through an open breaker: %v after %s", err, time.Since(start))
	}
	if !al.has("mcp.breaker_open:fake") {
		t.Error("breaker opening not audited")
	}
}
