//go:build windows

package nodes

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// lockFile opens path and holds an exclusive lock on it until it is closed.
func lockFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("nodes: opening the lock: %w", err)
	}
	if err := windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{}); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("nodes: another node is already using this state folder: %w", err)
	}
	return f, nil
}
