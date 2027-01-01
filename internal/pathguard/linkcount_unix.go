//go:build unix

package pathguard

import (
	"os"
	"syscall"
)

// linkCount returns how many names (hard links) the file p has.
func linkCount(p string) (uint32, bool) {
	fi, err := os.Stat(p)
	if err != nil {
		return 0, false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return uint32(st.Nlink), true //nolint:gosec // a link count fits
}

// sysLinkCount is the link count in a stat result.
func sysLinkCount(fi os.FileInfo) (uint32, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return uint32(st.Nlink), true //nolint:gosec // a link count fits
}
