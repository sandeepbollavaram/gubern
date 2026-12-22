// Package browser gives agent runs a real browser (Phase 5, Milestone O,
// rung 2), driven over the DevTools protocol with chromedp (decision D5:
// Go-only; it uses the Chrome or Edge already installed).
//
// Every visit gets a fresh headless browser with a throwaway profile, so no
// cookies or logins carry over, and downloads are denied. All its traffic
// goes through a proxy in this process that resolves each host itself and
// dials only checked, pinned addresses: private, loopback, link-local and
// metadata addresses are refused, so a page can't reach the server's
// network or a cloud metadata service, and there is no window between the
// check and the connection. QUIC is off and WebRTC is limited to proxied
// traffic so neither goes around the proxy.
package browser

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sandeepbollavaram/vortex/pkg/safedial"
)

// errBlocked marks a destination the proxy refused.
var errBlocked = errors.New("blocked by Gubern's browser policy")

// proxy is a forward proxy that checks every destination.
type proxy struct {
	ln      net.Listener
	srv     *http.Server
	allowLo bool // tests only: allow loopback destinations
	blocked atomic.Int64
	// target is the visit's host. Until the first request for it arrives
	// only the browser itself is talking (update checks, sign-in, time
	// sync), so nothing else passes; open is set then.
	target     string
	open       atomic.Bool
	background atomic.Int64 // browser-initiated requests refused
	mu         sync.Mutex
	hosts      map[string]bool // hosts contacted, for the step record
	// allow, when non-nil, is the only set of host:port a session's page may
	// reach (BR-M5): every request, not only navigations.
	allow map[string]bool
	// ca terminates the browser's TLS (mitm.go); roots verifies servers
	// upstream (nil: the system roots; tests set their own).
	ca    *sessionCA
	roots *x509.CertPool
	// writeAllowed says whether a write to another origin is the one a
	// person approved (the session's grant); nil: none is.
	writeAllowed func(method, url string) bool
	// onRecord receives what the inspection decided (WebSockets, refused
	// writes, upstream failures) for the session history and audit.
	onRecord func(kind, status, origin, url, detail string)
	once     map[string]bool // recordOnce
	// closed: after close no new upstream connection is dialled and every
	// live tunnel is closed (conns).
	closed atomic.Bool
	conns  map[net.Conn]bool
}

// restrictTo turns on the session allow-list (host:port, lower case).
func (p *proxy) restrictTo(hostports map[string]bool) {
	p.mu.Lock()
	p.allow = hostports
	p.mu.Unlock()
}

// allowOrigin adds an origin's host:port to the allow-list.
func (p *proxy) allowOrigin(origin string) {
	hp := originHostPort(origin)
	if hp == "" {
		return
	}
	p.mu.Lock()
	if p.allow != nil {
		p.allow[hp] = true
	}
	p.mu.Unlock()
}

// disallowOrigin removes an origin's host:port from the allow-list.
func (p *proxy) disallowOrigin(origin string) {
	hp := originHostPort(origin)
	p.mu.Lock()
	if p.allow != nil && hp != "" {
		delete(p.allow, hp)
	}
	p.mu.Unlock()
}

// originHostPort maps scheme://host[:port] to host:port.
func originHostPort(origin string) string {
	i := strings.Index(origin, "://")
	if i < 0 {
		return ""
	}
	scheme, host := origin[:i], origin[i+3:]
	if _, _, err := net.SplitHostPort(host); err == nil {
		return strings.ToLower(host)
	}
	port := "80"
	if scheme == "https" {
		port = "443"
	}
	return strings.ToLower(net.JoinHostPort(strings.Trim(host, "[]"), port))
}

// allowed reports whether host:port may be reached under the allow-list.
func (p *proxy) allowed(hostport string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.allow == nil {
		return true
	}
	h, port, err := net.SplitHostPort(hostport)
	if err != nil {
		return false
	}
	return p.allow[strings.ToLower(net.JoinHostPort(strings.TrimSuffix(h, "."), port))]
}

// startProxy listens on loopback. allowLoopback is for tests that serve
// pages from httptest.
func startProxy(allowLoopback bool) (*proxy, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	ca, err := newSessionCA()
	if err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("browser: creating the session's TLS inspection key: %w", err)
	}
	p := &proxy{ln: ln, allowLo: allowLoopback, hosts: map[string]bool{}, ca: ca}
	p.srv = &http.Server{Handler: p, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = p.srv.Serve(ln) }()
	return p, nil
}

func (p *proxy) addr() string { return p.ln.Addr().String() }

// browserService reports hosts the browser itself calls (updates, sign-in,
// safe-browsing lists, model downloads, telemetry). Pages don't need them,
// and an agent's browser must not phone home.
func browserService(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	switch h {
	case "accounts.google.com", "update.googleapis.com", "safebrowsing.googleapis.com",
		"optimizationguide-pa.googleapis.com", "content-autofill.googleapis.com",
		"edge.microsoft.com", "config.edge.skype.com", "edge-enterprise.activity.windows.com":
		return true
	}
	for _, suf := range []string{".gvt1.com", ".gvt2.com", ".clients.google.com", ".update.microsoft.com", ".smartscreen.microsoft.com"} {
		if strings.HasSuffix(h, suf) {
			return true
		}
	}
	// clients1..clients6.google.com: update and sync endpoints.
	return strings.HasPrefix(h, "clients") && strings.HasSuffix(h, ".google.com") && len(h) <= len("clients6.google.com")
}

// close stops the proxy and destroys its CA keys.
func (p *proxy) close() {
	p.closed.Store(true)
	_ = p.srv.Close()
	p.mu.Lock()
	for c := range p.conns {
		_ = c.Close()
	}
	p.conns = nil
	p.mu.Unlock()
	if p.ca != nil {
		p.ca.destroy()
	}
}

// spki is the session CA's key hash for Chrome's
// --ignore-certificate-errors-spki-list (this key only).
func (p *proxy) spki() string { return p.ca.spki }

// dial resolves host once, refuses blocked addresses, and dials a checked
// address (pinned: the browser never resolves names itself).
func (p *proxy) dial(ctx context.Context, hostport string) (net.Conn, error) {
	if p.closed.Load() {
		return nil, fmt.Errorf("%w: the session's proxy is closed", errBlocked)
	}
	host, port, err := p.check(hostport)
	if err != nil {
		return nil, err
	}
	var ips []net.IP
	if ip := net.ParseIP(host); ip != nil {
		ips = []net.IP{ip}
	} else {
		if ips, err = net.DefaultResolver.LookupIP(ctx, "ip", host); err != nil {
			return nil, err
		}
	}
	for _, ip := range ips {
		if p.allowLo && ip.IsLoopback() {
			continue
		}
		if safedial.IsBlockedIP(ip) {
			p.blocked.Add(1)
			return nil, fmt.Errorf("%w: %s is %s", errBlocked, host, ip)
		}
	}
	p.mu.Lock()
	p.hosts[host] = true
	p.mu.Unlock()
	d := net.Dialer{Timeout: 10 * time.Second}
	var last error
	for _, ip := range ips {
		c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), port))
		if err == nil {
			return c, nil
		}
		last = err
	}
	return nil, last
}

// check applies the destination policy without connecting: background
// traffic, the session allow-list, ports.
func (p *proxy) check(hostport string) (string, string, error) {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		return "", "", err
	}
	if !p.open.Load() && strings.EqualFold(strings.TrimSuffix(host, "."), p.target) {
		p.open.Store(true)
	}
	if !p.open.Load() || browserService(host) {
		p.background.Add(1)
		return "", "", fmt.Errorf("%w: browser background request to %s", errBlocked, host)
	}
	if !p.allowed(hostport) {
		p.blocked.Add(1)
		return "", "", fmt.Errorf("%w: %s isn't an approved origin for this session", errBlocked, host)
	}
	if n, err := strconv.Atoi(port); err != nil || (n != 80 && n != 443 && !p.allowLo) {
		p.blocked.Add(1)
		return "", "", fmt.Errorf("%w: port %s", errBlocked, port)
	}
	return host, port, nil
}

func (p *proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.tunnel(w, r)
		return
	}
	if r.URL.Scheme != "http" || r.URL.Host == "" {
		http.Error(w, "only http and https", http.StatusForbidden)
		return
	}
	hostport := r.URL.Host
	if _, _, err := net.SplitHostPort(hostport); err != nil {
		hostport = net.JoinHostPort(hostport, "80")
	}
	origin := inspectedOrigin("http", hostport)
	from := r.Header.Get("Origin")
	if isWebSocket(r) && (from == "" || from == "null" || !strings.EqualFold(from, origin)) {
		p.record("websocket", "blocked", origin, r.URL.String(), "a WebSocket from another origin was refused")
		http.Error(w, "refused", http.StatusForbidden)
		return
	}
	if writeRequest(r) && (from == "" || from == "null" || !strings.EqualFold(from, origin)) &&
		(p.writeAllowed == nil || !p.writeAllowed(strings.ToUpper(r.Method), r.URL.String())) {
		p.record("cross-origin-write", "blocked", origin, r.URL.String(), "a write from another origin was refused at the proxy")
		http.Error(w, "refused", http.StatusForbidden)
		return
	}
	tr := &http.Transport{
		DialContext:       func(ctx context.Context, _, _ string) (net.Conn, error) { return p.dial(ctx, hostport) },
		DisableKeepAlives: true,
	}
	out := r.Clone(r.Context())
	out.RequestURI = ""
	out.Header.Del("Proxy-Connection")
	out.Header.Del("Proxy-Authorization")
	resp, err := tr.RoundTrip(out) // redirects go back to the browser, through here again
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	defer resp.Body.Close()
	for k, vs := range resp.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (p *proxy) tunnel(w http.ResponseWriter, r *http.Request) {
	if _, _, err := net.SplitHostPort(r.Host); err != nil || p.closed.Load() {
		http.Error(w, "refused", http.StatusForbidden)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "no hijack", http.StatusInternalServerError)
		return
	}
	client, buf, err := hj.Hijack()
	if err != nil {
		return
	}
	if _, err := client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		_ = client.Close()
		return
	}
	// Every tunnel is inspected (mitm.go): the browser's TLS ends here and
	// each request is decided; nothing is relayed blind.
	var conn net.Conn = client
	if buf != nil {
		conn = &bufConn{Conn: client, r: buf.Reader}
	}
	p.mu.Lock()
	if p.closed.Load() {
		p.mu.Unlock()
		_ = client.Close()
		return
	}
	if p.conns == nil {
		p.conns = map[net.Conn]bool{}
	}
	p.conns[client] = true
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.conns, client)
		p.mu.Unlock()
	}()
	p.inspect(conn, r.Host)
}
