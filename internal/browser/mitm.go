package browser

// Session-isolated TLS inspection (doc 38 §13.11; owner decision 2026-11-15).
//
// Every browser session (and every one-shot visit) has its own CA: an ECDSA
// key made in memory when the proxy starts, never written anywhere, and
// destroyed when the proxy closes. Chrome trusts it only through
// --ignore-certificate-errors-spki-list, which names this one key and
// applies only to chains containing it, in that session's isolated profile;
// nothing is installed in any system or user store, and there is no
// general certificate-error bypass.
//
// The proxy terminates the browser's TLS (HTTP/1.1 only, so WebSockets
// can't hide inside HTTP/2), sees every request, and decides:
//   - a WebSocket handshake goes only to the origin that opened it (the
//     browser-set Origin header equals the destination origin), from any
//     context: page, frame, worker, shared or service worker;
//   - a write (an unsafe method) to another origin goes only if it is the
//     one submission a person approved (the session's grant);
//   - every WebSocket attempt is recorded, allowed or refused, without its
//     payload and with its path only as a hash.
//
// Upstream, the proxy dials through the same checked, pinned dialer as
// before (allow-list, private addresses refused at dial time, so DNS
// rebinding can't steer it) and verifies the server's certificate against
// the system roots; a failure fails the request (502), never relaxes it.
// Any inspection error closes the connection: fail closed.

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// sessionCA is one proxy's in-memory certificate authority.
type sessionCA struct {
	mu        sync.Mutex
	key       *ecdsa.PrivateKey // the CA key (signs leaves)
	leafKey   *ecdsa.PrivateKey // one key for every leaf of this session
	cert      *x509.Certificate
	spki      string // base64(sha256(SubjectPublicKeyInfo)) of the CA key
	leaves    map[string]*tls.Certificate
	destroyed bool
}

var errCADestroyed = errors.New("browser: the session's TLS inspection key is gone")

// maxLeaves bounds the per-session leaf cache.
const maxLeaves = 256

func newSessionCA() (*sessionCA, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return nil, err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "Gubern browser session (this session only)"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(48 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return &sessionCA{key: key, leafKey: leafKey, cert: cert, spki: base64.StdEncoding.EncodeToString(sum[:]),
		leaves: map[string]*tls.Certificate{}}, nil
}

// leafFor returns (and caches) a certificate for host signed by the CA.
func (ca *sessionCA) leafFor(host string) (*tls.Certificate, error) {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	ca.mu.Lock()
	defer ca.mu.Unlock()
	if ca.destroyed {
		return nil, errCADestroyed
	}
	if c, ok := ca.leaves[host]; ok {
		return c, nil
	}
	if len(ca.leaves) >= maxLeaves {
		ca.leaves = map[string]*tls.Certificate{} // bounded: re-signed on demand
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return nil, err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: host},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if ip := net.ParseIP(host); ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	} else {
		tmpl.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &ca.leafKey.PublicKey, ca.key)
	if err != nil {
		return nil, err
	}
	c := &tls.Certificate{Certificate: [][]byte{der, ca.cert.Raw}, PrivateKey: ca.leafKey}
	ca.leaves[host] = c
	return c, nil
}

// destroy zeroes the keys and drops every leaf: after it, nothing can be
// signed or served with this session's identity.
func (ca *sessionCA) destroy() {
	ca.mu.Lock()
	defer ca.mu.Unlock()
	if ca.destroyed {
		return
	}
	ca.destroyed = true
	for _, k := range []*ecdsa.PrivateKey{ca.key, ca.leafKey} {
		if k == nil {
			continue
		}
		// The raw value is touched on purpose: to overwrite it. The key is
		// never used again.
		if d := k.D; d != nil { //nolint:staticcheck // see above
			clear(d.Bits())
			d.SetInt64(0)
		}
	}
	for h, c := range ca.leaves {
		c.PrivateKey = nil
		delete(ca.leaves, h)
	}
	ca.key, ca.leafKey = nil, nil
}

// inspectedOrigin is scheme://host[:port] of a tunnel's destination.
func inspectedOrigin(scheme, hostport string) string {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		return ""
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		return scheme + "://" + host
	}
	return scheme + "://" + host + ":" + port
}

func isWebSocket(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
}

// writeRequest reports an unsafe method (OPTIONS with a body counts).
func writeRequest(r *http.Request) bool {
	m := strings.ToUpper(r.Method)
	if m == "OPTIONS" {
		return r.ContentLength != 0
	}
	return !safeMethod(m)
}

// inspect serves one CONNECT tunnel after the 200: TLS (terminated with the
// session's CA) or plaintext HTTP (ws:// and the like) alike.
func (p *proxy) inspect(client net.Conn, hostport string) {
	defer client.Close()
	host, _, _ := net.SplitHostPort(hostport)
	br := bufio.NewReader(client)
	_ = client.SetReadDeadline(time.Now().Add(15 * time.Second))
	first, err := br.Peek(1)
	if err != nil {
		return
	}
	_ = client.SetReadDeadline(time.Time{})
	conn := net.Conn(&bufConn{Conn: client, r: br})
	scheme := "http"
	if first[0] == 0x16 { // a TLS handshake
		if p.ca == nil {
			p.refused("tls", hostport, "TLS inspection isn't available; the connection was closed")
			return
		}
		srv := tls.Server(conn, &tls.Config{
			MinVersion: tls.VersionTLS12,
			NextProtos: []string{"http/1.1"},
			GetCertificate: func(hi *tls.ClientHelloInfo) (*tls.Certificate, error) {
				// The certificate is always for the CONNECT destination; a
				// different SNI (domain fronting) gets nothing.
				if hi.ServerName != "" && !strings.EqualFold(strings.TrimSuffix(hi.ServerName, "."), host) {
					return nil, fmt.Errorf("SNI %q isn't the tunnel's host", hi.ServerName)
				}
				return p.ca.leafFor(host)
			},
		})
		_ = srv.SetDeadline(time.Now().Add(15 * time.Second))
		if err := srv.Handshake(); err != nil {
			p.refused("tls", hostport, "the browser's TLS handshake failed")
			return
		}
		_ = srv.SetDeadline(time.Time{})
		conn = srv
		scheme = "https"
		br = bufio.NewReader(srv)
	}
	p.serveInspected(conn, br, scheme, hostport)
}

// serveInspected reads requests from the browser on one tunnel and answers
// each, until the browser or the server closes it.
func (p *proxy) serveInspected(conn net.Conn, br *bufio.Reader, scheme, hostport string) {
	origin := inspectedOrigin(scheme, hostport)
	host, _, _ := net.SplitHostPort(hostport)
	var up net.Conn
	var upBr *bufio.Reader
	defer func() {
		if up != nil {
			p.untrack(up)
			_ = up.Close()
		}
	}()
	for {
		// An idle or slow tunnel ends (a request's headers must arrive within
		// the idle window; its body within the body window).
		_ = conn.SetReadDeadline(time.Now().Add(tunnelIdle))
		req, err := http.ReadRequest(br)
		if err != nil {
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(tunnelBody))
		// The request must be for the tunnel's host (no fronting).
		rh := req.Host
		if h, _, err := net.SplitHostPort(rh); err == nil {
			rh = h
		}
		if !strings.EqualFold(strings.Trim(strings.TrimSuffix(rh, "."), "[]"), strings.Trim(host, "[]")) {
			refuse(conn, http.StatusMisdirectedRequest)
			return
		}
		from := req.Header.Get("Origin")
		target := origin + req.URL.RequestURI()
		if isWebSocket(req) {
			if from == "" || from == "null" || !strings.EqualFold(from, origin) {
				p.record("websocket", "blocked", origin, target, "a WebSocket from another origin was refused")
				refuse(conn, http.StatusForbidden)
				return
			}
			p.record("websocket", "opened", origin, target, "a same-origin WebSocket")
			p.relayWebSocket(conn, br, req, scheme, hostport)
			return
		}
		if writeRequest(req) && (from == "" || from == "null" || !strings.EqualFold(from, origin)) {
			if p.writeAllowed == nil || !p.writeAllowed(strings.ToUpper(req.Method), target) {
				p.record("cross-origin-write", "blocked", origin, target, "a write from another origin was refused at the proxy")
				refuse(conn, http.StatusForbidden)
				return
			}
		}
		if up == nil {
			if up, err = p.dialUpstream(scheme, hostport); err != nil {
				p.recordOnce("upstream", "refused", origin, target, "a request to this origin was refused (not approved, private, or its certificate didn't verify)")
				refuse(conn, http.StatusBadGateway)
				return
			}
			upBr = bufio.NewReader(up)
		}
		req.Header.Del("Proxy-Connection")
		req.Header.Del("Proxy-Authorization")
		if err := req.Write(up); err != nil {
			return
		}
		resp, err := http.ReadResponse(upBr, req)
		for err == nil && resp.StatusCode >= 100 && resp.StatusCode < 200 && resp.StatusCode != http.StatusSwitchingProtocols {
			if werr := resp.Write(conn); werr != nil {
				return
			}
			resp, err = http.ReadResponse(upBr, req)
		}
		if err != nil {
			refuse(conn, http.StatusBadGateway)
			return
		}
		if resp.StatusCode == http.StatusSwitchingProtocols {
			// Only a WebSocket handshake may switch protocols here.
			resp.Body.Close()
			refuse(conn, http.StatusBadGateway)
			return
		}
		werr := resp.Write(conn)
		resp.Body.Close()
		if werr != nil || resp.Close || req.Close {
			return
		}
	}
}

// dialUpstream connects to the destination through the checked dialer and,
// for https, verifies the server's certificate (system roots, or the test
// roots); a failure is an error, never a relaxed connection.
func (p *proxy) dialUpstream(scheme, hostport string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	raw, err := p.dial(ctx, hostport)
	if err != nil {
		return nil, err
	}
	if !p.track(raw) {
		_ = raw.Close()
		return nil, fmt.Errorf("%w: the session's proxy is closed", errBlocked)
	}
	if scheme != "https" {
		return raw, nil
	}
	host, _, _ := net.SplitHostPort(hostport)
	c := tls.Client(raw, &tls.Config{ServerName: strings.TrimSuffix(host, "."), RootCAs: p.roots,
		MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}})
	_ = c.SetDeadline(time.Now().Add(15 * time.Second))
	if err := c.Handshake(); err != nil {
		_ = raw.Close()
		return nil, fmt.Errorf("the server's certificate didn't verify: %w", err)
	}
	_ = c.SetDeadline(time.Time{})
	return c, nil
}

// relayWebSocket sends the approved handshake upstream and relays both ways
// (payloads are never read or recorded).
func (p *proxy) relayWebSocket(conn net.Conn, br *bufio.Reader, req *http.Request, scheme, hostport string) {
	up, err := p.dialUpstream(scheme, hostport)
	if err != nil {
		p.recordOnce("upstream", "refused", inspectedOrigin(scheme, hostport), inspectedOrigin(scheme, hostport)+req.URL.RequestURI(),
			"a WebSocket to this origin couldn't be connected (not approved, private, or its certificate didn't verify)")
		refuse(conn, http.StatusBadGateway)
		return
	}
	defer func() {
		p.untrack(up)
		_ = up.Close()
	}()
	req.Header.Del("Proxy-Connection")
	if err := req.Write(up); err != nil {
		return
	}
	upBr := bufio.NewReader(up)
	resp, err := http.ReadResponse(upBr, req)
	if err != nil {
		refuse(conn, http.StatusBadGateway)
		return
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		// Refused upstream: pass the answer on and end the tunnel; nothing
		// further from the browser is relayed.
		_ = resp.Write(conn)
		resp.Body.Close()
		return
	}
	if err := resp.Write(conn); err != nil {
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(up, br)
		if cw, ok := up.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
		close(done)
	}()
	_, _ = io.Copy(conn, upBr)
	_ = conn.Close()
	<-done
}

// track registers a connection so close() ends it (false: already
// closed). Connections are forgotten when the proxy closes.
func (p *proxy) track(c net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed.Load() {
		return false
	}
	if p.conns == nil {
		p.conns = map[net.Conn]bool{}
	}
	p.conns[c] = true
	return true
}

func (p *proxy) untrack(c net.Conn) {
	p.mu.Lock()
	delete(p.conns, c)
	p.mu.Unlock()
}

// refused records a tunnel that couldn't be inspected.
func (p *proxy) refused(kind, hostport, detail string) {
	o := inspectedOrigin("https", hostport)
	p.record(kind, "refused", o, o+"/", detail)
}

// Tunnel windows: idle between requests (and for a request's headers),
// and for a request's body.
var (
	tunnelIdle = 60 * time.Second
	tunnelBody = 5 * time.Minute
)

// recordOnce records a refusal the first time per (kind, origin).
func (p *proxy) recordOnce(kind, status, origin, url, detail string) {
	p.mu.Lock()
	if p.once == nil {
		p.once = map[string]bool{}
	}
	k := kind + "|" + status + "|" + origin
	seen := p.once[k]
	if !seen && len(p.once) >= 4096 {
		seen = true // bounded: under a flood, new names are counted only
	} else {
		p.once[k] = true
	}
	p.mu.Unlock()
	if seen {
		p.blocked.Add(1)
		return
	}
	p.record(kind, status, origin, url, detail)
}

func (p *proxy) record(kind, status, origin, url, detail string) {
	if p.onRecord != nil {
		p.onRecord(kind, status, origin, url, detail)
	}
	if status != "opened" {
		p.blocked.Add(1)
	}
}

func refuse(conn net.Conn, code int) {
	_, _ = fmt.Fprintf(conn, "HTTP/1.1 %d %s\r\nContent-Length: 0\r\nConnection: close\r\n\r\n", code, http.StatusText(code))
}

// bufConn reads through a bufio.Reader that already holds peeked bytes.
type bufConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufConn) Read(b []byte) (int, error) { return c.r.Read(b) }
