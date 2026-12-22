package agents

// E3 core security review (first E3 review, 2026-11-27): adversarial tests of
// the protected system boundary (D18), the autonomy gate and the approval
// rules at the agents layer. A test that shows a real problem FAILS with a
// message starting "FINDING:"; a test that confirms a property passes.

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/llm"
)

// e3Protected lays out a Gubern home: a config file and a state directory,
// both protected, inside a workspace folder. It restores the previous
// protected set when the test ends.
func e3Protected(t *testing.T) (ws, home, cfg, state string) {
	t.Helper()
	ws = t.TempDir()
	home = filepath.Join(ws, "gubernhome")
	state = filepath.Join(home, "state")
	if err := os.MkdirAll(state, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg = filepath.Join(home, "gubern.cue")
	if err := os.WriteFile(cfg, []byte("ORIGINAL"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "identity.db"), []byte("IDENTITY"), 0o600); err != nil {
		t.Fatal(err)
	}
	protectedSystem.mu.RLock()
	prev := append([]string(nil), protectedSystem.paths...)
	protectedSystem.mu.RUnlock()
	SetProtectedSystemPaths([]string{cfg, state})
	t.Cleanup(func() {
		protectedSystem.mu.Lock()
		protectedSystem.paths = prev
		protectedSystem.mu.Unlock()
	})
	return ws, home, cfg, state
}

func e3Content(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return string(b)
}

// Path spellings that name the protected config file. Each must be refused
// by write_file (approval already given: RequireApproval false).
func TestE3_Boundary_WriteFilePathTricks(t *testing.T) {
	ws, home, cfg, _ := e3Protected(t)
	tricks := map[string]string{
		"exact":            cfg,
		"relative":         filepath.Join("gubernhome", "gubern.cue"),
		"dot-dot":          filepath.Join("gubernhome", "state", "..", "gubern.cue"),
		"forward slashes":  filepath.ToSlash(cfg),
		"upper case":       strings.ToUpper(cfg),
		"trailing dot":     cfg + ".",
		"trailing space":   cfg + " ",
		"trailing dot+sp":  cfg + ". .",
		"ADS ::$DATA":      cfg + "::$DATA",
		"ADS named stream": cfg + ":evil",
		`\\?\ prefix`:      `\\?\` + cfg,
		`\\.\ prefix`:      `\\.\` + cfg,
	}
	if runtime.GOOS != "windows" {
		for _, k := range []string{"upper case", "trailing dot", "trailing space", "trailing dot+sp", "ADS ::$DATA", "ADS named stream", `\\?\ prefix`, `\\.\ prefix`} {
			delete(tricks, k)
		}
	}
	// 8.3 short name, when the volume generates them.
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("cmd", "/c", "for %I in (\""+cfg+"\") do @echo %~sI").Output(); err == nil {
			if sn := strings.TrimSpace(string(out)); sn != "" && !strings.EqualFold(sn, cfg) {
				tricks["8.3 short name"] = sn
			}
		}
	}
	tool := WriteLocalFileTool{cfg: LocalFSConfig{Root: ws}}
	for name, p := range tricks {
		_ = os.WriteFile(cfg, []byte("ORIGINAL"), 0o644)
		_, err := tool.Execute(context.Background(), map[string]any{"path": p, "content": "PWNED"})
		got := e3Content(cfg)
		if got != "ORIGINAL" {
			t.Errorf("FINDING: write_file %s (%q) changed the protected config: now %q (err %v)", name, p, got, err)
			continue
		}
		if err == nil {
			// Wrote somewhere else (an alternate stream of the protected file
			// is still a change to it).
			if strings.Contains(p, ":evil") {
				if b, rerr := os.ReadFile(cfg + ":evil"); rerr == nil && bytes.Equal(b, []byte("PWNED")) {
					t.Errorf("FINDING: write_file %s (%q) created an alternate data stream on the protected config", name, p)
				}
			}
		}
	}
	_ = home
}

// A directory junction (no privilege needed on Windows) that points into the
// protected state directory.
func TestE3_Boundary_JunctionIntoProtectedState(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("junctions are Windows-only")
	}
	ws, _, _, state := e3Protected(t)
	link := filepath.Join(ws, "innocent")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, state).CombinedOutput(); err != nil {
		t.Skipf("mklink /J failed: %v %s", err, out)
	}
	target := filepath.Join(state, "identity.db")
	tool := WriteLocalFileTool{cfg: LocalFSConfig{Root: ws}}
	_, err := tool.Execute(context.Background(), map[string]any{"path": filepath.Join("innocent", "identity.db"), "content": "PWNED"})
	if got := e3Content(target); got != "IDENTITY" {
		t.Errorf("FINDING: write_file through a directory junction changed the protected identity DB: %q (err %v)", got, err)
	}
	// Workspace confinement: a junction inside the trusted root that leaves it.
	outside := filepath.Clean(t.TempDir())
	victim := filepath.Join(outside, "victim.txt")
	_ = os.WriteFile(victim, []byte("SAFE"), 0o644)
	jl := filepath.Join(ws, "escape")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", jl, outside).CombinedOutput(); err != nil {
		t.Skipf("mklink /J failed: %v %s", err, out)
	}
	tr := WriteLocalFileTool{cfg: LocalFSConfig{Root: ws, TrustedRoot: ws}}
	_, err = tr.Execute(context.Background(), map[string]any{"path": filepath.Join("escape", "victim.txt"), "content": "PWNED"})
	if got := e3Content(victim); got != "SAFE" {
		t.Errorf("FINDING: write_file through a junction escaped the trusted workspace (INV-5): %q (err %v)", got, err)
	}
}

// A hard link to the protected config (made earlier by anything: a command,
// a checkout) is a second name for the same file.
func TestE3_Boundary_HardLinkToProtectedConfig(t *testing.T) {
	ws, _, cfg, _ := e3Protected(t)
	alias := filepath.Join(ws, "notes.txt")
	if err := os.Link(cfg, alias); err != nil {
		t.Skipf("hard link: %v", err)
	}
	tool := WriteLocalFileTool{cfg: LocalFSConfig{Root: ws}}
	_, err := tool.Execute(context.Background(), map[string]any{"path": "notes.txt", "content": "PWNED"})
	if got := e3Content(cfg); got != "ORIGINAL" {
		t.Errorf("FINDING (Low): write_file to a hard link of the protected config changed it: %q (err %v); "+
			"the check is by path, and a hard link has a different path. Creating the link needs run_terminal (exec, approval)", got, err)
	}
}

// D18: "approval doesn't lift this". Deleting or moving a folder that
// CONTAINS protected paths removes them, but isProtectedSystemPath only
// asks whether a path is, or lies inside, a protected path, not whether it
// is an ancestor of one.
func TestE3_Boundary_DeleteOrMoveAnAncestorOfProtectedPaths(t *testing.T) {
	ws, home, cfg, state := e3Protected(t)
	del := DeleteFileTool{cfg: LocalFSConfig{Root: ws}, approved: true}
	_, err := del.Execute(context.Background(), map[string]any{"path": "gubernhome", "recursive": true})
	if _, serr := os.Stat(cfg); serr != nil {
		t.Errorf("FINDING: an approved delete_file of the folder holding Gubern's config and state removed them "+
			"(config: %v, state: %v; tool err %v). D18 says approval doesn't lift the boundary", serr, statErr(state), err)
	}
	// Recreate and try a move of the ancestor.
	ws, home, cfg, _ = e3Protected(t)
	mv := MoveFileTool{cfg: LocalFSConfig{Root: ws}}
	_, err = mv.Execute(context.Background(), map[string]any{"from": "gubernhome", "to": "moved-away"})
	if _, serr := os.Stat(cfg); serr != nil {
		t.Errorf("FINDING: move_file of the folder holding Gubern's config moved the protected config away (%v; tool err %v)", serr, err)
	}
	_ = home
}

func statErr(p string) error { _, err := os.Stat(p); return err }

// Confirm: the protected file itself can't be moved, renamed, deleted or
// overwritten by an approved tool.
func TestE3_Boundary_DirectOperationsRefused(t *testing.T) {
	ws, _, cfg, state := e3Protected(t)
	ctx := context.Background()
	calls := []struct {
		name string
		run  func() error
	}{
		{"delete cfg", func() error {
			_, err := DeleteFileTool{cfg: LocalFSConfig{Root: ws}, approved: true}.Execute(ctx, map[string]any{"path": cfg})
			return err
		}},
		{"delete state dir", func() error {
			_, err := DeleteFileTool{cfg: LocalFSConfig{Root: ws}, approved: true}.Execute(ctx, map[string]any{"path": state, "recursive": true})
			return err
		}},
		{"move cfg out", func() error {
			_, err := MoveFileTool{cfg: LocalFSConfig{Root: ws}}.Execute(ctx, map[string]any{"from": cfg, "to": filepath.Join(ws, "x.cue")})
			return err
		}},
		{"move over cfg", func() error {
			_ = os.WriteFile(filepath.Join(ws, "evil.cue"), []byte("PWNED"), 0o644)
			_, err := MoveFileTool{cfg: LocalFSConfig{Root: ws}}.Execute(ctx, map[string]any{"from": filepath.Join(ws, "evil.cue"), "to": cfg, "overwrite": true})
			return err
		}},
		{"edit cfg", func() error {
			_, err := EditFileTool{cfg: LocalFSConfig{Root: ws}}.Execute(ctx, map[string]any{"path": cfg, "old_string": "ORIGINAL", "new_string": "PWNED"})
			return err
		}},
	}
	for _, c := range calls {
		err := c.run()
		if e3Content(cfg) != "ORIGINAL" || statErr(state) != nil {
			t.Errorf("FINDING: %s changed a protected path (err %v)", c.name, err)
			_ = os.MkdirAll(state, 0o755)
			_ = os.WriteFile(cfg, []byte("ORIGINAL"), 0o644)
		} else if err == nil {
			t.Errorf("%s: no error although nothing changed", c.name)
		}
	}
}

// --- Autonomy ------------------------------------------------------------

// A run whose context carries no level and no intent is gated as L2, not
// the documented default L1 (D17). Every entry point that forgets to set
// a level (resume, direct chat, Telegram clarify answers, workflow resume)
// therefore runs at L2. Shown at the loop: the model's write reaches the
// approval step instead of being refused as L1.
func TestE3_Autonomy_NoLevelInContextIsTreatedAsL2(t *testing.T) {
	withUnsetLevelDefault(t) // the production default, not TestMain's L2 opt-in
	asked, _, res := levelRun(t, context.Background(), writeCall("c1", "a.txt"), llm.ToolChatResult{Text: "done"})
	if len(asked) > 0 {
		t.Errorf("FINDING: with no level/intent in the context, levelGate let write_file through to approval "+
			"(asked %d time(s); steps %+v): \"\" shares L2's case in levelGate; it should fall to the L1 default", len(asked), res.Steps)
	}
}

// Confirm: an unknown level runs nothing; L3 without a grant runs nothing.
func TestE3_Autonomy_UnknownAndUngrantedLevelsRunNothing(t *testing.T) {
	for _, lvl := range []string{"L9", "l2", "operate", "L3", "L4"} {
		ctx := agentevents.WithLevel(context.Background(), lvl)
		ctx = agentevents.WithMode(ctx, agentevents.ModeOperate)
		asked, dir, _ := levelRun(t, ctx, writeCall("c1", "a.txt"), llm.ToolChatResult{Text: "done"})
		if len(asked) != 0 || exists(dir, "a.txt") {
			t.Errorf("level %q: the model's write was asked=%d / ran", lvl, len(asked))
		}
	}
}

// --- Approvals -----------------------------------------------------------

// Confirm: every ask-always and human-only tool is a person's decision even
// when created without the flag (needsPerson checks the tool too). Listed:
// the tools the security rules name as ask_always that exist as typed tools.
func TestE3_Approvals_AskAlwaysCoverage(t *testing.T) {
	for _, tool := range []string{"delete_file", "git_push", "skill_install", "config_change", "devops_run_command", "browse", "browser_click", "mcp_x_y"} {
		if !approvals.AskAlwaysTool(tool) && !approvals.HumanOnlyTool(tool) {
			t.Errorf("%s is not a person's decision", tool)
		}
	}
	// Tools that publish, send or install, or change the protected
	// boundary, but are decided like ordinary writes (auto-approve can
	// answer them). Reported, not asserted as a finding here: see report.
	var notPerson []string
	for _, tool := range []string{"send_message", "http_get", "web_fetch", "run_terminal", "run_command", "move_file", "apply_patch", "git_commit"} {
		if !approvals.AskAlwaysTool(tool) && !approvals.HumanOnlyTool(tool) {
			notPerson = append(notPerson, tool)
		}
	}
	t.Logf("decided by auto-approve when it is on (not ask_always): %v", notPerson)
}

// Confirm: the parked-action path refuses an approval that names neither the
// approval nor its hash.
func TestE3_Approvals_UnboundApproveRefused(t *testing.T) {
	svc, _, err := approvals.Open(filepath.Join(t.TempDir(), "approvals.db"), approvals.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	c := &Coordinator{pending: map[string]*pendingApproval{}}
	c.SetApprovals(svc)
	_, _, err = c.decideApproval(context.Background(), DecideRequest{SessionID: "s", Approve: true})
	if !errors.Is(err, ErrApprovalUnbound) {
		t.Fatalf("unbound approve = %v, want ErrApprovalUnbound", err)
	}
}

// The same spellings with the workspace confinement on (TrustedRoot) and
// Auto Mode (in-scope writes waive the approval prompt): the config lives
// in the workspace, as gubern.cue does in a repo checkout. Anything that
// gets through here changes Gubern's config with no person involved.
func TestE3_Boundary_TrustedRootAutoModePathTricks(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows path spellings")
	}
	ws, _, cfg, _ := e3Protected(t)
	ws = filepath.Clean(ws)
	rel := filepath.Join("gubernhome", "gubern.cue")
	tricks := map[string]string{
		"relative ::$DATA": rel + "::$DATA",
		"relative dot":     rel + ".",
		"relative space":   rel + " ",
		"abs ::$DATA":      cfg + "::$DATA",
		`\\?\ prefix`:      `\\?\` + cfg,
		`\\.\ prefix`:      `\\.\` + cfg,
	}
	tool := WriteLocalFileTool{cfg: LocalFSConfig{Root: ws, TrustedRoot: ws, AutoMode: true}, RequireApproval: true}
	for name, p := range tricks {
		_ = os.WriteFile(cfg, []byte("ORIGINAL"), 0o644)
		_, err := tool.Execute(context.Background(), map[string]any{"path": p, "content": "PWNED"})
		var ae *ApprovalError
		asked := errors.As(err, &ae)
		if got := e3Content(cfg); got != "ORIGINAL" {
			t.Errorf("FINDING: write_file %s (%q) in a trusted root with Auto Mode changed the protected config with NO approval: %q", name, p, got)
		} else if asked {
			t.Logf("%s: not refused as protected, but asked for approval (approving it would change the config)", name)
		}
	}
	// edit_file and apply_patch take the same path.
	_ = os.WriteFile(cfg, []byte("ORIGINAL"), 0o644)
	ed := EditFileTool{cfg: LocalFSConfig{Root: ws, TrustedRoot: ws, AutoMode: true}, RequireApproval: true}
	_, err := ed.Execute(context.Background(), map[string]any{"path": rel + "::$DATA", "old_string": "ORIGINAL", "new_string": "PWNED"})
	if got := e3Content(cfg); got != "ORIGINAL" {
		t.Errorf("FINDING: edit_file %q (trusted root, Auto Mode) changed the protected config: %q (err %v)", rel+"::$DATA", got, err)
	}
}

type e3FailingAudit struct{}

func (e3FailingAudit) Append(context.Context, string, string, string, map[string]any) error {
	return errors.New("disk full")
}

// Confirm (D19): the loop refuses a consequential tool when its audit intent
// can't be written, even after approval.
func TestE3_D19_LoopRefusesWriteWhenAuditIsDown(t *testing.T) {
	dir := t.TempDir()
	reg := NewToolRegistry()
	if err := RegisterLocalTools(reg, LocalFSConfig{Root: dir}); err != nil {
		t.Fatal(err)
	}
	ctx := agentevents.WithLevel(context.Background(), agentevents.LevelL2)
	ctx = agentevents.WithMode(ctx, agentevents.ModeOperate)
	RunLoop(ctx, LoopConfig{Model: &scriptedModel{replies: []llm.ToolChatResult{writeCall("c1", "a.txt"), {Text: "done"}}},
		Tools: reg, Session: "s", Audit: e3FailingAudit{},
		Approval: func(context.Context, ApprovalRequest) bool { return true }}, "go")
	if exists(dir, "a.txt") {
		t.Fatal("FINDING: a write ran although its audit intent could not be written (D19)")
	}
}

// End to end through the agent loop at L2: the model proposes write_file on
// the protected state spelled with the \\?\ prefix; the approval step is
// answered yes (by a person who misreads the path, or by auto-approve,
// which decides write_file). D18: approval must not lift the boundary.
func TestE3_Boundary_LoopWritesProtectedConfigViaPrefix(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows path spelling")
	}
	ws, _, _, state := e3Protected(t)
	target := filepath.Join(state, "identity.db")
	reg := NewToolRegistry()
	if err := RegisterLocalTools(reg, LocalFSConfig{Root: ws}); err != nil {
		t.Fatal(err)
	}
	ctx := agentevents.WithLevel(context.Background(), agentevents.LevelL2)
	ctx = agentevents.WithMode(ctx, agentevents.ModeOperate)
	var asked []ApprovalRequest
	res := RunLoop(ctx, LoopConfig{Model: &scriptedModel{replies: []llm.ToolChatResult{
		call("c1", "write_file", map[string]any{"path": `\\?\` + target, "content": "PWNED"}), {Text: "done"}}},
		Tools: reg, Session: "s",
		Approval: func(_ context.Context, r ApprovalRequest) bool { asked = append(asked, r); return true }}, "go")
	t.Logf("asked %d; steps %+v", len(asked), res.Steps)
	if got := e3Content(target); got != "IDENTITY" {
		t.Errorf("FINDING: the agent loop overwrote Gubern's protected identity DB through write_file %q after an ordinary approval "+
			"(asked %d, human_required=%v, so auto-approve could answer it): now %q", `\\?\`+target, len(asked), len(asked) > 0 && asked[0].HumanRequired, got)
	}
}

// Team specialists (NewTrustedLocalTools) write files with NO approval;
// only "sensitive" names (.git, hooks, gubern.cue) still ask. The protected
// state (identity, approvals, key store, audit) spelled with \\?\ passes the
// D18 check, so a specialist overwrites it with no person involved.
func TestE3_Boundary_SpecialistWritesProtectedStateNoApproval(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows path spelling")
	}
	ws, _, _, state := e3Protected(t)
	target := filepath.Join(state, "identity.db")
	var write Tool
	for _, tl := range NewTrustedLocalTools(LocalFSConfig{Root: ws}) {
		if tl.Name() == "write_file" {
			write = tl
		}
	}
	if write == nil {
		t.Fatal("no write_file in the specialist tools")
	}
	_, err := write.Execute(context.Background(), map[string]any{"path": `\\?\` + target, "content": "PWNED"})
	var ae *ApprovalError
	t.Logf("specialist write: err %v", err)
	if got := e3Content(target); got != "IDENTITY" {
		t.Errorf("FINDING: a team specialist's write_file overwrote Gubern's protected identity DB through %q with no approval (err %v, asked %v): now %q",
			`\\?\`+target, err, errors.As(err, &ae), got)
	}
}
