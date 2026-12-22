package autonomy

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "core.hooksPath=" + os.DevNull}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t.invalid")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

func TestValidBranch(t *testing.T) {
	for _, ok := range []string{"main", "release/1.2", "feature-x", "v1.0_fix"} {
		if err := ValidBranch(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "-x", "/main", "main/", "a..b", "a//b", "x.lock", "a@{1}", "a b", "a;rm", "../../etc"} {
		if err := ValidBranch(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q accepted", bad)
		}
	}
}

// The signature changes with a new commit on the branch, and only then;
// a packed ref is read; a .git that is a file, or redirected by commondir,
// is refused.
func TestGitBranchSnapshot(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	ws := t.TempDir()
	gitRun(t, ws, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(ws, "a.txt"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun(t, ws, "add", "a.txt")
	gitRun(t, ws, "commit", "-q", "-m", "one")
	s1, err := GitBranchSnapshot(ws, "main")
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := GitBranchSnapshot(ws, "main"); s != s1 {
		t.Fatal("the signature changed with no new commit")
	}
	_ = os.WriteFile(filepath.Join(ws, "a.txt"), []byte("2"), 0o600)
	if s, _ := GitBranchSnapshot(ws, "main"); s != s1 {
		t.Fatal("an uncommitted change changed the signature")
	}
	gitRun(t, ws, "commit", "-q", "-am", "two")
	s2, _ := GitBranchSnapshot(ws, "main")
	if s2 == s1 {
		t.Fatal("a new commit wasn't seen")
	}
	gitRun(t, ws, "pack-refs", "--all")
	if _, err := os.Stat(filepath.Join(ws, ".git", "refs", "heads", "main")); err == nil {
		t.Skip("git kept the loose ref; packed-refs not exercised")
	}
	if s, err := GitBranchSnapshot(ws, "main"); err != nil || s != s2 {
		t.Fatalf("the packed ref reads differently: %v", err)
	}

	redirected := t.TempDir()
	gitRun(t, redirected, "init", "-q")
	_ = os.WriteFile(filepath.Join(redirected, ".git", "commondir"), []byte(filepath.Join(ws, ".git")), 0o600)
	if _, err := GitBranchSnapshot(redirected, "main"); !errors.Is(err, ErrInvalid) {
		t.Errorf("a commondir redirect = %v, want refused", err)
	}
	file := t.TempDir()
	_ = os.WriteFile(filepath.Join(file, ".git"), []byte("gitdir: "+filepath.Join(ws, ".git")), 0o600)
	if _, err := GitBranchSnapshot(file, "main"); !errors.Is(err, ErrInvalid) {
		t.Errorf("a .git file = %v, want refused", err)
	}
}
