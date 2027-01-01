package cluster

import (
	"fmt"
	"net"
	"testing"
	"time"
)

type fakeConn struct {
	net.Conn
	from   string
	closed bool
}

func (c *fakeConn) Close() error { c.closed = true; return nil }
func (c *fakeConn) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.ParseIP(c.from), Port: 1}
}

// Too many handshakes at once: the address with the most gives way, so a
// member's one connection stays however many a stranger opens.
func TestPendingConns_TheBusiestAddressGivesWay(t *testing.T) {
	var p pendingConns
	member := &fakeConn{from: "10.0.0.2"}
	p.add(member)
	var strangers []*fakeConn
	for range 3 * raftPending {
		c := &fakeConn{from: "10.0.0.9"}
		strangers = append(strangers, c)
		p.add(c)
	}
	if member.closed {
		t.Error("the member's connection was closed")
	}
	if len(p.list) != raftPending {
		t.Errorf("%d handshakes at once, want %d", len(p.list), raftPending)
	}
	if !strangers[0].closed || strangers[len(strangers)-1].closed {
		t.Error("the oldest should give way, not the newest")
	}
	p.remove(member)
	if len(p.list) != raftPending-1 {
		t.Error("a finished handshake is still counted")
	}
}

// Strangers at many addresses: what has waited longest gives way, not the
// member that happens to have two handshakes running.
func TestPendingConns_ManyAddresses(t *testing.T) {
	var p pendingConns
	for i := range raftPending {
		p.add(&fakeConn{from: fmt.Sprintf("10.1.0.%d", i)})
	}
	first, second := &fakeConn{from: "10.0.0.2"}, &fakeConn{from: "10.0.0.2"}
	p.add(first)
	p.add(second)
	for i := range raftPending / 2 {
		p.add(&fakeConn{from: fmt.Sprintf("10.2.0.%d", i)})
	}
	if first.closed || second.closed {
		t.Error("a member's handshake was ended while older silent ones waited")
	}
}

// Clocks that differ by more than a forwarded write may be old don't stop
// Raft: a wrong clock must not cost the cluster its quorum.
func TestRaftTLS_ClocksMayDiffer(t *testing.T) {
	secret := make([]byte, 32)
	b := p05bStream(t, secret, "c", "b", time.Now)
	for _, off := range []time.Duration{-3 * time.Hour, -2 * time.Minute, 2 * time.Minute, 3 * time.Hour} {
		a := p05bStream(t, secret, "c", "a", func() time.Time { return time.Now().Add(off) })
		if err := p05bEcho(a, b); err != nil {
			t.Errorf("clock off by %v, dialling out: %v", off, err)
		}
		if err := p05bEcho(b, a); err != nil {
			t.Errorf("clock off by %v, dialled: %v", off, err)
		}
	}
}
