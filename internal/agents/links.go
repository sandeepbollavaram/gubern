package agents

import (
	"os"
	"path/filepath"
	"runtime"

	"github.com/sandeepbollavaram/vortex/internal/pathguard"
)

// evalLinks returns the real path of the existing path p, the way
// filepath.EvalSymlinks does elsewhere. On Windows EvalSymlinks can't be
// trusted for confinement: since Go 1.23 it treats a directory junction (a
// mount point) as an irregular file and returns it as written, so a junction
// inside a workspace that points out looked inside (sixth E3 review, R6-1).
// There the final path comes from the open handle (pathguard.Resolve), which
// follows junctions and every other reparse point Windows can open; one it
// can't is an error, and callers fail closed.
func evalLinks(p string) (string, error) {
	if runtime.GOOS != "windows" {
		return filepath.EvalSymlinks(p)
	}
	if _, err := os.Lstat(p); err != nil {
		return "", err
	}
	return pathguard.Resolve(p)
}

// resolvePrefix resolves links in the part of p that exists and keeps the
// rest as written. An error means a part exists that can't be resolved:
// callers treat the path as outside, or as sensitive.
func resolvePrefix(p string) (string, error) {
	if runtime.GOOS == "windows" {
		return pathguard.Resolve(p)
	}
	rest := ""
	for dir := p; ; dir = filepath.Dir(dir) {
		if evaluated, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(evaluated, rest), nil
		}
		if filepath.Dir(dir) == dir {
			return p, nil
		}
		rest = filepath.Join(filepath.Base(dir), rest)
	}
}
