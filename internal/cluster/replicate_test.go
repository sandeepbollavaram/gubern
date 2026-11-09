package cluster

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/raft"
)

// kvStore is a test Applier: put overwrites, claim is put-if-absent, stamp
// records the command's time and origin node.
type kvStore struct {
	mu sync.Mutex
	m  map[string]string
}

var errTaken = errors.New("taken")

type codeErr struct{ code, msg string }

func (e codeErr) Error() string { return e.msg }
func (e codeErr) Code() string  { return e.code }

type kvArgs struct{ K, V string }

func newKV() *kvStore { return &kvStore{m: map[string]string{}} }

func (s *kvStore) Apply(op string, args []byte, at time.Time, node string) ([]byte, error) {
	var a kvArgs
	if err := json.Unmarshal(args, &a); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch op {
	case "put":
		s.m[a.K] = a.V
	case "claim":
		if owner, ok := s.m[a.K]; ok {
			return nil, codeErr{"taken", "already claimed by " + owner}
		}
		s.m[a.K] = a.V
	case "stamp":
		s.m[a.K] = at.UTC().Format(time.RFC3339) + "@" + node
	default:
		return nil, fmt.Errorf("unknown op %s", op)
	}
	return []byte(s.m[a.K]), nil
}

func (s *kvStore) get(k string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[k]
	return v, ok
}

func (s *kvStore) Snapshot(w io.Writer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return json.NewEncoder(w).Encode(s.m)
}

func (s *kvStore) Restore(r io.Reader) error {
	m := map[string]string{}
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if len(data) > 0 {
		if err := json.Unmarshal(data, &m); err != nil {
			return err
		}
	}
	s.mu.Lock()
	s.m = m
	s.mu.Unlock()
	return nil
}

type member struct {
	node *RaftNode
	rep  *Replicator
	kv   *kvStore
}

// newCluster starts n in-memory Raft nodes (the first bootstraps and adds
// the rest as voters) with in-process forwarding to the leader.
func newCluster(t *testing.T, n int) []*member {
	t.Helper()
	var mu sync.Mutex
	byID := map[string]*Replicator{}
	forward := func(_ context.Context, leaderID string, cmd []byte) ([]byte, error) {
		mu.Lock()
		r := byID[leaderID]
		mu.Unlock()
		if r == nil {
			return nil, fmt.Errorf("no node %s", leaderID)
		}
		return r.HandleForwarded(cmd)
	}
	ms := make([]*member, n)
	for i := range ms {
		node := newRaftNode(t, fmt.Sprintf("n%d", i), i == 0)
		rep := NewReplicator(node, forward)
		kv := newKV()
		rep.Register("kv", kv)
		rep.RegisterError("taken", errTaken)
		mu.Lock()
		byID[node.cfg.NodeID] = rep
		mu.Unlock()
		ms[i] = &member{node, rep, kv}
	}
	if !waitLeader(t, ms[0].node, 10*time.Second) {
		t.Fatal("no leader")
	}
	for _, m := range ms[1:] {
		if err := ms[0].node.AddVoter(m.node.cfg.NodeID, m.node.Addr(), 0); err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range ms {
		waitFor(t, func() bool { return m.node.LeaderID() == "n0" }, "followers see the leader")
	}
	return ms
}

func waitFor(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting: %s", what)
}

func TestReplicate_FollowerWriteReachesEveryNode(t *testing.T) {
	ms := newCluster(t, 3)
	out, err := ms[2].rep.Propose(context.Background(), "kv", "put", kvArgs{"greeting", "hello"})
	if err != nil {
		t.Fatalf("propose on follower: %v", err)
	}
	if string(out) != "hello" {
		t.Errorf("result = %q", out)
	}
	for i, m := range ms {
		waitFor(t, func() bool { v, _ := m.kv.get("greeting"); return v == "hello" }, fmt.Sprintf("node %d applies the write", i))
	}
}

// The claim is decided in the log, not on the node that asked: of concurrent
// claims from all nodes exactly one wins, and every node agrees which.
func TestReplicate_ConcurrentClaimsOneWinsEverywhere(t *testing.T) {
	ms := newCluster(t, 3)
	var wg sync.WaitGroup
	errs := make([]error, len(ms))
	for i, m := range ms {
		wg.Add(1)
		go func(i int, m *member) {
			defer wg.Done()
			_, errs[i] = m.rep.Propose(context.Background(), "kv", "claim", kvArgs{"approval-1", fmt.Sprintf("n%d", i)})
		}(i, m)
	}
	wg.Wait()
	wins := 0
	for i, err := range errs {
		switch {
		case err == nil:
			wins++
		case errors.Is(err, errTaken):
		default:
			t.Errorf("node %d: unexpected error %v", i, err)
		}
	}
	if wins != 1 {
		t.Fatalf("%d claims won, want exactly 1 (errs %v)", wins, errs)
	}
	owner, _ := ms[0].kv.get("approval-1")
	for i, m := range ms {
		waitFor(t, func() bool { v, _ := m.kv.get("approval-1"); return v == owner }, fmt.Sprintf("node %d agrees on the owner", i))
	}
}

// Appliers get the leader's clock, so a follower with a wrong clock can't
// make nodes disagree about times.
func TestReplicate_TimeComesFromTheLeader(t *testing.T) {
	ms := newCluster(t, 2)
	ms[0].rep.now = func() time.Time { return time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC) }
	ms[1].rep.now = func() time.Time { return time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC) }
	out, err := ms[1].rep.Propose(context.Background(), "kv", "stamp", kvArgs{K: "t"})
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "2030-01-02T03:04:05Z@n1" {
		t.Errorf("stamp = %q, want the leader's time and the origin node", out)
	}
}

// A snapshot restores the same state into a fresh store, and a restore with
// no data for a store resets it.
func TestReplicate_SnapshotRestore(t *testing.T) {
	f := newMultiFSM()
	kv := newKV()
	f.register("kv", kv)
	f.state = []byte("cfg")
	for i, k := range []string{"a", "b", "c"} {
		body, _ := json.Marshal(Command{Store: "kv", Op: "put", Args: json.RawMessage(fmt.Sprintf(`{"K":%q,"V":"%d"}`, k, i))})
		f.Apply(&raft.Log{Data: append(append([]byte(nil), cmdMagic...), body...)})
	}
	snap, err := f.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	sink := &memSink{}
	if err := snap.Persist(sink); err != nil {
		t.Fatal(err)
	}

	g := newMultiFSM()
	kv2 := newKV()
	kv2.m["stale"] = "x"
	g.register("kv", kv2)
	if err := g.Restore(io.NopCloser(bytes.NewReader(sink.Bytes()))); err != nil {
		t.Fatal(err)
	}
	if string(g.state) != "cfg" || len(kv2.m) != 3 || kv2.m["b"] != "1" {
		t.Errorf("restored config %q, kv %v", g.state, kv2.m)
	}
	if _, ok := kv2.m["stale"]; ok {
		t.Error("restore kept a key that isn't in the snapshot")
	}
}

// With no leader a write fails; it is never applied locally.
func TestReplicate_NoLeaderRefusesWrites(t *testing.T) {
	lone := newRaftNode(t, "lone", false) // never bootstrapped: no leader
	rep := NewReplicator(lone, func(context.Context, string, []byte) ([]byte, error) {
		t.Error("forwarded with no known leader")
		return nil, nil
	})
	kv := newKV()
	rep.Register("kv", kv)
	_, err := rep.Propose(context.Background(), "kv", "put", kvArgs{"k", "v"})
	if !errors.Is(err, ErrNoLeader) {
		t.Fatalf("err = %v, want ErrNoLeader", err)
	}
	if _, ok := kv.get("k"); ok {
		t.Error("the write was applied without a quorum")
	}
}

// An unknown store or bad op comes back as an error on the proposing node.
func TestReplicate_ApplierErrorsReachTheCaller(t *testing.T) {
	ms := newCluster(t, 1)
	if _, err := ms[0].rep.Propose(context.Background(), "nope", "put", kvArgs{}); err == nil {
		t.Error("unknown store accepted")
	}
	if _, err := ms[0].rep.Propose(context.Background(), "kv", "frobnicate", kvArgs{}); err == nil {
		t.Error("unknown op accepted")
	}
}

type memSink struct{ bytes.Buffer }

func (s *memSink) ID() string    { return "mem" }
func (s *memSink) Cancel() error { return nil }
func (s *memSink) Close() error  { return nil }

// A follower that forwards a write sees it in its own store as soon as
// Propose returns (read your own writes), not some time later.
func TestReplicate_FollowerReadsItsOwnWrite(t *testing.T) {
	ms := newCluster(t, 3)
	for i := 0; i < 20; i++ {
		k := fmt.Sprintf("k%d", i)
		if _, err := ms[1].rep.Propose(context.Background(), "kv", "put", kvArgs{k, "v"}); err != nil {
			t.Fatal(err)
		}
		if _, ok := ms[1].kv.get(k); !ok {
			t.Fatalf("write %d not visible on the follower right after Propose", i)
		}
	}
}
