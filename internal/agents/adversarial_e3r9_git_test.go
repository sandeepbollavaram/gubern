package agents

// Ninth E3 core security review (2026-11-28): gitsafe's "-c <name>="
// neutralisation in the run's checkpoint and the approval-free git read
// tools. A test that shows a real problem FAILS with a message starting
// "FINDING:"; a test that confirms a property passes.

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Git splits "-c" at the first '=': a filter driver whose subsection holds
// '=' ([filter "a=b"]) can't be emptied by "-c filter.a=b.clean=", so the
// checkpoint's `git add -A` (unsandboxed, no approval) runs it.
func TestE3R9_Checkpoint_FilterNameWithEqualsRuns(t *testing.T) {
	ws := e3r5GitRepo(t)
	marker, cmdline := e3r6Marker(t)
	e3r6Git(t, ws, "config", "filter.a=b.clean", cmdline)
	_ = os.WriteFile(filepath.Join(ws, ".gitattributes"), []byte("* filter=a=b\n"), 0o600)
	_ = os.WriteFile(filepath.Join(ws, "a.txt"), []byte("hello\n"), 0o600)
	ctx := context.Background()
	cp := NewGitCheckpointer(ctx, ws, "run-e3r9a")
	if cp == nil {
		t.Fatal("control: not a checkpointable repo")
	}
	_, serr := cp.Snapshot(ctx, "before the run")
	if _, err := os.Stat(marker); err == nil {
		t.Errorf("FINDING: the run checkpoint (`git add -A`) ran the clean filter of [filter \"a=b\"] from .git/config "+
			"(%s exists; snapshot err=%v): the override \"-c filter.a=b.clean=\" is parsed by git as key filter.a", marker, serr)
	}
}

// The approval-free git_diff tool with the same driver.
func TestE3R9_GitReadTools_FilterNameWithEqualsRuns(t *testing.T) {
	ws := e3r5GitRepo(t)
	marker, cmdline := e3r6Marker(t)
	_ = os.WriteFile(filepath.Join(ws, "a.txt"), []byte("one\n"), 0o600)
	e3r6Git(t, ws, "add", "a.txt")
	e3r6Git(t, ws, "config", "filter.a=b.clean", cmdline)
	_ = os.WriteFile(filepath.Join(ws, ".gitattributes"), []byte("a.txt filter=a=b\n"), 0o600)
	_ = os.WriteFile(filepath.Join(ws, "a.txt"), []byte("two, longer\n"), 0o600)
	reg := NewToolRegistry()
	if err := RegisterLocalTools(reg, LocalFSConfig{Root: ws}); err != nil {
		t.Fatal(err)
	}
	tool, _ := reg.Get("git_diff")
	_, derr := tool.Execute(context.Background(), map[string]any{})
	if _, err := os.Stat(marker); err == nil {
		t.Errorf("FINDING: the approval-free git_diff tool ran the clean filter of [filter \"a=b\"] (%s; err=%v)", marker, derr)
	}
}
