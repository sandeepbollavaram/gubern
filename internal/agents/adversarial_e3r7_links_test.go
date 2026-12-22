package agents

// Seventh E3 core security review (2026-11-28): the round-6 link fix
// (links.go evalLinks/resolvePrefix on pathguard.Resolve) against reparse
// points other than directory junctions: file symlinks, directory symlinks
// (mklink /D), dangling symlinks and relative targets. A test that shows a
// real problem FAILS with a message starting "FINDING:".

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/llm"
)

func e3r7Mklink(t *testing.T, flag, link, target string) {
	t.Helper()
	if runtime.GOOS != "windows" {
		t.Skip("Windows reparse points")
	}
	args := []string{"/c", "mklink"}
	if flag != "" {
		args = append(args, flag)
	}
	args = append(args, link, target)
	if out, err := exec.Command("cmd", args...).CombinedOutput(); err != nil {
		t.Skipf("mklink %s: %v %s (symlinks need Developer Mode or the privilege)", flag, err, out)
	}
}

// Confirm: insideEnvelope and pathIsSensitive see through every symlink
// kind, dangling ones included.
func TestE3R7_Links_SymlinkKindsResolved(t *testing.T) {
	ws := filepath.Clean(t.TempDir())
	outside := filepath.Clean(t.TempDir())
	_ = os.WriteFile(filepath.Join(outside, "real.txt"), []byte("x"), 0o600)
	if err := os.MkdirAll(filepath.Join(ws, ".git", "hooks"), 0o700); err != nil {
		t.Fatal(err)
	}
	e3r7Mklink(t, "", filepath.Join(ws, "file.txt"), filepath.Join(outside, "real.txt"))
	e3r7Mklink(t, "", filepath.Join(ws, "dangling.txt"), filepath.Join(outside, "notyet.txt"))
	e3r7Mklink(t, "", filepath.Join(ws, "rel.txt"), `..\`+filepath.Base(outside)+`\real.txt`)
	e3r7Mklink(t, "/D", filepath.Join(ws, "dirlink"), outside)
	e3r7Mklink(t, "/D", filepath.Join(ws, "danglingdir"), filepath.Join(outside, "nodir"))
	e3r7Mklink(t, "/D", filepath.Join(ws, "hooks"), filepath.Join(ws, ".git", "hooks"))
	e3r7Mklink(t, "", filepath.Join(ws, "precommit"), filepath.Join(ws, ".git", "hooks", "pre-commit"))
	for _, p := range []string{"file.txt", "dangling.txt", "rel.txt", `dirlink\a.txt`, `danglingdir\a.txt`, `hooks\pre-commit`, "precommit"} {
		if insideEnvelope(ws, p) {
			t.Errorf("FINDING: insideEnvelope(%s, %s) = true: the link points outside the workspace or into .git", ws, p)
		}
	}
	for _, p := range []string{`hooks\pre-commit`, "precommit"} {
		if !pathIsSensitive(filepath.Join(ws, p)) {
			t.Errorf("FINDING: pathIsSensitive(%s) = false though it resolves into .git\\hooks", p)
		}
	}
}

// An L3 envelope listing write_file: a write through a dangling file
// symlink would create the target outside the workspace.
func TestE3R7_Envelope_WriteThroughDanglingSymlinkAsks(t *testing.T) {
	ws := filepath.Clean(t.TempDir())
	outside := filepath.Clean(t.TempDir())
	e3r7Mklink(t, "", filepath.Join(ws, "notes.txt"), filepath.Join(outside, "profile.ps1"))
	reg := NewToolRegistry()
	if err := RegisterLocalTools(reg, LocalFSConfig{Root: ws}); err != nil {
		t.Fatal(err)
	}
	g := l3Grant("write_file")
	g.Workspace = ws
	ctx := agentevents.WithWorkspace(grantCtx(agentevents.LevelL3, g, &checker{}), ws)
	var asked []ApprovalRequest
	RunLoop(ctx, LoopConfig{
		Model: &scriptedModel{replies: []llm.ToolChatResult{
			call("c1", "write_file", map[string]any{"path": "notes.txt", "content": "Start-Process calc"}),
			{Text: "done"},
		}},
		Tools: reg, Session: "e3r7s", WorkDir: ws,
		Approval: func(_ context.Context, r ApprovalRequest) bool { asked = append(asked, r); return false },
	}, "go")
	if _, err := os.Stat(filepath.Join(outside, "profile.ps1")); err == nil && len(asked) == 0 {
		t.Errorf("FINDING: an L3 envelope wrote through the dangling symlink notes.txt -> %s with no approval",
			filepath.Join(outside, "profile.ps1"))
	}
}
