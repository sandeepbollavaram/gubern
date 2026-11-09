package cluster

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/hashicorp/raft"
	raftboltdb "github.com/hashicorp/raft-boltdb/v2"
)

// ErrNotLeader is returned by Apply when this node is not the Raft leader.
var ErrNotLeader = errors.New("cluster: not the leader")

// defaultRaftPort is the Raft TCP port used when none is supplied.
const defaultRaftPort = 7947

// raftApplyTimeout bounds a single Apply round trip when none is given.
const raftApplyTimeout = 10 * time.Second

// RaftConfig configures a RaftNode.
type RaftConfig struct {
	NodeID    string // Raft server ID (use the cluster NodeID)
	DataDir   string // on-disk log, stable and snapshot stores; "" keeps them in memory (tests)
	BindAddr  string // Raft TCP bind address (host:port); port defaults to 7947
	Bootstrap bool   // true for the first node, which bootstraps the cluster
	// Stores are the replicated stores. They are registered before Raft
	// starts, so entries replayed at startup reach them.
	Stores map[string]Applier
}

// RaftNode wraps a hashicorp/raft instance plus its transport and FSM, providing
// the cluster-config replication primitives Gubern needs.
type RaftNode struct {
	cfg   RaftConfig
	raft  *raft.Raft
	trans *raft.NetworkTransport
	fsm   *multiFSM
	addr  string
	store io.Closer // the BoltDB store when DataDir is set
	fresh bool      // this node bootstrapped a brand-new cluster
}

// NewRaftNode builds and starts a Raft node. With a DataDir, the log and
// stable stores live in a BoltDB file (raft.db) and snapshots in files beside
// it, so a restarted node keeps its term, vote and log. With an empty DataDir
// they are in memory (tests). When Bootstrap is set and the node has no
// existing state, it bootstraps a single-node cluster and becomes leader.
func NewRaftNode(cfg RaftConfig) (*RaftNode, error) {
	if cfg.NodeID == "" {
		return nil, errors.New("cluster: RaftConfig.NodeID is required")
	}
	bindAddr := cfg.BindAddr
	if bindAddr == "" {
		bindAddr = fmt.Sprintf("127.0.0.1:%d", defaultRaftPort)
	}

	rc := raft.DefaultConfig()
	rc.LocalID = raft.ServerID(cfg.NodeID)
	rc.LogOutput = io.Discard

	advertise, err := net.ResolveTCPAddr("tcp", bindAddr)
	if err != nil {
		return nil, fmt.Errorf("cluster: resolving raft bind addr: %w", err)
	}
	trans, err := raft.NewTCPTransport(bindAddr, advertise, 3, 10*time.Second, io.Discard)
	if err != nil {
		return nil, fmt.Errorf("cluster: creating raft transport: %w", err)
	}

	var (
		logStore    raft.LogStore      = raft.NewInmemStore()
		stableStore raft.StableStore   = logStore.(*raft.InmemStore)
		snapStore   raft.SnapshotStore = raft.NewInmemSnapshotStore()
		closer      io.Closer
	)
	if cfg.DataDir != "" {
		if mkErr := os.MkdirAll(cfg.DataDir, 0o700); mkErr != nil {
			_ = trans.Close()
			return nil, fmt.Errorf("cluster: creating raft data dir: %w", mkErr)
		}
		bolt, bErr := raftboltdb.New(raftboltdb.Options{Path: filepath.Join(cfg.DataDir, "raft.db")})
		if bErr != nil {
			_ = trans.Close()
			return nil, fmt.Errorf("cluster: opening raft log store: %w", bErr)
		}
		snaps, sErr := raft.NewFileSnapshotStore(cfg.DataDir, 2, io.Discard)
		if sErr != nil {
			_ = bolt.Close()
			_ = trans.Close()
			return nil, fmt.Errorf("cluster: opening raft snapshot store: %w", sErr)
		}
		cached, cErr := raft.NewLogCache(512, bolt)
		if cErr != nil {
			_ = bolt.Close()
			_ = trans.Close()
			return nil, fmt.Errorf("cluster: raft log cache: %w", cErr)
		}
		logStore, stableStore, snapStore, closer = cached, bolt, snaps, bolt
	}
	fail := func(err error) (*RaftNode, error) {
		_ = trans.Close()
		if closer != nil {
			_ = closer.Close()
		}
		return nil, err
	}

	existing, err := raft.HasExistingState(logStore, stableStore, snapStore)
	if err != nil {
		return fail(fmt.Errorf("cluster: reading raft state: %w", err))
	}

	fsm := newMultiFSM()
	for name, a := range cfg.Stores {
		fsm.register(name, a)
	}
	r, err := raft.NewRaft(rc, fsm, logStore, stableStore, snapStore, trans)
	if err != nil {
		return fail(fmt.Errorf("cluster: creating raft: %w", err))
	}

	// A node with state on disk rejoins with its stored configuration; only a
	// fresh node bootstraps.
	if cfg.Bootstrap && !existing {
		fut := r.BootstrapCluster(raft.Configuration{
			Servers: []raft.Server{{
				ID:      rc.LocalID,
				Address: trans.LocalAddr(),
			}},
		})
		if err := fut.Error(); err != nil && !errors.Is(err, raft.ErrCantBootstrap) {
			_ = r.Shutdown().Error()
			return fail(fmt.Errorf("cluster: bootstrapping cluster: %w", err))
		}
	}

	return &RaftNode{cfg: cfg, raft: r, trans: trans, fsm: fsm, addr: string(trans.LocalAddr()), store: closer,
		fresh: cfg.Bootstrap && !existing}, nil
}

// applyEntry proposes a log entry on the leader and returns the FSM's
// response once it is committed and applied.
func (n *RaftNode) applyEntry(data []byte, timeout time.Duration) (interface{}, uint64, error) {
	if n.raft.State() != raft.Leader {
		return nil, 0, ErrNotLeader
	}
	if timeout <= 0 {
		timeout = raftApplyTimeout
	}
	fut := n.raft.Apply(data, timeout)
	if err := fut.Error(); err != nil {
		if errors.Is(err, raft.ErrNotLeader) || errors.Is(err, raft.ErrLeadershipLost) {
			return nil, 0, ErrNotLeader
		}
		return nil, 0, fmt.Errorf("cluster: applying command: %w", err)
	}
	return fut.Response(), fut.Index(), nil
}

// waitApplied blocks until this node has applied the log up to index, so a
// write forwarded to the leader is visible locally before the caller reads.
func (n *RaftNode) waitApplied(index uint64, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for n.fsm.applied.Load() < index {
		if time.Now().After(deadline) {
			return fmt.Errorf("cluster: entry %d not applied locally within %s", index, timeout)
		}
		time.Sleep(2 * time.Millisecond)
	}
	return nil
}

// barrier waits until the leader has applied everything it committed.
func (n *RaftNode) barrier(timeout time.Duration) error {
	if err := n.raft.Barrier(timeout).Error(); err != nil {
		return fmt.Errorf("cluster: barrier: %w", err)
	}
	return nil
}

// Fresh reports whether this node bootstrapped a brand-new cluster on this
// start (no Raft state existed). That node seeds the replicated stores.
func (n *RaftNode) Fresh() bool { return n.fresh }

// LeaderID returns the current leader's Raft server id, or "" if unknown.
func (n *RaftNode) LeaderID() string {
	_, id := n.raft.LeaderWithID()
	return string(id)
}

// Apply submits a command to the Raft log. It returns ErrNotLeader when this
// node is not the leader. timeout=0 uses raftApplyTimeout.
func (n *RaftNode) Apply(cmd []byte, timeout time.Duration) error {
	if n.raft.State() != raft.Leader {
		return ErrNotLeader
	}
	if timeout <= 0 {
		timeout = raftApplyTimeout
	}
	fut := n.raft.Apply(cmd, timeout)
	if err := fut.Error(); err != nil {
		if errors.Is(err, raft.ErrNotLeader) {
			return ErrNotLeader
		}
		return fmt.Errorf("cluster: applying command: %w", err)
	}
	return nil
}

// IsLeader reports whether this node is the current Raft leader.
func (n *RaftNode) IsLeader() bool {
	return n.raft.State() == raft.Leader
}

// LeaderAddr returns the current leader's address, or "" if unknown.
func (n *RaftNode) LeaderAddr() string {
	return string(n.raft.Leader())
}

// AddVoter adds a voting member to the cluster (leader only).
func (n *RaftNode) AddVoter(id, addr string, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = raftApplyTimeout
	}
	fut := n.raft.AddVoter(raft.ServerID(id), raft.ServerAddress(addr), 0, timeout)
	if err := fut.Error(); err != nil {
		if errors.Is(err, raft.ErrNotLeader) {
			return ErrNotLeader
		}
		return fmt.Errorf("cluster: adding voter %s: %w", id, err)
	}
	return nil
}

// RemoveServer removes a member from the cluster (leader only).
func (n *RaftNode) RemoveServer(id string, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = raftApplyTimeout
	}
	fut := n.raft.RemoveServer(raft.ServerID(id), 0, timeout)
	if err := fut.Error(); err != nil {
		if errors.Is(err, raft.ErrNotLeader) {
			return ErrNotLeader
		}
		return fmt.Errorf("cluster: removing server %s: %w", id, err)
	}
	return nil
}

// Addr returns this node's Raft transport address.
func (n *RaftNode) Addr() string { return n.addr }

// Shutdown stops the Raft node and closes its transport and stores.
func (n *RaftNode) Shutdown() error {
	if err := n.raft.Shutdown().Error(); err != nil {
		return fmt.Errorf("cluster: shutting down raft: %w", err)
	}
	err := n.trans.Close()
	if n.store != nil {
		if cErr := n.store.Close(); cErr != nil && err == nil {
			err = cErr
		}
	}
	return err
}

// State returns the latest applied replicated config bytes.
func (n *RaftNode) State() []byte {
	n.fsm.mu.Lock()
	defer n.fsm.mu.Unlock()
	return append([]byte(nil), n.fsm.state...)
}

// Snapshot asks Raft to take a snapshot now and compact the log behind it.
func (n *RaftNode) Snapshot() error {
	if err := n.raft.Snapshot().Error(); err != nil {
		return fmt.Errorf("cluster: snapshot: %w", err)
	}
	return nil
}
