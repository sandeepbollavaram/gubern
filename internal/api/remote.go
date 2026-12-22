package api

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// Remote access (design G1, roadmap R2). Plain HTTP stays on loopback; other
// devices reach the same handler over a TLS listener whose certificate they
// pin at pairing. Both listeners serve the same mux, authentication and
// authorization: TLS changes the transport, never the trust.

// ManagementTLS describes the TLS listener devices pair with.
type ManagementTLS struct {
	Listen string `json:"listen"` // the first listener (kept for older clients)
	// Listens is every TLS listener (R10: LAN plus VPN, say).
	Listens     []string  `json:"listens,omitempty"`
	Fingerprint string    `json:"fingerprint"` // SHA-256 of the leaf, lowercase hex; devices pin it
	NotAfter    time.Time `json:"not_after"`
	// URLs are the addresses a device can try, best first: the LAN, then
	// VPN interfaces (Tailscale, WireGuard), then GUBERN_PUBLIC_URL. One
	// certificate, so one pin, covers them all.
	URLs []string `json:"urls,omitempty"`
}

// MachineInfo identifies the server to the people and devices using it:
// approvals show it, so a person can tell which machine an action runs on.
type MachineInfo struct {
	Name string         `json:"name"`
	TLS  *ManagementTLS `json:"tls,omitempty"`
}

// ListenTLS binds the management TLS listeners on addrs (exclusively, like
// the plain listener) with cert: one address, or several (R10, a LAN and a
// VPN interface). Call it before Start; Start serves them next to the plain
// listener and Shutdown stops all of them.
func (s *Server) ListenTLS(addrs []string, cert tls.Certificate, fingerprint string, notAfter time.Time) error {
	if len(addrs) == 0 {
		return errors.New("api: no TLS listen address")
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert},
		// AEAD suites only for TLS 1.2: no CBC-SHA1 (pentest PT-8).
		CipherSuites: []uint16{
			tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256, tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
			tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
			tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256, tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
			tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
		}}
	var lns []net.Listener
	var bound []string
	for _, addr := range addrs {
		ln, err := listenExclusive(addr)
		if err != nil {
			for _, l := range lns {
				_ = l.Close()
			}
			return fmt.Errorf("%s: %w", addr, err)
		}
		lns = append(lns, tls.NewListener(ln, cfg))
		bound = append(bound, ln.Addr().String())
	}
	s.tlsSrv = &http.Server{
		Handler:           s.srv.Handler,
		TLSConfig:         cfg,
		ReadHeaderTimeout: s.srv.ReadHeaderTimeout,
		ReadTimeout:       s.srv.ReadTimeout,
		WriteTimeout:      s.srv.WriteTimeout,
		IdleTimeout:       s.srv.IdleTimeout,
	}
	s.tlsLns = lns
	s.mgmtTLS = &ManagementTLS{Listen: bound[0], Listens: bound, Fingerprint: fingerprint, NotAfter: notAfter}
	return nil
}

// Machine returns this server's identity for clients.
func (s *Server) Machine() MachineInfo {
	name, _ := os.Hostname()
	if s.mgmtTLS == nil {
		return MachineInfo{Name: name}
	}
	t := *s.mgmtTLS
	t.URLs = s.reachableURLs("")
	return MachineInfo{Name: name, TLS: &t}
}

// reachableURLs are the https addresses a device can try for this server,
// best first, without duplicates: first (when set), the LAN address, VPN
// addresses (Tailscale's 100.64.0.0/10, WireGuard and other tunnel
// interfaces), and every GUBERN_PUBLIC_URL entry. Only addresses a TLS
// listener actually covers are offered.
func (s *Server) reachableURLs(first string) []string {
	if s.mgmtTLS == nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	add := func(u string) {
		u = strings.TrimRight(strings.TrimSpace(u), "/")
		if u != "" && !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	add(first)
	for _, v := range publicURLs() {
		add(v)
	}
	if ip := lanAddress(); ip != "" {
		if port := s.tlsPortFor(ip); port != "" {
			add("https://" + net.JoinHostPort(ip, port))
		}
	}
	for _, ip := range vpnAddresses() {
		if port := s.tlsPortFor(ip); port != "" {
			add("https://" + net.JoinHostPort(ip, port))
		}
	}
	return out
}

// PublicURL is the first GUBERN_PUBLIC_URL entry ("" when unset): the
// address webhooks (Telegram) and pairing use. Later entries are only
// alternates for devices (R10).
func PublicURL() string {
	if v := publicURLs(); len(v) > 0 {
		return v[0]
	}
	return ""
}

// publicURLs is GUBERN_PUBLIC_URL split on commas (a VPN name such as a
// Tailscale MagicDNS host, a port-forward, ...).
func publicURLs() []string {
	var out []string
	for _, v := range strings.Split(os.Getenv("GUBERN_PUBLIC_URL"), ",") {
		if v = strings.TrimRight(strings.TrimSpace(v), "/"); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// tlsCovers reports whether a TLS listener accepts connections to ip: a
// wildcard listener covers every address; otherwise the IP must be bound.
func (s *Server) tlsCovers(ip string) bool { return s.tlsPortFor(ip) != "" }

// tlsPortFor is the port of the TLS listener that accepts connections to ip:
// one bound to ip itself first, else a wildcard one; "" when none does.
func (s *Server) tlsPortFor(ip string) string {
	listens := s.mgmtTLS.Listens
	if len(listens) == 0 {
		listens = []string{s.mgmtTLS.Listen}
	}
	wild := ""
	for _, l := range listens {
		h, port, err := net.SplitHostPort(l)
		if err != nil {
			continue
		}
		if h == ip {
			return port
		}
		if p := net.ParseIP(h); wild == "" && (h == "" || (p != nil && p.IsUnspecified())) {
			wild = port
		}
	}
	return wild
}

// tailnet is Tailscale's address range (CGNAT, 100.64.0.0/10).
var tailnet = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}

// vpnAddresses are this machine's IPv4 addresses on VPN interfaces: any
// address in Tailscale's range, or on an interface named like a tunnel
// (tailscale, wireguard, wg0, zerotier). The pairing link offers them after
// the LAN address, so the phone can reach Gubern away from home.
func vpnAddresses() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []string
	for _, i := range ifaces {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		name := strings.ToLower(i.Name)
		tunnel := strings.Contains(name, "tailscale") || strings.Contains(name, "wireguard") || strings.HasPrefix(name, "wg") || strings.Contains(name, "zerotier")
		addrs, err := i.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok || n.IP.To4() == nil {
				continue
			}
			if tunnel || tailnet.Contains(n.IP) {
				out = append(out, n.IP.String())
			}
		}
	}
	return out
}

// tlsPort is the TLS listener's port, or "" when it isn't on.
func (s *Server) tlsPort() string {
	if s.mgmtTLS == nil {
		return ""
	}
	_, port, err := net.SplitHostPort(s.mgmtTLS.Listen)
	if err != nil {
		return ""
	}
	return port
}

// lanAddress is the address a device on the same network should use to
// reach this machine. It takes up, broadcast-capable interfaces (so VPN and
// tunnel interfaces such as WARP or WireGuard, which are point-to-point, are
// left out; a VPN address is set with GUBERN_PUBLIC_URL), skips virtual
// adapters by name (WSL, Hyper-V, Docker, VirtualBox, VMware), and prefers
// one with a default gateway, then private (RFC 1918) addresses.
func lanAddress() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	return pickLANAddress(ifaces, gatewayInterfaces(), func(i net.Interface) ([]net.Addr, error) { return i.Addrs() })
}

var virtualAdapter = []string{"vethernet", "wsl", "hyper-v", "docker", "br-", "virbr", "veth", "vboxnet", "virtualbox", "vmware", "vmnet"}

func pickLANAddress(ifaces []net.Interface, gateways map[string]bool, addrs func(net.Interface) ([]net.Addr, error)) string {
	best, bestRank := "", -1
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 || ifc.Flags&net.FlagBroadcast == 0 {
			continue
		}
		name := strings.ToLower(ifc.Name)
		virtual := false
		for _, v := range virtualAdapter {
			if strings.Contains(name, v) {
				virtual = true
				break
			}
		}
		if virtual {
			continue
		}
		as, err := addrs(ifc)
		if err != nil {
			continue
		}
		for _, a := range as {
			ipn, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip := ipn.IP.To4()
			if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
				continue
			}
			rank := 0
			if ip.IsPrivate() {
				rank = 1
			}
			if gateways[ifc.Name] {
				rank += 2
			}
			if rank > bestRank {
				best, bestRank = ip.String(), rank
			}
		}
	}
	return best
}
