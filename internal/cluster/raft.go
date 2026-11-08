package cluster

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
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
}

// RaftNode wraps a hashicorp/raft instance plus its transport and FSM, providing
// the cluster-config replication primitives Gubern needs.
type RaftNode struct {
	cfg   RaftConfig
	raft  *raft.Raft
	trans *raft.NetworkTransport
	fsm   *configFSM
	addr  string
	store io.Closer // the BoltDB store when DataDir is set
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

	fsm := &configFSM{}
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

	return &RaftNode{cfg: cfg, raft: r, trans: trans, fsm: fsm, addr: string(trans.LocalAddr()), store: closer}, nil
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

// configFSM is a minimal Raft FSM that holds the latest replicated config bytes.
// Config replication is last-write-wins: each Apply replaces the stored state.
type configFSM struct {
	mu    sync.Mutex
	state []byte
}

// Apply stores the committed command as the current config state.
func (f *configFSM) Apply(log *raft.Log) interface{} {
	f.mu.Lock()
	f.state = append([]byte(nil), log.Data...)
	f.mu.Unlock()
	return nil
}

// Snapshot returns a point-in-time copy of the config state.
func (f *configFSM) Snapshot() (raft.FSMSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return &configSnapshot{state: append([]byte(nil), f.state...)}, nil
}

// Restore replaces the config state from a snapshot.
func (f *configFSM) Restore(rc io.ReadCloser) error {
	defer func() { _ = rc.Close() }()
	data, err := io.ReadAll(rc)
	if err != nil {
		return err
	}
	f.mu.Lock()
	f.state = data
	f.mu.Unlock()
	return nil
}

// configSnapshot persists the config state to a snapshot sink.
type configSnapshot struct {
	state []byte
}

func (s *configSnapshot) Persist(sink raft.SnapshotSink) error {
	if _, err := sink.Write(s.state); err != nil {
		_ = sink.Cancel()
		return err
	}
	return sink.Close()
}

func (s *configSnapshot) Release() {}
