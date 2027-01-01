package agents

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/llm"
)

// R3 G-17: while stopped, a message starts nothing.
func TestHalt_MessagesStartNothing(t *testing.T) {
	script := &scriptedModel{replies: []llm.ToolChatResult{
		call("c1", "write_file", map[string]any{"path": "x.txt", "content": "x"}), {Text: "done"},
	}}
	c, dir := agentCoord(t, toolGateway{script}, func(context.Context, ApprovalRequest) bool { return true })
	if err := c.Halt("owner", "test"); err != nil {
		t.Fatal(err)
	}
	reply, err := c.HandleMessage(context.Background(), "/agent write x.txt", "h1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reply, "emergency stop") {
		t.Errorf("reply = %q", reply)
	}
	if len(script.seen) != 0 {
		t.Error("the model was asked while stopped")
	}
	if _, err := os.Stat(filepath.Join(dir, "x.txt")); err == nil {
		t.Fatal("a file was written while stopped")
	}
	// The direct path refuses side effects, reads still work.
	if _, err := c.ExecuteLocalTool(context.Background(), "h1", "write_file", map[string]any{"path": "y.txt", "content": "y"}, func(string) {}); !errors.Is(err, ErrHalted) {
		t.Errorf("direct write: err = %v, want ErrHalted", err)
	}
	if _, err := c.ExecuteLocalTool(context.Background(), "h1", "list_directory", map[string]any{"path": "."}, func(string) {}); err != nil {
		t.Errorf("read refused while stopped: %v", err)
	}
	if err := c.Release("owner"); err != nil {
		t.Fatal(err)
	}
	if c.Halted() {
		t.Fatal("still stopped after release")
	}
}

// A run already going stops at its next step, and its side effect within
// the current turn is refused.
func TestHalt_StopsARunInFlight(t *testing.T) {
	reg, dir := loopWorkspace(t)
	stopped := false
	m := &scriptedModel{replies: []llm.ToolChatResult{
		call("c1", "read_file", map[string]any{"path": "missing.txt"}),
		call("c2", "write_file", map[string]any{"path": "late.txt", "content": "x"}),
		{Text: "done"},
	}}
	res := RunLoop(context.Background(), LoopConfig{
		Model: m, Tools: reg, Session: "s",
		Approval: func(context.Context, ApprovalRequest) bool { return true },
		Halted:   func() bool { return stopped },
		AfterStep: func(LoopStep) {
			stopped = true // the stop arrives after the first step
		},
	}, "do things")
	if !errors.Is(res.Err, ErrHalted) || res.Stop != LoopCancelled {
		t.Fatalf("res = %+v, want a halted run", res)
	}
	if _, err := os.Stat(filepath.Join(dir, "late.txt")); err == nil {
		t.Fatal("the run kept going after the stop")
	}
	// Within a turn, a side effect is refused even before the next turn.
	reg2, dir2 := loopWorkspace(t)
	m2 := &scriptedModel{replies: []llm.ToolChatResult{call("c1", "write_file", map[string]any{"path": "w.txt", "content": "x"})}}
	halted := true
	res2 := RunLoop(context.Background(), LoopConfig{Model: m2, Tools: reg2, Session: "s",
		Approval: func(context.Context, ApprovalRequest) bool { return true }, Halted: func() bool { return halted }}, "write")
	if !errors.Is(res2.Err, ErrHalted) {
		t.Fatalf("res2 = %+v", res2)
	}
	if _, err := os.Stat(filepath.Join(dir2, "w.txt")); err == nil {
		t.Fatal("a halted run wrote a file")
	}
}

// The stop survives a restart, and an unreadable state fails safe: stopped.
func TestHalt_SurvivesRestartAndFailsSafe(t *testing.T) {
	path := filepath.Join(t.TempDir(), "emergency-stop.json")
	c1, _ := localCoord(t, nil)
	if err := c1.SetHaltFile(path); err != nil {
		t.Fatal(err)
	}
	if err := c1.Halt("phone-1", "runaway"); err != nil {
		t.Fatal(err)
	}
	c2, _ := localCoord(t, nil)
	if err := c2.SetHaltFile(path); err != nil {
		t.Fatal(err)
	}
	if st := c2.HaltState(); !st.Stopped || st.By != "phone-1" || st.Reason != "runaway" {
		t.Fatalf("after restart = %+v", st)
	}
	_ = os.WriteFile(path, []byte("{not json"), 0o600)
	c3, _ := localCoord(t, nil)
	if err := c3.SetHaltFile(path); err == nil || !c3.Halted() {
		t.Fatalf("corrupt state: err=%v halted=%v, want an error and stopped", err, c3.Halted())
	}
	c4, _ := localCoord(t, nil)
	if err := c4.SetHaltFile(filepath.Join(t.TempDir(), "none.json")); err != nil || c4.Halted() {
		t.Fatalf("no file: err=%v halted=%v, want running", err, c4.Halted())
	}
}

// Nothing is approved during a stop, from any channel; rejecting still works.
func TestHalt_ApprovingIsRefused(t *testing.T) {
	c, svc, dir := brokeredCoord(t, time.Minute)
	id := park(t, c, "s1", "late.txt", "x")
	if err := c.Halt("owner", "test"); err != nil {
		t.Fatal(err)
	}
	a, _ := svc.Get(id)
	if _, _, err := c.DecideApproval(context.Background(), DecideRequest{SessionID: "s1", ApprovalID: id, Approve: true, ActionHash: a.ActionHash, Decider: owner}); !errors.Is(err, ErrHalted) {
		t.Fatalf("approve while stopped: err = %v, want ErrHalted", err)
	}
	if _, serr := os.Stat(filepath.Join(dir, "late.txt")); serr == nil {
		t.Fatal("an action ran while stopped")
	}
	if _, _, err := c.DecideApproval(context.Background(), DecideRequest{SessionID: "s1", ApprovalID: id, Approve: false, Decider: owner}); err != nil {
		t.Fatalf("reject while stopped: %v", err)
	}
}
