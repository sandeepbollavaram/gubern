package cluster

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	ForwardHTTP        = "http"
	ForwardMTLS        = "mtls"
	defaultForwardPort = 7948
	// A distinct metadata format prevents an HTTP follower from treating
	// this port as a management API endpoint.
	forwardMeta = "/mtls/v1/"
)

// Config configures a cluster Manager.
type Config struct {
	Node        *NodeConfig
	RaftDataDir string // "" = in-memory raft stores
	RaftPort    int    // default 7947
	GossipPort  int    // default 7946 (falls back to Node.BindPort)
	SecretKey   []byte // gossip encryption key (16/24/32 bytes); also signs forwarded writes
	Bootstrap   bool   // bootstrap a new cluster (first node)
	// APIAddr is this node's management API address (host:port), shared
	// through gossip so followers can forward writes to the leader.
	APIAddr          string
	ForwardTransport string           // "http" (default) or "mtls"
	ForwardPort      int              // mTLS listener on Node.BindAddr, default 7948
	ForwardClock     func() time.Time // optional mTLS clock, defaults to time.Now
	// Stores are replicated through Raft (registered before Raft starts).
	Stores map[string]Applier
	Peers  []string // gossip peer addresses to join
	Logger *slog.Logger
}

// Manager orchestrates the gossip membership layer and the Raft consensus layer,
// translating gossip member events into Raft voter membership changes.
type Manager struct {
	cfg        Config
	log        *slog.Logger
	gossip     *Gossip
	raft       *RaftNode
	rep        *Replicator
	management http.Handler
	identity   *forwardingTLS
	server     *http.Server
	served     chan struct{}

	mu      sync.Mutex
	started bool
	closed  bool
	stopCh  chan struct{}
}

// NewManager builds a Manager, creating the Gossip and RaftNode but not yet
// joining peers or starting the reconcile loop (that happens in Start).
func NewManager(cfg Config) (*Manager, error) {
	if cfg.Node == nil {
		return nil, errors.New("cluster: Config.Node is required")
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.RaftPort <= 0 {
		cfg.RaftPort = defaultRaftPort
	}

	if cfg.ForwardTransport == "" {
		cfg.ForwardTransport = ForwardHTTP
	}
	meta := cfg.APIAddr
	m := &Manager{log: cfg.Logger, stopCh: make(chan struct{})}
	switch cfg.ForwardTransport {
	case ForwardHTTP:
	case ForwardMTLS:
		if cfg.ForwardPort == 0 {
			cfg.ForwardPort = defaultForwardPort
		}
		if cfg.ForwardPort < 1 || cfg.ForwardPort > 65535 {
			return nil, errors.New("cluster: invalid forwarding port")
		}
		if cfg.ForwardClock == nil {
			cfg.ForwardClock = time.Now
		}
		identity, err := newForwardingTLS(cfg.SecretKey, cfg.Node.ClusterName, cfg.Node.NodeID, cfg.ForwardClock, m.liveMember)
		if err != nil {
			return nil, err
		}
		m.identity = identity
		meta = forwardMeta + strconv.Itoa(cfg.ForwardPort)
	default:
		return nil, errors.New("cluster: invalid forwarding transport")
	}
	m.cfg = cfg
	gossip, err := NewGossip(GossipConfig{
		NodeConfig: cfg.Node,
		SecretKey:  cfg.SecretKey,
		LogOutput:  io.Discard,
		Meta:       []byte(meta),
	})
	if err != nil {
		return nil, err
	}

	// With no secret (only possible in tests) gossip is open as well.
	var raftIdentity *forwardingTLS
	if len(cfg.SecretKey) > 0 {
		raftIdentity, err = newForwardingTLS(cfg.SecretKey, raftDomain(cfg.Node.ClusterName), cfg.Node.NodeID, time.Now, func(string) bool { return true })
		if err != nil {
			_ = gossip.Shutdown()
			return nil, err
		}
	}
	raftNode, err := NewRaftNode(RaftConfig{
		identity:  raftIdentity,
		NodeID:    cfg.Node.NodeID,
		DataDir:   cfg.RaftDataDir,
		BindAddr:  fmt.Sprintf("%s:%d", cfg.Node.BindAddr, cfg.RaftPort),
		Bootstrap: cfg.Bootstrap,
		Stores:    cfg.Stores,
	})
	if err != nil {
		_ = gossip.Shutdown()
		return nil, err
	}

	m.gossip, m.raft = gossip, raftNode
	var forward ForwardFunc
	if m.identity != nil {
		forward = m.forwardSecure
	} else if len(cfg.SecretKey) > 0 {
		forward = HTTPForwarder(cfg.SecretKey, m.apiAddrOf, nil)
	}
	m.rep = NewReplicator(raftNode, forward)
	if m.identity != nil {
		m.management = http.NotFoundHandler()
	} else if len(cfg.SecretKey) > 0 {
		m.management = ApplyHandler(cfg.SecretKey, m.rep)
	}
	return m, nil
}

// Start joins the configured peers via gossip and launches the reconcile loop
// that keeps Raft voter membership in sync with gossip membership. When
// Bootstrap is set it waits (briefly) to become leader before returning.
func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	if m.started {
		m.mu.Unlock()
		return nil
	}
	if m.closed {
		m.mu.Unlock()
		return errors.New("cluster: manager closed")
	}
	if m.identity != nil {
		if err := m.listenSecure(); err != nil {
			m.mu.Unlock()
			return err
		}
	}
	m.started = true
	m.mu.Unlock()

	// Joining peers is best-effort and asynchronous: a node must start promptly
	// even if peers are unreachable (a join to a down peer can block on network
	// timeouts). Gossip anti-entropy reconciles membership once peers come up.
	if len(m.cfg.Peers) > 0 {
		go func() {
			if err := m.gossip.Join(m.cfg.Peers); err != nil {
				m.log.Warn("initial gossip join failed, will retry via gossip", "err", err)
			}
		}()
	}

	if m.cfg.Bootstrap {
		// Give leadership a moment to settle so callers can Apply immediately.
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) && !m.raft.IsLeader() {
			time.Sleep(50 * time.Millisecond)
		}
	}

	go m.reconcileLoop(ctx)

	m.log.Info("cluster started",
		"node_id", m.cfg.Node.NodeID,
		"members", len(m.gossip.Members()),
		"leader", m.raft.IsLeader(),
	)
	return nil
}

// reconcileLoop periodically reconciles Raft voters with the live gossip member
// set: alive gossip members become Raft voters; this runs on the leader only.
func (m *Manager) reconcileLoop(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.stopCh:
			return
		case <-ticker.C:
			m.reconcile()
		}
	}
}

// reconcile adds any alive gossip member that is not yet a Raft voter. Removal of
// confirmed-dead members is handled here too. It is a no-op unless this node is
// the leader (only the leader may change configuration).
func (m *Manager) reconcile() {
	if !m.raft.IsLeader() {
		return
	}
	for _, mem := range m.gossip.Members() {
		if mem.NodeID == m.cfg.Node.NodeID {
			continue
		}
		switch mem.Status {
		case StatusAlive:
			// Best-effort: AddVoter is idempotent for an existing voter.
			if err := m.raft.AddVoter(mem.NodeID, raftAddrFor(mem.Addr, m.cfg.RaftPort), 5*time.Second); err != nil &&
				!errors.Is(err, ErrNotLeader) {
				m.log.Debug("reconcile add voter", "node", mem.NodeID, "err", err)
			}
		case StatusDead, StatusLeft:
			if err := m.raft.RemoveServer(mem.NodeID, 5*time.Second); err != nil &&
				!errors.Is(err, ErrNotLeader) {
				m.log.Debug("reconcile remove server", "node", mem.NodeID, "err", err)
			}
		}
	}
}

// ApplyConfig replicates a config change through Raft. On a follower it returns
// ErrNotLeader (HTTP forwarding to the leader is a later-milestone stub).
func (m *Manager) ApplyConfig(data []byte) error {
	return m.raft.Apply(data, raftApplyTimeout)
}

// Members returns the current gossip view of the cluster.
func (m *Manager) Members() []Member { return m.gossip.Members() }

// FreshCluster reports whether this node bootstrapped a brand-new cluster.
func (m *Manager) FreshCluster() bool { return m.raft.Fresh() }

// Replicator proposes writes to the replicated stores.
func (m *Manager) Replicator() *Replicator { return m.rep }

// ApplyHandler exposes forwarding on the management API only in HTTP mode.
func (m *Manager) ApplyHandler() http.Handler { return m.management }

func (m *Manager) liveMember(id string) bool {
	for _, member := range m.gossip.Members() {
		if member.NodeID == id {
			return member.Status == StatusAlive
		}
	}
	return false
}

// Use the authenticated gossip address, never a URL supplied by the peer.
func (m *Manager) forwardAddr(id string) string {
	for _, mem := range m.gossip.Members() {
		if mem.NodeID != id || mem.Status != StatusAlive {
			continue
		}
		port, ok := strings.CutPrefix(string(mem.Meta), forwardMeta)
		n, err := strconv.ParseUint(port, 10, 16)
		host, _, splitErr := net.SplitHostPort(mem.Addr)
		if !ok || err != nil || n == 0 || splitErr != nil {
			return ""
		}
		return net.JoinHostPort(host, port)
	}
	return ""
}

func (m *Manager) forwardSecure(ctx context.Context, leader string, cmd []byte) ([]byte, error) {
	if !validNode(leader) {
		return nil, errPeer
	}
	// One handshake per proposal binds the current leader and membership.
	// No proxy, connection reuse or fallback to the management API.
	tr := &http.Transport{TLSClientConfig: m.identity.config(leader), DisableKeepAlives: true, TLSHandshakeTimeout: 5 * time.Second}
	client := &http.Client{Transport: tr, Timeout: 15 * time.Second}
	return sendForward(ctx, client, "https", m.forwardAddr(leader), leader, m.cfg.SecretKey, cmd, m.identity.now())
}

// listenSecure binds synchronously so Start cannot report a partial startup.
func (m *Manager) listenSecure() error {
	addr := net.JoinHostPort(m.cfg.Node.BindAddr, strconv.Itoa(m.cfg.ForwardPort))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return errors.New("cluster: cannot bind forwarding listener")
	}
	srv := &http.Server{
		Handler:           applyHandler(m.cfg.SecretKey, m.rep, m.identity),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 20 * time.Second,
		MaxHeaderBytes: 8192,
		// TLS handshake errors can contain peer-controlled certificate details.
		ErrorLog: log.New(io.Discard, "", 0),
	}
	srv.SetKeepAlivesEnabled(false)
	m.server = srv
	m.served = make(chan struct{})
	go func() {
		defer close(m.served)
		if err := srv.Serve(tls.NewListener(ln, m.identity.config(""))); err != nil && !errors.Is(err, http.ErrServerClosed) {
			m.log.Error("cluster forwarding listener stopped")
		}
	}()
	return nil
}

// apiAddrOf returns a member's management API address from its gossip
// metadata.
func (m *Manager) apiAddrOf(nodeID string) string {
	for _, mem := range m.gossip.Members() {
		if mem.NodeID == nodeID && !strings.HasPrefix(string(mem.Meta), forwardMeta) {
			return string(mem.Meta)
		}
	}
	return ""
}

// IsLeader reports whether this node is the Raft leader.
func (m *Manager) IsLeader() bool { return m.raft.IsLeader() }

// LeaderAddr returns the current Raft leader address.
func (m *Manager) LeaderAddr() string { return m.raft.LeaderAddr() }

// Shutdown stops the reconcile loop and tears down raft and gossip. It is
// idempotent: repeated calls (e.g. an explicit Shutdown plus a test cleanup
// hook) are no-ops after the first.
func (m *Manager) Shutdown() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	if m.started {
		close(m.stopCh)
		m.started = false
	}
	m.mu.Unlock()

	var errs []error
	if m.server != nil {
		if err := m.server.Close(); err != nil {
			errs = append(errs, err)
		}
		<-m.served
	}
	if err := m.raft.Shutdown(); err != nil {
		errs = append(errs, err)
	}
	if err := m.gossip.Shutdown(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// raftAddrFor derives a peer's Raft address from its gossip address by replacing
// the port with the cluster's Raft port.
func raftAddrFor(gossipAddr string, raftPort int) string {
	host := gossipAddr
	if h, _, err := net.SplitHostPort(gossipAddr); err == nil {
		host = h
	}
	return fmt.Sprintf("%s:%d", host, raftPort)
}
