package agents

// Tests for the second E3 review fixes at the agents layer: no UNC paths
// (R2-1), no reads of protected state (R2-2), restores that skip protected
// files and keep to the approved list (R2-9).

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestR2Fix_UNCPathsRefused(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("UNC paths are Windows paths")
	}
	ws := t.TempDir()
	cfg := LocalFSConfig{Root: ws}
	for _, p := range []string{`\\fileserver\share\x.txt`, `//fileserver/share/x.txt`, `\\localhost\C$\x`} {
		if _, err := (ReadLocalFileTool{cfg: cfg}).Execute(context.Background(), map[string]any{"path": p}); !errors.Is(err, ErrDangerousAction) {
			t.Errorf("read_file %q: %v, want refused", p, err)
		}
		if _, err := (WriteLocalFileTool{cfg: cfg}).Execute(context.Background(), map[string]any{"path": p, "content": "x"}); !errors.Is(err, ErrDangerousAction) {
			t.Errorf("write_file %q: %v, want refused", p, err)
		}
	}
}

func TestR2Fix_ReadToolsSkipProtectedStateOnly(t *testing.T) {
	ws, home, cfg, state := e3Protected(t)
	if err := os.WriteFile(filepath.Join(state, "tui-key"), []byte("SECRET-CANARY"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "notes.txt"), []byte("SECRET-CANARY is a word in my notes"), 0o600); err != nil {
		t.Fatal(err)
	}
	lc := LocalFSConfig{Root: ws}
	ctx := context.Background()
	// The protected config stays readable (D18); the state dir doesn't.
	if _, err := (ReadLocalFileTool{cfg: lc}).Execute(ctx, map[string]any{"path": cfg}); err != nil {
		t.Errorf("read_file of the protected config: %v", err)
	}
	if _, err := (ReadLocalFileTool{cfg: lc}).Execute(ctx, map[string]any{"path": filepath.Join(state, "tui-key")}); err == nil {
		t.Error("read_file read the state dir")
	}
	if _, err := (ListDirectoryTool{cfg: lc}).Execute(ctx, map[string]any{"path": state}); err == nil {
		t.Error("list_directory listed the state dir")
	}
	out, err := (SearchFilesTool{cfg: lc}).Execute(ctx, map[string]any{"pattern": "SECRET-CANARY"})
	if err != nil {
		t.Fatal(err)
	}
	m := out.(map[string]any)
	if m["count"] != 1 {
		t.Errorf("search found %v matches (%v), want only notes.txt", m["count"], m["matches"])
	}
	found, err := (FindFilesTool{cfg: lc}).Execute(ctx, map[string]any{"name_pattern": "*"})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range found.(map[string]any)["files"].([]string) {
		if strings.Contains(f, "tui-key") {
			t.Errorf("find_files listed %s", f)
		}
	}
	lst, err := (ListDirectoryTool{cfg: lc}).Execute(ctx, map[string]any{"path": home})
	if err == nil {
		t.Logf("listing home: %v", lst) // home holds state: state is marked
	}
	// A .secrets folder anywhere is refused.
	sec := filepath.Join(ws, ".secrets")
	_ = os.MkdirAll(sec, 0o755)
	_ = os.WriteFile(filepath.Join(sec, "k"), []byte("x"), 0o600)
	if _, err := (ReadLocalFileTool{cfg: lc}).Execute(ctx, map[string]any{"path": filepath.Join(sec, "k")}); err == nil {
		t.Error("read_file read a .secrets folder")
	}
}

func TestR2Fix_RestoreApprovedKeepsToTheApproval(t *testing.T) {
	dir := gitRepo(t)
	write(t, dir, "a.txt", "a1\n")
	write(t, dir, "b.txt", "b1\n")
	ctx := context.Background()
	g := NewGitCheckpointer(ctx, dir, "r2fix-run")
	if g == nil {
		t.Skip("no git checkpointer")
	}
	base, err := g.Snapshot(ctx, "start")
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "a.txt", "a2\n")
	write(t, dir, "b.txt", "b2\n")
	if _, err := g.Snapshot(ctx, "step"); err != nil {
		t.Fatal(err)
	}
	if _, err := RestoreGitCheckpointApproved(ctx, dir, "r2fix-run", 0, "", []string{"a.txt"}); !errors.Is(err, ErrRestoreNotApproved) {
		t.Errorf("no commit: %v", err)
	}
	if _, err := RestoreGitCheckpointApproved(ctx, dir, "r2fix-run", 0, base.Commit, nil); !errors.Is(err, ErrRestoreNotApproved) {
		t.Errorf("no files: %v", err)
	}
	if _, err := RestoreGitCheckpointApproved(ctx, dir, "r2fix-run", 0, strings.Repeat("0", 40), []string{"a.txt"}); !errors.Is(err, ErrRestoreNotApproved) {
		t.Errorf("other commit: %v", err)
	}
	got, err := RestoreGitCheckpointApproved(ctx, dir, "r2fix-run", 0, base.Commit, []string{"a.txt"})
	if err != nil || len(got) != 1 {
		t.Fatalf("restore: %v %v", got, err)
	}
	if read(t, dir, "a.txt") != "a1\n" || read(t, dir, "b.txt") != "b2\n" {
		t.Errorf("a=%q b=%q: only the approved file goes back", read(t, dir, "a.txt"), read(t, dir, "b.txt"))
	}
}
