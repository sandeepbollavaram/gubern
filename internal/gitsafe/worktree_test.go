package gitsafe

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func gitT(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t.invalid")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

// A real linked worktree (git worktree add) is accepted; a plain
// repository too; a .git folder with a commondir, and a .git file pointing
// at a git directory inside the workspace, are refused (R10-1..3).
func TestCheckGitFile_RealWorktreeAcceptedForgeriesRefused(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	main := t.TempDir()
	gitT(t, main, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(main, "a.txt"), []byte("a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitT(t, main, "add", "a.txt")
	gitT(t, main, "commit", "-q", "-m", "a")
	if err := CheckGitFile(main); err != nil {
		t.Fatalf("a plain repository was refused: %v", err)
	}
	wt := filepath.Join(t.TempDir(), "wt")
	gitT(t, main, "worktree", "add", "-q", "-b", "side", wt)
	if err := CheckGitFile(wt); err != nil {
		t.Fatalf("a real linked worktree was refused: %v", err)
	}

	// A .git folder redirected by commondir.
	redirected := t.TempDir()
	gitT(t, redirected, "init", "-q")
	if err := os.WriteFile(filepath.Join(redirected, ".git", "commondir"), []byte(filepath.Join(main, ".git")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CheckGitFile(redirected); !errors.Is(err, ErrForeignGitDir) {
		t.Errorf("a .git folder with commondir = %v, want refused", err)
	}

	// Both halves of a worktree link forged inside the workspace.
	forged := t.TempDir()
	inner := filepath.Join(forged, ".wt")
	if err := os.MkdirAll(inner, 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(forged, ".git"), []byte("gitdir: .wt\n"), 0o600)
	_ = os.WriteFile(filepath.Join(inner, "gitdir"), []byte(filepath.Join(forged, ".git")), 0o600)
	_ = os.WriteFile(filepath.Join(inner, "commondir"), []byte(filepath.Join(main, ".git")), 0o600)
	if err := CheckGitFile(forged); !errors.Is(err, ErrForeignGitDir) {
		t.Errorf("a worktree link forged inside the workspace = %v, want refused", err)
	}
}
