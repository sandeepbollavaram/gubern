package agents

// Tenth E3 core security review (2026-11-28): the round-9 CheckGitFile fix
// (R9-4) on the run checkpointer, which runs with no approval at every
// step. A test that shows a real problem FAILS with a message starting
// "FINDING:"; a test that confirms a property passes.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A workspace whose .git FOLDER holds a commondir file naming another
// repository on this machine: the checkpointer accepts it (the work tree's
// top is the workspace), and every snapshot writes objects and a ref into
// the OTHER repository's git directory, with no approval, outside the
// workspace and outside any envelope's folder.
func TestE3R10_Checkpoint_CommondirWritesIntoAnotherRepository(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	other := t.TempDir()
	for _, args := range [][]string{{"init", "-q", "."}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "init"}} {
		if out, err := exec.Command("git", append([]string{"-C", other}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	ws := t.TempDir()
	gd := filepath.Join(ws, ".git")
	_ = os.MkdirAll(gd, 0o700)
	_ = os.WriteFile(filepath.Join(gd, "HEAD"), []byte("ref: refs/heads/master\n"), 0o600)
	_ = os.WriteFile(filepath.Join(gd, "commondir"), []byte(filepath.ToSlash(filepath.Join(other, ".git"))+"\n"), 0o600)
	if out, err := exec.Command("git", "-C", ws, "rev-parse", "--show-toplevel").CombinedOutput(); err != nil {
		t.Skipf("git does not honour commondir here: %v %s", err, out)
	}
	ctx := context.Background()
	cp := NewGitCheckpointer(ctx, ws, "run-e3r10")
	if cp == nil {
		return // refused: the property holds
	}
	_ = os.WriteFile(filepath.Join(ws, "a.txt"), []byte("workspace file\n"), 0o600)
	if _, err := cp.Snapshot(ctx, "step one"); err != nil {
		t.Logf("snapshot: %v", err)
	}
	refs, _ := exec.Command("git", "-C", other, "for-each-ref", "--format=%(refname)").CombinedOutput()
	if strings.Contains(string(refs), "run-e3r10") {
		t.Errorf("FINDING (Low): the run checkpointer accepted a workspace whose .git/commondir names another repository and "+
			"wrote its checkpoint ref into that repository (%s): CheckGitFile (R9-4) checks only a .git FILE",
			strings.TrimSpace(string(refs)))
	}
}
