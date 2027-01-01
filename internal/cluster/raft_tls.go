package cluster

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"log/slog"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/hashicorp/raft"
)

// Raft between members runs over mutual TLS with certificates derived from
// the cluster secret. Whoever can write to a Raft port can change everything
// the cluster replicates (identities, keys, approvals), so a connection that
// can't prove it holds the secret never reaches Raft.

// raftHandshake bounds one handshake, and raftPending how many run at once:
// an unproven connection may cost little and not for long.
const (
	raftHandshake = 10 * time.Second
	raftPending   = 64
	raftShare     = raftPending / 4
)

// raftDomain is the trust domain of Raft certificates. It differs from the
// forwarding listener's, so neither accepts the other's, and any cluster name
// will do.
func raftDomain(cluster string) string {
	sum := sha256.Sum256([]byte("gubern raft\n" + cluster))
	return "raft-" + hex.EncodeToString(sum[:16])
}

// raftStream is Raft's transport over mutual TLS.
type raftStream struct {
	ln       net.Listener
	identity *forwardingTLS
	ready    chan net.Conn
	done     chan struct{}
	once     sync.Once
	pending  pendingConns
	refused  occasional
}

// pendingConns are the connections whose handshake is still running. When
// there are too many, the oldest gives way: a handshake takes a moment, so what
// has waited longest is most likely silent. An address that holds more than its
// share goes first, so one that opens them quickly can't push the others out.
type pendingConns struct {
	mu   sync.Mutex
	list []pendingConn // oldest first
}

type pendingConn struct {
	conn net.Conn
	host string
}

func (p *pendingConns) add(c net.Conn) {
	host, _, err := net.SplitHostPort(c.RemoteAddr().String())
	if err != nil {
		host = c.RemoteAddr().String()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.list = append(p.list, pendingConn{c, host})
	if len(p.list) <= raftPending {
		return
	}
	count := map[string]int{}
	most := 0
	for _, q := range p.list {
		count[q.host]++
		most = max(most, count[q.host])
	}
	i := 0
	if most > raftShare {
		i = slices.IndexFunc(p.list, func(q pendingConn) bool { return count[q.host] == most })
	}
	_ = p.list[i].conn.Close() // ends its handshake
	p.list = slices.Delete(p.list, i, i+1)
}

func (p *pendingConns) remove(c net.Conn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.list = slices.DeleteFunc(p.list, func(q pendingConn) bool { return q.conn == c })
}

// occasional logs something that may happen all the time (anyone who reaches
// the port can cause it) at most once a minute, with how often it happened.
type occasional struct {
	mu    sync.Mutex
	last  time.Time
	count int
}

func (o *occasional) warn(msg, member string, err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.count++
	if time.Since(o.last) < time.Minute {
		return
	}
	slog.Warn(msg, "address", member, "err", err, "times", o.count,
		"hint", "a member needs the same cluster secret and name, and a clock within a few hours")
	o.last, o.count = time.Now(), 0
}

func newRaftStream(ln net.Listener, identity *forwardingTLS) *raftStream {
	s := &raftStream{ln: ln, identity: identity, ready: make(chan net.Conn), done: make(chan struct{})}
	go s.accept()
	return s
}

// accept takes connections and hands on the ones whose handshake succeeds.
// Handshakes run beside each other, so a silent caller delays nobody.
func (s *raftStream) accept() {
	for {
		raw, err := s.ln.Accept()
		if err != nil {
			select {
			case <-s.done:
				return
			case <-time.After(50 * time.Millisecond): // a passing error, such as too many open files
				continue
			}
		}
		s.pending.add(raw)
		go func() {
			conn := tls.Server(raw, s.identity.raftConfig(false))
			ctx, cancel := context.WithTimeout(context.Background(), raftHandshake)
			defer cancel()
			err := conn.HandshakeContext(ctx)
			s.pending.remove(raw)
			if err != nil {
				_ = raw.Close()
				s.refused.warn("raft: refused a connection that couldn't prove it is a member", raw.RemoteAddr().String(), err)
				return
			}
			select {
			case s.ready <- conn:
			case <-s.done:
				_ = conn.Close()
			}
		}()
	}
}

// Accept returns the next member's connection.
func (s *raftStream) Accept() (net.Conn, error) {
	select {
	case c := <-s.ready:
		return c, nil
	case <-s.done:
		return nil, net.ErrClosed
	}
}

// Close stops listening.
func (s *raftStream) Close() error {
	err := net.ErrClosed
	s.once.Do(func() {
		close(s.done)
		err = s.ln.Close()
	})
	return err
}

// Addr is the address members reach this one at.
func (s *raftStream) Addr() net.Addr { return s.ln.Addr() }

// Dial connects to a member, which must prove that it is one.
func (s *raftStream) Dial(address raft.ServerAddress, timeout time.Duration) (net.Conn, error) {
	if timeout <= 0 {
		timeout = raftHandshake
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	raw, err := (&net.Dialer{}).DialContext(ctx, "tcp", string(address))
	if err != nil {
		return nil, err
	}
	conn := tls.Client(raw, s.identity.raftConfig(true))
	if err := conn.HandshakeContext(ctx); err != nil {
		_ = raw.Close()
		s.refused.warn("raft: a member's address didn't prove it is a member", string(address), err)
		return nil, err
	}
	return conn, nil
}

// raftConfig asks both ends for a certificate of this cluster. Unlike a
// forwarded write it doesn't ask gossip whether the member is alive: Raft must
// reach a member that gossip has lost sight of.
func (f *forwardingTLS) raftConfig(client bool) *tls.Config {
	cfg := &tls.Config{
		MinVersion: tls.VersionTLS13, Time: f.now, SessionTicketsDisabled: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			_, err := f.identityOf(cs)
			return err
		},
	}
	if client {
		cfg.RootCAs, cfg.ServerName = f.roots, forwardDNS
		cfg.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return f.certificate() }
		return cfg
	}
	cfg.ClientCAs, cfg.ClientAuth = f.roots, tls.RequireAndVerifyClientCert
	cfg.GetCertificate = func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return f.certificate() }
	return cfg
}

// newRaftTransport listens on bindAddr. identity is nil only for an
// in-process test cluster; a Manager always has the cluster secret.
func newRaftTransport(bindAddr string, identity *forwardingTLS, logOut interface{ Write([]byte) (int, error) }) (*raft.NetworkTransport, error) {
	if identity == nil {
		advertise, err := net.ResolveTCPAddr("tcp", bindAddr)
		if err != nil {
			return nil, err
		}
		return raft.NewTCPTransport(bindAddr, advertise, 3, 10*time.Second, logOut)
	}
	ln, err := net.Listen("tcp", bindAddr)
	if err != nil {
		return nil, err
	}
	if a, ok := ln.Addr().(*net.TCPAddr); !ok || a.IP == nil || a.IP.IsUnspecified() {
		_ = ln.Close()
		return nil, errors.New("the bind address must be one that other members can reach, not 0.0.0.0")
	}
	return raft.NewNetworkTransport(newRaftStream(ln, identity), 3, 10*time.Second, logOut), nil
}
