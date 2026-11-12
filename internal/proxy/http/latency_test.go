package proxyhttp

import (
	"testing"
	"time"
)

func rr(t *testing.T, addrs ...string) (Balancer, []BackendAddr) {
	t.Helper()
	var b []BackendAddr
	for _, a := range addrs {
		b = append(b, BackendAddr{Addr: a})
	}
	inner, err := NewRoundRobinBalancer(b)
	if err != nil {
		t.Fatal(err)
	}
	return inner, b
}

func TestTraffic_PercentilesAndCountsFromRecordedRequests(t *testing.T) {
	now := time.Unix(10_000, 0)
	h := NewHealthBalancer(rr(t, "a", "b"))
	h.now = func() time.Time { return now }

	if tr := h.Traffic(); tr.Requests != 0 || tr.P50 != 0 || tr.P95 != 0 {
		t.Fatalf("no requests yet, got %+v", tr)
	}
	// a: 1..100 ms, all fine. b: two failures with no response.
	for i := 1; i <= 100; i++ {
		h.RecordResult("a", true, time.Duration(i)*time.Millisecond)
	}
	h.RecordResult("b", false, 0)
	h.RecordResult("b", false, 0)

	tr := h.Traffic()
	if tr.Requests != 102 || tr.Errors != 2 {
		t.Errorf("counts = %d/%d, want 102 requests, 2 errors", tr.Requests, tr.Errors)
	}
	// Failed connections carry no time, so they don't drag the percentiles.
	if tr.P50 != 50*time.Millisecond || tr.P95 != 95*time.Millisecond {
		t.Errorf("p50/p95 = %v/%v, want 50ms/95ms", tr.P50, tr.P95)
	}
	var b BackendHealth
	for _, x := range h.Health() {
		if x.Addr == "b" {
			b = x
		}
	}
	if b.Traffic.Requests != 2 || b.Traffic.Errors != 2 || b.Traffic.P95 != 0 {
		t.Errorf("backend b traffic = %+v", b.Traffic)
	}

	// Requests older than the window drop out.
	now = now.Add(latencyWindow + time.Second)
	if tr := h.Traffic(); tr.Requests != 0 {
		t.Errorf("after the window: %+v", tr)
	}
}

func TestTraffic_KeepsOnlyTheLatestSamples(t *testing.T) {
	now := time.Unix(10_000, 0)
	h := NewHealthBalancer(rr(t, "a"))
	h.now = func() time.Time { return now }
	for i := 0; i < latencySamples; i++ {
		h.RecordResult("a", true, time.Second)
	}
	for i := 0; i < latencySamples; i++ {
		h.RecordResult("a", true, time.Millisecond)
	}
	if tr := h.Traffic(); tr.Requests != latencySamples || tr.P95 != time.Millisecond {
		t.Errorf("ring kept old samples: %+v", tr)
	}
}
