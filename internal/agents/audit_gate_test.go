package agents

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/llm"
)

// gateAudit is an audit log that can be made to fail, and that checks what
// was on disk at the moment each intent record was written.
type gateAudit struct {
	mu        sync.Mutex
	fail      bool
	actions   []string
	atIntent  func() bool // reports whether the effect had already happened
	early     bool
	intentFor []string
	details   []map[string]any
}

func (g *gateAudit) Append(_ context.Context, _, action, resource string, detail map[string]any) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.fail {
		return errors.New("disk full")
	}
	g.actions = append(g.actions, action+"|"+resource)
	if action == "agent.action.intent" {
		g.intentFor = append(g.intentFor, resource)
		g.details = append(g.details, detail)
		if g.atIntent != nil && g.atIntent() {
			g.early = true
		}
	}
	return nil
}

// Decision D19: when the audit log can't be written, a side-effecting tool
// is refused before anything is asked or done; a read still works.
func TestAuditGate_LoopRefusesUnrecordableActions(t *testing.T) {
	reg, dir := loopWorkspace(t)
	_ = os.WriteFile(filepath.Join(dir, "in.txt"), []byte("hello"), 0o600)
	asked := 0
	m := &scriptedModel{replies: []llm.ToolChatResult{
		call("c1", "read_file", map[string]any{"path": "in.txt"}),
		call("c2", "write_file", map[string]any{"path": "out.txt", "content": "x"}),
		{Text: "done"},
	}}
	res := RunLoop(context.Background(), LoopConfig{
		Model: m, Tools: reg, Session: "s", Audit: &gateAudit{fail: true},
		Approval: func(context.Context, ApprovalRequest) bool { asked++; return true },
	}, "copy it")
	if len(res.Steps) != 2 || res.Steps[0].Outcome != "ok" {
		t.Fatalf("read step = %+v (reads stay best-effort)", res.Steps)
	}
	if res.Steps[1].Outcome != "refused" {
		t.Fatalf("write step = %+v, want refused", res.Steps[1])
	}
	if asked != 0 {
		t.Errorf("approval was asked for an action that can't be recorded (%d)", asked)
	}
	if _, err := os.Stat(filepath.Join(dir, "out.txt")); err == nil {
		t.Fatal("the unrecorded write happened")
	}
}

// The intent record is written before the effect, and names the session.
func TestAuditGate_IntentIsWrittenBeforeTheEffect(t *testing.T) {
	reg, dir := loopWorkspace(t)
	out := filepath.Join(dir, "out.txt")
	audit := &gateAudit{atIntent: func() bool { _, err := os.Stat(out); return err == nil }}
	m := &scriptedModel{replies: []llm.ToolChatResult{
		call("c1", "write_file", map[string]any{"path": "out.txt", "content": "x"}),
		{Text: "done"},
	}}
	res := RunLoop(context.Background(), LoopConfig{Model: m, Tools: reg, Session: "s9", Audit: audit,
		Approval: func(context.Context, ApprovalRequest) bool { return true }}, "write it")
	if res.Steps[0].Outcome != "ok" {
		t.Fatalf("step = %+v", res.Steps[0])
	}
	if len(audit.intentFor) != 1 || audit.intentFor[0] != "write_file" || audit.details[0]["session"] != "s9" {
		t.Fatalf("intents = %v %v", audit.intentFor, audit.details)
	}
	if audit.early {
		t.Error("the effect happened before its intent record was written")
	}
	if audit.actions[0] != "agent.action.intent|write_file" {
		t.Errorf("first audit record = %s, want the intent", audit.actions[0])
	}
}

// The coordinator's direct path (slash commands, channels) is gated too.
func TestAuditGate_DirectPathRefuses(t *testing.T) {
	c, dir := localCoord(t, func(context.Context, ApprovalRequest) bool { return true })
	c.cfg.Audit = &gateAudit{fail: true}
	_, err := c.ExecuteLocalTool(context.Background(), "s1", "write_file",
		map[string]any{"path": "x.txt", "content": "x"}, func(string) {})
	if !errors.Is(err, ErrAuditUnavailable) {
		t.Fatalf("err = %v, want ErrAuditUnavailable", err)
	}
	if _, serr := os.Stat(filepath.Join(dir, "x.txt")); serr == nil {
		t.Fatal("the unrecorded write happened")
	}
	if _, err := c.ExecuteLocalTool(context.Background(), "s1", "list_directory", map[string]any{"path": "."}, func(string) {}); err != nil {
		t.Errorf("a read was refused: %v", err)
	}
}

// A DevOps change the model asks for never reaches DevOps while the audit is
// down.
func TestAuditGate_SpecialistChangeRefused(t *testing.T) {
	ops := &fakeDevOps{}
	c, _ := agentCoord(t, toolGateway{&scriptedModel{replies: []llm.ToolChatResult{
		call("c1", "devops_restart_service", map[string]any{"service": "nginx"}), {Text: "ok"},
	}}}, func(context.Context, ApprovalRequest) bool { return true })
	c.cfg.Audit = &gateAudit{fail: true}
	c.SetSpecialistOps(ops, ToolPolicy{})
	if _, err := c.HandleMessage(context.Background(), "/agent restart nginx", "s-a"); err != nil {
		t.Fatal(err)
	}
	if n := len(ops.snapshot()); n != 0 {
		t.Fatalf("an unrecorded DevOps change ran (%d calls)", n)
	}
}
