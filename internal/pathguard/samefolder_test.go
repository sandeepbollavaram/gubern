package pathguard

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSameFolder(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	for _, d := range []string{a, b} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	gone := filepath.Join(dir, "gone")
	if !SameFolder(a, filepath.Join(b, "..", "a")) || !SameFolder(gone, gone+string(filepath.Separator)) {
		t.Error("one folder told apart from itself")
	}
	if SameFolder(a, b) || SameFolder(a, gone) || SameFolder("", "") || SameFolder(a, filepath.Join(a, "x")) {
		t.Error("different folders taken for one")
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(a, link); err != nil {
		t.Skip("no symlinks here:", err)
	}
	if !SameFolder(link, a) {
		t.Error("a link to the folder isn't recognised")
	}
}
