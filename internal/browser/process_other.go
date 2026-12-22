//go:build !windows

package browser

import "syscall"

// processAlive reports whether pid is a running process.
func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

// killTree is a no-op here: chromedp stops the browser's process group on
// Unix, and Chrome's helpers exit with their parent.
func killTree(pid int) int { return 0 }

// liveDescendants is not measured here (see killTree).
func liveDescendants(pid int) int { return 0 }

// treePrivateBytes isn't measured here.
func treePrivateBytes(pid int) (uint64, int) { return 0, 0 }
