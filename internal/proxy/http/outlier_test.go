package proxyhttp

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func threeBackends() []BackendAddr {
	return []BackendAddr{{Addr: "a:1", Weight: 1}, {Addr: "b:1", Weight: 1}, {Addr: "c:1", Weight: 1}}
}

func newHB(t *testing.T, bes []BackendAddr) (*HealthBalancer, *time.Time) {
	t.Helper()
	inner, err := NewRoundRobinBalancer(bes)
	if err != nil {
		t.Fatal(err)
	}
	hb := NewHealthBalancer(inner, bes)
	now := time.Unix(1000, 0)
	hb.now = func() time.Time { return now }
	return hb, &now
}

// Five failures in a row eject a backend; it gets no traffic until its
// ejection ends, then exactly one trial request decides.
func TestHealth_EjectsAfterConsecutiveFailuresThenTrial(t *testing.T) {
	hb, now := newHB(t, threeBackends())
	for i := 0; i < consecutiveFailures; i++ {
		hb.RecordResult("b:1", false, 0)
	}
	if st := hb.Health()[1]; st.State != BackendEjected || st.Ejections != 1 {
		t.Fatalf("after %d failures: %+v", consecutiveFailures, st)
	}
	for i := 0; i < 30; i++ {
		be, _ := hb.Next(nil)
		if be.Addr == "b:1" {
			t.Fatal("an ejected backend got a request")
		}
		hb.RecordResult(be.Addr, true, 0)
	}

	*now = now.Add(baseEjection + time.Second)
	if hb.Health()[1].State != BackendProbing {
		t.Fatalf("after the ejection: %+v", hb.Health()[1])
	}
	trials := 0
	for i := 0; i < 9; i++ { // no result recorded for b yet: only one trial
		be, _ := hb.Next(nil)
		if be.Addr == "b:1" {
			trials++
		}
	}
	if trials != 1 {
		t.Fatalf("%d trial requests went to the half-open backend, want 1", trials)
	}
	hb.RecordResult("b:1", false, 0) // the trial fails: ejected again, twice as long
	st := hb.Health()[1]
	if st.State != BackendEjected || st.Ejections != 2 || st.EjectedUntil.Sub(*now) != 2*baseEjection {
		t.Fatalf("after a failed trial: %+v", st)
	}

	*now = now.Add(2*baseEjection + time.Second)
	for i := 0; i < 3; i++ {
		be, _ := hb.Next(nil)
		if be.Addr == "b:1" {
			hb.RecordResult("b:1", true, 0) // the trial succeeds
			break
		}
	}
	if st := hb.Health()[1]; st.State != BackendHealthy || st.Ejections != 0 {
		t.Fatalf("after a good trial: %+v", st)
	}
}

// A backend is never ejected if that would take out more than half of them:
// with two backends both failing, one stays in rotation (degraded).
func TestHealth_NeverEjectsMoreThanHalf(t *testing.T) {
	hb, _ := newHB(t, []BackendAddr{{Addr: "a:1", Weight: 1}, {Addr: "b:1", Weight: 1}})
	for i := 0; i < consecutiveFailures; i++ {
		hb.RecordResult("a:1", false, 0)
		hb.RecordResult("b:1", false, 0)
	}
	h := hb.Health()
	ejected := 0
	for _, b := range h {
		if b.State == BackendEjected {
			ejected++
		}
	}
	if ejected != 1 {
		t.Fatalf("%d of 2 ejected, want 1: %+v", ejected, h)
	}
	if _, err := hb.Next(nil); err != nil {
		t.Fatalf("no backend served: %v", err)
	}
}

// A single-backend route keeps its backend: there is nowhere else to send
// traffic.
func TestHealth_SingleBackendIsNotEjected(t *testing.T) {
	hb, _ := newHB(t, []BackendAddr{{Addr: "only:1", Weight: 1}})
	for i := 0; i < 3*consecutiveFailures; i++ {
		hb.RecordResult("only:1", false, 0)
	}
	if st := hb.Health()[0].State; st == BackendEjected {
		t.Fatal("the only backend was ejected")
	}
}

// An active health check marks a backend down while it fails and back up
// when it passes.
func TestHealth_ActiveCheckMarksDownAndUp(t *testing.T) {
	var healthy atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		if !healthy.Load() {
			http.Error(w, "warming up", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	bes := []BackendAddr{{Addr: addr, Weight: 1}, {Addr: "other:1", Weight: 1}}
	inner, _ := NewRoundRobinBalancer(bes)
	hb := NewHealthBalancer(inner, bes)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go hb.RunChecks(ctx, HealthCheckConfig{Path: "/healthz", Interval: 30 * time.Millisecond}, nil)

	waitState := func(want string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for hb.Health()[0].State != want {
			if time.Now().After(deadline) {
				t.Fatalf("state %q, want %q", hb.Health()[0].State, want)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	waitState(BackendDown)
	if !strings.Contains(hb.Health()[0].LastError, "503") {
		t.Errorf("reason = %q", hb.Health()[0].LastError)
	}
	for i := 0; i < 10; i++ {
		if be, _ := hb.Next(nil); be.Addr == addr {
			t.Fatal("a backend failing its health check got a request")
		}
	}
	healthy.Store(true)
	waitState(BackendHealthy)
}

// End to end through the handler: one backend refuses connections. After a
// few failures it is ejected, every request then goes to the healthy one,
// and clients never see an error (the handler retries).
func TestHandler_DeadBackendIsEjected(t *testing.T) {
	var good atomic.Int64
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		good.Add(1)
		_, _ = w.Write([]byte("ok"))
	}))
	defer ok.Close()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := l.Addr().String()
	_ = l.Close() // nothing listens there now

	h, err := NewHandler(HandlerConfig{
		Backends: []BackendAddr{{Addr: dead, Weight: 1}, {Addr: strings.TrimPrefix(ok.URL, "http://"), Weight: 1}},
		Retries:  2,
		Timeout:  2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 40; i++ {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("request %d: %d %s", i, rec.Code, rec.Body.String())
		}
	}
	st := h.BackendHealth()[0]
	if st.State != BackendEjected {
		t.Fatalf("dead backend state = %+v, want ejected", st)
	}
	if st.LastError == "" {
		t.Error("no reason recorded for the dead backend")
	}
}
