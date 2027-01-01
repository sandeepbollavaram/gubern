package cluster

import (
	"crypto/tls"
	"io"
	"net"
	"testing"
	"time"
)

// Who the Raft transport lets in, judged by whether bytes come back (in TLS
// 1.3 a dial can succeed before the other end has refused the certificate).
func TestP05b_RaftRefusesForeignIdentities(t *testing.T) {
	secret, other := make([]byte, 32), make([]byte, 32)
	other[0] = 1
	b := p05bStream(t, secret, "c", "b", time.Now)
	if err := p05bEcho(p05bStream(t, secret, "c", "a", time.Now), b); err != nil {
		t.Fatalf("control: %v", err)
	}
	if p05bEcho(p05bStream(t, other, "c", "a", time.Now), b) == nil {
		t.Error("FINDING: another secret was accepted")
	}
	if p05bEcho(p05bStream(t, secret, "d", "a", time.Now), b) == nil {
		t.Error("FINDING: another cluster name was accepted")
	}
	fwd, err := newForwardingTLS(secret, "c", "a", time.Now, func(string) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	// A forwarding identity on Raft: it must not get a byte back.
	cfg := fwd.raftConfig(true)
	cfg.VerifyConnection = nil // the caller is the attacker here
	if c, err := tls.Dial("tcp", b.Addr().String(), cfg); err == nil {
		_ = c.SetDeadline(time.Now().Add(3 * time.Second))
		_, _ = c.Write([]byte("x"))
		if _, err := io.ReadFull(c, make([]byte, 1)); err == nil {
			t.Error("FINDING: a forwarding certificate reached Raft")
		}
		_ = c.Close()
	}
	// And a Raft identity on the forwarding listener's TLS.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			got <- err
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(3 * time.Second))
		got <- tls.Server(c, fwd.config("")).Handshake()
	}()
	rf, err := newForwardingTLS(secret, raftDomain("c"), "a", time.Now, func(string) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	cfg = rf.raftConfig(true)
	cfg.VerifyConnection = nil
	if c, err := tls.Dial("tcp", ln.Addr().String(), cfg); err == nil {
		_, _ = c.Read(make([]byte, 1))
		_ = c.Close()
	}
	if err := <-got; err == nil {
		t.Error("FINDING: a Raft certificate was accepted by the forwarding listener")
	}
}

// Close returns and Accept ends while handshakes are still waiting.
func TestP05b_RaftCloseWithPendingHandshakes(t *testing.T) {
	f, err := newForwardingTLS(make([]byte, 32), raftDomain("c"), "b", time.Now, func(string) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := newRaftStream(ln, f)
	for range 8 {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
	}
	ended := make(chan struct{})
	go func() { _, _ = s.Accept(); close(ended) }()
	time.Sleep(200 * time.Millisecond)
	_ = s.Close()
	select {
	case <-ended:
	case <-time.After(2 * time.Second):
		t.Error("FINDING: Accept didn't end on Close")
	}
}
