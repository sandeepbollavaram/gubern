//go:build !windows

package pathguard

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// CheckSpelling refuses a path with a NUL byte. Other systems have no
// device namespaces or alternate streams to refuse.
func CheckSpelling(p string) error {
	if strings.ContainsRune(p, 0) {
		return fmt.Errorf("%w: %q contains a NUL byte", ErrSpelling, p)
	}
	return nil
}

// trimElements is the identity: only Windows ignores trailing dots and
// spaces.
func trimElements(p string) string { return p }

// finalPath resolves the symlinks of an existing p.
func finalPath(p string) (string, error) { return filepath.EvalSymlinks(p) }

// stripDevicePrefix is the identity outside Windows.
func stripDevicePrefix(p string) string { return p }

// PlainAbs reports whether p is an absolute path in an accepted spelling.
func PlainAbs(p string) bool { return filepath.IsAbs(p) && CheckSpelling(p) == nil }

// localFromUNC is the identity outside Windows.
func localFromUNC(p string) (string, error) { return p, nil }

// openNoTruncate opens name for writing without truncating it, creating it
// when it doesn't exist. created reports which happened.
func openNoTruncate(name string) (f *os.File, created bool, err error) {
	f, err = os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644) //nolint:gosec // checked by the caller
	if err == nil {
		return f, true, nil
	}
	if !errors.Is(err, os.ErrExist) {
		return nil, false, err
	}
	f, err = os.OpenFile(name, os.O_WRONLY, 0) //nolint:gosec // checked by the caller
	return f, false, err
}

// handlePath is the path of an open file: /proc/self/fd on Linux, where
// the kernel names the file actually opened; elsewhere the name resolved
// again, which narrows but does not close a swap between the open and this
// lookup.
func handlePath(f *os.File) (string, error) {
	if runtime.GOOS == "linux" {
		if p, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", f.Fd())); err == nil && filepath.IsAbs(p) {
			return p, nil
		}
	}
	return filepath.EvalSymlinks(f.Name())
}

// handleLinkCount is the number of names of the open file.
func handleLinkCount(f *os.File) (uint32, bool) {
	fi, err := f.Stat()
	if err != nil {
		return 0, false
	}
	return sysLinkCount(fi)
}

// removeCreated removes a file this package just created, by its final
// path.
func removeCreated(_ *os.File, final string) { _ = os.Remove(final) }
