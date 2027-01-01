package agents

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/llm"
)

// Owner decision Q-4: L0–L4 are enforced by the server for every tool call.

type checker struct{ err error }

func (c *checker) CheckGrant(string) error { return c.err }

func grantCtx(level string, g *agentevents.Grant, chk agentevents.GrantChecker) context.Context {
	ctx := agentevents.WithLevel(context.Background(), level)
	ctx = agentevents.WithMode(ctx, agentevents.ModeOperate)
	if g != nil {
		ctx = agentevents.WithGrant(ctx, g, chk)
	}
	return ctx
}

func l3Grant(ops ...string) *agentevents.Grant {
	return &agentevents.Grant{ID: "g-1", Level: "L3", Operations: ops, Network: "off", TokenBudget: 50_000,
		MaxSteps: 10, MaxDepth: 1, MaxFanout: 1, ExpiresAt: time.Now().Add(time.Hour)}
}

// levelRun runs the loop with an untrusted registry (writes ask) plus a
// fake browser, recording what was asked.
func levelRun(t *testing.T, ctx context.Context, replies ...llm.ToolChatResult) ([]ApprovalRequest, string, LoopResult) { //nolint:revive // a test helper takes t first
	t.Helper()
	dir := t.TempDir()
	reg := NewToolRegistry()
	if err := RegisterLocalTools(reg, LocalFSConfig{Root: dir}); err != nil {
		t.Fatal(err)
	}
	_ = reg.Register(fakeBrowse{})
	var asked []ApprovalRequest
	res := RunLoop(ctx, LoopConfig{WorkDir: dir, Model: &scriptedModel{replies: replies}, Tools: reg, Session: "s",
		Approval: func(_ context.Context, r ApprovalRequest) bool { asked = append(asked, r); return true }}, "go")
	return asked, dir, res
}

func exists(dir, name string) bool {
	_, err := os.Stat(filepath.Join(dir, name))
	return err == nil
}

func writeCall(id, name string) llm.ToolChatResult {
	return call(id, "write_file", map[string]any{"path": name, "content": "x"})
}

// L0: the model's calls never run, whatever it asks for.
func TestLevel_L0_ModelRunsNothing(t *testing.T) {
	asked, dir, res := levelRun(t, grantCtx("L0", nil, nil), writeCall("c1", "a.txt"), llm.ToolChatResult{Text: "done"})
	if len(asked) != 0 || exists(dir, "a.txt") {
		t.Fatalf("L0 ran a model call: asked=%v", asked)
	}
	if len(res.Steps) != 1 || res.Steps[0].Outcome != "denied" {
		t.Fatalf("steps = %+v", res.Steps)
	}
}

// L0 at the coordinator: a typed slash command runs (behind its approval);
// a free-text request, /agent, /team and orchestration start nothing.
func TestLevel_L0_OnlyTypedCommands(t *testing.T) {
	model := &scriptedModel{replies: []llm.ToolChatResult{writeCall("c1", "model.txt"), {Text: "ok"}}}
	var asked []ApprovalRequest
	c, dir := agentCoord(t, toolGateway{model}, func(_ context.Context, r ApprovalRequest) bool { asked = append(asked, r); return true })
	ctx := agentevents.WithLevel(context.Background(), "L0")
	// Free text that isn't an action gets an answer only; nothing runs.
	if _, err := c.HandleMessage(ctx, "please create model.txt with hello", "l0"); err != nil {
		t.Fatal(err)
	}
	for _, msg := range []string{"/agent write model.txt", "/team write model.txt", "/orchestrate write model.txt", "build me an app"} {
		out, err := c.HandleMessage(ctx, msg, "l0")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "L0 Manual") {
			t.Errorf("%q: %q, want the L0 refusal", msg, out)
		}
	}
	if exists(dir, "model.txt") {
		t.Fatal("L0 let the model write")
	}
	if _, err := c.HandleMessage(ctx, "/write typed.txt hello", "l0"); err != nil {
		t.Fatal(err)
	}
	if !exists(dir, "typed.txt") || len(asked) != 1 {
		t.Fatalf("a typed /write at L0 should run behind its approval: exists=%v asked=%d", exists(dir, "typed.txt"), len(asked))
	}
}

// L1: the model reads; a change is refused (not asked).
func TestLevel_L1_ReadsOnly(t *testing.T) {
	ctx := agentevents.WithLevel(context.Background(), "L1")
	asked, dir, _ := levelRun(t, ctx, writeCall("c1", "a.txt"), llm.ToolChatResult{Text: "done"})
	if len(asked) != 0 || exists(dir, "a.txt") {
		t.Fatal("L1 ran or asked for a change")
	}
}

// L2: a change waits for an approval.
func TestLevel_L2_ChangesAsk(t *testing.T) {
	ctx := agentevents.WithLevel(context.Background(), "L2")
	asked, dir, _ := levelRun(t, ctx, writeCall("c1", "a.txt"), llm.ToolChatResult{Text: "done"})
	if len(asked) != 1 || !exists(dir, "a.txt") {
		t.Fatalf("L2: asked=%d exists=%v", len(asked), exists(dir, "a.txt"))
	}
}

// L3: permitted operations run without asking; mandatory ones still ask a
// person; anything else is refused; commands run freely only when
// pre-authorized exactly.
func TestLevel_L3_Envelope(t *testing.T) {
	g := l3Grant("write_file", "delete_file", "run_terminal")
	g.Commands = []string{"echo ok"}
	asked, dir, res := levelRun(t, grantCtx("L3", g, &checker{}),
		writeCall("c1", "a.txt"),
		call("c2", "delete_file", map[string]any{"path": "a.txt"}),
		call("c3", "move_file", map[string]any{"from": "x", "to": "y"}),
		call("c4", "run_terminal", map[string]any{"command": "echo other"}),
		llm.ToolChatResult{Text: "done"})
	if len(res.Steps) < 4 {
		t.Fatalf("steps = %+v", res.Steps)
	}
	if res.Steps[0].Outcome != "ok" {
		t.Errorf("permitted write: %+v", res.Steps[0])
	}
	if res.Steps[2].Outcome != "denied" {
		t.Errorf("move_file isn't in the envelope: %+v", res.Steps[2])
	}
	var tools []string
	for _, r := range asked {
		tools = append(tools, r.Tool)
		if !r.HumanRequired {
			t.Errorf("%s asked inside an envelope without human_required", r.Tool)
		}
	}
	if strings.Join(tools, ",") != "delete_file,run_terminal" {
		t.Fatalf("asked = %v, want delete_file (high risk) and the non-pre-authorized command", tools)
	}
	_ = dir
}

// L3: revocation and expiry stop the run at its next step; no grant, no run.
func TestLevel_L3_RevokedExpiredOrMissing(t *testing.T) {
	g := l3Grant("write_file")
	for name, ctx := range map[string]context.Context{
		"revoked": grantCtx("L3", g, &checker{err: errors.New("revoked")}),
		"expired": grantCtx("L3", &agentevents.Grant{ID: "g-2", Level: "L3", Operations: []string{"write_file"}, ExpiresAt: time.Now().Add(-time.Second)}, &checker{}),
		"none":    grantCtx("L3", nil, nil),
		"L4 none": grantCtx("L4", nil, nil),
	} {
		asked, dir, res := levelRun(t, ctx, writeCall("c1", "a.txt"), llm.ToolChatResult{Text: "done"})
		if len(asked) != 0 || exists(dir, "a.txt") || res.Steps[0].Outcome == "ok" {
			t.Errorf("%s: the write ran or asked: %+v", name, res.Steps)
		}
	}
}

// Untrusted content inside an envelope: a permitted write still goes to a
// person (G-18 comes first).
func TestLevel_L3_UntrustedContentStillEscalates(t *testing.T) {
	asked, _, _ := levelRun(t, grantCtx("L3", l3Grant("write_file"), &checker{}),
		call("c1", "browse", map[string]any{"url": "https://example.com"}), writeCall("c2", "a.txt"), llm.ToolChatResult{Text: "done"})
	if len(asked) != 1 || !asked[0].HumanRequired || !strings.Contains(asked[0].Description, "external content") {
		t.Fatalf("asked = %+v", asked)
	}
}

// The emergency stop wins inside an envelope.
func TestLevel_L3_EmergencyStop(t *testing.T) {
	dir := t.TempDir()
	reg := NewToolRegistry()
	_ = RegisterLocalTools(reg, LocalFSConfig{Root: dir})
	res := RunLoop(grantCtx("L3", l3Grant("write_file"), &checker{}), LoopConfig{
		Model: &scriptedModel{replies: []llm.ToolChatResult{writeCall("c1", "a.txt"), {Text: "done"}}}, Tools: reg, Session: "s",
		Halted: func() bool { return true }}, "go")
	if exists(dir, "a.txt") || res.Err == nil {
		t.Fatalf("ran during an emergency stop: %+v", res)
	}
}

// Budgets, steps and time come from the envelope, narrower than the
// defaults and never wider.
func TestLevel_EnvelopeBounds(t *testing.T) {
	g := l3Grant("write_file")
	if runTokens(g) != 50_000 || runSteps(g) != 10 {
		t.Fatalf("tokens=%d steps=%d", runTokens(g), runSteps(g))
	}
	big := l3Grant()
	big.TokenBudget, big.MaxSteps = 10_000_000, 500
	if runTokens(big) != 250_000 || runSteps(big) != 0 {
		t.Fatal("an envelope widened the defaults")
	}
	soon := l3Grant()
	soon.ExpiresAt = time.Now().Add(time.Minute)
	if runTimeout(soon) > time.Minute {
		t.Fatal("the run outlives its envelope")
	}
}

// Child runs inherit: L0 starts none; an envelope bounds depth.
func TestLevel_ChildRunsInherit(t *testing.T) {
	c, _ := childCoord(t, &scriptedModel{replies: []llm.ToolChatResult{{Text: "done"}}})
	c.cfg.MemoryStore = t.TempDir()
	ctx := withChildTree(agentevents.WithLevel(context.Background(), "L0"), "chat-l0", "root")
	if _, err := c.RunChild(ctx, "general", "x"); err == nil || !errors.Is(err, ErrChildRunMode) {
		t.Fatalf("L0 child run: %v", err)
	}
	g := l3Grant("write_file")
	g.MaxDepth = 0
	ctx = withChildTree(grantCtx("L3", g, &checker{}), "chat-l3", "root")
	if _, err := c.RunChild(ctx, "general", "x"); !errors.Is(err, ErrGrantScope) {
		t.Fatalf("child beyond the envelope's depth: %v", err)
	}
}

// Resume: the level travels with the run's context, so a resumed run is
// gated the same way (the API re-resolves it and re-checks the grant).
func TestLevel_ResumeIsGated(t *testing.T) {
	resume := &LoopState{Messages: []llm.ChatMessage{{Role: "user", Content: "go"}}}
	dir := t.TempDir()
	reg := NewToolRegistry()
	_ = RegisterLocalTools(reg, LocalFSConfig{Root: dir})
	RunLoop(agentevents.WithLevel(context.Background(), "L1"), LoopConfig{
		Model: &scriptedModel{replies: []llm.ToolChatResult{writeCall("c1", "a.txt"), {Text: "done"}}}, Tools: reg, Session: "s",
		Resume: resume, Approval: func(context.Context, ApprovalRequest) bool { return true }}, "go")
	if exists(dir, "a.txt") {
		t.Fatal("a resumed L1 run wrote")
	}
}

// The server's capability description matches the gate.
func TestDescribeLevel(t *testing.T) {
	l1 := DescribeLevel("L1", "assist", nil)
	if !contains(l1.Free, "read_file") || !contains(l1.Approval, "research") || !contains(l1.Prohibited, "write_file") {
		t.Fatalf("L1 = %+v", l1)
	}
	l0 := DescribeLevel("L0", "", nil)
	if len(l0.Free) != 0 || len(l0.Approval) != 0 {
		t.Fatal("L0 lets the model do something")
	}
	g := l3Grant("write_file", "delete_file")
	l3 := DescribeLevel("L3", "operate", g)
	if !contains(l3.Free, "write_file") || !contains(l3.Approval, "delete_file") || !contains(l3.Prohibited, "move_file") {
		t.Fatalf("L3 = free %v approval %v", l3.Free, l3.Approval)
	}
	if none := DescribeLevel("L3", "operate", nil); len(none.Free) != 0 {
		t.Fatal("L3 without an envelope lets something run")
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
