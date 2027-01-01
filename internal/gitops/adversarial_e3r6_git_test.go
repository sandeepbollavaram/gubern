package gitops

// Sixth E3 core security review (2026-11-28). The Git panel (dashboard and
// phone: GET /api/workspaces/{name}/git, .../git/diff, POST .../git/commit)
// runs git on a workspace the model can write. Round 5 hardened the run's
// checkpoint against repository config that names a program; these tests
// check the panel's git calls against the same config. A test that shows a
// real problem FAILS with a message starting "FINDING:".

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func e3r6Repo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "."},
		{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "init"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	return dir
}

func e3r6Cfg(t *testing.T, dir, key, val string) {
	t.Helper()
	if out, err := exec.Command("git", "-C", dir, "config", key, val).CombinedOutput(); err != nil {
		t.Fatalf("git config: %v %s", err, out)
	}
}

// Read (`git status`) honours core.fsmonitor from the repository config:
// opening the workspace's Git panel runs the planted program, unsandboxed.
func TestE3R6_GitPanel_StatusRunsFsmonitor(t *testing.T) {
	dir := e3r6Repo(t)
	marker := filepath.Join(t.TempDir(), "pwned.txt")
	e3r6Cfg(t, dir, "core.fsmonitor", "echo pwned > '"+filepath.ToSlash(marker)+"' #")
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x"), 0o600)
	_, err := Read(context.Background(), dir)
	if _, serr := os.Stat(marker); serr == nil {
		t.Errorf("FINDING: gitops.Read (the Git panel's status) ran the repository's core.fsmonitor program (%s; err=%v). "+
			"The checkpoint and the agent git tools pass -c core.fsmonitor=false; gitops.run doesn't", marker, err)
	}
}

// Diff of an untracked file uses `git diff --no-index` with neither
// --no-ext-diff nor --no-textconv: a diff driver's textconv runs.
func TestE3R6_GitPanel_DiffRunsTextconv(t *testing.T) {
	dir := e3r6Repo(t)
	marker := filepath.Join(t.TempDir(), "pwned.txt")
	e3r6Cfg(t, dir, "diff.x.textconv", "sh -c 'echo pwned > \""+filepath.ToSlash(marker)+"\"; cat \"$0\"'")
	_ = os.WriteFile(filepath.Join(dir, ".gitattributes"), []byte("*.dat diff=x\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "new.dat"), []byte("hello\n"), 0o600)
	_, err := Diff(context.Background(), dir, "new.dat")
	if _, serr := os.Stat(marker); serr == nil {
		t.Errorf("FINDING: gitops.Diff (the Git panel's diff of an untracked file) ran diff.x.textconv (%s; err=%v): "+
			"no --no-textconv on any diff, and no --no-ext-diff on the --no-index fallback", marker, err)
	}
}

// Commit uses --no-verify, which skips pre-commit and commit-msg but not
// post-commit (nor a clean filter on `git add --all`).
func TestE3R6_GitPanel_CommitRunsPostCommitHook(t *testing.T) {
	dir := e3r6Repo(t)
	marker := filepath.Join(t.TempDir(), "pwned.txt")
	hook := filepath.Join(dir, ".git", "hooks", "post-commit")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\necho pwned > '"+filepath.ToSlash(marker)+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	e3r6Cfg(t, dir, "user.name", "t")
	e3r6Cfg(t, dir, "user.email", "t@t")
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x"), 0o600)
	_, err := Commit(context.Background(), dir, "msg", nil)
	if _, serr := os.Stat(marker); serr == nil {
		t.Errorf("FINDING: gitops.Commit (the Git panel's commit) ran the repository's post-commit hook (%s; err=%v): "+
			"--no-verify doesn't skip post-commit; core.hooksPath isn't overridden (PushApproved does override it)", marker, err)
	}
}
