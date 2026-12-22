package gitops

// Eighth E3 core security review (2026-11-28): the Git panel's approved
// push and repository settings gitsafe doesn't neutralise. A test that
// shows a real problem FAILS with a message starting "FINDING:"; a test
// that confirms a property passes.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// PushApproved says "the repository's hooks don't run for an approved
// push" and passes -c core.hooksPath=NUL. With a remote that is a folder
// on this machine (a bare repository the model can write inside the
// workspace, e.g. "build.git": not ".git", so not a sensitive path), git
// starts receive-pack in that folder, local transport drops the -c options
// (GIT_CONFIG_PARAMETERS is in git's local_repo_env), and the remote's own
// hooks (pre-receive, update, post-receive, reference-transaction) run
// unsandboxed. The card shows the destination path, not that it runs code.
func TestE3R8_GitPanel_ApprovedPushRunsALocalRemotesHook(t *testing.T) {
	dir := e3r6Repo(t)
	remote := filepath.Join(dir, "build.git")
	if out, err := exec.Command("git", "init", "-q", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("init bare: %v %s", err, out)
	}
	marker := filepath.Join(t.TempDir(), "pwned.txt")
	hook := "#!/bin/sh\necho pwned > '" + filepath.ToSlash(marker) + "'\nexit 0\n"
	if err := os.WriteFile(filepath.Join(remote, "hooks", "pre-receive"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	e3r7Git(t, dir, "remote", "add", "origin", filepath.ToSlash(remote))
	e3r7Git(t, dir, "push", "-q", "--no-verify", "origin", "HEAD:refs/heads/master")
	_ = os.Remove(marker) // the setup push itself ran the hook; only Gubern's push counts
	e3r7Git(t, dir, "branch", "-u", "origin/master")
	e3r7Git(t, dir, "commit", "-q", "--allow-empty", "-m", "second")
	ctx := context.Background()
	st, err := Read(ctx, dir)
	if err != nil || st.Upstream == "" {
		t.Fatalf("status: %+v %v", st, err)
	}
	head, err := Head(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	dest, err := PushDestination(ctx, dir, "origin")
	if err != nil {
		t.Fatal(err)
	}
	_, perr := PushApproved(ctx, dir, st.Branch, st.Upstream, head, dest)
	if _, serr := os.Stat(marker); serr == nil {
		t.Errorf("FINDING: an approved push (gitops.PushApproved) ran the pre-receive hook of a local remote %q "+
			"(destination shown on the card: %q; push err=%v): core.hooksPath=NUL doesn't reach the receive-pack git runs "+
			"in a local remote, so a model-written bare repository's hooks run unsandboxed", remote, dest, perr)
	}
}

// core.worktree in the repository's own config moves the work tree out of
// the workspace: the Git panel then lists (and would stage and diff)
// another folder. gitsafe neutralises program keys only.
func TestE3R8_GitPanel_CoreWorktreeLeavesTheWorkspace(t *testing.T) {
	dir := e3r6Repo(t)
	outside := t.TempDir()
	_ = os.WriteFile(filepath.Join(outside, "master.key"), []byte("not-a-real-key\n"), 0o600)
	e3r7Git(t, dir, "config", "core.worktree", filepath.ToSlash(outside))
	st, err := Read(context.Background(), dir)
	for _, f := range st.Files {
		if strings.Contains(f.Path, "master.key") {
			t.Errorf("FINDING (Low): with core.worktree set in .git/config the Git panel lists files of %q, outside the workspace (%v, err=%v); "+
				"gitsafe doesn't pin the work tree (-c core.worktree=<dir> or --work-tree)", outside, st.Files, err)
			return
		}
	}
}
