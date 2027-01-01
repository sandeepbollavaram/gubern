//go:build !windows

package nodes

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// ErrExposed means a private node file or folder isn't private.
var ErrExposed = errors.New("nodes: this must be private to the account running Gubern (mode 0700 for a folder, 0600 for a file)")

// writePrivate creates path, which must not exist, readable by its owner only
// from the moment it exists, and writes data to it (E10R2-5).
func writePrivate(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("nodes: creating %s: %w", path, err)
	}
	_, werr := f.Write(data)
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = os.Remove(path)
		return fmt.Errorf("nodes: writing %s: %w", path, werr)
	}
	return nil
}

// restrict makes path usable by its owner only.
func restrict(path string, dir bool) error {
	mode := os.FileMode(0o600)
	if dir {
		mode = 0o700
	}
	if err := os.Chmod(path, mode); err != nil {
		return fmt.Errorf("nodes: restricting %s: %w", path, err)
	}
	return nil
}

// checkPrivate refuses a path that another user owns or may use.
func checkPrivate(path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("nodes: %w", err)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%w: %s belongs to another user", ErrExposed, path)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%w: %s is open to other users (%s)", ErrExposed, path, fi.Mode().Perm())
	}
	return nil
}
