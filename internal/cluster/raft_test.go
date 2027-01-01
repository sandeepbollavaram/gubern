package cluster

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// freeTCPAddr returns a free 127.0.0.1:port address for a Raft transport.
func freeTCPAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return "127.0.0.1:" + strconv.Itoa(port)
}

// newRaftNode builds a Raft node with the given ID; bootstrap makes it a
// single-node leader.
func newRaftNode(t *testing.T, id string, bootstrap bool) *RaftNode {
	t.Helper()
	n, err := NewRaftNode(RaftConfig{NodeID: id, BindAddr: freeTCPAddr(t), Bootstrap: bootstrap})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.Shutdown() })
	return n
}

// waitLeader blocks until n reports leadership or the timeout elapses.
func waitLeader(t *testing.T, n *RaftNode, timeout time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if n.IsLeader() {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return n.IsLeader()
}

func TestRaft_SingleNodeBecomesLeader(t *testing.T) {
	n := newRaftNode(t, "node-a", true)
	if !waitLeader(t, n, 5*time.Second) {
		t.Fatal("single bootstrap node should become leader")
	}
	if n.LeaderAddr() == "" {
		t.Error("LeaderAddr should be set once a leader is elected")
	}
}

func TestRaft_ApplyOnNonLeaderErrors(t *testing.T) {
	// A non-bootstrapped node has no cluster and is not leader.
	n := newRaftNode(t, "node-follower", false)
	if err := n.Apply([]byte("cmd"), time.Second); !errors.Is(err, ErrNotLeader) {
		t.Errorf("Apply on non-leader = %v, want ErrNotLeader", err)
	}
}

func TestRaft_LeaderCanApply(t *testing.T) {
	n := newRaftNode(t, "node-a", true)
	if !waitLeader(t, n, 5*time.Second) {
		t.Fatal("node should be leader")
	}
	if err := n.Apply([]byte(`{"config":"v1"}`), 5*time.Second); err != nil {
		t.Errorf("leader Apply = %v, want nil", err)
	}
}

func TestRaft_TwoNodesLeaderAndFollower(t *testing.T) {
	leader := newRaftNode(t, "leader", true)
	if !waitLeader(t, leader, 5*time.Second) {
		t.Fatal("bootstrap node should become leader")
	}
	follower := newRaftNode(t, "follower", false)

	// Leader adds the follower as a voter.
	if err := leader.AddVoter("follower", follower.Addr(), 5*time.Second); err != nil {
		t.Fatalf("AddVoter: %v", err)
	}

	// The follower must converge to a non-leader state with a known leader.
	ok := false
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !follower.IsLeader() && follower.LeaderAddr() != "" {
			ok = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !ok {
		t.Error("follower should see a leader and not be leader itself")
	}
	if !leader.IsLeader() {
		t.Error("original leader should remain leader")
	}
}

func TestRaft_AddAndRemoveServer(t *testing.T) {
	leader := newRaftNode(t, "leader", true)
	if !waitLeader(t, leader, 5*time.Second) {
		t.Fatal("leader not elected")
	}
	follower := newRaftNode(t, "follower", false)

	if err := leader.AddVoter("follower", follower.Addr(), 5*time.Second); err != nil {
		t.Fatalf("AddVoter: %v", err)
	}
	if err := leader.RemoveServer("follower", 5*time.Second); err != nil {
		t.Errorf("RemoveServer: %v", err)
	}
}

func TestRaft_AddVoterOnNonLeaderErrors(t *testing.T) {
	n := newRaftNode(t, "lonely", false)
	if err := n.AddVoter("x", "127.0.0.1:1", time.Second); !errors.Is(err, ErrNotLeader) {
		t.Errorf("AddVoter on non-leader = %v, want ErrNotLeader", err)
	}
}

// P.1: with a data directory the log, term and vote survive a restart. The
// node comes back as leader of the same one-node cluster (no re-bootstrap)
// and replays the committed log into its state, with and without a snapshot.
func TestRaft_OnDiskStateSurvivesRestart(t *testing.T) {
	for _, snapshot := range []bool{false, true} {
		name := "log-replay"
		if snapshot {
			name = "from-snapshot"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			addr := freeTCPAddr(t)
			open := func() *RaftNode {
				n, err := NewRaftNode(RaftConfig{NodeID: "node-a", DataDir: dir, BindAddr: addr, Bootstrap: true})
				if err != nil {
					t.Fatal(err)
				}
				if !waitLeader(t, n, 10*time.Second) {
					_ = n.Shutdown()
					t.Fatal("node did not become leader")
				}
				return n
			}

			n := open()
			for _, v := range []string{"v1", "v2", "v3"} {
				if err := n.Apply([]byte(v), 0); err != nil {
					t.Fatal(err)
				}
			}
			if snapshot {
				if err := n.Snapshot(); err != nil {
					t.Fatal(err)
				}
				if err := n.Apply([]byte("v4"), 0); err != nil {
					t.Fatal(err)
				}
			}
			want := "v3"
			if snapshot {
				want = "v4"
			}
			if got := string(n.State()); got != want {
				t.Fatalf("before restart: state %q, want %q", got, want)
			}
			if err := n.Shutdown(); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(dir, "raft.db")); err != nil {
				t.Fatalf("no log store on disk: %v", err)
			}

			n2 := open()
			defer func() { _ = n2.Shutdown() }()
			deadline := time.Now().Add(5 * time.Second)
			for string(n2.State()) != want && time.Now().Before(deadline) {
				time.Sleep(20 * time.Millisecond)
			}
			if got := string(n2.State()); got != want {
				t.Fatalf("after restart: state %q, want %q (log not replayed from disk)", got, want)
			}
			if err := n2.Apply([]byte("v5"), 0); err != nil {
				t.Fatalf("restarted leader can't apply: %v", err)
			}
		})
	}
}

// Without a data directory nothing is kept: a new node starts empty.
func TestRaft_InMemoryStateIsNotKept(t *testing.T) {
	n := newRaftNode(t, "node-mem", true)
	if !waitLeader(t, n, 5*time.Second) {
		t.Fatal("no leader")
	}
	if err := n.Apply([]byte("x"), 0); err != nil {
		t.Fatal(err)
	}
	m := newRaftNode(t, "node-mem2", true)
	if !waitLeader(t, m, 5*time.Second) {
		t.Fatal("no leader")
	}
	if len(m.State()) != 0 {
		t.Errorf("a fresh in-memory node has state %q", m.State())
	}
}
