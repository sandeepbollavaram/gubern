package approvals

// Track P.2b: approvals replicated through Raft. Three real in-process nodes,
// each with its own SQLite store, agree on every approval.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/cluster"
)

type cnode struct {
	id    string
	raft  *cluster.RaftNode
	rep   *cluster.Replicator
	svc   *Service
	hooks atomic.Int32
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return "127.0.0.1:" + strconv.Itoa(port)
}

func startCluster(t *testing.T, n int, ttl time.Duration) []*cnode {
	t.Helper()
	var mu sync.Mutex
	byID := map[string]*cluster.Replicator{}
	forward := func(_ context.Context, leader string, cmd []byte) ([]byte, error) {
		mu.Lock()
		r := byID[leader]
		mu.Unlock()
		if r == nil {
			return nil, fmt.Errorf("no node %s", leader)
		}
		return r.HandleForwarded(cmd)
	}
	ns := make([]*cnode, n)
	for i := range ns {
		id := fmt.Sprintf("node%d", i)
		rn, err := cluster.NewRaftNode(cluster.RaftConfig{NodeID: id, BindAddr: freeAddr(t), Bootstrap: i == 0})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = rn.Shutdown() })
		svc, _, err := Open(filepath.Join(t.TempDir(), "approvals.db"), Options{Clustered: true, TTL: ttl, Authorizer: allowAll})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = svc.Close() })
		rep := cluster.NewReplicator(rn, forward)
		rep.Register(StoreName, svc)
		for code, sentinel := range ErrorCodes() {
			rep.RegisterError(code, sentinel)
		}
		mu.Lock()
		byID[id] = rep
		mu.Unlock()
		c := &cnode{id: id, raft: rn, rep: rep, svc: svc}
		svc.OnChange(func(Approval) { c.hooks.Add(1) })
		ns[i] = c
	}
	until(t, ns[0].raft.IsLeader, "node0 leads")
	for _, c := range ns[1:] {
		if err := ns[0].raft.AddVoter(c.id, c.raft.Addr(), 0); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range ns {
		c := c
		until(t, func() bool { return c.raft.LeaderID() == "node0" }, c.id+" sees the leader")
		c.svc.Replicate(c.rep)
		if _, err := c.svc.CancelOrphans(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	return ns
}

func until(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func request(session string) CreateRequest {
	return CreateRequest{SessionID: session, Risk: "HIGH RISK", Action: Action{Tool: "run_terminal", Command: "make deploy", Params: map[string]any{"command": "make deploy"}}}
}

func statusOn(c *cnode, id string) Status {
	a, err := c.svc.Get(id)
	if err != nil {
		return ""
	}
	return a.Status
}

// A run on node1 waits for an approval; a person decides it on node2. The
// waiter on node1 wakes with the decision, and node0 has the same record.
func TestCluster_DecisionOnAnotherNodeWakesTheRun(t *testing.T) {
	ns := startCluster(t, 3, time.Minute)
	ctx := context.Background()
	a, err := ns[1].svc.Create(ctx, request("s1"))
	if err != nil {
		t.Fatal(err)
	}
	if a.Node != "node1" {
		t.Errorf("approval node = %q, want node1", a.Node)
	}
	for _, c := range ns {
		c := c
		until(t, func() bool { return statusOn(c, a.ID) == Pending }, c.id+" has the approval")
	}

	got := make(chan Approval, 1)
	go func() {
		done, _ := ns[1].svc.Wait(ctx, a.ID)
		got <- done
	}()
	time.Sleep(100 * time.Millisecond)
	d, err := ns[2].svc.Decide(ctx, a.ID, Decision{Approve: true, ActionHash: a.ActionHash, Decider: Decider{PrincipalID: "alice", Channel: "mobile"}})
	if err != nil {
		t.Fatalf("decide on node2: %v", err)
	}
	if d.Status != Approved || d.DecidedBy != "alice" {
		t.Errorf("decision = %+v", d)
	}
	select {
	case w := <-got:
		if w.Status != Approved || w.DecidedVia != "mobile" {
			t.Errorf("waiter on node1 got %+v", w)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the run on node1 never saw the decision made on node2")
	}
	for _, c := range ns {
		c := c
		until(t, func() bool { return statusOn(c, a.ID) == Approved }, c.id+" records the approval")
	}
}

// Two people decide the same approval on different nodes at once: exactly
// one decision stands, and every node records the same one.
func TestCluster_ConcurrentDecisionsOneWins(t *testing.T) {
	ns := startCluster(t, 3, time.Minute)
	ctx := context.Background()
	for round := 0; round < 5; round++ {
		a, err := ns[0].svc.Create(ctx, request(fmt.Sprintf("s%d", round)))
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range ns {
			c := c
			until(t, func() bool { return statusOn(c, a.ID) == Pending }, "replicated")
		}
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i, approve := range []bool{true, false} {
			wg.Add(1)
			go func(i int, approve bool) {
				defer wg.Done()
				_, errs[i] = ns[i+1].svc.Decide(ctx, a.ID, Decision{Approve: approve, Decider: Decider{PrincipalID: fmt.Sprintf("p%d", i), Channel: "api"}})
			}(i, approve)
		}
		wg.Wait()
		ok := 0
		for _, err := range errs {
			if err == nil {
				ok++
			} else if !errors.Is(err, ErrNotPending) {
				t.Fatalf("round %d: unexpected error %v", round, err)
			}
		}
		if ok != 1 {
			t.Fatalf("round %d: %d decisions succeeded, want 1 (%v)", round, ok, errs)
		}
		want := statusOn(ns[0], a.ID)
		for _, c := range ns {
			c := c
			until(t, func() bool { return statusOn(c, a.ID) == want }, "all nodes agree")
		}
	}
}

// Notifications and audit fire once, on the node that owns the approval,
// not once per node.
func TestCluster_HooksFireOnlyOnTheOwningNode(t *testing.T) {
	ns := startCluster(t, 3, time.Minute)
	for _, c := range ns {
		c.hooks.Store(0)
	}
	ctx := context.Background()
	a, err := ns[2].svc.Create(ctx, request("s"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ns[0].svc.Decide(ctx, a.ID, Decision{Approve: false, Decider: Decider{PrincipalID: "bob", Channel: "api"}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range ns {
		c := c
		until(t, func() bool { return statusOn(c, a.ID) == Rejected }, "replicated")
	}
	// The owner's hook for the decision runs just after the status
	// replicates; wait for it (a wrong count still fails below).
	deadline := time.Now().Add(5 * time.Second)
	for ns[2].hooks.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond) // room for a wrong extra call to show
	if got := ns[2].hooks.Load(); got != 2 {
		t.Errorf("owner saw %d hook calls, want 2 (created, rejected)", got)
	}
	if ns[0].hooks.Load()+ns[1].hooks.Load() != 0 {
		t.Errorf("non-owners fired hooks: node0 %d, node1 %d", ns[0].hooks.Load(), ns[1].hooks.Load())
	}
}

// A node that restarts cancels only its own pending approvals; a run waiting
// on another node keeps its approval.
func TestCluster_RestartCancelsOnlyThisNodesOrphans(t *testing.T) {
	ns := startCluster(t, 3, time.Minute)
	ctx := context.Background()
	mine, _ := ns[1].svc.Create(ctx, request("on-node1"))
	theirs, _ := ns[2].svc.Create(ctx, request("on-node2"))
	for _, c := range ns {
		c := c
		until(t, func() bool { return statusOn(c, theirs.ID) == Pending }, "replicated")
	}
	n, err := ns[1].svc.CancelOrphans(ctx) // node1 comes back after a restart
	if err != nil || n != 1 {
		t.Fatalf("cancelled %d (err %v), want 1", n, err)
	}
	for _, c := range ns {
		c := c
		until(t, func() bool { return statusOn(c, mine.ID) == Cancelled }, c.id+" cancels node1's orphan")
		if st := statusOn(c, theirs.ID); st != Pending {
			t.Errorf("%s: node2's approval became %s", c.id, st)
		}
	}
}

// An approval that nobody decides expires, on every node, at the same point.
func TestCluster_ExpiryIsReplicated(t *testing.T) {
	ns := startCluster(t, 3, 300*time.Millisecond)
	ctx := context.Background()
	a, err := ns[1].svc.Create(ctx, request("slow"))
	if err != nil {
		t.Fatal(err)
	}
	done, err := ns[1].svc.Wait(ctx, a.ID)
	if err != nil || done.Status != Expired {
		t.Fatalf("wait = %+v, %v; want expired", done, err)
	}
	for _, c := range ns {
		c := c
		until(t, func() bool { return statusOn(c, a.ID) == Expired }, c.id+" expires it")
	}
	if _, err := ns[2].svc.Decide(ctx, a.ID, Decision{Approve: true, Decider: Decider{PrincipalID: "late", Channel: "api"}}); err == nil {
		t.Error("an expired approval was decided")
	}
}

// A store opened for a cluster refuses writes until the replicator is
// attached: a local write then would never reach the other nodes.
func TestCluster_NoLocalWritesBeforeAttach(t *testing.T) {
	svc, _, err := Open(filepath.Join(t.TempDir(), "a.db"), Options{Clustered: true, Authorizer: allowAll})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = svc.Close() }()
	if _, err := svc.Create(context.Background(), request("early")); !errors.Is(err, ErrClusterNotReady) {
		t.Fatalf("create before attach: %v, want ErrClusterNotReady", err)
	}
	if all, _ := svc.List(Filter{}); len(all) != 0 {
		t.Errorf("a write landed locally: %v", all)
	}
}
