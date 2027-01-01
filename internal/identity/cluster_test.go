package identity

// Track P.2c: the identity store replicated through Raft, on three real
// in-process nodes.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/cluster"
)

type inode struct {
	id   string
	raft *cluster.RaftNode
	rep  *cluster.Replicator
	st   *Store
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

// startIdentityCluster starts n nodes. seed, if set, runs on node0 before the
// others join (an existing install becoming the first node).
func startIdentityCluster(t *testing.T, n int, seed func(*Store)) []*inode {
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
	ns := make([]*inode, n)
	for i := range ns {
		id := fmt.Sprintf("node%d", i)
		st, err := Open(filepath.Join(t.TempDir(), "identity.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		if i == 0 && seed != nil {
			seed(st) // local data from before the cluster
		}
		st.Clustered()
		rn, err := cluster.NewRaftNode(cluster.RaftConfig{NodeID: id, BindAddr: freeAddr(t), Bootstrap: i == 0,
			Stores: map[string]cluster.Applier{StoreName: st}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = rn.Shutdown() })
		rep := cluster.NewReplicator(rn, forward)
		for code, sentinel := range ErrorCodes() {
			rep.RegisterError(code, sentinel)
		}
		st.Replicate(rep)
		mu.Lock()
		byID[id] = rep
		mu.Unlock()
		ns[i] = &inode{id, rn, rep, st}
	}
	until(t, ns[0].raft.IsLeader, "node0 leads")
	if err := ns[0].st.Seed(context.Background(), ns[0].rep); err != nil {
		t.Fatal(err)
	}
	for _, c := range ns[1:] {
		if err := ns[0].raft.AddVoter(c.id, c.raft.Addr(), 0); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range ns {
		c := c
		until(t, func() bool { return c.raft.LeaderID() == "node0" }, c.id+" sees the leader")
	}
	return ns
}

func snapshot(t *testing.T, s *Store) string {
	t.Helper()
	var b bytes.Buffer
	if err := s.Snapshot(&b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// sameEverywhere waits until every node's replicated tables are identical.
func sameEverywhere(t *testing.T, ns []*inode) {
	t.Helper()
	until(t, func() bool {
		want := snapshot(t, ns[0].st)
		for _, c := range ns[1:] {
			if snapshot(t, c.st) != want {
				return false
			}
		}
		return true
	}, "all nodes hold the same identity state")
}

// A person created on one node exists on every node, with the same grants.
func TestIdentityCluster_WritesReachEveryNode(t *testing.T) {
	ns := startIdentityCluster(t, 3, nil)
	p, err := ns[2].st.CreatePrincipal("", authz.Person, "Alice", "owner")
	if err != nil {
		t.Fatal(err)
	}
	if err := ns[1].st.ApplyTemplate(p.ID, "operator", "owner"); err != nil {
		t.Fatal(err)
	}
	for _, c := range ns {
		got, err := c.st.Principal(p.ID)
		if err != nil || got.Name != "Alice" {
			t.Fatalf("%s: principal %+v, %v", c.id, got, err)
		}
	}
	sameEverywhere(t, ns)
}

// A pairing code can be redeemed once in the whole cluster, even when two
// nodes try at the same moment.
func TestIdentityCluster_PairingCodeRedeemedOnce(t *testing.T) {
	ns := startIdentityCluster(t, 3, nil)
	p, err := ns[0].st.CreatePrincipal("", authz.Person, "Bob", "owner")
	if err != nil {
		t.Fatal(err)
	}
	for round := 0; round < 4; round++ {
		_, code, err := ns[0].st.CreatePairing(p.ID, PairTelegram, "phone", nil, "owner", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				_, errs[i] = ns[i+1].st.RedeemExternal(code, "telegram", fmt.Sprintf("tg-%d-%d", round, i))
			}(i)
		}
		wg.Wait()
		ok := 0
		for _, e := range errs {
			if e == nil {
				ok++
			}
		}
		if ok != 1 {
			t.Fatalf("round %d: %d redemptions succeeded, want exactly 1 (%v)", round, ok, errs)
		}
	}
	sameEverywhere(t, ns)
}

// An existing install becoming the first node keeps its people: its state is
// seeded into the log, and nodes that join get it.
func TestIdentityCluster_SeedCarriesExistingState(t *testing.T) {
	ns := startIdentityCluster(t, 3, func(s *Store) {
		if _, err := s.EnsureOwner(); err != nil {
			t.Fatal(err)
		}
		if _, err := s.CreatePrincipal("", authz.Service, "ci-bot", "owner"); err != nil {
			t.Fatal(err)
		}
	})
	sameEverywhere(t, ns)
	if _, err := ns[2].st.Principal(OwnerID); err != nil {
		t.Errorf("a joined node lacks the owner seeded from node0: %v", err)
	}
	// Bootstrapping again through the cluster is a no-op, from any node.
	if created, err := ns[1].st.EnsureOwner(); err != nil || created {
		t.Errorf("EnsureOwner on a follower: created %v, err %v", created, err)
	}
}

// Two nodes creating the same fixed-id principal at once: one wins, the
// other gets ErrConflict, and the stores stay identical.
func TestIdentityCluster_ConflictingCreatesOneWins(t *testing.T) {
	ns := startIdentityCluster(t, 3, nil)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = ns[i+1].st.CreatePrincipal("shared-id", authz.Person, fmt.Sprintf("P%d", i), "owner")
		}(i)
	}
	wg.Wait()
	wins := 0
	for _, e := range errs {
		if e == nil {
			wins++
		} else if !errors.Is(e, ErrConflict) {
			t.Errorf("unexpected error: %v", e)
		}
	}
	if wins != 1 {
		t.Fatalf("%d creates succeeded, want 1 (%v)", wins, errs)
	}
	sameEverywhere(t, ns)
}

// Before the cluster is attached, a clustered store writes nothing locally.
func TestIdentityCluster_NoLocalWritesBeforeAttach(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "identity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	st.Clustered()
	if _, err := st.CreatePrincipal("", authz.Person, "Early", "owner"); !errors.Is(err, ErrClusterNotReady) {
		t.Fatalf("err = %v, want ErrClusterNotReady", err)
	}
	if ps, _ := st.Principals(); len(ps) != 0 {
		t.Errorf("a write landed locally: %v", ps)
	}
}
