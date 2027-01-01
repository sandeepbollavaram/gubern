package browser

// Re-review 7 (independent): the session proxy without Chrome. A local
// process (any process of any user on this machine) can reach the session's
// loopback proxy port: it needs no credential. These tests show what such a
// client gets, what reaches the records (history and the OnEvent audit
// sink), and whether refusals are deduplicated.

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// rr7Session is a Session without Chrome: just enough for proxyRecord,
// proxyWriteAllowed and Manager.record (the audit sink).
func rr7Session(t *testing.T) (*Session, *proxy, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var recs []string
	m := &Manager{now: time.Now, sessions: map[string]*Session{}}
	m.OnEvent = func(_ *Session, e HistoryEntry) {
		mu.Lock()
		recs = append(recs, e.Kind+"."+e.Status+" origin="+e.Origin+" detail="+e.Detail)
		mu.Unlock()
	}
	s := &Session{ID: "bs_rr7", mgr: m, state: StateReady, origins: map[string]bool{}, executed: map[string]bool{}, prepared: map[string]Bound{}}
	px, err := startProxy(true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(px.close)
	px.open.Store(true)
	px.restrictTo(map[string]bool{})
	px.writeAllowed = s.proxyWriteAllowed
	px.onRecord = s.proxyRecord
	s.px = px
	return s, px, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), recs...)
	}
}

// rr7Connect opens a CONNECT tunnel to hostport through px (plaintext inside).
func rr7Connect(t *testing.T, px *proxy, hostport string) (net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("tcp", px.addr())
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", hostport, hostport)
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil) //nolint:bodyclose // the test's connection or server is closed instead
	if err != nil || resp.StatusCode != 200 {
		c.Close()
		t.Fatalf("CONNECT %s: %v %v", hostport, resp, err)
	}
	return c, br
}

// A local process (no credential) uses the session's proxy: it forges the
// Origin header, so its POST to an approved origin counts as same-origin
// and is delivered; the session's grant isn't needed.
func TestRR7_LocalProcessUsesProxyWithForgedOrigin(t *testing.T) {
	var writes atomic.Int64
	site := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			writes.Add(1)
		}
		_, _ = io.WriteString(w, "ok")
	})}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	go func() { _ = site.Serve(ln) }()
	defer site.Close()
	s, px, recs := rr7Session(t)
	hp := ln.Addr().String()
	s.addOrigin("http://" + hp) // approved for the session
	c, br := rr7Connect(t, px, hp)
	defer c.Close()
	fmt.Fprintf(c, "POST /transfer HTTP/1.1\r\nHost: %s\r\nOrigin: http://%s\r\nContent-Length: 3\r\n\r\nabc", hp, hp)
	resp, err := http.ReadResponse(br, nil) //nolint:bodyclose // the test's connection or server is closed instead
	t.Logf("local client POST: %v %v; site writes %d; records %q", resp != nil && resp.StatusCode == 200, err, writes.Load(), recs())
	if err == nil && resp.StatusCode == 200 && writes.Load() == 1 {
		t.Logf("OBSERVED (Low): an unauthenticated local process relays a write through the session proxy to an approved origin by forging Origin")
	}
}

// Refusals are recorded one by one: N foreign-origin WebSocket attempts and
// N cross-origin writes (same origin, same path) give 2N audit records; and
// N distinct refused upstream hosts give N records (the per-origin dedupe
// keys on a page-chosen name). Leaves and dedupe keys are never freed.
func TestRR7_RefusalRecordsNotBounded(t *testing.T) {
	s, px, recs := rr7Session(t)
	_ = s
	const n = 150
	ws := "GET /ws HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\nOrigin: http://a.example\r\n\r\n"
	post := "POST /x HTTP/1.1\r\nHost: %s\r\nOrigin: http://a.example\r\nContent-Length: 1\r\n\r\nx"
	start := time.Now()
	for i := 0; i < n; i++ {
		for _, req := range []string{ws, post} {
			c, br := rr7Connect(t, px, "b.example:80")
			fmt.Fprintf(c, req, "b.example")
			_, _ = http.ReadResponse(br, nil) //nolint:bodyclose // the test's connection or server is closed instead
			c.Close()
		}
		c, br := rr7Connect(t, px, fmt.Sprintf("h%d.example:80", i))
		fmt.Fprintf(c, "GET / HTTP/1.1\r\nHost: h%d.example\r\n\r\n", i)
		_, _ = http.ReadResponse(br, nil) //nolint:bodyclose // the test's connection or server is closed instead
		c.Close()
	}
	time.Sleep(200 * time.Millisecond)
	got := recs()
	px.mu.Lock()
	onceKeys := len(px.once)
	px.mu.Unlock()
	px.ca.mu.Lock()
	leaves := len(px.ca.leaves)
	px.ca.mu.Unlock()
	var wsb, wb, up int
	for _, r := range got {
		switch {
		case strings.HasPrefix(r, "websocket.blocked"):
			wsb++
		case strings.HasPrefix(r, "cross-origin-write.blocked"):
			wb++
		case strings.HasPrefix(r, "upstream.refused"):
			up++
		}
	}
	t.Logf("in %v: %d audit records (websocket.blocked %d, cross-origin-write.blocked %d, upstream.refused %d); dedupe keys %d; leaves %d",
		time.Since(start).Round(time.Millisecond), len(got), wsb, wb, up, onceKeys, leaves)
	if wsb >= n && wb >= n {
		t.Logf("OBSERVED: identical refusals are not deduplicated or rate-limited (%d + %d records for one origin and path)", wsb, wb)
	}
	if up >= n {
		t.Logf("OBSERVED: per-origin dedupe of upstream refusals is bypassed by distinct names (%d records)", up)
	}
}

// A TLS client that sends an SNI other than the CONNECT host gets the
// handshake refused, and the refusal record quotes the client's SNI text.
func TestRR7_SNITextReachesRecord(t *testing.T) {
	_, px, recs := rr7Session(t)
	c, _ := rr7Connect(t, px, "b.example:443")
	tc := tls.Client(c, &tls.Config{ServerName: "INJECTED-text-from-a-local-client.example", InsecureSkipVerify: true})
	_ = tc.SetDeadline(time.Now().Add(5 * time.Second))
	_ = tc.Handshake()
	c.Close()
	time.Sleep(200 * time.Millisecond)
	for _, r := range recs() {
		t.Logf("record: %s", r)
		if strings.Contains(r, "INJECTED-text") {
			t.Logf("OBSERVED (Low): client-chosen SNI text reaches the audit record detail")
		}
	}
}

// The plain-HTTP proxy path (http:// pages: absolute-form requests, not
// CONNECT) puts the request's raw Origin header into the record detail.
func TestRR7_PlainPathRawOriginInRecord(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()
	s, px, recs := rr7Session(t)
	hp := ln.Addr().String()
	s.addOrigin("http://" + hp)
	for _, req := range []string{
		"POST http://%s/x HTTP/1.1\r\nHost: %s\r\nOrigin: http://typedsecret4799.example\r\nContent-Length: 1\r\n\r\nx",
		"GET http://%s/ws HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\nOrigin: http://typedsecret4799.example\r\n\r\n",
	} {
		c, err := net.Dial("tcp", px.addr())
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(c, req, hp, hp)
		_, _ = http.ReadResponse(bufio.NewReader(c), nil) //nolint:bodyclose // the test's connection or server is closed instead
		c.Close()
	}
	time.Sleep(200 * time.Millisecond)
	for _, r := range recs() {
		t.Logf("record: %s", r)
		if strings.Contains(r, "typedsecret4799") {
			t.Errorf("FINDING: a raw, unapproved Origin header reaches a record on the plain-HTTP path: %s", r)
		}
	}
}

// An upstream that stops answering keeps its connection (and the tunnel
// goroutine) alive after the session's proxy is closed: nothing reads with
// a deadline upstream, and close() closes only the browser side.
func TestRR7_StalledUpstreamOutlivesClose(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	closed := make(chan struct{}, 4)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				br := bufio.NewReader(c)
				req, err := http.ReadRequest(br)
				if err == nil && req.URL.Path == "/ws" {
					fmt.Fprintf(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
				}
				// Never answer (or never send a frame); report when the proxy hangs up.
				_, _ = io.Copy(io.Discard, br)
				closed <- struct{}{}
			}(c)
		}
	}()
	s, px, _ := rr7Session(t)
	hp := ln.Addr().String()
	s.addOrigin("http://" + hp)
	c1, _ := rr7Connect(t, px, hp)
	fmt.Fprintf(c1, "GET /slow HTTP/1.1\r\nHost: %s\r\n\r\n", hp)
	c2, br2 := rr7Connect(t, px, hp)
	fmt.Fprintf(c2, "GET /ws HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\nOrigin: http://%s\r\n\r\n", hp, hp)
	if r, err := http.ReadResponse(br2, nil); err != nil || r.StatusCode != 101 { //nolint:bodyclose // the test's connection or server is closed instead
		t.Fatalf("ws: %v %v", r, err)
	}
	time.Sleep(300 * time.Millisecond)
	px.close()
	c1.Close()
	c2.Close()
	n := 0
	deadline := time.After(3 * time.Second)
loop:
	for n < 2 {
		select {
		case <-closed:
			n++
		case <-deadline:
			break loop
		}
	}
	if n < 2 {
		t.Logf("OBSERVED (Low): %d of 2 upstream connections still open 3s after the session proxy closed (stalled upstream outlives close)", 2-n)
	}
}
