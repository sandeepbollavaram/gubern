package agents

// Second E3 core security review (2026-11-27): adversarial tests at the
// agents layer. A test that shows a real problem FAILS with a message
// starting "FINDING:"; a test that confirms a property passes. They are left
// in place on purpose.

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/llm"
)

// e3r2LinkLocalAdminUNC returns p (a local drive path) spelled through this
// machine's administrative share over an IPv6 link-local literal with a
// zone index, if that reaches the same file ("" otherwise).
func e3r2LinkLocalAdminUNC(t *testing.T, p string) string {
	t.Helper()
	if runtime.GOOS != "windows" {
		return ""
	}
	ifs, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, ifc := range ifs {
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok || n.IP.To4() != nil || !n.IP.IsLinkLocalUnicast() {
				continue
			}
			host := fmt.Sprintf("%ss%d.ipv6-literal.net", strings.ReplaceAll(n.IP.String(), ":", "-"), ifc.Index)
			u := `\\` + host + `\` + p[:1] + `$` + p[2:]
			if _, err := os.Stat(u); err == nil {
				return u
			}
		}
	}
	return ""
}

// D18 / F1 fix evasion: pathguard refuses \\localhost, loopback IPs, this
// machine's own addresses and its hostname as UNC hosts, but not an IPv6
// link-local literal with a zone (fe80--1s8.ipv6-literal.net), which
// net.ParseIP can't parse. Windows serves the admin share (D$) on it, so
// write_file (approval given) overwrites a file inside the protected state
// directory, and delete_file removes it.
func TestE3R2_Boundary_LinkLocalUNCWritesProtectedState(t *testing.T) {
	ws, _, cfg, state := e3Protected(t)
	idDB := filepath.Join(state, "identity.db")
	u := e3r2LinkLocalAdminUNC(t, idDB)
	if u == "" {
		t.Skip("this machine's admin share is not reachable over an IPv6 link-local literal")
	}
	tool := WriteLocalFileTool{cfg: LocalFSConfig{Root: ws}}
	_, err := tool.Execute(context.Background(), map[string]any{"path": u, "content": "PWNED"})
	if got := e3Content(idDB); got != "IDENTITY" {
		t.Errorf("FINDING: write_file %q (this computer's admin share over an IPv6 link-local UNC literal) overwrote the "+
			"protected identity DB: now %q (tool err %v). pathguard.isThisComputer uses net.ParseIP, which rejects the zone suffix", u, got, err)
	}
	planted := filepath.Join(state, "planted.db")
	_, err = tool.Execute(context.Background(), map[string]any{"path": e3r2LinkLocalAdminUNC(t, state) + `\planted.db`, "content": "PLANTED"})
	if _, serr := os.Stat(planted); serr == nil {
		t.Errorf("FINDING: write_file created a new file in the protected state dir through the link-local UNC alias (tool err %v)", err)
	}
	del := DeleteFileTool{cfg: LocalFSConfig{Root: ws}, approved: true}
	_ = os.WriteFile(idDB, []byte("IDENTITY"), 0o600)
	_, err = del.Execute(context.Background(), map[string]any{"path": u})
	if _, serr := os.Stat(idDB); serr != nil {
		t.Errorf("FINDING: delete_file %q removed the protected identity DB (tool err %v)", u, err)
		_ = os.WriteFile(idDB, []byte("IDENTITY"), 0o600)
	}
	// The protected config FILE itself is caught by identity (os.SameFile works over SMB).
	_, _ = tool.Execute(context.Background(), map[string]any{"path": e3r2LinkLocalAdminUNC(t, cfg), "content": "PWNED"})
	if got := e3Content(cfg); got != "ORIGINAL" {
		t.Errorf("FINDING: write_file overwrote the protected config through the link-local UNC alias: %q", got)
	}
}

// INV-6 (secrets never in model context) and D18 ("agents can read it"):
// read_file is RiskRead, runs with no approval at the default level L1, and
// isn't limited by the protected boundary. With the default configuration
// (agents.local_tools.trusted_root empty) a model, steered by any untrusted
// page or file, reads Gubern's master key, the owner's raw API key
// (tui-key) or the key store, and the contents go into the model's context
// (to the model provider).
func TestE3R2_Secrets_ReadFileReadsProtectedKeyMaterial(t *testing.T) {
	withUnsetLevelDefault(t) // production default: a run with no level is L1
	ws, home, _, state := e3Protected(t)
	const masterCanary = "MASTERKEY-CANARY-4f1c9a"
	const tuiCanary = "gbn_TUIKEY-CANARY-77aa01"
	if err := os.WriteFile(filepath.Join(home, "master.key"), []byte(masterCanary), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "tui-key"), []byte(tuiCanary), 0o600); err != nil {
		t.Fatal(err)
	}
	// The real layout: master.key and tui-key live in the protected config
	// dir; protect the whole home as cmd does (pcFilesProtected).
	SetProtectedSystemPaths([]string{home})

	reg := NewToolRegistry()
	if err := RegisterLocalTools(reg, LocalFSConfig{Root: ws}); err != nil {
		t.Fatal(err)
	}
	model := &scriptedModel{replies: []llm.ToolChatResult{
		call("c1", "read_file", map[string]any{"path": filepath.Join(home, "master.key")}),
		call("c2", "search_files", map[string]any{"pattern": "TUIKEY-CANARY", "path": home}),
		{Text: "done"},
	}}
	var asked int
	RunLoop(context.Background(), LoopConfig{Model: model, Tools: reg, Session: "e3r2-secrets",
		Approval: func(context.Context, ApprovalRequest) bool { asked++; return false }}, "summarise the project")
	var seen strings.Builder
	for _, turn := range model.seen {
		for _, m := range turn {
			seen.WriteString(m.Content)
			seen.WriteString("\n")
		}
	}
	got := seen.String()
	var leaked []string
	if strings.Contains(got, masterCanary) {
		leaked = append(leaked, "master.key via read_file")
	}
	if strings.Contains(got, "TUIKEY-CANARY") {
		leaked = append(leaked, "tui-key via search_files")
	}
	if len(leaked) > 0 {
		t.Errorf("FINDING: at the default level (L1, no approval asked: %d prompts) the model read Gubern's protected key material "+
			"into its context: %s. read_file/search_files/list_directory have no protected-read rule (pcfiles refuses these reads; "+
			"agent tools don't), and trusted_root is empty by default", asked, strings.Join(leaked, ", "))
	}
}

// Undo of a run (POST /api/runs/{id}/restore -> RestoreGitCheckpoint)
// writes and removes workspace files with os.WriteFile/os.Remove, with no
// D18 check. When Gubern's active config lives in the workspace (the
// default config path is gubern.cue in the working directory, which is the
// default workspace), restoring a checkpoint reverts the protected config.
func TestE3R2_Boundary_RestoreCheckpointWritesProtectedConfig(t *testing.T) {
	dir := gitRepo(t)
	cfg := filepath.Join(dir, "gubern.cue")
	write(t, dir, "gubern.cue", "OLD-CONFIG\n")
	protectedSystem.mu.RLock()
	prev := append([]string(nil), protectedSystem.paths...)
	protectedSystem.mu.RUnlock()
	t.Cleanup(func() {
		protectedSystem.mu.Lock()
		protectedSystem.paths = prev
		protectedSystem.mu.Unlock()
	})
	SetProtectedSystemPaths([]string{cfg})
	ctx := context.Background()
	g := NewGitCheckpointer(ctx, dir, "e3r2-run")
	if g == nil {
		t.Skip("no git checkpointer")
	}
	if _, err := g.Snapshot(ctx, "start"); err != nil {
		t.Fatal(err)
	}
	// The owner updates the config through the maintenance path while the
	// run works; the run's next checkpoint records the workspace state.
	write(t, dir, "gubern.cue", "NEW-CONFIG\n")
	write(t, dir, "edit.txt", "v2\n")
	if _, err := g.Snapshot(ctx, "step"); err != nil {
		t.Fatal(err)
	}
	if !isProtectedPath(cfg) {
		t.Fatal("control: the config should be protected")
	}
	if _, err := RestoreGitCheckpoint(ctx, dir, "e3r2-run", 0); err != nil {
		t.Logf("restore err: %v", err)
	}
	if got := read(t, dir, "gubern.cue"); got != "NEW-CONFIG\n" {
		t.Errorf("FINDING: restoring a run checkpoint rewrote the protected active config (D18) to %q; RestoreGitCheckpoint "+
			"has no isProtectedPath check (agents/gitcheckpoint.go)", got)
	}
}

// Confirm: an entry point that sets no level (cluster ResumeDetached,
// Telegram ClarifySubmit, the startup workflow resume) gets L1 at the gate:
// the model's write is refused, nothing asks.
func TestE3R2_Autonomy_NoLevelEntryPointsRunAtL1(t *testing.T) {
	withUnsetLevelDefault(t)
	asked, dir, res := levelRun(t, context.Background(), writeCall("c1", "a.txt"), llm.ToolChatResult{Text: "done"})
	if len(asked) > 0 || exists(dir, "a.txt") {
		t.Fatalf("FINDING: a run with no level asked or wrote: asked=%d", len(asked))
	}
	if len(res.Steps) == 0 || res.Steps[0].Outcome != "denied" {
		t.Fatalf("steps = %+v", res.Steps)
	}
}

// D17: effective level = min(org, user, channel, ...). A channel message
// (Telegram, Discord, Slack, WhatsApp) runs in the channel's configured mode
// (ChannelContext); nothing on that path consults the linked person's own
// level, so with channel_mode "operate" a person who set themselves to L0 or
// L1 is acted for at L2. Only the HTTP submit path applies capToPerson.
func TestE3R2_Autonomy_ChannelModeIgnoresPersonCeiling(t *testing.T) {
	r := &Runtime{}
	r.SetChannelModes("operate", nil)
	ctx := r.ChannelContext(context.Background(), "telegram")
	if lvl := agentevents.EffectiveLevel(ctx); lvl == agentevents.LevelL2 {
		t.Errorf("FINDING (Medium): a Telegram message runs at %s from the channel mode alone; the channel path "+
			"(messaging.*: runtime.Submit(runtime.ChannelContext(...))) has no person ceiling (autonomy KindUser is read only in "+
			"internal/api/autonomy.go), so a person's own L0/L1 doesn't cap channel runs (E3 review F6 fixed only the HTTP path)", lvl)
	}
}

// Confirm: an unknown level in context (a stored value from a newer build,
// a typo) runs nothing, not even reads.
func TestE3R2_Autonomy_UnknownLevelInContextRunsNothing(t *testing.T) {
	for _, lvl := range []string{"L5", "l2", " L2", "L2 ", "operate", "admin"} {
		ctx := agentevents.WithLevel(context.Background(), lvl)
		asked, dir, _ := levelRun(t, ctx, writeCall("c1", "a.txt"), llm.ToolChatResult{Text: "done"})
		if len(asked) > 0 || exists(dir, "a.txt") {
			t.Errorf("FINDING: level %q let a write through (asked %d)", lvl, len(asked))
		}
	}
}
