package runs

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// ResumeFunc starts a local run that continues run from its checkpoint and
// returns the new run's id. The old run's id is passed so the agent loop can
// resume from it (and reuse an approval decided while it moved).
type ResumeFunc func(ctx context.Context, run Run) (newRunID string, err error)

// Node is this node's part of the run registry: it records local runs,
// renews their leases, and takes over runs whose node died.
type Node struct {
	reg    *Registry
	p      Proposer
	live   func() []string // ids of the live cluster nodes, this one included
	resume ResumeFunc
	renew  time.Duration
	grace  time.Duration // extra time past a lease before taking a run over
	now    func() time.Time
	log    *slog.Logger

	mu    sync.Mutex
	local map[string]bool // runs this node is running
}

// NodeConfig configures a Node.
type NodeConfig struct {
	Registry *Registry
	Proposer Proposer
	Live     func() []string
	Resume   ResumeFunc
	Renew    time.Duration // default DefaultRenew
	Grace    time.Duration // default 2 s
	Logger   *slog.Logger
}

// NewNode builds a Node.
func NewNode(cfg NodeConfig) *Node {
	if cfg.Renew <= 0 {
		cfg.Renew = DefaultRenew
	}
	if cfg.Grace <= 0 {
		cfg.Grace = 2 * time.Second
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Node{reg: cfg.Registry, p: cfg.Proposer, live: cfg.Live, resume: cfg.Resume, renew: cfg.Renew,
		grace: cfg.Grace, now: time.Now, log: cfg.Logger, local: map[string]bool{}}
}

// Started records a run that started on this node.
func (n *Node) Started(ctx context.Context, id, session, principal, message string) error {
	n.mu.Lock()
	n.local[id] = true
	n.mu.Unlock()
	_, err := n.p.Propose(ctx, StoreName, "register", registerArgs{Run: Run{
		ID: id, Session: session, Principal: principal, Message: message, Node: n.p.NodeID(),
	}})
	return err
}

// Checkpointed replicates a run's latest checkpoint, so another node can
// continue it.
func (n *Node) Checkpointed(ctx context.Context, id string, cp []byte) error {
	_, err := n.p.Propose(ctx, StoreName, "checkpoint", checkpointArgs{ID: id, Checkpoint: json.RawMessage(cp)})
	return err
}

// Finished records a run's end.
func (n *Node) Finished(ctx context.Context, id, status string) error {
	n.mu.Lock()
	delete(n.local, id)
	n.mu.Unlock()
	_, err := n.p.Propose(ctx, StoreName, "finish", finishArgs{ID: id, Status: status})
	return err
}

// ClaimManual claims run id for a manual resume on this node (after this
// node restarted). It fails if the cluster already moved the run elsewhere,
// so a run is never resumed twice. A run the registry doesn't know (started
// before the cluster) is not blocked.
func (n *Node) ClaimManual(ctx context.Context, id string) error {
	run, ok := n.reg.Get(id)
	if !ok {
		return nil
	}
	if run.Status == StatusMoved {
		return fmt.Errorf("this run was already resumed on node %s after this node left the cluster", run.MovedTo)
	}
	_, err := n.p.Propose(ctx, StoreName, "claim", claimArgs{ID: id, Owner: run.Node, NewNode: n.p.NodeID()})
	if err != nil {
		if cur, ok := n.reg.Get(id); ok && cur.Status == StatusMoved && cur.MovedTo != n.p.NodeID() {
			return fmt.Errorf("this run was already resumed on node %s after this node left the cluster", cur.MovedTo)
		}
		return err
	}
	return nil
}

// Checkpoint returns a run's replicated checkpoint (for a resume here).
func (n *Node) Checkpoint(id string) ([]byte, bool) {
	run, ok := n.reg.Get(id)
	if !ok || len(run.Checkpoint) == 0 {
		return nil, false
	}
	return run.Checkpoint, true
}

// Run renews this node's leases and takes over orphaned runs until ctx ends.
func (n *Node) Run(ctx context.Context) {
	t := time.NewTicker(n.renew)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			n.Tick(ctx)
		}
	}
}

// Tick renews leases once and takes over the orphaned runs that hash to this
// node. Exported for tests.
func (n *Node) Tick(ctx context.Context) {
	self := n.p.NodeID()
	n.mu.Lock()
	ids := make([]string, 0, len(n.local))
	for id := range n.local {
		ids = append(ids, id)
	}
	n.mu.Unlock()
	if len(ids) > 0 {
		if _, err := n.p.Propose(ctx, StoreName, "renew", renewArgs{Node: self, IDs: ids}); err != nil {
			n.log.Debug("renewing run leases failed", "err", err)
		}
	}
	live := n.live()
	now := n.now()
	for _, run := range n.reg.Running() {
		if run.Node == self || now.Before(run.LeaseUntil.Add(n.grace)) || len(run.Checkpoint) == 0 {
			continue
		}
		if contains(live, run.Node) && run.Node != "" {
			continue // its node is still here (a slow renew), leave it alone
		}
		if Home(run.Session, live) != self {
			continue
		}
		n.takeOver(ctx, run)
	}
}

func (n *Node) takeOver(ctx context.Context, run Run) {
	self := n.p.NodeID()
	// Claim first: only one node may resume a run, and only after its lease
	// ran out by the leader's clock.
	if _, err := n.p.Propose(ctx, StoreName, "claim", claimArgs{ID: run.ID, Owner: run.Node, NewNode: self}); err != nil {
		n.log.Debug("run claim lost", "run", run.ID, "err", err)
		return
	}
	newID, err := n.resume(ctx, run)
	if err != nil {
		n.log.Error("resuming a run from a node that left failed", "run", run.ID, "from_node", run.Node, "err", err)
		return
	}
	n.log.Warn("resumed a run whose node left the cluster", "run", run.ID, "from_node", run.Node, "new_run", newID)
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}
