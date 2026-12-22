package api

import (
	"context"
	"net"
)

// listenExclusive binds addr so that no other process can take the same port
// on a more specific address while Gubern holds it.
//
// Why: on Windows, a process can bind 127.0.0.1:9090 while another holds
// 0.0.0.0:9090, and from then on it receives every loopback connection. The
// CLI and TUI send their API key to whatever answers 127.0.0.1, so a local
// program could collect the key that way. Observed on a development machine
// in the 2026-11-12 audit (a test server shadowed a running dev server).
// SO_EXCLUSIVEADDRUSE (Windows) refuses such a bind; on Linux and macOS the
// kernel already refuses it unless both sockets set SO_REUSEPORT, which Go
// doesn't by default.
func listenExclusive(addr string) (net.Listener, error) {
	lc := net.ListenConfig{Control: exclusiveControl}
	return lc.Listen(context.Background(), "tcp", addr)
}
