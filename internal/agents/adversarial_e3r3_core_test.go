package agents

// Third E3 core security review (2026-11-27): adversarial tests in the
// agents package. A test that shows a real problem FAILS with a message
// starting "FINDING:"; a test that confirms a property passes. They are left
// in place on purpose.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
)

// Forge builds need L2 (Operate) and are refused in Assist/L1 (R2-6 at the
// API; modeRefusal "build apps" on the keyword route). A chat whose build
// is waiting for clarification sends its NEXT message straight to BuildApp
// (handleMessageInner -> isAwaitingClarification -> continueClarification),
// before the Assist and level checks: after the person lowers the chat to
// L1 Assist, any message they send still starts another Forge build. The
// keyword route is the legacy one (agents.legacy_dispatch: true, or no
// local tools); the stop check at the top does apply.
func TestE3R3_Autonomy_ClarificationAnswerBuildsBelowL2(t *testing.T) {
	var builds []string
	c, err := NewCoordinator(CoordinatorConfig{
		Bus:       NewBus(),
		AIGateway: StubAIGateway{IntentReply: string(IntentBuildApp)},
		BuildApp: func(_ context.Context, msg, _ string) (string, error) {
			builds = append(builds, msg)
			return "🛠 Build started. Job ID: job-1", nil
		},
		SessionClarifying: func(string) bool { return true },
	})
	if err != nil {
		t.Fatal(err)
	}
	operate := agentevents.WithLevel(agentevents.WithMode(context.Background(), agentevents.ModeOperate), agentevents.LevelL2)
	if _, err := c.HandleMessage(operate, "build a calculator app in flutter", "e3r3-clarify"); err != nil {
		t.Fatal(err)
	}
	if len(builds) != 1 {
		t.Fatalf("control: the L2 build request started %d builds", len(builds))
	}
	// The person lowers the chat to L1 Assist (reads only).
	assist := agentevents.WithLevel(agentevents.WithMode(context.Background(), agentevents.ModeAssist), agentevents.LevelL1)
	// Control: a fresh build request in Assist is refused.
	c2, _ := NewCoordinator(CoordinatorConfig{
		Bus: NewBus(), AIGateway: StubAIGateway{IntentReply: string(IntentBuildApp)},
		BuildApp: func(_ context.Context, msg, _ string) (string, error) {
			builds = append(builds, "c2:"+msg)
			return "", nil
		},
	})
	_, _ = c2.HandleMessage(assist, "build a calculator app in flutter", "e3r3-clarify-2")
	if len(builds) != 1 {
		t.Fatalf("control: Assist started a fresh build: %v", builds)
	}
	reply, _ := c.HandleMessage(assist, "what does this project do?", "e3r3-clarify")
	if len(builds) > 1 {
		t.Errorf("FINDING: in an L1 Assist chat a message started another Forge build because an earlier build was "+
			"awaiting clarification (continueClarification runs before the Assist/level checks): builds=%q reply=%q", builds, reply)
	}
}

// "Approvals bind to exactly what was shown": move_file with overwrite
// replaces an existing file, but its approval card says only "move a -> b".
// The action hash covers overwrite=true; the person is never told that b
// exists and will be replaced.
func TestE3R3_Approval_MoveOverwriteCardHidesReplacement(t *testing.T) {
	root, err := os.MkdirTemp("", "e3r3mv")
	if err != nil {
		root = t.TempDir()
	} else {
		t.Cleanup(func() { _ = os.RemoveAll(root) })
	}
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "b.txt"), []byte("the person's only copy"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := LocalFSConfig{Root: root, RequireApproval: true}
	_, err = MoveFileTool{cfg: cfg, RequireApproval: true}.Execute(context.Background(),
		map[string]any{"from": "a.txt", "to": "b.txt", "overwrite": true})
	var ae *ApprovalError
	if !errors.As(err, &ae) {
		t.Fatalf("move with overwrite did not ask: %v", err)
	}
	card := strings.ToLower(ae.Request.Description + "\n" + ae.Request.Preview)
	if !strings.Contains(card, "replac") && !strings.Contains(card, "overwrit") && !strings.Contains(card, "exist") {
		t.Errorf("FINDING (Low): the approval for a move that REPLACES an existing file doesn't say so: description=%q preview=%q",
			ae.Request.Description, ae.Request.Preview)
	}
}

// R2-10 made write, edit, patch and restore write through
// pathguard.WriteFile (landing check). undo still restores with a plain
// os.WriteFile after an isProtectedPath check of the name, and move/rename
// use os.Rename after a name check: the same check-then-act gap R2-10
// closed for writes. This test pins the source so the gap is visible; it
// is a code check (a race can't be forced deterministically).
func TestE3R3_PathGuard_UndoAndMoveSkipLandingCheck(t *testing.T) {
	for _, c := range []struct{ file, needle, what string }{
		{"undo_tools.go", "os.WriteFile(dest, data", "undo restores with os.WriteFile, not writeGuarded"},
		{"fs_tools.go", "os.Rename(src, dst)", "move/rename use os.Rename with no landing check"},
	} {
		b, err := os.ReadFile(c.file)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), c.needle) {
			t.Errorf("FINDING (Low): %s (%s): a junction swapped after the name check steers the effect, as R2-10 described for writes", c.what, c.file)
		}
	}
}
