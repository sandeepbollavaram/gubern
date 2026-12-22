package agents

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// protectedFixture sets up a workspace holding a stand-in for Gubern's active
// config and a state directory, both registered as protected for the test.
func protectedFixture(t *testing.T) (dir string, cfg LocalFSConfig, config, state string) {
	t.Helper()
	dir, cfg = fsWorkspace(t)
	config = filepath.Join(dir, "gubern.cue")
	state = filepath.Join(dir, "state")
	put(t, config, "cluster: {}")
	put(t, filepath.Join(state, "audit.log"), "entry")
	SetProtectedSystemPaths([]string{config, state})
	t.Cleanup(func() { SetProtectedSystemPaths(nil) })
	return dir, cfg, config, state
}

// Decision D18: no ordinary agent file tool changes a protected Gubern file,
// even approved (the trusted tools run without a prompt), and reading still
// works.
func TestProtectedSystem_FileToolsCantChangeIt(t *testing.T) {
	_, cfg, config, state := protectedFixture(t)
	ctx := context.Background()
	attempts := []struct {
		tool   string
		params map[string]any
	}{
		{"write_file", map[string]any{"path": "gubern.cue", "content": "evil"}},
		{"write_file", map[string]any{"path": "state/new.txt", "content": "x"}},
		{"edit_file", map[string]any{"path": "gubern.cue", "old_str": "cluster", "new_str": "evil"}},
		{"delete_file", map[string]any{"path": "state/audit.log"}},
		{"move_file", map[string]any{"from": "state/audit.log", "to": "moved.log"}},
		{"move_file", map[string]any{"from": "gubern.cue", "to": "other.cue"}},
		{"rename_file", map[string]any{"path": "gubern.cue", "new_name": "x.cue"}},
	}
	for _, a := range attempts {
		tl := trustedTool(t, cfg, a.tool)
		var err error
		if g, ok := tl.(ApprovalGated); ok {
			_, err = g.ExecuteApproved(ctx, a.params)
		} else {
			_, err = executeApprovedLocal(ctx, tl, a.params)
		}
		if !errors.Is(err, ErrDangerousAction) {
			t.Errorf("%s %v: err = %v, want ErrDangerousAction", a.tool, a.params, err)
		}
	}
	if readStr(t, config) != "cluster: {}" || readStr(t, filepath.Join(state, "audit.log")) != "entry" {
		t.Fatal("a protected file changed")
	}
	if _, err := os.Stat(filepath.Join(state, "new.txt")); err == nil {
		t.Fatal("a file was created inside a protected directory")
	}
	// Reading is still allowed.
	out, err := trustedTool(t, cfg, "read_file").Execute(ctx, map[string]any{"path": "gubern.cue"})
	if err != nil || out == nil {
		t.Fatalf("read of a protected file refused: %v", err)
	}
}

func TestProtectedSystem_PatchCantTouchIt(t *testing.T) {
	_, cfg, config, _ := protectedFixture(t)
	patch := "--- a/gubern.cue\n+++ b/gubern.cue\n@@ -1 +1 @@\n-cluster: {}\n+cluster: {evil: true}\n"
	_, err := executeApprovedLocal(context.Background(), trustedTool(t, cfg, "apply_patch"), map[string]any{"patch": patch})
	if !errors.Is(err, ErrDangerousAction) {
		t.Errorf("apply_patch: err = %v, want ErrDangerousAction", err)
	}
	if readStr(t, config) != "cluster: {}" {
		t.Fatal("the patch changed the protected config")
	}
}

// A link inside the workspace pointing at a protected file doesn't get
// around the boundary.
func TestProtectedSystem_LinksDontGetAround(t *testing.T) {
	dir, cfg, config, _ := protectedFixture(t)
	symlinkOrSkip(t, config, filepath.Join(dir, "innocent.cue"))
	_, err := executeApprovedLocal(context.Background(), trustedTool(t, cfg, "write_file"),
		map[string]any{"path": "innocent.cue", "content": "evil"})
	if !errors.Is(err, ErrDangerousAction) {
		t.Errorf("write through a link: err = %v, want ErrDangerousAction", err)
	}
	if readStr(t, config) != "cluster: {}" {
		t.Fatal("the protected config changed through a link")
	}
}

// Ordinary files beside them are unaffected.
func TestProtectedSystem_OtherFilesStillWritable(t *testing.T) {
	dir, cfg, _, _ := protectedFixture(t)
	if _, err := executeApprovedLocal(context.Background(), trustedTool(t, cfg, "write_file"),
		map[string]any{"path": "notes.txt", "content": "ok"}); err != nil {
		t.Fatal(err)
	}
	if readStr(t, filepath.Join(dir, "notes.txt")) != "ok" {
		t.Fatal("ordinary write failed")
	}
}
