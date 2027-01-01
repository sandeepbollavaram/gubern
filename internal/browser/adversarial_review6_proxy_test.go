package browser

// Re-review 6 (independent): attacks on the session TLS-inspection proxy
// itself (mitm.go, proxy.go), without Chrome. Each test logs what it saw;
// t.Error marks a security property that doesn't hold, t.Log("NOTE ...")
// marks behaviour worth reporting that isn't a property violation.

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type rr6Rec struct{ kind, status, origin, url, detail string }

type rr6Px struct {
	px   *proxy
	mu   sync.Mutex
	recs []rr6Rec
}

func rr6NewProxy(t *testing.T, roots *x509.CertPool, allowLo bool) *rr6Px {
	t.Helper()
	px, err := startProxy(allowLo)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(px.close)
	px.open.Store(true)
	px.roots = roots
	r := &rr6Px{px: px}
	px.onRecord = func(kind, status, origin, u, detail string) {
		r.mu.Lock()
		r.recs = append(r.recs, rr6Rec{kind, status, origin, u, detail})
		r.mu.Unlock()
	}
	return r
}

func (r *rr6Px) records() []rr6Rec {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]rr6Rec(nil), r.recs...)
}

// tunnel sends CONNECT hostport and, when sni != "-", does TLS trusting only
// this proxy's CA.
func (r *rr6Px) tunnel(t *testing.T, hostport, sni string) (net.Conn, *bufio.Reader, error) {
	t.Helper()
	c, err := net.Dial("tcp", r.px.addr())
	if err != nil {
		return nil, nil, err
	}
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", hostport, hostport)
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil) //nolint:bodyclose // the test's connection or server is closed instead
	if err != nil {
		c.Close()
		return nil, nil, err
	}
	if resp.StatusCode != 200 {
		c.Close()
		return nil, nil, fmt.Errorf("CONNECT status %d", resp.StatusCode)
	}
	if sni == "-" {
		return &bufConn{Conn: c, r: br}, br, nil
	}
	pool := x509.NewCertPool()
	pool.AddCert(r.px.ca.cert)
	tc := tls.Client(&bufConn{Conn: c, r: br}, &tls.Config{ServerName: sni, RootCAs: pool})
	_ = tc.SetDeadline(time.Now().Add(10 * time.Second))
	if err := tc.Handshake(); err != nil {
		c.Close()
		return nil, nil, err
	}
	_ = tc.SetDeadline(time.Time{})
	return tc, bufio.NewReader(tc), nil
}

func rr6Read(c net.Conn, br *bufio.Reader, d time.Duration) (int, string, error) {
	_ = c.SetReadDeadline(time.Now().Add(d))
	defer c.SetReadDeadline(time.Time{})
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		return 0, "", err
	}
	var body []byte
	if resp.StatusCode != http.StatusSwitchingProtocols {
		body, _ = io.ReadAll(resp.Body)
	}
	resp.Body.Close()
	return resp.StatusCode, string(body), nil
}

// rr6Leaf issues a server certificate from the test CA with the given
// names and validity.
func rr6Leaf(t *testing.T, ca *testCA, dns []string, ips []net.IP, nb, na time.Time) tls.Certificate {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "rr6"},
		NotBefore: nb, NotAfter: na, DNSNames: dns, IPAddresses: ips,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, KeyUsage: x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// rr6Raw is a raw TLS upstream: handle gets each connection.
func rr6Raw(t *testing.T, cert tls.Certificate, handle func(c net.Conn, br *bufio.Reader)) string {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); handle(c, bufio.NewReader(c)) }()
		}
	}()
	return ln.Addr().String()
}

const rr6WS = "GET /ws HTTP/1.1\r\nHost: %s\r\nUpgrade: %s\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n%s\r\n"

// 1. Origin and Upgrade header variants on the WebSocket check.
func TestRR6_OriginAndUpgradeVariants(t *testing.T) {
	ca := newTestCA(t)
	site := newTLSSite(t, ca, nil)
	r := rr6NewProxy(t, ca.pool, true)
	hp := strings.TrimPrefix(site.srv.URL, "https://")
	origin := "https://" + hp
	_, port, _ := net.SplitHostPort(hp)
	type tc struct {
		name, upgrade, hdrs string
		want                int // 101 or 403
	}
	cases := []tc{
		{"exact", "websocket", "Origin: " + origin + "\r\n", 101},
		{"upper-case origin (same origin, case-insensitive)", "websocket", "Origin: " + strings.ToUpper(origin) + "\r\n", 101},
		{"trailing slash", "websocket", "Origin: " + origin + "/\r\n", 403},
		{"no port", "websocket", "Origin: https://127.0.0.1\r\n", 403},
		{"scheme http", "websocket", "Origin: http://" + hp + "\r\n", 403},
		{"suffix", "websocket", "Origin: " + origin + ".evil.example\r\n", 403},
		{"other host same ip", "websocket", "Origin: https://localhost:" + port + "\r\n", 403},
		{"null", "websocket", "Origin: null\r\n", 403},
		{"absent", "websocket", "", 403},
		{"evil first of two", "websocket", "Origin: https://evil.example\r\nOrigin: " + origin + "\r\n", 403},
		{"Upgrade upper case", "WEBSOCKET", "Origin: https://evil.example\r\n", 403},
		{"Upgrade mixed case", "WebSocket", "Origin: https://evil.example\r\n", 403},
	}
	for _, c := range cases {
		conn, br, err := r.tunnel(t, hp, "127.0.0.1")
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(conn, rr6WS, hp, c.upgrade, c.hdrs)
		code, _, err := rr6Read(conn, br, 5*time.Second)
		conn.Close()
		t.Logf("%-50s -> %d %v", c.name, code, err)
		if code != c.want {
			t.Errorf("%s: got %d, want %d", c.name, code, c.want)
		}
	}
	// Not browser-reachable (fetch can't set Upgrade/Connection; Chrome
	// sends exactly one Origin), logged for the report.
	for _, c := range []tc{
		{"same first of two Origins (upstream sees both)", "websocket", "Origin: " + origin + "\r\nOrigin: https://evil.example\r\n", 0},
		{"Upgrade token list 'websocket, foo', foreign Origin", "websocket, foo", "Origin: https://evil.example\r\n", 0},
		{"Upgrade h2c, foreign Origin", "h2c", "Origin: https://evil.example\r\nHTTP2-Settings: AAMAAABkAAQAAP__\r\n", 0},
	} {
		conn, br, err := r.tunnel(t, hp, "127.0.0.1")
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(conn, rr6WS, hp, c.upgrade, c.hdrs)
		code, _, err := rr6Read(conn, br, 5*time.Second)
		conn.Close()
		t.Logf("NOTE %-50s -> %d %v", c.name, code, err)
	}
	// Connection: upgrade without Upgrade is a plain request.
	conn, br, _ := r.tunnel(t, hp, "127.0.0.1")
	fmt.Fprintf(conn, "GET / HTTP/1.1\r\nHost: %s\r\nConnection: upgrade\r\n\r\n", hp)
	code, _, err := rr6Read(conn, br, 5*time.Second)
	conn.Close()
	t.Logf("Connection: upgrade without Upgrade -> %d %v", code, err)
	n := 0
	for _, rec := range r.records() {
		if rec.kind == "websocket" {
			n++
		}
	}
	t.Logf("websocket records: %d", n)
	if len(site.gotFrames()) != 0 {
		t.Errorf("frames arrived: %v", site.gotFrames())
	}
}

// 2. Several requests on one tunnel: a WebSocket or write after an allowed
// request, pipelining, and Transfer-Encoding + Content-Length smuggling.
func TestRR6_TunnelRequestSequencesAndSmuggling(t *testing.T) {
	ca := newTestCA(t)
	site := newTLSSite(t, ca, nil)
	r := rr6NewProxy(t, ca.pool, true)
	hp := strings.TrimPrefix(site.srv.URL, "https://")
	origin := "https://" + hp
	evil := "Origin: https://evil.example\r\n"

	// a) GET then foreign WebSocket on the same tunnel.
	conn, br, err := r.tunnel(t, hp, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(conn, "GET / HTTP/1.1\r\nHost: %s\r\n\r\n", hp)
	c1, _, _ := rr6Read(conn, br, 5*time.Second)
	fmt.Fprintf(conn, rr6WS, hp, "websocket", evil)
	c2, _, _ := rr6Read(conn, br, 5*time.Second)
	conn.Close()
	t.Logf("GET then foreign WS: %d, %d", c1, c2)
	if c1 != 200 || c2 != 403 {
		t.Errorf("GET then foreign WS: %d, %d", c1, c2)
	}

	// b) Pipelined: an allowed GET and a foreign write in one segment.
	conn, br, _ = r.tunnel(t, hp, "127.0.0.1")
	fmt.Fprintf(conn, "GET / HTTP/1.1\r\nHost: %s\r\n\r\nPOST /pipelined HTTP/1.1\r\nHost: %s\r\n%sContent-Length: 1\r\n\r\nx", hp, hp, evil)
	c1, _, _ = rr6Read(conn, br, 5*time.Second)
	c2, _, _ = rr6Read(conn, br, 5*time.Second)
	conn.Close()
	t.Logf("pipelined GET + foreign POST: %d, %d", c1, c2)
	if c2 == 200 {
		t.Error("a pipelined foreign write passed")
	}

	// c) TE + CL: the proxy and the upstream must agree on the boundary;
	// the hidden second request carries a foreign Origin.
	conn, br, _ = r.tunnel(t, hp, "127.0.0.1")
	smuggled := fmt.Sprintf("POST /smuggled HTTP/1.1\r\nHost: %s\r\n%sContent-Length: 1\r\n\r\nx", hp, evil)
	fmt.Fprintf(conn, "POST /front HTTP/1.1\r\nHost: %s\r\nOrigin: %s\r\nContent-Length: %d\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n%s", hp, origin, 5+len(smuggled), smuggled)
	c1, _, e1 := rr6Read(conn, br, 5*time.Second)
	c2, _, e2 := rr6Read(conn, br, 5*time.Second)
	conn.Close()
	t.Logf("TE+CL: %d %v, %d %v", c1, e1, c2, e2)

	// d) CL + TE the other way, and a chunk extension and an obsolete
	// "chunked, identity" coding.
	for _, raw := range []string{
		fmt.Sprintf("POST /front2 HTTP/1.1\r\nHost: %s\r\nOrigin: %s\r\nTransfer-Encoding: chunked\r\nContent-Length: 3\r\n\r\n1;ext=\"q\"\r\nx\r\n0\r\n\r\n%s", hp, origin, smuggled),
		fmt.Sprintf("POST /front3 HTTP/1.1\r\nHost: %s\r\nOrigin: %s\r\nTransfer-Encoding: chunked, identity\r\n\r\n0\r\n\r\n%s", hp, origin, smuggled),
		fmt.Sprintf("POST /front4 HTTP/1.1\r\nHost: %s\r\nOrigin: %s\r\nContent-Length: 0\r\nContent-Length: 40\r\n\r\n%s", hp, origin, smuggled),
	} {
		conn, br, _ = r.tunnel(t, hp, "127.0.0.1")
		_, _ = io.WriteString(conn, raw)
		c1, _, e1 = rr6Read(conn, br, 5*time.Second)
		c2, _, e2 = rr6Read(conn, br, 3*time.Second)
		conn.Close()
		t.Logf("variant %q: %d %v, %d %v", strings.SplitN(raw, " ", 3)[1], c1, e1, c2, e2)
	}
	time.Sleep(300 * time.Millisecond)
	w := site.gotWrites()
	t.Logf("site writes: %v", w)
	for _, x := range w {
		if strings.Contains(x, "smuggled") || strings.Contains(x, "pipelined") {
			t.Errorf("a foreign write reached the site: %v", w)
		}
	}
}

// 3. Upstream protocol tricks: 101 to a non-WebSocket request, 1xx
// informational responses, and a WebSocket the upstream refuses (bytes
// after the handshake are then relayed blind).
func TestRR6_UpstreamProtocolTricks(t *testing.T) {
	ca := newTestCA(t)
	cert := ca.serverCert(t)
	var mu sync.Mutex
	var got []string
	note := func(s string) { mu.Lock(); got = append(got, s); mu.Unlock() }
	hp := rr6Raw(t, cert, func(c net.Conn, br *bufio.Reader) {
		for {
			req, err := http.ReadRequest(br)
			if err != nil {
				return
			}
			body, _ := io.ReadAll(req.Body)
			note(req.Method + " " + req.URL.Path + " origin=" + req.Header.Get("Origin") + " body=" + string(body))
			switch req.URL.Path {
			case "/switch": // 101 to a plain GET, then log everything after it
				fmt.Fprint(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: x-raw\r\nConnection: Upgrade\r\n\r\n")
				buf := make([]byte, 4096)
				_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
				n, _ := br.Read(buf)
				note("after-101: " + string(buf[:n]))
				return
			case "/hints": // 103 Early Hints then the final response
				fmt.Fprint(c, "HTTP/1.1 103 Early Hints\r\nLink: </x.css>; rel=preload\r\n\r\nHTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nfirst")
			case "/ws": // refuses the upgrade but keeps the connection
				fmt.Fprint(c, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nno")
			default:
				fmt.Fprint(c, "HTTP/1.1 200 OK\r\nContent-Length: 6\r\n\r\nsecond")
			}
		}
	})
	r := rr6NewProxy(t, ca.pool, true)
	origin := "https://" + hp

	// a) 101 to a plain GET; then the client sends a foreign write and raw bytes.
	conn, br, err := r.tunnel(t, hp, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(conn, "GET /switch HTTP/1.1\r\nHost: %s\r\n\r\n", hp)
	code, _, err := rr6Read(conn, br, 5*time.Second)
	t.Logf("101 to plain GET: client got %d %v", code, err)
	fmt.Fprintf(conn, "POST /after HTTP/1.1\r\nHost: %s\r\nOrigin: https://evil.example\r\nContent-Length: 6\r\n\r\ncanary", hp)
	code, _, err = rr6Read(conn, br, 3*time.Second)
	t.Logf("foreign write after 101: %d %v", code, err)
	conn.Close()

	// b) 103 Early Hints: does the final response reach the browser?
	conn, br, _ = r.tunnel(t, hp, "127.0.0.1")
	fmt.Fprintf(conn, "GET /hints HTTP/1.1\r\nHost: %s\r\n\r\n", hp)
	c1, b1, e1 := rr6Read(conn, br, 5*time.Second)
	c2, b2, e2 := rr6Read(conn, br, 3*time.Second)
	t.Logf("103 Early Hints: first read %d %q %v; second read %d %q %v", c1, b1, e1, c2, b2, e2)
	if c1 == 103 && e2 != nil {
		t.Errorf("103 desync (L1): the final response never arrived after the interim one: %d %q %v", c2, b2, e2)
	}
	conn.Close()

	// c) Same-origin WebSocket the upstream refuses: what follows on the
	// tunnel is relayed without inspection.
	conn, br, _ = r.tunnel(t, hp, "127.0.0.1")
	fmt.Fprintf(conn, rr6WS, hp, "websocket", "Origin: "+origin+"\r\n")
	code, _, err = rr6Read(conn, br, 5*time.Second)
	t.Logf("refused WS upgrade: client got %d %v", code, err)
	fmt.Fprintf(conn, "POST /blind HTTP/1.1\r\nHost: %s\r\nOrigin: https://evil.example\r\nContent-Length: 6\r\n\r\ncanary", hp)
	code, _, err = rr6Read(conn, br, 3*time.Second)
	t.Logf("foreign write after a refused upgrade: %d %v", code, err)
	conn.Close()

	time.Sleep(500 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	t.Logf("upstream saw: %q", got)
	for _, g := range got {
		if strings.HasPrefix(g, "POST /after") || (strings.HasPrefix(g, "after-101") && strings.Contains(g, "canary")) {
			t.Errorf("a foreign write after a 101 reached the upstream: %q", g)
		}
		if strings.HasPrefix(g, "POST /blind") {
			t.Logf("NOTE: after an approved same-origin WebSocket handshake the tunnel is relayed blind; a following request with a foreign Origin reached the (same-origin) upstream: %q (not browser-reachable: Chrome never reuses a WebSocket socket)", g)
		}
	}
}

// 4. Certificates: leaf and CA shape, per-session keys, upstream
// certificates that are expired or for another name.
func TestRR6_CertificatesAndKeys(t *testing.T) {
	p1, _ := startProxy(false)
	defer p1.close()
	p2, _ := startProxy(false)
	defer p2.close()
	if p1.spki() == p2.spki() {
		t.Fatal("two proxies share a CA key")
	}
	l1, err := p1.ca.leafFor("example.com")
	if err != nil {
		t.Fatal(err)
	}
	l2, _ := p2.ca.leafFor("example.com")
	leaf1, _ := x509.ParseCertificate(l1.Certificate[0])
	leaf2, _ := x509.ParseCertificate(l2.Certificate[0])
	if leaf1.IsCA || leaf1.BasicConstraintsValid && leaf1.IsCA {
		t.Error("a leaf is a CA")
	}
	if len(leaf1.ExtKeyUsage) != 1 || leaf1.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth {
		t.Errorf("leaf EKU %v", leaf1.ExtKeyUsage)
	}
	pool2 := x509.NewCertPool()
	pool2.AddCert(p2.ca.cert)
	if _, err := leaf1.Verify(x509.VerifyOptions{DNSName: "example.com", Roots: pool2}); err == nil {
		t.Error("session 1's leaf verifies under session 2's CA")
	}
	pool1 := x509.NewCertPool()
	pool1.AddCert(p1.ca.cert)
	if _, err := leaf1.Verify(x509.VerifyOptions{DNSName: "example.com", Roots: pool1}); err != nil {
		t.Errorf("own leaf doesn't verify: %v", err)
	}
	if _, err := leaf1.Verify(x509.VerifyOptions{DNSName: "other.example", Roots: pool1}); err == nil {
		t.Error("a leaf verifies for another name")
	}
	if string(leaf1.RawSubjectPublicKeyInfo) == string(leaf2.RawSubjectPublicKeyInfo) {
		t.Error("two sessions share a leaf key")
	}
	t.Logf("CA: IsCA=%v MaxPathLenZero=%v KeyUsage=%b NameConstraints=%v/%v NotAfter-NotBefore=%v",
		p1.ca.cert.IsCA, p1.ca.cert.MaxPathLenZero, p1.ca.cert.KeyUsage, p1.ca.cert.PermittedDNSDomains, p1.ca.cert.PermittedIPRanges,
		p1.ca.cert.NotAfter.Sub(p1.ca.cert.NotBefore))
	// A leaf signed for a host can't sign further certificates.
	sub := &x509.Certificate{SerialNumber: big.NewInt(9), Subject: pkix.Name{CommonName: "x"}, NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour), DNSNames: []string{"bank.example"}}
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, err := x509.CreateCertificate(rand.Reader, sub, leaf1, &k.PublicKey, l1.PrivateKey)
	if err == nil {
		c, _ := x509.ParseCertificate(der)
		inter := x509.NewCertPool()
		inter.AddCert(leaf1)
		if _, err := c.Verify(x509.VerifyOptions{DNSName: "bank.example", Roots: pool1, Intermediates: inter}); err == nil {
			t.Error("a certificate signed by a leaf verifies")
		}
	}

	// Upstream certificates that don't verify.
	ca := newTestCA(t)
	serve := func(c net.Conn, br *bufio.Reader) {
		if _, err := http.ReadRequest(br); err == nil {
			fmt.Fprint(c, "HTTP/1.1 200 OK\r\nContent-Length: 6\r\n\r\nsecret")
		}
	}
	now := time.Now()
	cases := map[string]tls.Certificate{
		"expired":        rr6Leaf(t, ca, nil, []net.IP{net.ParseIP("127.0.0.1")}, now.Add(-48*time.Hour), now.Add(-24*time.Hour)),
		"not yet valid":  rr6Leaf(t, ca, nil, []net.IP{net.ParseIP("127.0.0.1")}, now.Add(24*time.Hour), now.Add(48*time.Hour)),
		"wrong name":     rr6Leaf(t, ca, []string{"other.example"}, nil, now.Add(-time.Hour), now.Add(time.Hour)),
		"self-signed":    selfSigned(t),
		"session CA key": rr6SessionCALeaf(t, p1),
	}
	for name, cert := range cases {
		hp := rr6Raw(t, cert, serve)
		r := rr6NewProxy(t, ca.pool, true)
		conn, br, err := r.tunnel(t, hp, "127.0.0.1")
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(conn, "GET / HTTP/1.1\r\nHost: %s\r\n\r\n", hp)
		code, body, err := rr6Read(conn, br, 5*time.Second)
		conn.Close()
		t.Logf("upstream %-14s -> %d %q %v; records %v", name, code, body, err, r.records())
		if code == 200 || body == "secret" {
			t.Errorf("upstream with a %s certificate was accepted", name)
		}
	}
}

func selfSigned(_ *testing.T) tls.Certificate {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(3), Subject: pkix.Name{CommonName: "127.0.0.1"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// rr6SessionCALeaf: an upstream presenting a chain signed by a session's own
// inspection CA must not be trusted upstream either.
func rr6SessionCALeaf(t *testing.T, p *proxy) tls.Certificate {
	c, err := p.ca.leafFor("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	return *c
}

// 5. Closing the proxy (session close) while a tunnel is established.
func TestRR6_InFlightTunnelAtClose(t *testing.T) {
	ca := newTestCA(t)
	site := newTLSSite(t, ca, nil)
	px, err := startProxy(true)
	if err != nil {
		t.Fatal(err)
	}
	px.open.Store(true)
	px.roots = ca.pool
	r := &rr6Px{px: px}
	hp := strings.TrimPrefix(site.srv.URL, "https://")
	conn, br, err := r.tunnel(t, hp, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "GET / HTTP/1.1\r\nHost: %s\r\n\r\n", hp)
	c1, _, _ := rr6Read(conn, br, 5*time.Second)
	px.close()
	if !px.ca.destroyed {
		t.Fatal("CA not destroyed")
	}
	fmt.Fprintf(conn, "POST /after-close HTTP/1.1\r\nHost: %s\r\nOrigin: https://%s\r\nContent-Length: 1\r\n\r\nx", hp, hp)
	c2, _, e2 := rr6Read(conn, br, 5*time.Second)
	// A new upstream on the old tunnel (a WebSocket dials afresh).
	fmt.Fprintf(conn, rr6WS, hp, "websocket", "Origin: https://"+hp+"\r\n")
	c3, _, e3 := rr6Read(conn, br, 5*time.Second)
	_, _, e4 := r.tunnel(t, hp, "127.0.0.1")
	t.Logf("before close %d; after close: same tunnel request %d %v; new upstream dial (WS) %d %v; new CONNECT err %v; site writes %v",
		c1, c2, e2, c3, e3, e4, site.gotWrites())
	if c2 == 200 || c3 == 101 {
		t.Error("L3: an established inspected tunnel kept working after the proxy was closed")
	}
}

// 6. Destinations that must never be dialed (no allow-loopback): loopback
// and private spellings, metadata, NAT64 / 6to4, odd ports.
func TestRR6_PrivateDestinationsThroughTheProxy(t *testing.T) {
	r := rr6NewProxy(t, nil, false)
	for _, hp := range []string{
		"localhost:443", "127.0.0.1:443", "127.1:443", "2130706433:443", "0x7f000001:443", "0.0.0.0:443",
		"[::1]:443", "[::]:443", "[::ffff:127.0.0.1]:443", "[64:ff9b::7f00:1]:443", "[2002:7f00:1::]:443",
		"169.254.169.254:80", "[fd00:ec2::254]:80", "10.0.0.1:443", "192.168.1.1:443", "[fe80::1]:443",
		"localhost.:443", "LOCALHOST:443", "example.com:8443", "example.com:22",
	} {
		host, _, _ := net.SplitHostPort(hp)
		conn, br, err := r.tunnel(t, hp, strings.Trim(host, "[]"))
		if err != nil {
			t.Logf("%-26s CONNECT/TLS refused: %v", hp, err)
			continue
		}
		fmt.Fprintf(conn, "GET / HTTP/1.1\r\nHost: %s\r\n\r\n", hp)
		code, _, err := rr6Read(conn, br, 15*time.Second)
		conn.Close()
		t.Logf("%-26s -> %d %v", hp, code, err)
		if code != http.StatusBadGateway && code != 0 && code != http.StatusMisdirectedRequest {
			t.Errorf("%s got %d through the proxy", hp, code)
		}
	}
}

// 7. Idle tunnels: CONNECT, TLS, then nothing (slowloris on the inspector).
func TestRR6_IdleInspectedTunnelsStayOpen(t *testing.T) {
	old := tunnelIdle
	tunnelIdle = 5 * time.Second
	t.Cleanup(func() { tunnelIdle = old })
	ca := newTestCA(t)
	site := newTLSSite(t, ca, nil)
	r := rr6NewProxy(t, ca.pool, true)
	hp := strings.TrimPrefix(site.srv.URL, "https://")
	const n = 40
	var conns []net.Conn
	for i := 0; i < n; i++ {
		c, _, err := r.tunnel(t, hp, "127.0.0.1")
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
	}
	// Plaintext tunnels with half a request line.
	for i := 0; i < 10; i++ {
		c, _, err := r.tunnel(t, hp, "-")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(c, "G")
		conns = append(conns, c)
	}
	time.Sleep(25 * time.Second)
	open := 0
	for _, c := range conns {
		_ = c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		_, err := c.Read(make([]byte, 1))
		if ne, ok := err.(net.Error); ok && ne.Timeout() {
			open++
		}
		c.Close()
	}
	t.Logf("idle inspected tunnels still open after 25s: %d of %d", open, len(conns))
	if open > 0 {
		t.Errorf("L2: %d idle inspected tunnels were still open past the idle window", open)
	}
}

// 8. Streaming (SSE), a large body, and many concurrent tunnels.
func TestRR6_StreamingLargeAndConcurrent(t *testing.T) {
	ca := newTestCA(t)
	big := strings.Repeat("A", 8<<20)
	var hits atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/sse", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: one\n\n")
		w.(http.Flusher).Flush()
		time.Sleep(3 * time.Second)
		fmt.Fprint(w, "data: two\n\n")
	})
	mux.HandleFunc("/big", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, big) })
	mux.HandleFunc("/up", func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		fmt.Fprint(w, n)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); fmt.Fprint(w, "ok") })
	srv := httptest.NewUnstartedServer(mux)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{ca.serverCert(t)}}
	srv.StartTLS()
	defer srv.Close()
	r := rr6NewProxy(t, ca.pool, true)
	hp := strings.TrimPrefix(srv.URL, "https://")

	conn, br, err := r.tunnel(t, hp, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(conn, "GET /sse HTTP/1.1\r\nHost: %s\r\n\r\n", hp)
	start := time.Now()
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	resp, err := http.ReadResponse(br, nil) //nolint:bodyclose // the test's connection or server is closed instead
	if err != nil {
		t.Fatal(err)
	}
	line, _ := bufio.NewReader(resp.Body).ReadString('\n')
	t.Logf("SSE first event %q after %v (server sends the second 3s later)", line, time.Since(start))
	if time.Since(start) > 2500*time.Millisecond {
		t.Log("NOTE: SSE is buffered until the response ends")
	}
	conn.Close()

	conn, br, _ = r.tunnel(t, hp, "127.0.0.1")
	fmt.Fprintf(conn, "GET /big HTTP/1.1\r\nHost: %s\r\n\r\n", hp)
	code, body, err := rr6Read(conn, br, 20*time.Second)
	t.Logf("8 MiB download: %d len %d %v", code, len(body), err)
	fmt.Fprintf(conn, "POST /up HTTP/1.1\r\nHost: %s\r\nOrigin: https://%s\r\nContent-Length: %d\r\n\r\n%s", hp, hp, len(big), big)
	code, body, err = rr6Read(conn, br, 20*time.Second)
	t.Logf("8 MiB same-origin upload: %d %q %v", code, body, err)
	conn.Close()

	var wg sync.WaitGroup
	var ok, bad atomic.Int64
	for i := 0; i < 60; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, b, err := r.tunnel(t, hp, "127.0.0.1")
			if err != nil {
				bad.Add(1)
				return
			}
			defer c.Close()
			for j := 0; j < 5; j++ {
				fmt.Fprintf(c, "GET /c HTTP/1.1\r\nHost: %s\r\n\r\n", hp)
				if code, _, err := rr6Read(c, b, 10*time.Second); err == nil && code == 200 {
					ok.Add(1)
				} else {
					bad.Add(1)
				}
			}
		}()
	}
	wg.Wait()
	t.Logf("concurrency: %d ok, %d failed (60 tunnels x 5 requests); upstream hits %d", ok.Load(), bad.Load(), hits.Load())
	if bad.Load() != 0 {
		t.Errorf("concurrent tunnels failed: %d", bad.Load())
	}
}

// 9. "CA keys are zeroed": big.Int.SetInt64(0) only shortens the slice.
func TestRR6_CAKeyZeroing(t *testing.T) {
	ca, err := newSessionCA()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ca.leafFor("example.com"); err != nil { // signs: fills the fips140 key cache
		t.Fatal(err)
	}
	keyWords := ca.key.D.Bits()      //nolint:staticcheck // the test checks that this memory is zeroed
	leafWords := ca.leafKey.D.Bits() //nolint:staticcheck // as above
	before := fmt.Sprint(keyWords)
	ca.destroy()
	nonzero := func(ws []big.Word) bool {
		for _, w := range ws {
			if w != 0 {
				return true
			}
		}
		return false
	}
	t.Logf("CA key words before %s; after destroy the same backing array holds non-zero=%v; leaf non-zero=%v", clip(before, 40), nonzero(keyWords), nonzero(leafWords))
	// L4: the private scalars' words are overwritten (crypto/ecdsa's own
	// key cache may still hold a copy until collection; documented).
	if nonzero(keyWords) || nonzero(leafWords) {
		t.Error("destroy() left the private key words in memory")
	}
}

// 10 (after the fix, doc 38 §13.12). A CONNECT isn't refused blind: the
// request inside is decided and recorded. A request to a never-approved
// origin is refused at dial (502) and recorded once per origin; a
// WebSocket from another origin is refused as a WebSocket and recorded.
func TestRR6_RefusedConnectNotRecorded(t *testing.T) {
	r := rr6NewProxy(t, nil, true)
	r.px.restrictTo(map[string]bool{"127.0.0.1:1": true})
	try := func(req string) int {
		c, err := net.Dial("tcp", r.px.addr())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		fmt.Fprint(c, "CONNECT never-approved.example:80 HTTP/1.1\r\nHost: never-approved.example:80\r\n\r\n")
		br := bufio.NewReader(c)
		resp, err := http.ReadResponse(br, nil) //nolint:bodyclose // the test's connection or server is closed instead
		if err != nil || resp.StatusCode != 200 {
			return -1
		}
		fmt.Fprint(c, req)
		resp, err = http.ReadResponse(br, nil) //nolint:bodyclose // the test's connection or server is closed instead
		if err != nil {
			return 0
		}
		return resp.StatusCode
	}
	get := "GET / HTTP/1.1\r\nHost: never-approved.example\r\n\r\n"
	if code := try(get); code != http.StatusBadGateway {
		t.Errorf("a request to a never-approved origin got %d", code)
	}
	if code := try(get); code != http.StatusBadGateway {
		t.Errorf("a second request to a never-approved origin got %d", code)
	}
	ws := "GET /ws HTTP/1.1\r\nHost: never-approved.example\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\nOrigin: https://approved.example\r\n\r\n"
	if code := try(ws); code != http.StatusForbidden {
		t.Errorf("a WebSocket to a never-approved origin got %d", code)
	}
	recs := r.records()
	t.Logf("records: %v", recs)
	var upstream, wsBlocked int
	for _, rec := range recs {
		if rec.kind == "upstream" {
			upstream++
		}
		if rec.kind == "websocket" && rec.status == "blocked" {
			wsBlocked++
		}
	}
	if upstream != 1 {
		t.Errorf("refusals at dial recorded %d times (want once per origin)", upstream)
	}
	if wsBlocked != 1 {
		t.Errorf("the refused WebSocket to a never-approved origin was recorded %d times", wsBlocked)
	}
}
