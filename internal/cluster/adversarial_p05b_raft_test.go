package cluster

import (
	"io"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/hashicorp/raft"
)

func p05bStream(t *testing.T, secret []byte, cluster, id string, now func() time.Time) *raftStream {
	t.Helper()
	f, err := newForwardingTLS(secret, raftDomain(cluster), id, now, func(string) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := newRaftStream(ln, f)
	t.Cleanup(func() { _ = s.Close() })
	go func() {
		for {
			c, err := s.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(c, c); _ = c.Close() }()
		}
	}()
	return s
}

func p05bEcho(from, to *raftStream) error {
	c, err := from.Dial(raft.ServerAddress(to.Addr().String()), 3*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := c.Write([]byte("x")); err != nil {
		return err
	}
	_, err = io.ReadFull(c, make([]byte, 1))
	return err
}

// Silent connections, with no secret, fill every handshake slot.
func TestP05b_StrangerFillsHandshakeSlots(t *testing.T) {
	secret := make([]byte, 32)
	a := p05bStream(t, secret, "c", "a", time.Now)
	b := p05bStream(t, secret, "c", "b", time.Now)
	if err := p05bEcho(a, b); err != nil {
		t.Fatalf("control: %v", err)
	}
	for range raftPending {
		c, err := net.Dial("tcp", b.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
	}
	time.Sleep(300 * time.Millisecond)
	if err := p05bEcho(a, b); err != nil {
		t.Errorf("FINDING: %d idle connections from a stranger keep a real member out: %v", raftPending, err)
	}
}

// A member whose clock is a few minutes ahead.
func TestP05b_ClockSkew(t *testing.T) {
	secret := make([]byte, 32)
	b := p05bStream(t, secret, "c", "b", time.Now)
	for _, off := range []time.Duration{30 * time.Second, 2 * time.Minute, -2 * time.Minute} {
		a := p05bStream(t, secret, "c", "a", func() time.Time { return time.Now().Add(off) })
		err1, err2 := p05bEcho(a, b), p05bEcho(b, a)
		t.Logf("offset %v: dial out %v, dial in %v", off, err1, err2)
		if off > maxSkew && (err1 != nil || err2 != nil) {
			t.Logf("NOTE: Raft stops between members whose clocks differ by %v", off)
		}
	}
}

// The member as a Manager really starts it refuses a plain TCP writer.
func TestP05b_ManagerRaftRefusesPlainTCP(t *testing.T) {
	node, err := NewNodeConfig("p05b", "127.0.0.1", testPort(t))
	if err != nil {
		t.Fatal(err)
	}
	port := testPort(t)
	m, err := NewManager(Config{Node: node, RaftPort: port, SecretKey: make([]byte, 32), Bootstrap: true, Logger: discardLogger()})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Shutdown()
	attacker, err := raft.NewTCPTransport("127.0.0.1:0", nil, 1, 3*time.Second, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer attacker.Close()
	var resp raft.RequestVoteResponse
	err = attacker.RequestVote(raft.ServerID(node.NodeID), raft.ServerAddress(net.JoinHostPort("127.0.0.1", strconv.Itoa(port))),
		&raft.RequestVoteRequest{RPCHeader: raft.RPCHeader{ProtocolVersion: raft.ProtocolVersionMax}, Term: 1000}, &resp)
	if err == nil {
		t.Errorf("FINDING: a plain TCP client got a Raft answer: %+v", resp)
	}
}
