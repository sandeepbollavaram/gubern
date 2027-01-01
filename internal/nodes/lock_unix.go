//go:build !windows

package nodes

import (
	"fmt"
	"os"
	"syscall"
)

// lockFile opens path and holds an exclusive lock on it until it is closed.
func lockFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("nodes: opening the lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("nodes: another node is already using this state folder: %w", err)
	}
	return f, nil
}
