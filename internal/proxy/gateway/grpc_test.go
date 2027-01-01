package proxygateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	proxyhttp "github.com/sandeepbollavaram/vortex/internal/proxy/http"
	"github.com/sandeepbollavaram/vortex/internal/security"
)

func grpcReq(t *testing.T, ct string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "http://svc/pkg.Service/Method", nil)
	req.Header.Set("Content-Type", ct)
	req.RemoteAddr = "203.0.113.5:1111"
	return req
}

func beAddr(t *testing.T, srv *httptest.Server) proxyhttp.BackendAddr {
	t.Helper()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return proxyhttp.BackendAddr{Addr: u.Host, Weight: 1}
}

// h2cServer is a backend speaking cleartext HTTP/2, as gRPC servers do.
func h2cServer(h http.Handler) *httptest.Server {
	srv := httptest.NewUnstartedServer(h)
	srv.Config.Protocols = new(http.Protocols)
	srv.Config.Protocols.SetHTTP1(true)
	srv.Config.Protocols.SetUnencryptedHTTP2(true)
	srv.Start()
	return srv
}

func TestIsGRPC_Grpc(t *testing.T) {
	if !IsGRPC(grpcReq(t, "application/grpc")) {
		t.Error("application/grpc should be detected as gRPC")
	}
}

func TestIsGRPC_GrpcProto(t *testing.T) {
	if !IsGRPC(grpcReq(t, "application/grpc+proto")) {
		t.Error("application/grpc+proto should be gRPC")
	}
}

func TestIsGRPC_GrpcWeb(t *testing.T) {
	if !IsGRPC(grpcReq(t, "application/grpc-web")) {
		t.Error("application/grpc-web should be gRPC")
	}
}

func TestIsGRPC_JSON(t *testing.T) {
	if IsGRPC(grpcReq(t, "application/json")) {
		t.Error("application/json is not gRPC")
	}
}

func TestIsGRPC_Empty(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "http://svc/", nil)
	if IsGRPC(req) {
		t.Error("empty Content-Type is not gRPC")
	}
}

func TestGRPCProxy_NoBackendsError(t *testing.T) {
	if _, err := NewGRPCProxy(GRPCProxyConfig{}); err == nil {
		t.Error("expected error with no backends")
	}
}

func TestGRPCProxy_ForwardsRequest(t *testing.T) {
	var gotCT string
	be := h2cServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCT = r.Header.Get("Content-Type")
		w.Header().Set("Content-Type", "application/grpc")
		w.WriteHeader(http.StatusOK)
	}))
	defer be.Close()

	p, err := NewGRPCProxy(GRPCProxyConfig{Backends: []proxyhttp.BackendAddr{beAddr(t, be)}})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, grpcReq(t, "application/grpc"))

	if gotCT != "application/grpc" {
		t.Errorf("backend Content-Type = %q, want application/grpc", gotCT)
	}
	if rec.Result().StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Result().StatusCode)
	}
}

func TestGRPCProxy_PreservesTrailers(t *testing.T) {
	// Backend declares trailers, then sets them after writing the body.
	be := h2cServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Trailer", "Grpc-Status, Grpc-Message")
		w.Header().Set("Content-Type", "application/grpc")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "response")
		w.Header().Set("Grpc-Status", "0")
		w.Header().Set("Grpc-Message", "OK")
	}))
	defer be.Close()

	p, _ := NewGRPCProxy(GRPCProxyConfig{Backends: []proxyhttp.BackendAddr{beAddr(t, be)}})

	// Drive through a real server so trailers are transmitted on the wire.
	front := httptest.NewServer(p)
	defer front.Close()

	req, _ := http.NewRequest(http.MethodPost, front.URL+"/pkg.Service/M", nil)
	req.Header.Set("Content-Type", "application/grpc")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.ReadAll(resp.Body) // trailers are populated after the body is read

	if got := resp.Trailer.Get("Grpc-Status"); got != "0" {
		t.Errorf("Grpc-Status trailer = %q, want 0", got)
	}
	if got := resp.Trailer.Get("Grpc-Message"); got != "OK" {
		t.Errorf("Grpc-Message trailer = %q, want OK", got)
	}
}

func TestGRPCProxy_BackendUnreachable(t *testing.T) {
	// Reserve a port with nothing listening.
	probe := h2cServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	dead := beAddr(t, probe)
	probe.Close() // now nothing is listening on dead.Addr

	p, _ := NewGRPCProxy(GRPCProxyConfig{Backends: []proxyhttp.BackendAddr{dead}})
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, grpcReq(t, "application/grpc"))

	if got := rec.Header().Get("Grpc-Status"); got != grpcStatusUnavailable {
		t.Errorf("Grpc-Status = %q, want %s (UNAVAILABLE)", got, grpcStatusUnavailable)
	}
}

// What a caller claims about its address must not reach the backend; what the
// edge worked out must.
func TestGRPCProxy_CallerCannotForgeItsAddress(t *testing.T) {
	got := make(chan http.Header, 1)
	be := h2cServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r.Header.Clone()
		w.Header().Set("Grpc-Status", "0")
	}))
	defer be.Close()
	p, err := NewGRPCProxy(GRPCProxyConfig{Backends: []proxyhttp.BackendAddr{beAddr(t, be)}})
	if err != nil {
		t.Fatal(err)
	}
	call := func(edgeIP string) http.Header {
		req := grpcReq(t, "application/grpc")
		req.RemoteAddr = "203.0.113.7:4000"
		for _, h := range []string{"X-Forwarded-For", "X-Real-IP", "Forwarded", security.ClientIPHeader, "X-Hop"} {
			req.Header.Set(h, "10.9.9.9")
		}
		req.Header.Set("Connection", "X-Hop")
		req.Header.Set("X-App", "kept")
		if edgeIP != "" {
			req = req.WithContext(security.WithClientIP(req.Context(), edgeIP))
		}
		p.ServeHTTP(httptest.NewRecorder(), req)
		return <-got
	}
	h := call("")
	for name, want := range map[string]string{"X-Forwarded-For": "203.0.113.7", "X-Real-IP": "203.0.113.7",
		"Forwarded": "", security.ClientIPHeader: "", "X-Hop": "", "X-App": "kept"} {
		if v := h.Get(name); v != want {
			t.Errorf("%s = %q, want %q", name, v, want)
		}
	}
	h = call("198.51.100.4")
	for _, name := range []string{security.ClientIPHeader, "X-Real-Ip"} {
		if v := h.Get(name); v != "198.51.100.4" {
			t.Errorf("the edge's own verdict in %s = %q", name, v)
		}
	}
}

// Calls that give a backend no time to answer say nothing about the backend.
// Running out of the route's own timeout does.
func TestGRPCProxy_CallerDeadlinesDontEjectBackends(t *testing.T) {
	be := h2cServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer be.Close()
	failures := func(route time.Duration, callerLimit string) int {
		rec := &resultRecorder{addr: beAddr(t, be)}
		p, err := NewGRPCProxy(GRPCProxyConfig{Backends: []proxyhttp.BackendAddr{rec.addr}, Balancer: rec, Timeout: route})
		if err != nil {
			t.Fatal(err)
		}
		for range 6 {
			req := grpcReq(t, "application/grpc")
			if callerLimit != "" {
				req.Header.Set("Grpc-Timeout", callerLimit)
			}
			w := httptest.NewRecorder()
			p.ServeHTTP(w, req)
			if s := w.Header().Get("Grpc-Status"); s != grpcStatusDeadlineExceeded {
				t.Fatalf("status %q", s)
			}
		}
		return rec.failed
	}
	if n := failures(0, "1n"); n != 0 {
		t.Errorf("%d of 6 caller deadlines counted against the backend", n)
	}
	if n := failures(time.Minute, "20m"); n != 0 {
		t.Errorf("%d of 6 caller deadlines counted against the backend of a route with a timeout", n)
	}
	if n := failures(20*time.Millisecond, ""); n != 6 {
		t.Errorf("%d of 6 route timeouts counted, want 6", n)
	}
}

type resultRecorder struct {
	addr   proxyhttp.BackendAddr
	failed int
}

func (r *resultRecorder) Next(*http.Request) (proxyhttp.BackendAddr, error) { return r.addr, nil }
func (r *resultRecorder) RecordResult(_ string, ok bool, _ time.Duration) {
	if !ok {
		r.failed++
	}
}

// A call in which nobody says anything ends after the idle time, and one that
// is used stays open.
func TestGRPCProxy_IdleCallsEnd(t *testing.T) {
	be := h2cServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Talk") != "" {
			for range 6 {
				_, _ = w.Write([]byte("x"))
				_ = http.NewResponseController(w).Flush()
				time.Sleep(100 * time.Millisecond)
			}
			w.Header().Set(http.TrailerPrefix+"Grpc-Status", "0")
			return
		}
		<-r.Context().Done()
	}))
	defer be.Close()
	p, err := NewGRPCProxy(GRPCProxyConfig{Backends: []proxyhttp.BackendAddr{beAddr(t, be)}, IdleTimeout: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	start := time.Now()
	p.ServeHTTP(w, grpcReq(t, "application/grpc"))
	if d := time.Since(start); d > 3*time.Second || w.Header().Get("Grpc-Status") != grpcStatusUnavailable {
		t.Errorf("a silent call ended after %s with status %q", d, w.Header().Get("Grpc-Status"))
	}
	req := grpcReq(t, "application/grpc")
	req.Header.Set("X-Talk", "1")
	w = httptest.NewRecorder()
	p.ServeHTTP(w, req)
	if got := w.Body.String(); got != "xxxxxx" {
		t.Errorf("a call in use was cut: %q", got)
	}
	if p.open.all != 0 || len(p.open.from) != 0 {
		t.Errorf("finished calls are still counted: %d, %v", p.open.all, p.open.from)
	}
}

// One address can't use up a route's calls.
func TestGRPCProxy_OpenCallLimits(t *testing.T) {
	var o openCalls
	for i := range maxCallsPerAddress {
		if !o.enter("203.0.113.7") {
			t.Fatalf("refused at %d", i)
		}
	}
	if o.enter("203.0.113.7") {
		t.Error("one address went over its limit")
	}
	if !o.enter("203.0.113.8") {
		t.Error("another address was refused")
	}
	o.leave("203.0.113.7")
	if !o.enter("203.0.113.7") {
		t.Error("a finished call didn't free its place")
	}
}

// A caller that leaves early must not bring a failing backend back.
func TestGRPCProxy_AbandonedCallsDontHealABackend(t *testing.T) {
	a := proxyhttp.BackendAddr{Addr: "a", Weight: 1}
	b := proxyhttp.BackendAddr{Addr: "b", Weight: 1}
	rr, err := proxyhttp.NewRoundRobinBalancer([]proxyhttp.BackendAddr{a, b})
	if err != nil {
		t.Fatal(err)
	}
	h := proxyhttp.NewHealthBalancer(rr, []proxyhttp.BackendAddr{a, b})
	p, err := NewGRPCProxy(GRPCProxyConfig{Backends: []proxyhttp.BackendAddr{a, b}, Balancer: h})
	if err != nil {
		t.Fatal(err)
	}
	for range 4 {
		h.RecordResult("a", false, 0)
		p.abandon("a")
	}
	h.RecordResult("a", false, 0)
	if st := h.Health()[0]; st.State != proxyhttp.BackendEjected {
		t.Errorf("after five failures with abandoned calls between them: %+v", st)
	}
}
