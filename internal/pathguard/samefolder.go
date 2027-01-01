package pathguard

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// SameFolder reports whether a and b name one folder: as written (on Windows
// in any case), or, while both exist, by what is really there (through links
// and short names).
func SameFolder(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	a, b = filepath.Clean(a), filepath.Clean(b)
	if a == b || (runtime.GOOS == "windows" && strings.EqualFold(a, b)) {
		return true
	}
	sa, err := os.Stat(a)
	if err != nil {
		return false
	}
	sb, err := os.Stat(b)
	return err == nil && os.SameFile(sa, sb)
}
