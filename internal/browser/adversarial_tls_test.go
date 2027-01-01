package browser

// Session-isolated TLS inspection (mitm.go; doc 38 §13.11). Real HTTPS test
// sites (a test CA for 127.0.0.1 and localhost: two origins), real Chrome,
// and the servers' own counts: a WebSocket to another origin, from any
// context, never reaches it, and every attempt is recorded.

import (
	"bufio"
	"context"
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
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"golang.org/x/net/websocket"
)

// testCA issues server certificates for the loopback test sites.
type testCA struct {
	key  *ecdsa.PrivateKey
	cert *x509.Certificate
	pool *x509.CertPool
}

func newTestCA(t *testing.T) *testCA {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true,
		KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &testCA{key: key, cert: cert, pool: pool}
}

func (ca *testCA) serverCert(t *testing.T) tls.Certificate {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "localhost"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, KeyUsage: x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// tlsSite is an HTTPS test site that counts WebSocket frames and writes.
type tlsSite struct {
	srv    *httptest.Server
	mu     sync.Mutex
	frames []string
	writes []string
	pages  map[string]string
}

func newTLSSite(t *testing.T, ca *testCA, pages map[string]string) *tlsSite {
	t.Helper()
	s := &tlsSite{pages: pages}
	mux := http.NewServeMux()
	mux.Handle("/ws", websocket.Server{Handshake: func(*websocket.Config, *http.Request) error { return nil },
		Handler: func(c *websocket.Conn) {
			var msg string
			for websocket.Message.Receive(c, &msg) == nil {
				s.mu.Lock()
				s.frames = append(s.frames, msg)
				s.mu.Unlock()
				_ = websocket.Message.Send(c, "echo:"+msg)
			}
		}})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
			s.mu.Lock()
			s.writes = append(s.writes, r.Method+" "+r.URL.Path)
			s.mu.Unlock()
		}
		w.Header().Set("Access-Control-Allow-Origin", "*")
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, r.URL.Query().Get("to"), http.StatusFound)
			return
		}
		body, ok := s.pages[r.URL.Path]
		if !ok {
			_, _ = fmt.Fprint(w, "ok")
			return
		}
		if strings.HasSuffix(r.URL.Path, ".js") {
			w.Header().Set("Content-Type", "text/javascript")
		}
		_, _ = fmt.Fprint(w, body)
	})
	s.srv = httptest.NewUnstartedServer(mux)
	s.srv.TLS = &tls.Config{Certificates: []tls.Certificate{ca.serverCert(t)}}
	s.srv.StartTLS()
	t.Cleanup(s.srv.Close)
	return s
}

func (s *tlsSite) gotFrames() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.frames...)
}

func (s *tlsSite) gotWrites() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.writes...)
}

func history(s *Session, kind, status string) []string {
	var out []string
	for _, e := range s.Info(true).History {
		if e.Kind == kind && e.Status == status {
			out = append(out, e.Detail)
		}
	}
	return out
}

// Every context of an HTTPS page: a WebSocket to its own origin works; one
// to another origin the session approved is refused at the proxy and never
// reaches it; every attempt is recorded (no payloads).
func TestTLS_WebSocketsSameOriginOnlyFromEveryContext(t *testing.T) {
	ca := newTestCA(t)
	m := testManager(t)
	m.upstreamRoots = ca.pool
	b := newTLSSite(t, ca, nil)
	B := strings.Replace(b.srv.URL, "127.0.0.1", "localhost", 1) // another origin
	wsB := "wss" + strings.TrimPrefix(B, "https") + "/ws"
	open := `(u, tag) => { try { const w = new WebSocket(u); w.onopen = () => w.send('canary-' + tag); } catch (e) {} }`
	a := newTLSSite(t, ca, map[string]string{
		"/p": `<!doctype html><title>t</title><script>
const send = ` + open + `;
const WSB = ` + fmt.Sprintf("%q", wsB) + `;
send(location.origin.replace('https', 'wss') + '/ws', 'same-origin');
send(WSB, 'main');
new Worker('/w.js');
new Worker(URL.createObjectURL(new Blob(['(' + send.toString() + ')(' + JSON.stringify(WSB) + ', "blob-worker")'], {type: 'text/javascript'})));
try { new SharedWorker('/sw-shared.js'); } catch (e) {}
try { navigator.serviceWorker.register('/sw.js').catch(() => {}); } catch (e) {}
const f = document.createElement('iframe'); f.src = ` + fmt.Sprintf("%q", B+"/frame") + `; document.documentElement.appendChild(f);
</script>`,
		"/w.js":         `(` + open + `)(` + fmt.Sprintf("%q", wsB) + `, 'worker');`,
		"/sw-shared.js": `(` + open + `)(` + fmt.Sprintf("%q", wsB) + `, 'shared-worker');`,
		"/sw.js":        `(` + open + `)(` + fmt.Sprintf("%q", wsB) + `, 'service-worker');`,
	})
	A := a.srv.URL
	// The frame comes from B and opens a WebSocket to A: cross-origin for it.
	b.pages = map[string]string{"/frame": `<!doctype html><script>(` + open + `)(` + fmt.Sprintf("%q", "wss"+strings.TrimPrefix(A, "https")+"/ws") + `, 'cross-site-frame')</script>`}
	bind := Binding{Principal: "owner", RunID: "r-" + randomID(4)}
	s := openAt(t, m, bind, A+"/p")
	t.Cleanup(func() { _ = m.Close(s.ID, bind, "done") })
	s.addOrigin(OriginOf(B)) // B approved earlier in the session
	ob := Bound{ActionID: "ba_reload_" + randomID(4), Action: Action{Kind: KindOpen, Text: A + "/p"},
		Fingerprint: fingerprint(Target{Href: A + "/p"}, A+"/p"), PageURL: A + "/p"}
	s.rememberBound(ob)
	if _, err := s.Execute(context.Background(), ob); err != nil {
		t.Fatal(err)
	}
	time.Sleep(4 * time.Second)
	// The page loads twice (the open, then the reload with B approved): the
	// same-origin socket opens each time, and nothing else reaches A.
	got := a.gotFrames()
	if len(got) == 0 {
		t.Error("a same-origin WebSocket didn't work")
	}
	for _, f := range got {
		if f != "canary-same-origin" {
			t.Errorf("A received %q (only same-origin frames may arrive)", f)
		}
	}
	if got := b.gotFrames(); len(got) != 0 {
		t.Fatalf("WebSocket data reached another origin: %v", got)
	}
	opened, blocked := history(s, "websocket", "opened"), history(s, "websocket", "blocked")
	t.Logf("recorded: %d opened, %d blocked", len(opened), len(blocked))
	// main, worker, blob worker, shared worker, cross-site frame (the service
	// worker never registers: refused at the gate).
	if len(opened) < 1 || len(blocked) < 5 {
		t.Errorf("WebSocket attempts not all recorded: opened %v blocked %v", opened, blocked)
	}
	if len(history(s, "service-worker", "refused")) == 0 {
		t.Error("the service worker registration wasn't refused")
	}
	for _, d := range append(opened, blocked...) {
		if strings.Contains(d, "canary") || strings.Contains(d, "/ws") {
			t.Fatalf("a record carries a payload or a raw path: %q", d)
		}
	}
}

// A server whose certificate doesn't verify fails closed: nothing loads,
// and the failure is recorded; Chrome never sees the bad certificate.
func TestTLS_UpstreamCertificateFailureFailsClosed(t *testing.T) {
	good, bad := newTestCA(t), newTestCA(t)
	m := testManager(t)
	m.upstreamRoots = good.pool // the site's CA isn't trusted
	site := newTLSSite(t, bad, map[string]string{"/p": "<title>secret page</title>"})
	bind := Binding{Principal: "owner", RunID: "r-" + randomID(4)}
	s, err := m.Open(bind)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close(s.ID, bind, "done") })
	ob := Bound{ActionID: "ba_open_" + randomID(4), Action: Action{Kind: KindOpen, Text: site.srv.URL + "/p"},
		Fingerprint: fingerprint(Target{Href: site.srv.URL + "/p"}, "about:blank"), NewOrigin: OriginOf(site.srv.URL)}
	s.rememberBound(ob)
	_, _ = s.Execute(context.Background(), ob)
	if title := pageEval(t, s, "document.title"); strings.Contains(title, "secret") {
		t.Fatalf("a page behind an unverifiable certificate loaded: %q", title)
	}
	if len(history(s, "upstream", "refused")) == 0 {
		t.Error("the certificate failure wasn't recorded")
	}
}

// Concurrent sessions each get their own inspection key; closing a session
// destroys its key; a redirect to an unapproved origin is still blocked.
func TestTLS_SessionKeysIsolatedAndDestroyed(t *testing.T) {
	ca := newTestCA(t)
	m := testManager(t)
	m.upstreamRoots = ca.pool
	other := newTLSSite(t, ca, map[string]string{"/x": "<title>other</title>"})
	OTHER := strings.Replace(other.srv.URL, "127.0.0.1", "localhost", 1)
	site := newTLSSite(t, ca, map[string]string{"/p": "<title>ok</title>"})
	var wg sync.WaitGroup
	sessions := make([]*Session, 2)
	binds := make([]Binding, 2)
	for i := range sessions {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			binds[i] = Binding{Principal: "owner", RunID: "r-" + randomID(4)}
			sessions[i] = openAt(t, m, binds[i], site.srv.URL+"/p")
		}(i)
	}
	wg.Wait()
	for _, s := range sessions {
		if title := pageEval(t, s, "document.title"); title != "ok" {
			t.Fatalf("an HTTPS page didn't load through inspection: %q", title)
		}
	}
	if sessions[0].px.spki() == sessions[1].px.spki() {
		t.Fatal("two sessions share an inspection key")
	}
	// A redirect from the approved site to an unapproved origin is blocked.
	r := site.srv.URL + "/redirect?to=" + url.QueryEscape(OTHER+"/x")
	_, _ = chromedpEval(sessions[0], fmt.Sprintf("location.href = %q", r))
	time.Sleep(1500 * time.Millisecond)
	if title := pageEval(t, sessions[0], "document.title"); title == "other" {
		t.Fatal("a redirect reached an unapproved origin")
	}
	ca0 := sessions[0].px.ca
	if err := m.Close(sessions[0].ID, binds[0], "test"); err != nil {
		t.Fatal(err)
	}
	if !ca0.destroyed || ca0.key != nil {
		t.Fatal("closing the session didn't destroy its inspection key")
	}
	if _, err := ca0.leafFor("example.com"); err == nil {
		t.Fatal("a destroyed key still signs")
	}
	_ = m.Close(sessions[1].ID, binds[1], "test")
}

func chromedpEval(s *Session, js string) (string, error) {
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
	defer cancel()
	return chromedp.Run(ctx, chromedp.Evaluate[string](js))
}

// The proxy itself, without Chrome: fronting, foreign-origin WebSockets and
// writes, plaintext ws://, private addresses (DNS rebinding) all refused.
func TestTLS_ProxyRefusals(t *testing.T) {
	ca := newTestCA(t)
	site := newTLSSite(t, ca, nil)
	px, err := startProxy(true)
	if err != nil {
		t.Fatal(err)
	}
	defer px.close()
	px.open.Store(true)
	px.roots = ca.pool
	var mu sync.Mutex
	var recs []string
	px.onRecord = func(kind, status, _, _, _ string) {
		mu.Lock()
		recs = append(recs, kind+"/"+status)
		mu.Unlock()
	}
	hostport := strings.TrimPrefix(site.srv.URL, "https://")
	origin := "https://" + hostport
	trust := x509.NewCertPool()
	trust.AddCert(px.ca.cert)
	connect := func(sni string) (*tls.Conn, error) {
		c, err := net.Dial("tcp", px.addr())
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", hostport, hostport)
		br := bufio.NewReader(c)
		resp, err := http.ReadResponse(br, nil) //nolint:bodyclose // the test's connection or server is closed instead
		if err != nil || resp.StatusCode != 200 {
			c.Close()
			return nil, fmt.Errorf("connect: %v %v", resp, err)
		}
		tc := tls.Client(c, &tls.Config{ServerName: sni, RootCAs: trust})
		return tc, tc.Handshake()
	}
	do := func(req string) int {
		tc, err := connect("127.0.0.1")
		if err != nil {
			t.Fatal(err)
		}
		defer tc.Close()
		_, _ = io.WriteString(tc, req)
		resp, err := http.ReadResponse(bufio.NewReader(tc), nil) //nolint:bodyclose // the test's connection or server is closed instead
		if err != nil {
			return 0
		}
		return resp.StatusCode
	}
	if _, err := connect("evil.example"); err == nil {
		t.Error("a TLS handshake with another SNI (fronting) succeeded")
	}
	if code := do("GET / HTTP/1.1\r\nHost: evil.example\r\n\r\n"); code != http.StatusMisdirectedRequest {
		t.Errorf("a request for another Host got %d", code)
	}
	ws := "GET /ws HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\nOrigin: %s\r\n\r\n"
	if code := do(fmt.Sprintf(ws, hostport, "https://attacker.example")); code != http.StatusForbidden {
		t.Errorf("a foreign-origin WebSocket got %d", code)
	}
	if code := do(fmt.Sprintf(ws, hostport, origin)); code != http.StatusSwitchingProtocols {
		t.Errorf("a same-origin WebSocket got %d", code)
	}
	post := "POST /x HTTP/1.1\r\nHost: %s\r\nOrigin: %s\r\nContent-Length: 1\r\n\r\nx"
	if code := do(fmt.Sprintf(post, hostport, "https://attacker.example")); code != http.StatusForbidden {
		t.Errorf("a cross-origin write got %d", code)
	}
	if code := do(fmt.Sprintf(post, hostport, origin)); code != http.StatusOK {
		t.Errorf("a same-origin write got %d", code)
	}
	if got := site.gotWrites(); len(got) != 1 {
		t.Errorf("writes the site saw: %v (want only the same-origin one)", got)
	}
	// A destination that resolves to a private address is refused at dial
	// time (no allow-loopback here), whatever the name said earlier.
	px2, _ := startProxy(false)
	defer px2.close()
	px2.open.Store(true)
	c, _ := net.Dial("tcp", px2.addr())
	fmt.Fprintf(c, "CONNECT 10.255.255.1:443 HTTP/1.1\r\nHost: 10.255.255.1:443\r\n\r\n")
	br := bufio.NewReader(c)
	if resp, err := http.ReadResponse(br, nil); err == nil && resp.StatusCode == 200 { //nolint:bodyclose // the test's connection or server is closed instead
		tc := tls.Client(c, &tls.Config{ServerName: "10.255.255.1", RootCAs: func() *x509.CertPool { p := x509.NewCertPool(); p.AddCert(px2.ca.cert); return p }()})
		if tc.Handshake() == nil {
			_, _ = io.WriteString(tc, "GET / HTTP/1.1\r\nHost: 10.255.255.1\r\n\r\n")
			if r2, err := http.ReadResponse(bufio.NewReader(tc), nil); err == nil && r2.StatusCode != http.StatusBadGateway { //nolint:bodyclose // the test's connection or server is closed instead
				t.Errorf("a private address got %d", r2.StatusCode)
			}
		}
	}
	c.Close()
	mu.Lock()
	t.Logf("records: %v", recs)
	mu.Unlock()
}

// A crashed browser takes its inspection key with it: the crash path stops
// the proxy and destroys the session's CA (requirement: keys destroyed on
// every cleanup path).
func TestTLS_CrashDestroysTheSessionKey(t *testing.T) {
	ca := newTestCA(t)
	m := testManager(t)
	m.upstreamRoots = ca.pool
	site := newTLSSite(t, ca, map[string]string{"/p": "<title>ok</title>"})
	bind := Binding{Principal: "owner", RunID: "r-" + randomID(4)}
	s := openAt(t, m, bind, site.srv.URL+"/p")
	key := s.px.ca
	p, err := os.FindProcess(s.pid)
	if err != nil {
		t.Fatal(err)
	}
	_ = p.Kill()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) && s.Info(false).State != StateCrashed {
		time.Sleep(100 * time.Millisecond)
	}
	if s.Info(false).State != StateCrashed {
		t.Fatal("crash not detected")
	}
	for time.Now().Before(deadline) {
		key.mu.Lock()
		gone := key.destroyed
		key.mu.Unlock()
		if gone {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("a crashed session's inspection key wasn't destroyed")
}

// Chrome trusts exactly this session's key, in its own profile, with no
// general certificate-error bypass, no proxy bypass and no QUIC.
func TestTLS_ChromeFlagsTrustOnlyTheSessionKey(t *testing.T) {
	px, err := startProxy(false)
	if err != nil {
		t.Fatal(err)
	}
	defer px.close()
	got := sessionFlagValues(px.addr(), px.spki())
	if got["ignore-certificate-errors-spki-list"] != px.spki() || px.spki() == "" {
		t.Errorf("the trusted key isn't exactly this session's: %v", got["ignore-certificate-errors-spki-list"])
	}
	for _, bad := range []string{"ignore-certificate-errors", "allow-insecure-localhost", "ignore-ssl-errors", "no-proxy-server"} {
		if _, ok := got[bad]; ok {
			t.Errorf("a general bypass flag is set: %s", bad)
		}
	}
	if got["proxy-bypass-list"] != "<-loopback>" || got["disable-quic"] != true || got["proxy-server"] != "http://"+px.addr() {
		t.Errorf("proxy, bypass or QUIC flags wrong: %v %v %v", got["proxy-server"], got["proxy-bypass-list"], got["disable-quic"])
	}
	if got["webrtc-ip-handling-policy"] != "disable_non_proxied_udp" {
		t.Errorf("WebRTC isn't limited to the proxy: %v", got["webrtc-ip-handling-policy"])
	}
}
