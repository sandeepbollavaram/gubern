package gitops

// Ninth E3 core security review (2026-11-28): the Git panel's git calls
// against repository config that gitsafe neutralises with "-c <name>=".
// A test that shows a real problem FAILS with a message starting
// "FINDING:"; a test that confirms a property passes.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A driver whose subsection holds "=" (filter."a=b".clean). Git splits a
// "-c" argument at the FIRST "=", so gitsafe's override
// "-c filter.a=b.clean=" sets the key "filter.a" to "b.clean=" and leaves
// the real driver in place. .gitattributes selects it with "filter=a=b".
func TestE3R9_GitPanel_FilterNameWithEqualsEscapesOverride(t *testing.T) {
	dir := e3r6Repo(t)
	marker, cmdline := e3r7Marker(t)
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\n"), 0o600)
	e3r7Git(t, dir, "add", "a.txt")
	e3r7Git(t, dir, "commit", "-q", "-m", "a")
	e3r7Git(t, dir, "config", "filter.a=b.clean", cmdline)
	_ = os.WriteFile(filepath.Join(dir, ".gitattributes"), []byte("a.txt filter=a=b\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("two, longer\n"), 0o600)
	_, rerr := Read(context.Background(), dir)
	_, derr := Diff(context.Background(), dir, "a.txt")
	if _, err := os.Stat(marker); err == nil {
		t.Errorf("FINDING: the Git panel (gitops.Read/Diff) ran a clean filter from .git/config whose driver name holds '=' "+
			"(filter.\"a=b\".clean; read err=%v, diff err=%v): gitsafe.LocalOverrides emits \"-c filter.a=b.clean=\", which git "+
			"parses as key filter.a, so the override never applies", rerr, derr)
	}
}

// The same with a diff driver's textconv is covered by --no-textconv; the
// Git panel's commit runs "git add", where a filter with '=' in its name
// also escapes. A second program key: core.fsmonitor is forced off by
// gitsafe.Args, so only subsection keys are affected. This control shows
// a plain driver name IS neutralised (the override works when the name has
// no '=').
func TestE3R9_GitPanel_PlainFilterNameIsNeutralised(t *testing.T) {
	dir := e3r6Repo(t)
	marker, cmdline := e3r7Marker(t)
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\n"), 0o600)
	e3r7Git(t, dir, "add", "a.txt")
	e3r7Git(t, dir, "commit", "-q", "-m", "a")
	e3r7Git(t, dir, "config", "filter.ab.clean", cmdline)
	_ = os.WriteFile(filepath.Join(dir, ".gitattributes"), []byte("a.txt filter=ab\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("two, longer\n"), 0o600)
	_, _ = Read(context.Background(), dir)
	_, _ = Diff(context.Background(), dir, "a.txt")
	if _, err := os.Stat(marker); err == nil {
		t.Fatalf("control failed: a plain-named filter ran too")
	}
}

// A ".git" FILE ("gitdir: <elsewhere>") points git at another repository's
// git directory: the Git panel then shows, commits into and pushes that
// other repository (its index, refs, remote and credentials) from this
// workspace. gitsafe.Refuse checks only core.worktree (R8-3), the mirror
// image of this redirection.
func TestE3R9_GitPanel_GitdirFileRedirectsToAnotherRepository(t *testing.T) {
	other := e3r6Repo(t)
	e3r7Git(t, other, "checkout", "-q", "-b", "victim-branch")
	e3r7Git(t, other, "remote", "add", "origin", "https://example.invalid/victim.git")
	ws := t.TempDir()
	gitdir := filepath.ToSlash(filepath.Join(other, ".git"))
	if err := os.WriteFile(filepath.Join(ws, ".git"), []byte("gitdir: "+gitdir+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", ws, "rev-parse", "--git-dir").CombinedOutput(); err != nil {
		t.Skipf("git does not follow the gitdir file here: %v %s", err, out)
	}
	st, err := Read(context.Background(), ws)
	if err == nil && strings.Contains(st.Branch, "victim-branch") {
		t.Errorf("FINDING (Low): a workspace whose .git is a gitdir FILE pointing at another repository is accepted: the Git "+
			"panel reads branch %q of %s from workspace %s (commit and push would go there too); gitsafe.Refuse "+
			"refuses core.worktree but not a git directory outside the workspace", st.Branch, other, ws)
	}
}
