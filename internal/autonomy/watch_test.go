package autonomy

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestValidWatch(t *testing.T) {
	for _, ok := range []string{"reports", "reports/*.csv", "inbox/new.txt", "data", "a/b/c"} {
		if err := ValidWatch(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "/etc", `C:\x`, "../up", "a/../../up", ".git", ".git/hooks", "x/.GIT", "gubern.cue", "src/**/*.go", ".secrets", "c:x"} {
		if err := ValidWatch(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q accepted (%v)", bad, err)
		}
	}
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The signature changes when a watched file is added, changed or removed,
// and only then; a glob sees only matching files in its own folder; .git
// and links are never followed.
func TestWatchSnapshot(t *testing.T) {
	ws := t.TempDir()
	write(t, filepath.Join(ws, "reports", "a.csv"), "1")
	write(t, filepath.Join(ws, "reports", "notes.txt"), "x")
	write(t, filepath.Join(ws, "reports", "sub", "b.csv"), "2")
	base, n, err := WatchSnapshot(ws, "reports/*.csv")
	if err != nil || n != 1 {
		t.Fatalf("glob snapshot = %d files, %v; want 1 (a.csv only)", n, err)
	}
	if again, _, _ := WatchSnapshot(ws, "reports/*.csv"); again != base {
		t.Fatal("the signature changed with nothing changed")
	}
	write(t, filepath.Join(ws, "reports", "notes.txt"), "changed")
	if s, _, _ := WatchSnapshot(ws, "reports/*.csv"); s != base {
		t.Fatal("a file the glob doesn't match changed the signature")
	}
	time.Sleep(20 * time.Millisecond)
	write(t, filepath.Join(ws, "reports", "a.csv"), "12")
	if s, _, _ := WatchSnapshot(ws, "reports/*.csv"); s == base {
		t.Fatal("a changed watched file wasn't seen")
	}

	// A folder watch sees every file under it, but never a .git inside.
	all, n, _ := WatchSnapshot(ws, "reports")
	if n != 3 {
		t.Fatalf("folder watch = %d files, want 3", n)
	}
	write(t, filepath.Join(ws, "reports", ".git", "config"), "[core]")
	if s, n2, _ := WatchSnapshot(ws, "reports"); s != all || n2 != 3 {
		t.Fatal("a .git folder under the watch was looked at")
	}

	// Not there yet: its creation is a change.
	empty, n, err := WatchSnapshot(ws, "inbox")
	if err != nil || n != 0 {
		t.Fatalf("missing folder = %d, %v", n, err)
	}
	write(t, filepath.Join(ws, "inbox", "new.txt"), "hi")
	if s, _, _ := WatchSnapshot(ws, "inbox"); s == empty {
		t.Fatal("a created folder wasn't seen")
	}
}

// A watched path that is a link is refused (it could point outside the
// workspace).
func TestWatchSnapshot_LinkRefused(t *testing.T) {
	ws, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(ws, "out")); err != nil {
		t.Skip("symlinks not available here:", err)
	}
	if _, _, err := WatchSnapshot(ws, "out"); err == nil {
		t.Fatal("a watched link was followed")
	}
}
