package runs

// Track P.5, the gate: kill the leader while a run on it waits for an
// approval. The decision is made on another node; the run resumes on a
// surviving node; the approved action runs exactly once.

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

	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/cluster"
)

type gnode struct {
	id    string
	raft  *cluster.RaftNode
	rep   *cluster.Replicator
	appr  *approvals.Service
	reg   *Registry
	runs  *Node
	alive atomic.Bool
}

func gfreeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return "127.0.0.1:" + strconv.Itoa(p)
}

func gwait(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func allowAll(_ context.Context, _ approvals.Approval, d approvals.Decider) (approvals.Decider, error) {
	return d, nil
}

func TestGate_LeaderKilledDuringApproval(t *testing.T) {
	const session = "deploy-fix-2241"
	action := approvals.Action{Tool: "run_terminal", Command: "make deploy", Params: map[string]any{"command": "make deploy"}}
	hash := approvals.HashAction(action)

	var executed atomic.Int32 // times the approved action actually ran
	var resumed atomic.Int32  // times a node resumed the run
	var mu sync.Mutex
	byID := map[string]*cluster.Replicator{}
	ns := make([]*gnode, 3)
	live := func() []string {
		var out []string
		for _, n := range ns {
			if n != nil && n.alive.Load() {
				out = append(out, n.id)
			}
		}
		return out
	}
	forward := func(_ context.Context, leader string, cmd []byte) ([]byte, error) {
		mu.Lock()
		r := byID[leader]
		mu.Unlock()
		if r == nil {
			return nil, fmt.Errorf("no node %s", leader)
		}
		for _, n := range ns {
			if n != nil && n.id == leader && !n.alive.Load() {
				return nil, fmt.Errorf("node %s is down", leader)
			}
		}
		return r.HandleForwarded(cmd)
	}

	for i := range ns {
		id := fmt.Sprintf("g%d", i)
		appr, _, err := approvals.Open(filepath.Join(t.TempDir(), "a.db"), approvals.Options{Clustered: true, Authorizer: allowAll, TTL: time.Minute})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = appr.Close() })
		reg := NewRegistry(time.Second)
		rn, err := cluster.NewRaftNode(cluster.RaftConfig{NodeID: id, BindAddr: gfreeAddr(t), Bootstrap: i == 0,
			Stores: map[string]cluster.Applier{approvals.StoreName: appr, StoreName: reg}})
		if err != nil {
			t.Fatal(err)
		}
		rep := cluster.NewReplicator(rn, forward)
		for _, codes := range []map[string]error{approvals.ErrorCodes(), ErrorCodes()} {
			for c, s := range codes {
				rep.RegisterError(c, s)
			}
		}
		appr.Replicate(rep)
		g := &gnode{id: id, raft: rn, rep: rep, appr: appr, reg: reg}
		g.alive.Store(true)
		// The resumed run: it continues from the checkpoint, finds the
		// approval decided while it moved, and runs the action.
		g.runs = NewNode(NodeConfig{Registry: reg, Proposer: rep, Live: live, Renew: 200 * time.Millisecond, Grace: 200 * time.Millisecond,
			Resume: func(ctx context.Context, run Run) (string, error) {
				resumed.Add(1)
				newID := run.ID + "-resumed-on-" + g.id
				if err := g.runs.Started(ctx, newID, run.Session, run.Principal, run.Message); err != nil {
					return "", err
				}
				if _, err := g.appr.Reuse(ctx, run.Session, hash, newID); err != nil {
					return "", fmt.Errorf("no reusable approval: %w", err)
				}
				executed.Add(1) // the approved action runs here
				return newID, g.runs.Finished(ctx, newID, StatusDone)
			}})
		mu.Lock()
		byID[id] = rep
		mu.Unlock()
		ns[i] = g
	}
	t.Cleanup(func() {
		for _, n := range ns {
			_ = n.raft.Shutdown()
		}
	})
	gwait(t, ns[0].raft.IsLeader, "g0 leads")
	for _, n := range ns[1:] {
		if err := ns[0].raft.AddVoter(n.id, n.raft.Addr(), 0); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range ns {
		n := n
		gwait(t, func() bool { return n.raft.LeaderID() == "g0" }, n.id+" follows g0")
	}
	ctx := context.Background()

	// 1. The run starts on the leader, checkpoints, and asks for approval.
	if err := ns[0].runs.Started(ctx, "run-1", session, "sandy", "/agent deploy the fix"); err != nil {
		t.Fatal(err)
	}
	if err := ns[0].runs.Checkpointed(ctx, "run-1", []byte(`{"session":"deploy-fix-2241","state":{"step":3}}`)); err != nil {
		t.Fatal(err)
	}
	a, err := ns[0].appr.Create(ctx, approvals.CreateRequest{SessionID: session, Risk: "HIGH RISK", Action: action})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range ns {
		n := n
		gwait(t, func() bool { _, ok := n.reg.Get("run-1"); x, e := n.appr.Get(a.ID); return ok && e == nil && x.Status == approvals.Pending }, n.id+" has the run and the approval")
	}

	// 2. Kill the leader while the run waits.
	ns[0].alive.Store(false)
	if err := ns[0].raft.Shutdown(); err != nil {
		t.Fatal(err)
	}
	gwait(t, func() bool { return ns[1].raft.IsLeader() || ns[2].raft.IsLeader() }, "a new leader")

	// 3. A person approves on g1.
	if _, err := ns[1].appr.Decide(ctx, a.ID, approvals.Decision{Approve: true, ActionHash: hash, Decider: approvals.Decider{PrincipalID: "sandy", Channel: "mobile"}}); err != nil {
		t.Fatalf("decide on g1 after the leader died: %v", err)
	}

	// 4. Both survivors run their failover loop at the same time.
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for _, n := range ns[1:] {
		wg.Add(1)
		go func(n *gnode) {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					n.runs.Tick(ctx)
					time.Sleep(50 * time.Millisecond)
				}
			}
		}(n)
	}
	gwait(t, func() bool { return executed.Load() >= 1 }, "the run resumes on a survivor and runs the action")
	time.Sleep(1500 * time.Millisecond) // let any second takeover try (it must not)
	close(stop)
	wg.Wait()

	if got := executed.Load(); got != 1 {
		t.Fatalf("the approved action ran %d times, want exactly 1", got)
	}
	if got := resumed.Load(); got != 1 {
		t.Fatalf("the run was resumed %d times, want exactly 1", got)
	}
	var consumedBy string
	for _, n := range ns[1:] {
		n := n
		gwait(t, func() bool { x, _ := n.appr.Get(a.ID); consumedBy = x.ConsumedBy; return x.ConsumedBy != "" }, n.id+" records who used the approval")
		run, _ := n.reg.Get("run-1")
		if run.Status != StatusMoved || run.MovedTo == "" {
			t.Errorf("%s: old run %+v, want moved", n.id, run)
		}
	}
	if consumedBy == "" || consumedBy == "run-1" {
		t.Fatalf("approval consumed by %q, want the resumed run", consumedBy)
	}
	// The old run, if its node came back, could not act on the decision again.
	if _, err := ns[1].appr.Consume(ctx, a.ID, "run-1"); !errors.Is(err, approvals.ErrNotConsumable) {
		t.Fatalf("the dead run's late consume: %v, want ErrNotConsumable", err)
	}
	// The session's home among the survivors is where it resumed.
	if want := Home(session, []string{"g1", "g2"}); !strings2(consumedBy, want) {
		t.Errorf("resumed on %q, want the session's home %s", consumedBy, want)
	}
}

func strings2(s, sub string) bool {
	return len(s) >= len(sub) && s[len(s)-len(sub):] == sub
}

// Home spreads sessions over nodes and only moves the sessions of a node
// that leaves.
func TestHome_StableAndMinimalMoves(t *testing.T) {
	nodes := []string{"a", "b", "c"}
	moved, total := 0, 600
	for i := 0; i < total; i++ {
		s := fmt.Sprintf("session-%d", i)
		before := Home(s, nodes)
		if Home(s, nodes) != before {
			t.Fatal("Home is not deterministic")
		}
		after := Home(s, []string{"a", "c"})
		if before != "b" && after != before {
			t.Fatalf("session %s moved from %s although its node stayed", s, before)
		}
		if before == "b" {
			moved++
		}
	}
	if moved < total/6 || moved > total/2 {
		t.Errorf("node b held %d of %d sessions; the spread is off", moved, total)
	}
}
