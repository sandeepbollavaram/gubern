package cluster

import (
	"encoding/json"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/raft"
)

type p05Store struct {
	mu  sync.Mutex
	ops []string
}

func (s *p05Store) Apply(op string, _ []byte, _ time.Time, _ string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ops = append(s.ops, op)
	return nil, nil
}
func (s *p05Store) Snapshot(io.Writer) error { return nil }
func (s *p05Store) Restore(io.Reader) error  { return nil }

// The Raft port takes entries from anyone who can reach it: no secret, no
// certificate. forward_transport "mtls" does not cover it.
func TestP05_RaftPortAcceptsWritesWithoutTheClusterSecret(t *testing.T) {
	store := &p05Store{}
	// The member as a Manager starts it: with the cluster secret. Without
	// one (in-process tests only) the port is still open.
	identity, err := newForwardingTLS(make([]byte, 32), raftDomain("c"), "victim", time.Now, func(string) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	n, err := NewRaftNode(RaftConfig{NodeID: "victim", BindAddr: "127.0.0.1:0", Bootstrap: true, identity: identity,
		Stores: map[string]Applier{"probe": store}})
	if err != nil {
		t.Fatal(err)
	}
	defer n.Shutdown()
	for end := time.Now().Add(10 * time.Second); !n.IsLeader(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("no leader")
		}
	}
	attacker, err := raft.NewTCPTransport("127.0.0.1:0", nil, 1, 5*time.Second, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer attacker.Close()
	body, _ := json.Marshal(Command{Store: "probe", Op: "forged", At: time.Now(), Node: "nobody"})
	last, lastTerm := n.raft.LastIndex(), n.raft.CurrentTerm()
	req := &raft.AppendEntriesRequest{
		RPCHeader: raft.RPCHeader{ProtocolVersion: raft.ProtocolVersionMax, ID: []byte("nobody"), Addr: []byte(attacker.LocalAddr())},
		Term:      lastTerm + 10, PrevLogEntry: last, PrevLogTerm: lastTerm, LeaderCommitIndex: last + 1,
		Entries: []*raft.Log{{Index: last + 1, Term: lastTerm + 10, Type: raft.LogCommand,
			Data: append(append([]byte(nil), cmdMagic...), body...)}},
	}
	var resp raft.AppendEntriesResponse
	if err := attacker.AppendEntries("victim", n.trans.LocalAddr(), req, &resp); err != nil {
		t.Logf("refused: %v", err)
	}
	time.Sleep(300 * time.Millisecond)
	store.mu.Lock()
	defer store.mu.Unlock()
	if resp.Success && len(store.ops) > 0 {
		t.Errorf("FINDING: an unauthenticated TCP client wrote %v into the replicated store through the Raft port (leader=%v)", store.ops, n.IsLeader())
	} else {
		t.Logf("not applied: success=%v ops=%v", resp.Success, store.ops)
	}
}
