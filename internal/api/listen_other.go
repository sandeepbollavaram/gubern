//go:build !windows

package api

import "syscall"

// exclusiveControl is a no-op off Windows: without SO_REUSEPORT on both
// sockets (Go sets neither), Linux and macOS already refuse a second bind of
// the same port on an overlapping address.
func exclusiveControl(_, _ string, _ syscall.RawConn) error { return nil }
