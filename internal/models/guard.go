package models

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"time"
)

// LocalAddr reports an address that stays on this machine or its private
// network: loopback, or a private range (10/8, 172.16/12, 192.168/16,
// fc00::/7). Link-local is excluded: it includes cloud metadata endpoints.
func LocalAddr(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsValid() && (a.IsLoopback() || a.IsPrivate())
}

// OfflineGuard is the network half of strict offline (INV-9): the model
// gateway's HTTP transport. While On reports true, every request goes
// through a transport that uses no proxy and connects only after resolving
// the host and finding every address local; the address it checked is the
// address it dials (no second lookup a DNS answer could change). Off, it
// is the inner transport unchanged.
type OfflineGuard struct {
	inner  http.RoundTripper
	on     func() bool
	strict *http.Transport
	// lookup resolves a host (tests replace it).
	lookup func(ctx context.Context, host string) ([]netip.Addr, error)
}

// NewOfflineGuard wraps inner (nil: http.DefaultTransport).
func NewOfflineGuard(inner http.RoundTripper, on func() bool) *OfflineGuard {
	if inner == nil {
		inner = http.DefaultTransport
	}
	g := &OfflineGuard{inner: inner, on: on}
	g.lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
		return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	}
	g.strict = &http.Transport{
		Proxy:                 nil, // never a proxy: it would carry the call off the machine
		DialContext:           g.dial,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
	return g
}

// RoundTrip sends req through the strict transport while offline is on.
func (g *OfflineGuard) RoundTrip(req *http.Request) (*http.Response, error) {
	if g.on == nil || !g.on() {
		return g.inner.RoundTrip(req)
	}
	return g.strict.RoundTrip(req)
}

func (g *OfflineGuard) dial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("%w (%s)", ErrOffline, address)
	}
	var addrs []netip.Addr
	if a, perr := netip.ParseAddr(host); perr == nil {
		addrs = []netip.Addr{a}
	} else if addrs, err = g.lookup(ctx, host); err != nil || len(addrs) == 0 {
		return nil, fmt.Errorf("%w: %s doesn't resolve to a local address", ErrOffline, host)
	}
	for _, a := range addrs {
		if !LocalAddr(a) {
			return nil, fmt.Errorf("%w: %s resolves to %s, outside this machine and its private network", ErrOffline, host, a)
		}
	}
	var d net.Dialer
	return d.DialContext(ctx, network, net.JoinHostPort(addrs[0].Unmap().String(), port))
}

// LocalEndpoint reports whether a provider endpoint is local by its URL's
// host alone (an IP literal that is local, or localhost). A name is not
// trusted here: the network guard checks names when it resolves them.
func LocalEndpoint(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if host == "localhost" {
		return true
	}
	a, err := netip.ParseAddr(host)
	return err == nil && LocalAddr(a)
}
