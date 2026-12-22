package gitops

// Tenth E3 core security review (2026-11-28): attacks on the round-9
// gitsafe fixes (R9-1 GIT_CONFIG_COUNT overrides, R9-4 CheckGitFile). A
// test that shows a real problem FAILS with a message starting
// "FINDING:"; a test that confirms a property passes.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// R9-4 accepts a .git FOLDER without looking inside it. A .git folder
// may hold a "commondir" file: git then takes the repository's config,
// objects and refs from that other git directory (it is how linked
// worktrees share one repository). A workspace whose .git/commondir names
// another repository on this machine makes the Git panel show, commit
// into and push that other repository, which is what CheckGitFile refuses
// for the .git FILE form.
func TestE3R10_GitPanel_CommondirRedirectsToAnotherRepository(t *testing.T) {
	other := e3r6Repo(t)
	e3r7Git(t, other, "checkout", "-q", "-b", "victim-branch")
	_ = os.WriteFile(filepath.Join(other, "victim.txt"), []byte("victim content\n"), 0o600)
	e3r7Git(t, other, "add", "victim.txt")
	e3r7Git(t, other, "commit", "-q", "-m", "victim commit")
	before := strings.TrimSpace(e3r10Out(t, other, "rev-parse", "victim-branch"))

	ws := t.TempDir()
	gd := filepath.Join(ws, ".git")
	if err := os.MkdirAll(gd, 0o700); err != nil {
		t.Fatal(err)
	}
	// A private HEAD and a commondir pointing at the other repository: the
	// minimum git needs to treat ws/.git as a git directory.
	_ = os.WriteFile(filepath.Join(gd, "HEAD"), []byte("ref: refs/heads/victim-branch\n"), 0o600)
	_ = os.WriteFile(filepath.Join(gd, "commondir"), []byte(filepath.ToSlash(filepath.Join(other, ".git"))+"\n"), 0o600)
	if out, err := exec.Command("git", "-C", ws, "rev-parse", "--git-common-dir").CombinedOutput(); err != nil {
		t.Skipf("git does not honour commondir here: %v %s", err, out)
	}
	ctx := context.Background()
	st, err := Read(ctx, ws)
	if err != nil {
		t.Logf("Read refused: %v", err)
		return // refused: the property holds
	}
	_ = os.WriteFile(filepath.Join(ws, "planted.txt"), []byte("written from another workspace\n"), 0o600)
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@t")
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@t")
	h, cerr := Commit(ctx, ws, "from the workspace", []string{"planted.txt"})
	after := strings.TrimSpace(e3r10Out(t, other, "rev-parse", "victim-branch"))
	if st.Branch == "victim-branch" || (cerr == nil && after != before) {
		t.Errorf("FINDING (Low): a workspace whose .git FOLDER holds a commondir file pointing at another repository is "+
			"accepted: the Git panel reports that repository's branch %q, and Commit (err=%v, hash %q) moved its branch "+
			"victim-branch from %s to %s. gitsafe.CheckGitFile (R9-4) checks only a .git FILE; the commondir form is the "+
			"same redirection", st.Branch, cerr, h, before[:8], after[:min(8, len(after))])
	}
}

// R9-4 accepts a .git FILE when its git directory's "gitdir" file links
// back. Both halves can be written inside the workspace: a .git file
// naming ./.wt, and .wt/gitdir naming ws/.git. Combined with a commondir in
// .wt, the panel again operates on another repository.
func TestE3R10_GitPanel_ForgedWorktreeLinkInsideWorkspace(t *testing.T) {
	other := e3r6Repo(t)
	e3r7Git(t, other, "checkout", "-q", "-b", "victim-branch")
	ws := t.TempDir()
	wt := filepath.Join(ws, ".wt")
	if err := os.MkdirAll(wt, 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(ws, ".git"), []byte("gitdir: .wt\n"), 0o600)
	_ = os.WriteFile(filepath.Join(wt, "gitdir"), []byte(filepath.ToSlash(filepath.Join(ws, ".git"))+"\n"), 0o600)
	_ = os.WriteFile(filepath.Join(wt, "HEAD"), []byte("ref: refs/heads/victim-branch\n"), 0o600)
	_ = os.WriteFile(filepath.Join(wt, "commondir"), []byte(filepath.ToSlash(filepath.Join(other, ".git"))+"\n"), 0o600)
	if out, err := exec.Command("git", "-C", ws, "rev-parse", "--git-common-dir").CombinedOutput(); err != nil {
		t.Skipf("git does not follow this layout here: %v %s", err, out)
	}
	st, err := Read(context.Background(), ws)
	if err == nil && st.Branch == "victim-branch" {
		t.Errorf("FINDING (Low): a .git file and its back-link, both written inside the workspace (.git -> .wt, .wt/gitdir -> "+
			".git), pass gitsafe.CheckGitFile, and a commondir in .wt points the Git panel at another repository (branch %q)", st.Branch)
	}
}

// A submodule's checkout (.git FILE naming the superproject's
// .git/modules/<name>, whose config sets core.worktree and has no
// back-link file) is refused, not silently run against.
func TestE3R10_GitPanel_SubmoduleGitFileRefused(t *testing.T) {
	super := e3r6Repo(t)
	mod := filepath.Join(super, ".git", "modules", "sub")
	if out, err := exec.Command("git", "init", "-q", "--bare", mod).CombinedOutput(); err != nil {
		t.Fatalf("init: %v %s", err, out)
	}
	ws := filepath.Join(super, "sub")
	_ = os.MkdirAll(ws, 0o700)
	e3r7Git(t, mod, "config", "core.bare", "false")
	e3r7Git(t, mod, "config", "core.worktree", "../../../sub")
	_ = os.WriteFile(filepath.Join(ws, ".git"), []byte("gitdir: ../.git/modules/sub\n"), 0o600)
	if _, err := Read(context.Background(), ws); err == nil {
		t.Errorf("FINDING: a submodule checkout (gitdir file with no back-link, core.worktree in its config) was accepted")
	}
}

// R9-1: the overrides travel as GIT_CONFIG_COUNT/KEY/VALUE. Gubern's own
// environment may already carry GIT_CONFIG_COUNT (a person's shell, a
// service manager). Go's exec keeps the LAST duplicate, so the runner's
// count must win, and a larger inherited count must not re-enable an
// inherited key past the runner's own entries. A planted filter must still
// be neutralised.
func TestE3R10_GitPanel_InheritedGitConfigCountDoesNotUndoOverrides(t *testing.T) {
	dir := e3r6Repo(t)
	marker, cmdline := e3r7Marker(t)
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\n"), 0o600)
	e3r7Git(t, dir, "add", "a.txt")
	e3r7Git(t, dir, "commit", "-q", "-m", "a")
	e3r7Git(t, dir, "config", "filter.x.clean", cmdline)
	_ = os.WriteFile(filepath.Join(dir, ".gitattributes"), []byte("a.txt filter=x\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("two, longer\n"), 0o600)
	// Inherited: three entries; the third re-sets the planted filter.
	t.Setenv("GIT_CONFIG_COUNT", "3")
	t.Setenv("GIT_CONFIG_KEY_0", "user.name")
	t.Setenv("GIT_CONFIG_VALUE_0", "t")
	t.Setenv("GIT_CONFIG_KEY_1", "user.email")
	t.Setenv("GIT_CONFIG_VALUE_1", "t@t")
	t.Setenv("GIT_CONFIG_KEY_2", "filter.x.clean")
	t.Setenv("GIT_CONFIG_VALUE_2", cmdline)
	_, _ = Read(context.Background(), dir)
	_, _ = Diff(context.Background(), dir, "a.txt")
	_, _ = Commit(context.Background(), dir, "m", []string{"a.txt"})
	if _, err := os.Stat(marker); err == nil {
		t.Errorf("FINDING: with GIT_CONFIG_COUNT already in Gubern's environment the planted clean filter ran from the Git panel")
	}
}

func e3r10Out(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return string(out)
}
