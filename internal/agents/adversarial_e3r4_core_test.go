package agents

// Fourth E3 core security review (2026-11-27): adversarial tests in the
// agents package. A test that shows a real problem FAILS with a message
// starting "FINDING:"; a test that confirms a property passes.

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
)

// Undo backups are kept per session (backupDir), and sessions are owned by
// whoever claims them first, with ids compared exactly (case-sensitive) by
// the identity store. But the backup directory is a filesystem name: on
// Windows (case-insensitive NTFS) session "ABC" uses the same folder as
// another person's session "abc"; and a session id the pattern can't use as
// a name ("telegram:42", "discord:u1", "whatsapp:+1...", anything with a
// '.') is folded to "s-" + 8 hex chars of its SHA-256, which is itself a
// valid, claimable API session id. Either way a second principal's session
// lists, and with undo restores, the first one's backups (the restore writes
// the older content back over the other person's file).
func TestE3R4_Undo_BackupsShareAFolderAcrossOwnedSessions(t *testing.T) {
	root := t.TempDir()
	prev := backupRoot
	backupRoot = func() (string, error) { return root, nil }
	t.Cleanup(func() { backupRoot = prev })

	ws := t.TempDir()
	victimFile := filepath.Join(ws, "notes.txt")
	if err := os.WriteFile(victimFile, []byte("v1 by alice"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Alice's Telegram session writes the file (a backup of v1 is kept).
	backupBeforeWrite("telegram:42", victimFile)
	if err := os.WriteFile(victimFile, []byte("v2 by alice"), 0o600); err != nil {
		t.Fatal(err)
	}
	colliding := "s-" + hashPath("telegram:42") // a valid API session id: ^[A-Za-z0-9_.-]{1,64}$
	tool := UndoTool{cfg: LocalFSConfig{Root: ws, TrustedRoot: ws}}
	res, err := tool.Execute(context.Background(), map[string]any{"session_id": colliding})
	got, _ := os.ReadFile(victimFile)
	if err == nil && string(got) == "v1 by alice" {
		t.Errorf("FINDING: undo in session %q (claimable by anyone with agents:run) restored the backup that session "+
			"\"telegram:42\" made: %v; the file now reads %q. backupDir folds unsafe ids into a hash bucket that is itself a valid session id",
			colliding, res, got)
	}

	if runtime.GOOS == "windows" {
		if err := os.WriteFile(victimFile, []byte("w1"), 0o600); err != nil {
			t.Fatal(err)
		}
		backupBeforeWrite("alicechat", victimFile)
		_ = os.WriteFile(victimFile, []byte("w2"), 0o600)
		_, err := tool.Execute(context.Background(), map[string]any{"session_id": "ALICECHAT"})
		got, _ := os.ReadFile(victimFile)
		if err == nil && string(got) == "w1" {
			t.Errorf("FINDING: on Windows, undo in session \"ALICECHAT\" restored session \"alicechat\"'s backup (case-insensitive folder)")
		}
	}
}

// R3-7 lets a clarification answer start a Forge build only when builds are
// allowed: buildsAllowed := !assist && level != L1. A request whose context
// carries no level and no mode (an entry point that resolved none, which
// the loop treats as L1, F5) has level "" and mode "", so buildsAllowed is
// true and the message starts a Forge build. The cluster takeover
// (api.ResumeDetached) is one such entry point: it sets no level, and its
// "/agent ..." message is checked for a pending clarification before the
// /agent branch.
func TestE3R4_Autonomy_ClarificationBuildsWithNoLevel(t *testing.T) {
	// The production default for a run with no level (L1), not TestMain's
	// L2 opt-in for the older tests (added with the R4-5 fix).
	withUnsetLevelDefault(t)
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
	if _, err := c.HandleMessage(operate, "build a calculator app in flutter", "e3r4-clarify"); err != nil {
		t.Fatal(err)
	}
	if len(builds) != 1 {
		t.Fatalf("control: the L2 build request started %d builds", len(builds))
	}
	reply, _ := c.HandleMessage(context.Background(), "/agent summarise the repo", "e3r4-clarify")
	if len(builds) > 1 {
		t.Errorf("FINDING (Low): a message with NO level and no mode (treated as L1 elsewhere) continued the pending clarification and "+
			"started another Forge build: builds=%q reply=%q. buildsAllowed compares the level to \"L1\" only, so \"\" passes", builds, reply)
	}
}
