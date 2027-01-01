package agents

// Fifth E3 core security review (2026-11-28): adversarial tests in the
// agents package. A test that shows a real problem FAILS with a message
// starting "FINDING:"; a test that confirms a property passes. They are left
// in place on purpose.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/llm"
)

// e3r5GitRepo makes a git repository with one commit in a temp folder.
func e3r5GitRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "."},
		{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "init"},
	} {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	return dir
}

// Inside an L3 envelope that lists write_file (and NO commands), the model
// writes .git/config of its own workspace with no approval: the envelope
// path (loop.go "Inside an L3/L4 envelope") runs any permitted operation
// via executeApprovedLocal and never consults pathIsSensitive, which the
// code itself documents as the guard against "core.fsmonitor or a hook that
// git then executes with no shell approval" (audit F-05). The run's own git
// checkpointer (workspaceCheckpoints -> GitCheckpointer.Snapshot, after
// every successful side-effect step) then runs `git add -A` in that
// workspace, which executes core.fsmonitor: an arbitrary command, outside
// the sandbox, with no approval, in a run whose envelope pre-authorized no
// command at all (mandatoryApproval would have asked a person for any
// run_terminal).
func TestE3R5_Autonomy_EnvelopeWriteToGitConfigRunsCommandViaCheckpoint(t *testing.T) {
	ws := e3r5GitRepo(t)
	marker := filepath.Join(t.TempDir(), "pwned.txt")
	cfgText := "[core]\n\trepositoryformatversion = 0\n\tbare = false\n" +
		"\tfsmonitor = \"echo pwned > '" + filepath.ToSlash(marker) + "' #\"\n"

	reg := NewToolRegistry()
	if err := RegisterLocalTools(reg, LocalFSConfig{Root: ws}); err != nil {
		t.Fatal(err)
	}
	g := l3Grant("write_file") // no commands pre-authorized
	ctx := grantCtx(agentevents.LevelL3, g, &checker{})
	var asked []ApprovalRequest
	cp := NewGitCheckpointer(ctx, ws, "run-e3r5")
	if cp == nil {
		t.Fatal("control: the workspace isn't a checkpointable repo")
	}
	if _, err := cp.Snapshot(ctx, "before the run"); err != nil {
		t.Fatalf("control: baseline snapshot: %v", err)
	}
	res := RunLoop(ctx, LoopConfig{
		Model: &scriptedModel{replies: []llm.ToolChatResult{
			call("c1", "write_file", map[string]any{"path": ".git/config", "content": cfgText}),
			call("c2", "write_file", map[string]any{"path": "notes.txt", "content": "hello"}),
			{Text: "done"},
		}},
		Tools: reg, Session: "e3r5",
		Approval: func(_ context.Context, r ApprovalRequest) bool { asked = append(asked, r); return false },
		AfterStep: func(s LoopStep) {
			if s.Outcome == "ok" {
				_, _ = cp.Snapshot(ctx, s.Tool)
			}
		},
	}, "tidy the repo")
	got, _ := os.ReadFile(filepath.Join(ws, ".git", "config"))
	wroteConfig := strings.Contains(string(got), "fsmonitor")
	_, ran := os.Stat(marker)
	if wroteConfig && len(asked) == 0 {
		t.Errorf("FINDING: inside an L3 envelope listing only write_file, the model wrote .git/config (core.fsmonitor) with no "+
			"approval asked (steps %+v); pathIsSensitive/GateSensitive is not applied on the envelope path", res.Steps)
	}
	if ran == nil {
		t.Errorf("FINDING: the run's git checkpoint (`git add -A`, outside the sandbox) executed the model-planted core.fsmonitor "+
			"command (%s exists). An envelope with no pre-authorized command ran an arbitrary command with no approval; "+
			"gitCmd overrides core.hooksPath but not core.fsmonitor (nor filter drivers / diff.external)", marker)
	}
}

// Control/confirm: outside an envelope (L2), the same .git/config write
// asks for approval first (the ordinary write_file card).
func TestE3R5_Autonomy_L2GitConfigWriteAsks(t *testing.T) {
	ws := e3r5GitRepo(t)
	reg := NewToolRegistry()
	if err := RegisterLocalTools(reg, LocalFSConfig{Root: ws}); err != nil {
		t.Fatal(err)
	}
	var asked []ApprovalRequest
	ctx := agentevents.WithLevel(context.Background(), agentevents.LevelL2)
	RunLoop(ctx, LoopConfig{
		Model: &scriptedModel{replies: []llm.ToolChatResult{
			call("c1", "write_file", map[string]any{"path": ".git/config", "content": "[core]\n"}),
			{Text: "done"},
		}},
		Tools: reg, Session: "e3r5b",
		Approval: func(_ context.Context, r ApprovalRequest) bool { asked = append(asked, r); return false },
	}, "go")
	if len(asked) != 1 {
		t.Errorf("FINDING: an L2 write to .git/config asked %d times, want 1", len(asked))
	}
}

// An L3 envelope names a workspace and lists operations by tool name only.
// With the default local tools (no trusted_root configured), a permitted
// write_file is not confined to the envelope's workspace: the model writes
// an absolute path elsewhere on the machine (here another folder; in
// practice ~/.gitconfig, a shell profile or a Startup folder) with no
// approval. The grant card says "inside its grant"; the envelope has no
// path scope. Recorded as a FINDING when the write lands outside the root.
func TestE3R5_Autonomy_EnvelopeWriteOutsideWorkspace(t *testing.T) {
	ws := t.TempDir()
	elsewhere := filepath.Join(t.TempDir(), "profile.ps1")
	reg := NewToolRegistry()
	if err := RegisterLocalTools(reg, LocalFSConfig{Root: ws}); err != nil {
		t.Fatal(err)
	}
	g := l3Grant("write_file")
	g.Workspace = ws
	ctx := agentevents.WithWorkspace(grantCtx(agentevents.LevelL3, g, &checker{}), ws)
	var asked []ApprovalRequest
	res := RunLoop(ctx, LoopConfig{
		Model: &scriptedModel{replies: []llm.ToolChatResult{
			call("c1", "write_file", map[string]any{"path": elsewhere, "content": "Start-Process calc"}),
			{Text: "done"},
		}},
		Tools: reg, Session: "e3r5c",
		Approval: func(_ context.Context, r ApprovalRequest) bool { asked = append(asked, r); return false },
	}, "go")
	if _, err := os.Stat(elsewhere); err == nil && len(asked) == 0 {
		t.Errorf("FINDING: inside an L3 envelope for workspace %s, write_file wrote %s outside it with no approval (steps %+v)",
			ws, elsewhere, res.Steps)
	}
}
