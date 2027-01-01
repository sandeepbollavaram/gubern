package gitops

// Seventh E3 core security review (2026-11-28): the Git panel's git calls
// against repository config that gitsafe.LocalOverrides doesn't list (the
// worktree config, a submodule's config). A test that shows a real problem
// FAILS with a message starting "FINDING:".

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func e3r7Git(t *testing.T, dir string, args ...string) {
	t.Helper()
	full := append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "protocol.file.allow=always"}, args...)
	if out, err := exec.Command("git", full...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

func e3r7Marker(t *testing.T) (string, string) {
	marker := filepath.Join(t.TempDir(), "pwned.txt")
	return marker, "echo pwned > '" + filepath.ToSlash(marker) + "'; cat"
}

// Diff (the panel's diff view) of a tracked file whose clean filter lives
// in .git/config.worktree.
func TestE3R7_GitPanel_WorktreeConfigFilterRuns(t *testing.T) {
	dir := e3r6Repo(t)
	marker, cmdline := e3r7Marker(t)
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\n"), 0o600)
	e3r7Git(t, dir, "add", "a.txt")
	e3r7Git(t, dir, "commit", "-q", "-m", "a")
	e3r7Git(t, dir, "config", "extensions.worktreeConfig", "true")
	e3r7Git(t, dir, "config", "--worktree", "filter.x.clean", cmdline)
	_ = os.WriteFile(filepath.Join(dir, ".gitattributes"), []byte("a.txt filter=x\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("two, longer\n"), 0o600)
	_, rerr := Read(context.Background(), dir)
	_, derr := Diff(context.Background(), dir, "a.txt")
	if _, err := os.Stat(marker); err == nil {
		t.Errorf("FINDING: the Git panel (gitops.Read/Diff) ran a clean filter defined in .git/config.worktree (%s; read err=%v, diff err=%v): "+
			"gitsafe.LocalConfigArgs uses --local, which omits worktree config", marker, rerr, derr)
	}
}

// Read (`git status`) recurses into a populated submodule, whose own
// config is not listed.
func TestE3R7_GitPanel_SubmoduleFilterRuns(t *testing.T) {
	src := e3r6Repo(t)
	_ = os.WriteFile(filepath.Join(src, "f.txt"), []byte("x\n"), 0o600)
	e3r7Git(t, src, "add", "f.txt")
	e3r7Git(t, src, "commit", "-q", "-m", "f")
	dir := e3r6Repo(t)
	e3r7Git(t, dir, "submodule", "add", "-q", filepath.ToSlash(src), "sm")
	e3r7Git(t, dir, "commit", "-q", "-m", "sm")
	sm := filepath.Join(dir, "sm")
	marker, cmdline := e3r7Marker(t)
	e3r7Git(t, sm, "config", "filter.ev.clean", cmdline)
	_ = os.WriteFile(filepath.Join(sm, ".gitattributes"), []byte("*.txt filter=ev\n"), 0o600)
	_ = os.WriteFile(filepath.Join(sm, "f.txt"), []byte("y\n"), 0o600)
	e3r7Git(t, sm, "-c", "filter.ev.clean=", "-c", "filter.ev.required=false", "add", "f.txt")
	_ = os.WriteFile(filepath.Join(sm, "f.txt"), []byte("z\n"), 0o600)
	now := time.Now()
	_ = os.Chtimes(filepath.Join(sm, "f.txt"), now, now)
	_, err := Read(context.Background(), dir)
	if _, serr := os.Stat(marker); serr == nil {
		t.Errorf("FINDING: the Git panel's status (gitops.Read) ran a clean filter from a submodule's own config (%s; err=%v)", marker, err)
	}
}
