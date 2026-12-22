package agents

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/llm"
)

// R3 step 4: typed move, rename, delete and apply_patch.

func fsWorkspace(t *testing.T) (string, LocalFSConfig) {
	t.Helper()
	dir := t.TempDir()
	return dir, LocalFSConfig{Root: dir, TrustedRoot: dir}
}

func put(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readStr(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func wantApproval(t *testing.T, err error) ApprovalRequest {
	t.Helper()
	var ae *ApprovalError
	if !errors.As(err, &ae) {
		t.Fatalf("want an approval request, got %v", err)
	}
	return ae.Request
}

func TestTypedFileTools_SpecsAndModes(t *testing.T) {
	_, cfg := fsWorkspace(t)
	for _, tl := range []Tool{MoveFileTool{cfg: cfg}, RenameFileTool{cfg: cfg}, DeleteFileTool{cfg: cfg}, ApplyPatchTool{cfg: cfg}} {
		s, ok := SpecFor(tl)
		if !ok || s.Risk != RiskWorkspaceWrite || !s.SideEffect || s.Parameters == nil {
			t.Errorf("%s spec = %+v %v", tl.Name(), s, ok)
		}
		for _, m := range []string{agentevents.ModeAsk, agentevents.ModeAssist} {
			if err := ModeAllows(m, tl); !errors.Is(err, ErrModeForbids) {
				t.Errorf("%s allowed in %s: %v", tl.Name(), m, err)
			}
		}
		if err := ModeAllows(agentevents.ModeOperate, tl); err != nil {
			t.Errorf("%s refused in Operate: %v", tl.Name(), err)
		}
	}
	reg := NewToolRegistry()
	if err := RegisterLocalTools(reg, cfg); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"move_file", "rename_file", "delete_file", "apply_patch"} {
		if _, err := reg.Get(n); err != nil {
			t.Errorf("%s not registered: %v", n, err)
		}
	}
}

func TestMoveFile(t *testing.T) {
	dir, cfg := fsWorkspace(t)
	put(t, filepath.Join(dir, "a.txt"), "A")
	put(t, filepath.Join(dir, "b.txt"), "B")
	ctx := context.Background()
	mv := MoveFileTool{cfg: cfg, RequireApproval: true}

	req := wantApproval(t, func() error {
		_, err := mv.Execute(ctx, map[string]any{"from": "a.txt", "to": "sub/c.txt"})
		return err
	}())
	if !strings.Contains(req.Description, "a.txt") || !strings.Contains(req.Description, "c.txt") {
		t.Fatalf("approval doesn't name both files: %q", req.Description)
	}
	if _, err := executeApprovedLocal(ctx, mv, map[string]any{"from": "a.txt", "to": "sub/c.txt"}); err != nil {
		t.Fatal(err)
	}
	if readStr(t, filepath.Join(dir, "sub", "c.txt")) != "A" {
		t.Fatal("not moved")
	}
	if _, err := os.Stat(filepath.Join(dir, "a.txt")); err == nil {
		t.Fatal("source still there")
	}

	// No clobbering unless asked; then it replaces (with a backup).
	if _, err := executeApprovedLocal(ctx, mv, map[string]any{"from": "sub/c.txt", "to": "b.txt"}); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("clobbered without overwrite: %v", err)
	}
	if _, err := executeApprovedLocal(ctx, mv, map[string]any{"from": "sub/c.txt", "to": "b.txt", "overwrite": true}); err != nil {
		t.Fatal(err)
	}
	if readStr(t, filepath.Join(dir, "b.txt")) != "A" {
		t.Fatal("overwrite didn't replace")
	}

	// Refused: out of the workspace, the root itself, into itself.
	outside := filepath.Join(t.TempDir(), "x.txt")
	for _, p := range []map[string]any{
		{"from": "b.txt", "to": outside},
		{"from": ".", "to": "moved-root"},
		{"from": "sub", "to": "sub/inner"},
	} {
		if _, err := executeApprovedLocal(ctx, mv, p); err == nil {
			t.Errorf("move %v was allowed", p)
		}
	}
	if _, err := os.Stat(outside); err == nil {
		t.Fatal("moved a file out of the workspace")
	}
}

func TestRenameFile(t *testing.T) {
	dir, cfg := fsWorkspace(t)
	put(t, filepath.Join(dir, "d", "old.go"), "package d")
	ctx := context.Background()
	rn := RenameFileTool{cfg: cfg, RequireApproval: true}
	for _, bad := range []string{"../x.go", "e/new.go", `e\new.go`, "..", ""} {
		if _, err := executeApprovedLocal(ctx, rn, map[string]any{"path": "d/old.go", "new_name": bad}); err == nil {
			t.Errorf("new_name %q accepted", bad)
		}
	}
	if _, err := executeApprovedLocal(ctx, rn, map[string]any{"path": "d/old.go", "new_name": "new.go"}); err != nil {
		t.Fatal(err)
	}
	if readStr(t, filepath.Join(dir, "d", "new.go")) != "package d" {
		t.Fatal("not renamed in place")
	}
}

func TestDeleteFile(t *testing.T) {
	dir, cfg := fsWorkspace(t)
	f := filepath.Join(dir, "gone.txt")
	put(t, f, "keep me")
	put(t, filepath.Join(dir, "tree", "x.txt"), "x")
	ctx := context.Background()

	// Asks every time: plain registry, team (trusted) tools and Auto Mode.
	auto := cfg
	auto.AutoMode = true
	for name, tl := range map[string]Tool{
		"local":   DeleteFileTool{cfg: cfg},
		"auto":    DeleteFileTool{cfg: auto},
		"trusted": trustedTool(t, cfg, "delete_file"),
	} {
		if _, err := tl.Execute(ctx, map[string]any{"path": "gone.txt"}); err == nil {
			t.Fatalf("%s: deleted without an approval", name)
		} else {
			wantApproval(t, err)
		}
	}
	if _, err := os.Stat(f); err != nil {
		t.Fatal("file went before approval")
	}

	del := DeleteFileTool{cfg: cfg}
	if _, err := executeApprovedLocal(ctx, del, map[string]any{"path": "gone.txt", "session_id": "del1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f); err == nil {
		t.Fatal("not deleted")
	}
	// Undo brings it back (it was backed up first).
	if _, err := executeApprovedLocal(ctx, UndoTool{cfg: cfg}, map[string]any{"session_id": "del1"}); err != nil {
		t.Fatal(err)
	}
	if readStr(t, f) != "keep me" {
		t.Fatal("undo didn't restore the deleted file")
	}

	// A directory needs recursive; the root never goes; nothing outside.
	if _, err := executeApprovedLocal(ctx, del, map[string]any{"path": "tree"}); err == nil {
		t.Fatal("deleted a directory without recursive")
	}
	if _, err := executeApprovedLocal(ctx, del, map[string]any{"path": ".", "recursive": true}); !errors.Is(err, ErrDangerousAction) {
		t.Fatalf("workspace root: %v", err)
	}
	outside := filepath.Join(t.TempDir(), "o.txt")
	put(t, outside, "o")
	if _, err := executeApprovedLocal(ctx, del, map[string]any{"path": outside}); err == nil {
		t.Fatal("deleted outside the workspace")
	}
	if _, err := executeApprovedLocal(ctx, del, map[string]any{"path": "tree", "recursive": true}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "tree")); err == nil {
		t.Fatal("tree still there")
	}
}

func trustedTool(t *testing.T, cfg LocalFSConfig, name string) Tool {
	t.Helper()
	for _, tl := range NewTrustedLocalTools(cfg) {
		if tl.Name() == name {
			return tl
		}
	}
	t.Fatalf("%s isn't a trusted tool", name)
	return nil
}

const twoFilePatch = `diff --git a/one.txt b/one.txt
index 111..222 100644
--- a/one.txt
+++ b/one.txt
@@ -1,3 +1,3 @@
 alpha
-beta
+BETA
 gamma
--- a/two.txt
+++ b/two.txt
@@ -2,2 +2,3 @@
 second
 third
+fourth
--- /dev/null
+++ b/new/three.txt
@@ -0,0 +1,2 @@
+hello
+world
`

func TestApplyPatch(t *testing.T) {
	dir, cfg := fsWorkspace(t)
	put(t, filepath.Join(dir, "one.txt"), "alpha\nbeta\ngamma\n")
	put(t, filepath.Join(dir, "two.txt"), "first\r\nsecond\r\nthird\r\n")
	ctx := context.Background()
	ap := ApplyPatchTool{cfg: cfg, RequireApproval: true}

	req := wantApproval(t, func() error { _, err := ap.Execute(ctx, map[string]any{"patch": twoFilePatch}); return err }())
	if !strings.Contains(req.Description, "3 file") {
		t.Fatalf("approval: %q", req.Description)
	}
	if readStr(t, filepath.Join(dir, "one.txt")) != "alpha\nbeta\ngamma\n" {
		t.Fatal("changed before approval")
	}
	if _, err := executeApprovedLocal(ctx, ap, map[string]any{"patch": twoFilePatch}); err != nil {
		t.Fatal(err)
	}
	if got := readStr(t, filepath.Join(dir, "one.txt")); got != "alpha\nBETA\ngamma\n" {
		t.Fatalf("one.txt = %q", got)
	}
	if got := readStr(t, filepath.Join(dir, "two.txt")); got != "first\r\nsecond\r\nthird\r\nfourth\r\n" {
		t.Fatalf("two.txt (CRLF kept) = %q", got)
	}
	if got := readStr(t, filepath.Join(dir, "new", "three.txt")); got != "hello\nworld\n" {
		t.Fatalf("three.txt = %q", got)
	}
}

func TestApplyPatch_AllOrNothingAndRefusals(t *testing.T) {
	dir, cfg := fsWorkspace(t)
	put(t, filepath.Join(dir, "one.txt"), "alpha\nbeta\ngamma\n")
	put(t, filepath.Join(dir, "two.txt"), "something else\n")
	ctx := context.Background()
	ap := ApplyPatchTool{cfg: cfg}

	// two.txt's hunk doesn't match, so one.txt must stay untouched too.
	if _, err := executeApprovedLocal(ctx, ap, map[string]any{"patch": twoFilePatch}); err == nil || !strings.Contains(err.Error(), "two.txt") {
		t.Fatalf("bad hunk: %v", err)
	}
	if readStr(t, filepath.Join(dir, "one.txt")) != "alpha\nbeta\ngamma\n" {
		t.Fatal("a failed patch changed one.txt")
	}
	if _, err := os.Stat(filepath.Join(dir, "new", "three.txt")); err == nil {
		t.Fatal("a failed patch created a file")
	}

	outside := filepath.ToSlash(filepath.Join(t.TempDir(), "evil.txt"))
	for name, p := range map[string]string{
		"delete": "--- a/one.txt\n+++ /dev/null\n@@ -1,3 +0,0 @@\n-alpha\n-beta\n-gamma\n",
		"rename": "diff --git a/one.txt b/z.txt\nrename from one.txt\nrename to z.txt\n",
		"escape": "--- a/../escape.txt\n+++ b/../escape.txt\n@@ -0,0 +1 @@\n+x\n",
		"abs":    "--- /dev/null\n+++ " + outside + "\n@@ -0,0 +1 @@\n+x\n",
		"counts": "--- a/one.txt\n+++ b/one.txt\n@@ -1,5 +1,5 @@\n alpha\n",
		"empty":  "just some prose",
		"exists": "--- /dev/null\n+++ b/one.txt\n@@ -0,0 +1 @@\n+x\n",
	} {
		if _, err := executeApprovedLocal(ctx, ap, map[string]any{"patch": p}); err == nil {
			t.Errorf("%s patch accepted", name)
		}
	}
	if _, err := os.Stat(outside); err == nil {
		t.Fatal("patched outside the workspace")
	}
}

func TestApplyHunks_FindsMovedContext(t *testing.T) {
	// The stated line is off (the file grew above the hunk); a unique match
	// still applies, an ambiguous one doesn't.
	h := []patchHunk{{oldStart: 1, lines: []string{" b", "-c", "+C"}}}
	got, err := applyHunks("x\ny\na\nb\nc\nd\n", h)
	if err != nil || got != "x\ny\na\nb\nC\nd\n" {
		t.Fatalf("got %q %v", got, err)
	}
	if _, err := applyHunks("b\nc\nb\nc\n", []patchHunk{{oldStart: 9, lines: []string{" b", "-c", "+C"}}}); err == nil {
		t.Fatal("ambiguous hunk applied")
	}
}

// Through the model loop: an Operate run can patch with approval; an Assist
// run isn't offered the typed tools and changes nothing.
func TestTypedFileTools_ThroughTheLoop(t *testing.T) {
	model := &scriptedModel{}
	c, dir := agentCoord(t, toolGateway{model}, func(context.Context, ApprovalRequest) bool { return true })
	put(t, filepath.Join(dir, "one.txt"), "alpha\nbeta\ngamma\n")
	patch := "--- a/one.txt\n+++ b/one.txt\n@@ -2 +2 @@\n-beta\n+BETA\n"

	model.replies = []llm.ToolChatResult{call("p1", "apply_patch", map[string]any{"patch": patch}), {Text: "patched"}}
	if _, err := c.HandleMessage(withMode(agentevents.ModeOperate), "/agent fix one.txt", "op1"); err != nil {
		t.Fatal(err)
	}
	if got := readStr(t, filepath.Join(dir, "one.txt")); got != "alpha\nBETA\ngamma\n" {
		t.Fatalf("Operate patch: %q", got)
	}

	model.replies = []llm.ToolChatResult{
		call("d1", "delete_file", map[string]any{"path": "one.txt"}),
		call("m1", "move_file", map[string]any{"from": "one.txt", "to": "two.txt"}),
		{Text: "done"},
	}
	model.tools = nil
	if _, err := c.HandleMessage(withMode(agentevents.ModeAssist), "/agent tidy up", "as1"); err != nil {
		t.Fatal(err)
	}
	for _, tl := range model.tools {
		switch tl.Name {
		case "move_file", "rename_file", "delete_file", "apply_patch":
			t.Errorf("Assist offered %s", tl.Name)
		}
	}
	if readStr(t, filepath.Join(dir, "one.txt")) != "alpha\nBETA\ngamma\n" {
		t.Fatal("Assist changed one.txt")
	}
	if _, err := c.ExecuteLocalTool(withMode(agentevents.ModeAssist), "as2", "delete_file", map[string]any{"path": "one.txt"}, func(string) {}); !errors.Is(err, ErrModeForbids) {
		t.Fatalf("Assist delete_file: %v", err)
	}
}
