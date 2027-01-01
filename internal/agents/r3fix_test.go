package agents

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// R3-9: a rename whose destination resolves into Gubern's state (as when a
// junction is swapped in after the name checks) is moved back and refused.
// renameLanded is called directly, standing in for checks that a swap made
// stale.
func TestRenameLanded_ProtectedDestinationIsReverted(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	SetProtectedSystemPaths([]string{state})
	t.Cleanup(func() { SetProtectedSystemPaths(nil) })
	src := filepath.Join(root, "planted.db")
	if err := os.WriteFile(src, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(src)
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(state, "planted.db")
	err = renameLanded(src, dst, info)
	if !errors.Is(err, ErrDangerousAction) {
		t.Fatalf("renameLanded into the protected folder = %v, want a protected-path refusal", err)
	}
	if _, serr := os.Stat(dst); !os.IsNotExist(serr) {
		t.Errorf("the entry stayed in the protected folder: %v", serr)
	}
	if _, serr := os.Stat(src); serr != nil {
		t.Errorf("the entry was not moved back: %v", serr)
	}
}

// R3-9: the entry moved must be the one that was checked (refused before the
// rename here; a swap during the rename is caught after it and reverted).
func TestRenameLanded_DifferentEntryIsReverted(t *testing.T) {
	root := t.TempDir()
	SetProtectedSystemPaths(nil)
	checked := filepath.Join(root, "checked.txt")
	other := filepath.Join(root, "other.txt")
	for _, p := range []string{checked, other} {
		if err := os.WriteFile(p, []byte(p), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	info, err := os.Lstat(checked)
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(root, "moved.txt")
	if err := renameLanded(other, dst, info); err == nil {
		t.Fatal("a rename that moved a different entry than the one checked was accepted")
	}
	if _, serr := os.Stat(other); serr != nil {
		t.Errorf("the other entry was moved: %v", serr)
	}
	// Control: the checked entry moves normally.
	if err := renameLanded(checked, dst, info); err != nil {
		t.Fatalf("ordinary move refused: %v", err)
	}
}
