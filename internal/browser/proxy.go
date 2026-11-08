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
	mu      sync.Mutex
	hosts   map[string]bool // hosts contacted, for the step record
}

// startProxy listens on loopback. allowLoopback is for tests that serve
// pages from httptest.
func startProxy(allowLoopback bool) (*proxy, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	p := &proxy{ln: ln, allowLo: allowLoopback, hosts: map[string]bool{}}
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

func (p *proxy) close() { _ = p.srv.Close() }

// dial resolves host once, refuses blocked addresses, and dials a checked
// address (pinned: the browser never resolves names itself).
func (p *proxy) dial(ctx context.Context, hostport string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		return nil, err
	}
	if !p.open.Load() && strings.EqualFold(strings.TrimSuffix(host, "."), p.target) {
		p.open.Store(true)
	}
	if !p.open.Load() || browserService(host) {
		p.background.Add(1)
		return nil, fmt.Errorf("%w: browser background request to %s", errBlocked, host)
	}
	if n, err := strconv.Atoi(port); err != nil || (n != 80 && n != 443 && !p.allowLo) {
		p.blocked.Add(1)
		return nil, fmt.Errorf("%w: port %s", errBlocked, port)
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
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	up, err := p.dial(ctx, r.Host)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		_ = up.Close()
		http.Error(w, "no hijack", http.StatusInternalServerError)
		return
	}
	client, buf, err := hj.Hijack()
	if err != nil {
		_ = up.Close()
		return
	}
	if _, err := client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		_ = up.Close()
		_ = client.Close()
		return
	}
	if buf != nil && buf.Reader.Buffered() > 0 {
		pending := make([]byte, buf.Reader.Buffered())
		_, _ = buf.Read(pending)
		_, _ = up.Write(pending)
	}
	go func() { _, _ = io.Copy(up, client); _ = up.Close() }()
	_, _ = io.Copy(client, up)
	_ = client.Close()
}
