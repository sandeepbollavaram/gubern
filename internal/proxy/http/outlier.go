package proxyhttp

// Backend health for HTTP routes (Track P.4): passive outlier ejection with a
// circuit breaker per backend, plus optional active health checks.
//
// Passive: every request outcome is recorded. A backend that fails
// consecutiveFailures times in a row (transport error or 5xx) is ejected for
// baseEjection, doubling on each repeat ejection up to maxEjection. When its
// time is up it is half-open: one trial request decides whether it is back or
// ejected again. At most half the backends can be ejected at once, so a wide
// failure degrades traffic instead of refusing all of it.
//
// Active: when the route has a health check, each backend is probed on its
// interval; a failed probe marks it down until a probe passes. A backend that
// is down or ejected receives no traffic (unless every backend is out, in
// which case traffic still goes to the least-bad ones).

import (
	"context"
	"net/http"
	"sort"
	"sync"
	"time"
)

const (
	consecutiveFailures = 5
	baseEjection        = 30 * time.Second
	maxEjection         = 5 * time.Minute
	maxEjectedFraction  = 0.5
)

// Backend states shown in the API and the dashboard.
const (
	BackendHealthy  = "healthy"
	BackendEjected  = "ejected"   // passive: too many failures in a row
	BackendProbing  = "half-open" // ejection over; one trial request allowed
	BackendDown     = "down"      // active health check failing
	BackendDegraded = "degraded"  // recent failures, not yet ejected
)

// BackendHealth is one backend's state.
type BackendHealth struct {
	Addr         string    `json:"addr"`
	State        string    `json:"state"`
	Failures     int       `json:"consecutive_failures"`
	Ejections    int       `json:"ejections"`
	EjectedUntil time.Time `json:"ejected_until,omitempty"`
	LastError    string    `json:"last_error,omitempty"`
	CheckFailing bool      `json:"check_failing,omitempty"`
	// Traffic is this backend's measured requests over the recent window.
	Traffic Traffic `json:"traffic"`
}

type backendState struct {
	failures     int
	ejections    int
	ejectedUntil time.Time
	trial        bool // a half-open trial request is in flight
	down         bool // active check failing
	lastErr      string
	recent       samples
}

// HealthBalancer wraps a Balancer and keeps unhealthy backends out of it.
type HealthBalancer struct {
	inner    Balancer
	backends []BackendAddr
	now      func() time.Time

	mu    sync.Mutex
	state map[string]*backendState
}

// NewHealthBalancer wraps inner, which balances over backends.
func NewHealthBalancer(inner Balancer, backends []BackendAddr) *HealthBalancer {
	h := &HealthBalancer{inner: inner, backends: append([]BackendAddr(nil), backends...), now: time.Now, state: map[string]*backendState{}}
	for _, b := range backends {
		h.state[b.Addr] = &backendState{}
	}
	return h
}

// usable reports whether addr may take a request now, reserving the
// half-open trial if that is what it would be.
func (h *HealthBalancer) usable(addr string, reserve bool) bool {
	st := h.state[addr]
	if st == nil {
		return true
	}
	if st.down {
		return false
	}
	if st.ejectedUntil.IsZero() {
		return true
	}
	if h.now().Before(st.ejectedUntil) || st.trial {
		return false
	}
	if reserve {
		st.trial = true
	}
	return true
}

// outCount is how many backends are currently kept out of rotation.
func (h *HealthBalancer) outCount() int {
	n := 0
	for _, b := range h.backends {
		if !h.usable(b.Addr, false) {
			n++
		}
	}
	return n
}

// Next asks the inner balancer for a backend that is in rotation. If every
// backend is out, it still returns one (the inner balancer's choice): a
// partial outage is better served than refused.
func (h *HealthBalancer) Next(req *http.Request) (BackendAddr, error) {
	var first BackendAddr
	var firstErr error
	for i := 0; i < len(h.backends)+1; i++ {
		be, err := h.inner.Next(req)
		if err != nil {
			return BackendAddr{}, err
		}
		if i == 0 {
			first, firstErr = be, err
		}
		h.mu.Lock()
		ok := h.usable(be.Addr, true)
		h.mu.Unlock()
		if ok {
			return be, nil
		}
		// The inner balancer counted this pick (least-conn); give it back.
		h.inner.RecordResult(be.Addr, true, 0)
	}
	return first, firstErr
}

// RecordResult records a request's outcome and ejects or restores backends.
func (h *HealthBalancer) RecordResult(addr string, success bool, latency time.Duration) {
	h.inner.RecordResult(addr, success, latency)
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.state[addr]
	if st == nil {
		return
	}
	st.recent.add(sample{at: h.now(), dur: latency, ok: success})
	wasTrial := st.trial
	st.trial = false
	if success {
		st.failures, st.ejectedUntil, st.lastErr = 0, time.Time{}, ""
		if wasTrial {
			st.ejections = 0
		}
		return
	}
	st.failures++
	if wasTrial || st.failures >= consecutiveFailures {
		if !wasTrial && float64(h.outCount()+1) > maxEjectedFraction*float64(len(h.backends)) && st.ejectedUntil.IsZero() {
			// Ejecting this one would take out more than half the backends:
			// keep it in rotation, degraded, rather than overload the rest.
			return
		}
		st.ejections++
		d := baseEjection << (st.ejections - 1)
		if d > maxEjection || d <= 0 {
			d = maxEjection
		}
		st.ejectedUntil = h.now().Add(d)
	}
}

// Abandon ends a request that says nothing about its backend: the caller went
// away or gave it no time. It counts neither for nor against the backend; if
// the request was the trial after an ejection, the next one is.
func (h *HealthBalancer) Abandon(addr string) {
	h.inner.RecordResult(addr, true, 0)
	h.mu.Lock()
	defer h.mu.Unlock()
	if st := h.state[addr]; st != nil {
		st.trial = false
	}
}

// RecordError keeps a short reason for the last failure (shown in the UI).
func (h *HealthBalancer) RecordError(addr, reason string) {
	h.mu.Lock()
	if st := h.state[addr]; st != nil {
		if len(reason) > 160 {
			reason = reason[:160]
		}
		st.lastErr = reason
	}
	h.mu.Unlock()
}

// SetCheckResult records an active health check result for addr.
func (h *HealthBalancer) SetCheckResult(addr string, ok bool, reason string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.state[addr]
	if st == nil {
		return
	}
	st.down = !ok
	if !ok {
		st.lastErr = reason
	}
}

// Health returns every backend's state, in configured order.
func (h *HealthBalancer) Health() []BackendHealth {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	out := make([]BackendHealth, 0, len(h.backends))
	for _, b := range h.backends {
		st := h.state[b.Addr]
		bh := BackendHealth{Addr: b.Addr, State: BackendHealthy, Failures: st.failures, Ejections: st.ejections, LastError: st.lastErr, CheckFailing: st.down,
			Traffic: summarise(st.recent.recent(now.Add(-latencyWindow), nil), latencyWindow)}
		switch {
		case st.down:
			bh.State = BackendDown
		case !st.ejectedUntil.IsZero() && now.Before(st.ejectedUntil):
			bh.State, bh.EjectedUntil = BackendEjected, st.ejectedUntil
		case !st.ejectedUntil.IsZero():
			bh.State = BackendProbing
		case st.failures > 0:
			bh.State = BackendDegraded
		}
		out = append(out, bh)
	}
	return out
}

// Traffic summarises the requests to all backends over the recent window
// (percentiles over every request, not an average of the backends').
func (h *HealthBalancer) Traffic() Traffic {
	h.mu.Lock()
	defer h.mu.Unlock()
	since := h.now().Add(-latencyWindow)
	var all []sample
	for _, b := range h.backends {
		if st := h.state[b.Addr]; st != nil {
			all = st.recent.recent(since, all)
		}
	}
	return summarise(all, latencyWindow)
}

// HealthCheckConfig is a route's active health check.
type HealthCheckConfig struct {
	Path     string
	Interval time.Duration
	Timeout  time.Duration
}

// RunChecks probes every backend at cfg.Path on cfg.Interval until ctx ends.
// A 2xx or 3xx answer passes; anything else, or no answer, fails.
func (h *HealthBalancer) RunChecks(ctx context.Context, cfg HealthCheckConfig, client *http.Client) {
	if cfg.Path == "" {
		return
	}
	if cfg.Interval <= 0 {
		cfg.Interval = 10 * time.Second
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 3 * time.Second
	}
	if client == nil {
		client = &http.Client{Timeout: cfg.Timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	addrs := make([]string, 0, len(h.backends))
	for _, b := range h.backends {
		addrs = append(addrs, b.Addr)
	}
	sort.Strings(addrs)
	// Backends are probed in parallel: one slow or unreachable backend must
	// not delay the checks of the others.
	probeOne := func(addr string) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+cfg.Path, nil)
		if err != nil {
			return
		}
		resp, err := client.Do(req)
		if err != nil {
			if ctx.Err() == nil {
				h.SetCheckResult(addr, false, "health check: "+err.Error())
			}
			return
		}
		_ = resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 400 {
			h.SetCheckResult(addr, true, "")
		} else {
			h.SetCheckResult(addr, false, "health check: status "+resp.Status)
		}
	}
	var inflight sync.Map // addr -> struct{}: skip a backend whose last probe is still running
	probe := func() {
		for _, addr := range addrs {
			if _, busy := inflight.LoadOrStore(addr, struct{}{}); busy {
				continue
			}
			go func(addr string) {
				defer inflight.Delete(addr)
				probeOne(addr)
			}(addr)
		}
	}
	probe()
	t := time.NewTicker(cfg.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			probe()
		}
	}
}
