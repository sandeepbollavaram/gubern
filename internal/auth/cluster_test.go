package auth

// Track P.2c: API keys replicated through Raft.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/cluster"
)

type knode struct {
	id   string
	raft *cluster.RaftNode
	rep  *cluster.Replicator
	ks   *APIKeyStore
}

func kfreeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return "127.0.0.1:" + strconv.Itoa(port)
}

func kuntil(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// startKeyCluster starts n nodes; before attaching, pre(i, store) runs on
// each node's store (keys created during startup, before the cluster).
func startKeyCluster(t *testing.T, n int, pre func(int, *APIKeyStore)) []*knode {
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
	ns := make([]*knode, n)
	for i := range ns {
		id := fmt.Sprintf("k%d", i)
		ks := NewAPIKeyStore()
		ks.SetPath(filepath.Join(t.TempDir(), "apikeys.json"))
		ks.Clustered()
		if pre != nil {
			pre(i, ks)
		}
		rn, err := cluster.NewRaftNode(cluster.RaftConfig{NodeID: id, BindAddr: kfreeAddr(t), Bootstrap: i == 0,
			Stores: map[string]cluster.Applier{KeyStoreName: ks}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = rn.Shutdown() })
		rep := cluster.NewReplicator(rn, forward)
		for code, sentinel := range KeyErrorCodes() {
			rep.RegisterError(code, sentinel)
		}
		ks.Replicate(rep)
		mu.Lock()
		byID[id] = rep
		mu.Unlock()
		ns[i] = &knode{id, rn, rep, ks}
	}
	kuntil(t, ns[0].raft.IsLeader, "k0 leads")
	if err := ns[0].ks.Seed(context.Background(), ns[0].rep); err != nil {
		t.Fatal(err)
	}
	for _, c := range ns[1:] {
		if err := ns[0].raft.AddVoter(c.id, c.raft.Addr(), 0); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range ns {
		c := c
		kuntil(t, func() bool { return c.raft.LeaderID() == "k0" }, c.id+" sees the leader")
	}
	return ns
}

// A key issued on one node authenticates on every node; revoked on another,
// it fails everywhere and can't be re-imported.
func TestKeyCluster_IssueAndRevokeEverywhere(t *testing.T) {
	ns := startKeyCluster(t, 3, nil)
	key, secret, err := ns[1].ks.Issue("alice", "default", []Role{RoleViewer}, "laptop", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range ns {
		c := c
		kuntil(t, func() bool { _, err := c.ks.Verify(secret); return err == nil }, c.id+" accepts the key")
	}
	if err := ns[2].ks.Revoke(key.ID); err != nil {
		t.Fatal(err)
	}
	for _, c := range ns {
		c := c
		kuntil(t, func() bool { _, err := c.ks.Verify(secret); return err != nil }, c.id+" refuses the revoked key")
	}
	if err := ns[0].ks.ImportRaw(secret, "alice", "default", []Role{RoleViewer}, "again"); !errors.Is(err, ErrRevoked) {
		t.Errorf("re-import of a revoked key: %v, want ErrRevoked", err)
	}
}

// The local operator's key, created at startup before the cluster is
// attached, works on its own node at once and on every node after the flush.
// A key from the seeding node is in the seed.
func TestKeyCluster_StartupKeysReachTheCluster(t *testing.T) {
	secrets := make([]string, 3)
	ns := startKeyCluster(t, 3, func(i int, ks *APIKeyStore) {
		_, s, err := ks.Issue("admin", "default", []Role{RoleAdmin}, "auto-created", 0)
		if err != nil {
			t.Fatal(err)
		}
		secrets[i] = s
		if _, err := ks.Verify(s); err != nil {
			t.Fatalf("node %d's own key doesn't work before the cluster: %v", i, err)
		}
	})
	for _, c := range ns {
		if err := c.ks.FlushPending(context.Background()); err != nil {
			t.Fatalf("%s: flush: %v", c.id, err)
		}
	}
	for _, c := range ns {
		for i, s := range secrets {
			c, s := c, s
			kuntil(t, func() bool { _, err := c.ks.Verify(s); return err == nil }, fmt.Sprintf("%s accepts node %d's startup key", c.id, i))
		}
	}
}

// Before the cluster is attached, a revocation is refused rather than kept
// only on this node.
func TestKeyCluster_NoLocalRevokeBeforeAttach(t *testing.T) {
	ks := NewAPIKeyStore()
	ks.Clustered()
	key, _, err := ks.Issue("bob", "default", []Role{RoleViewer}, "x", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := ks.Revoke(key.ID); !errors.Is(err, ErrClusterNotReady) {
		t.Fatalf("revoke before attach: %v, want ErrClusterNotReady", err)
	}
}
