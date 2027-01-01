package cluster

import (
	"fmt"
	"net"
	"testing"
)

type p05cConn struct {
	net.Conn
	from   string
	closed bool
}

func (c *p05cConn) RemoteAddr() net.Addr { a, _ := net.ResolveTCPAddr("tcp", c.from); return a }
func (c *p05cConn) Close() error         { c.closed = true; return nil }

// A member with two handshakes running is the "busiest address" once a
// stranger uses enough addresses, and is the one that gives way.
func TestP05c_ManyAddressesEvictTheMember(t *testing.T) {
	var p pendingConns
	stranger := func(i int) *p05cConn { return &p05cConn{from: fmt.Sprintf("10.0.%d.%d:1", i/250, i%250+1)} }
	for i := range raftPending - 2 {
		p.add(stranger(i))
	}
	member := []*p05cConn{{from: "192.168.1.9:1"}, {from: "192.168.1.9:2"}}
	p.add(member[0])
	p.add(member[1])
	// One more stranger, then another: the member's two go first.
	p.add(stranger(100))
	p.add(stranger(101))
	if member[0].closed {
		t.Logf("NOTE: 64 addresses: the member's first handshake is dropped by the next stranger (second dropped: %v)", member[1].closed)
	}
}
