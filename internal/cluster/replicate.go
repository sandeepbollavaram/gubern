package cluster

// Replicated state (Track P.2, design: docs/design/track-p2-replicated-state.md).
//
// A store that must agree across nodes (approvals, identity) registers an
// Applier. Every write becomes a Command in the Raft log; each node applies
// the same commands in the same order, so each node's copy is identical.
// Reads stay local. A write on a follower is forwarded to the leader, which
// stamps the time and proposes it.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hashicorp/raft"
)

// cmdMagic marks a log entry as a replicated Command. Entries without it are
// the legacy raw config bytes (ApplyConfig).
var cmdMagic = []byte{0x00, 'g', 'c', '1'}

// Command is one replicated write.
type Command struct {
	Store string          `json:"store"`
	Op    string          `json:"op"`
	Args  json.RawMessage `json:"args,omitempty"`
	// At is the leader's clock when the command was proposed. Appliers use
	// it instead of time.Now so every node computes the same result.
	At time.Time `json:"at"`
	// Node is the id of the node where the write started.
	Node string `json:"node"`
}

// Applier is a store whose writes are replicated. Apply must be
// deterministic: the same commands in the same order give the same state on
// every node, so it must not read the clock or a random source.
type Applier interface {
	Apply(op string, args []byte, at time.Time, node string) (result []byte, err error)
	// Snapshot writes the store's full replicated state.
	Snapshot(w io.Writer) error
	// Restore replaces the replicated state with a snapshot (empty r: reset).
	Restore(r io.Reader) error
}

// CodedError is an applier error that keeps its identity across nodes:
// Propose returns an error that matches (errors.Is) the sentinel registered
// for the same code with RegisterError.
type CodedError interface {
	error
	Code() string
}

// RemoteError is an applier error returned to the proposing node.
type RemoteError struct {
	Code string
	Msg  string
	is   error
}

func (e *RemoteError) Error() string { return e.Msg }
func (e *RemoteError) Unwrap() error { return e.is }

// ErrNoLeader is returned when a write can't reach a leader.
var ErrNoLeader = errors.New("cluster: no leader; replicated stores are read-only until one is elected")

// applyResult is what the FSM returns for a Command.
type applyResult struct {
	Data []byte `json:"data,omitempty"`
	Code string `json:"code,omitempty"`
	Err  string `json:"err,omitempty"`
	// Index is the log index of the entry, so a follower can wait until it
	// has applied it too (read your own writes).
	Index uint64 `json:"index,omitempty"`
}

// ForwardFunc sends an encoded Command to the leader (by Raft server id) and
// returns the encoded applyResult. The cmd layer implements it over HTTP.
type ForwardFunc func(ctx context.Context, leaderID string, cmd []byte) ([]byte, error)

// Replicator proposes Commands and routes applied ones to their stores.
type Replicator struct {
	node    *RaftNode
	fsm     *multiFSM
	nodeID  string
	now     func() time.Time
	forward ForwardFunc

	mu     sync.RWMutex
	errors map[string]error
}

// NewReplicator wires a Replicator to a Raft node.
func NewReplicator(n *RaftNode, forward ForwardFunc) *Replicator {
	return &Replicator{node: n, fsm: n.fsm, nodeID: n.cfg.NodeID, now: time.Now, forward: forward, errors: map[string]error{}}
}

// Register adds a replicated store. Register every store before the node
// starts applying commands for it (at startup).
func (r *Replicator) Register(store string, a Applier) { r.fsm.register(store, a) }

// RegisterError maps an applier error code to a sentinel, so callers on any
// node can test for it with errors.Is.
func (r *Replicator) RegisterError(code string, sentinel error) {
	r.mu.Lock()
	r.errors[code] = sentinel
	r.mu.Unlock()
}

// NodeID is this node's Raft server id.
func (r *Replicator) NodeID() string { return r.nodeID }

// Propose replicates one write and returns the applier's result once it is
// committed and applied on the leader. On a follower it forwards to the
// leader. args is marshalled to JSON.
func (r *Replicator) Propose(ctx context.Context, store, op string, args any) ([]byte, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, fmt.Errorf("cluster: encoding %s/%s: %w", store, op, err)
	}
	cmd := Command{Store: store, Op: op, Args: raw, Node: r.nodeID}
	var res applyResult
	if r.node.IsLeader() {
		res, err = r.proposeLocal(cmd)
	} else {
		res, err = r.proposeRemote(ctx, cmd)
		if err == nil && res.Index > 0 {
			err = r.node.waitApplied(res.Index, raftApplyTimeout)
		}
	}
	if err != nil {
		return nil, err
	}
	if res.Err != "" {
		return nil, r.remoteErr(res)
	}
	return res.Data, nil
}

// syncStore is a reserved store name: a no-op entry used as a read barrier.
const syncStore = "_sync"

// Sync returns once this node has applied every entry committed before the
// call (a read barrier), so a write that first reads local state sees the
// latest cluster state. On a follower it costs one round trip to the leader.
func (r *Replicator) Sync(ctx context.Context) error {
	if r.node.IsLeader() {
		return r.node.barrier(raftApplyTimeout)
	}
	_, err := r.Propose(ctx, syncStore, "noop", struct{}{})
	return err
}

// HandleForwarded applies a Command forwarded by a follower. Only the leader
// accepts it; it stamps the time itself.
func (r *Replicator) HandleForwarded(encoded []byte) ([]byte, error) {
	var cmd Command
	if err := json.Unmarshal(encoded, &cmd); err != nil {
		return nil, fmt.Errorf("cluster: bad forwarded command: %w", err)
	}
	if !r.node.IsLeader() {
		return nil, ErrNotLeader
	}
	res, err := r.proposeLocal(cmd)
	if err != nil {
		return nil, err
	}
	return json.Marshal(res)
}

func (r *Replicator) proposeLocal(cmd Command) (applyResult, error) {
	cmd.At = r.now().UTC()
	body, err := json.Marshal(cmd)
	if err != nil {
		return applyResult{}, err
	}
	resp, index, err := r.node.applyEntry(append(append([]byte(nil), cmdMagic...), body...), raftApplyTimeout)
	if err != nil {
		return applyResult{}, err
	}
	res, ok := resp.(applyResult)
	if !ok {
		return applyResult{}, fmt.Errorf("cluster: unexpected apply response %T", resp)
	}
	res.Index = index
	return res, nil
}

func (r *Replicator) proposeRemote(ctx context.Context, cmd Command) (applyResult, error) {
	leader := r.node.LeaderID()
	if leader == "" || r.forward == nil {
		return applyResult{}, ErrNoLeader
	}
	body, err := json.Marshal(cmd)
	if err != nil {
		return applyResult{}, err
	}
	out, err := r.forward(ctx, leader, body)
	if err != nil {
		return applyResult{}, fmt.Errorf("cluster: forwarding to leader %s: %w", leader, err)
	}
	var res applyResult
	if err := json.Unmarshal(out, &res); err != nil {
		return applyResult{}, fmt.Errorf("cluster: bad leader response: %w", err)
	}
	return res, nil
}

func (r *Replicator) remoteErr(res applyResult) error {
	r.mu.RLock()
	sentinel := r.errors[res.Code]
	r.mu.RUnlock()
	return &RemoteError{Code: res.Code, Msg: res.Err, is: sentinel}
}

// --- FSM ------------------------------------------------------------------------

// multiFSM is the Raft FSM: legacy config bytes plus registered stores.
type multiFSM struct {
	mu       sync.Mutex
	state    []byte // legacy config (ApplyConfig)
	appliers map[string]Applier
	// applied is the index of the last entry this FSM actually applied.
	// Raft's AppliedIndex moves when entries are handed to the FSM, before
	// they are applied, so read-your-writes waits on this instead.
	applied atomic.Uint64
}

func newMultiFSM() *multiFSM { return &multiFSM{appliers: map[string]Applier{}} }

func (f *multiFSM) register(store string, a Applier) {
	f.mu.Lock()
	f.appliers[store] = a
	f.mu.Unlock()
}

func (f *multiFSM) Apply(l *raft.Log) interface{} {
	defer f.markApplied(l.Index)
	if !bytes.HasPrefix(l.Data, cmdMagic) {
		f.mu.Lock()
		f.state = append([]byte(nil), l.Data...)
		f.mu.Unlock()
		return nil
	}
	var cmd Command
	if err := json.Unmarshal(l.Data[len(cmdMagic):], &cmd); err != nil {
		return applyResult{Code: "bad_command", Err: "cluster: undecodable command: " + err.Error()}
	}
	if cmd.Store == syncStore {
		return applyResult{}
	}
	f.mu.Lock()
	a := f.appliers[cmd.Store]
	f.mu.Unlock()
	if a == nil {
		// A store this node doesn't run (yet). Every node registers the same
		// stores at startup, so this only happens with mixed versions.
		return applyResult{Code: "unknown_store", Err: "cluster: unknown store " + cmd.Store}
	}
	data, err := a.Apply(cmd.Op, cmd.Args, cmd.At, cmd.Node)
	if err != nil {
		res := applyResult{Err: err.Error()}
		var ce CodedError
		if errors.As(err, &ce) {
			res.Code = ce.Code()
		}
		return res
	}
	return applyResult{Data: data}
}

func (f *multiFSM) markApplied(index uint64) {
	for {
		cur := f.applied.Load()
		if index <= cur || f.applied.CompareAndSwap(cur, index) {
			return
		}
	}
}

type fsmSnapshot struct {
	Config []byte            `json:"config,omitempty"`
	Stores map[string][]byte `json:"stores"`
}

// Snapshot captures every store now (Raft doesn't call Apply concurrently).
func (f *multiFSM) Snapshot() (raft.FSMSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	snap := &fsmSnapshot{Config: append([]byte(nil), f.state...), Stores: map[string][]byte{}}
	for name, a := range f.appliers {
		var buf bytes.Buffer
		if err := a.Snapshot(&buf); err != nil {
			return nil, fmt.Errorf("cluster: snapshot of %s: %w", name, err)
		}
		snap.Stores[name] = buf.Bytes()
	}
	return snap, nil
}

func (f *multiFSM) Restore(rc io.ReadCloser) error {
	defer func() { _ = rc.Close() }()
	data, err := io.ReadAll(rc)
	if err != nil {
		return err
	}
	var snap fsmSnapshot
	if len(data) > 0 && data[0] == '{' {
		if err := json.Unmarshal(data, &snap); err != nil {
			return fmt.Errorf("cluster: decoding snapshot: %w", err)
		}
	} else {
		snap.Config = data // a snapshot written before replicated stores
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state = snap.Config
	names := make([]string, 0, len(f.appliers))
	for name := range f.appliers {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := f.appliers[name].Restore(bytes.NewReader(snap.Stores[name])); err != nil {
			return fmt.Errorf("cluster: restoring %s: %w", name, err)
		}
	}
	return nil
}

func (s *fsmSnapshot) Persist(sink raft.SnapshotSink) error {
	data, err := json.Marshal(s)
	if err == nil {
		_, err = sink.Write(data)
	}
	if err != nil {
		_ = sink.Cancel()
		return err
	}
	return sink.Close()
}

func (s *fsmSnapshot) Release() {}
