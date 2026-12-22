//go:build windows

package api

import "syscall"

// soExclusiveAddrUse is SO_EXCLUSIVEADDRUSE from winsock2.h: ((int)(~SO_REUSEADDR)),
// with SO_REUSEADDR = 4. The syscall package doesn't name it.
const soExclusiveAddrUse = ^4

// exclusiveControl sets SO_EXCLUSIVEADDRUSE before bind, so another socket
// can't bind the same port on any overlapping address while this one is open.
func exclusiveControl(_, _ string, c syscall.RawConn) error {
	var serr error
	if err := c.Control(func(fd uintptr) {
		serr = syscall.SetsockoptInt(syscall.Handle(fd), syscall.SOL_SOCKET, soExclusiveAddrUse, 1)
	}); err != nil {
		return err
	}
	return serr
}
