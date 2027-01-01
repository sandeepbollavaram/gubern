package agents

// Re-review 16, focus B: is an approval still single use? The parked path
// (ExecuteLocalTool + DecideApproval executes the action) never consumes
// the approval, so it stays "approved, unused" in the store, and Reuse
// (a resumed run looking for "a decision already made for exactly this
// action") can act on it a second time without asking anyone.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/approvals"
)

func TestRR16_ParkedApprovalReusedByResumedRun(t *testing.T) {
	c, svc, dir := brokeredCoord(t, time.Minute)
	params := map[string]any{"path": "deploy.sh", "content": "echo deploy\n"}
	var lines []string
	if _, err := c.ExecuteLocalTool(context.Background(), "s16", "write_file", copyParams(params), func(l string) { lines = append(lines, l) }); err != nil {
		t.Fatal(err)
	}
	p := c.PendingApprovals()
	if len(p) == 0 {
		t.Fatalf("control: nothing pending; lines=%v", lines)
	}
	id := p[len(p)-1].ActionID
	// The person approves once; the parked action runs once.
	if _, _, err := c.DecideApproval(context.Background(), DecideRequest{SessionID: "s16", ApprovalID: id, Approve: true, Decider: owner}); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "deploy.sh")
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("control: the approved write didn't run: %v", err)
	}
	a, _ := svc.Get(id)
	if a.ConsumedBy != "" {
		return // consumed by the parked execution: single use holds
	}
	_ = os.Remove(target)

	// A resumed run in the same session proposes exactly the same action.
	tool, err := c.cfg.LocalTools.Get("write_file")
	if err != nil {
		t.Fatal(err)
	}
	lp := copyParams(params)
	lp["session_id"] = "s16"
	_, xerr := tool.Execute(context.Background(), lp)
	var ae *ApprovalError
	if !errors.As(xerr, &ae) {
		t.Fatalf("control: write_file didn't ask for approval: %v", xerr)
	}
	req := visibleCard(ae.Request)
	ctx := agentevents.WithResume(agentevents.WithRunID(context.Background(), "run-16b"), "run-16a")
	var said []string
	approver := c.loopApproverBrokered(svc, "s16", func(l string) { said = append(said, l) })
	done := make(chan bool, 1)
	go func() { done <- approver(ctx, req) }()
	select {
	case ok := <-done:
		if ok {
			t.Errorf("FINDING: an approval already acted on by the parked path (ExecuteLocalTool + DecideApproval, never "+
				"consumed: consumed_by=%q) was reused by a resumed run for the same action, without asking anyone: "+
				"approval %s authorized the write twice. Lines: %v", a.ConsumedBy, id, said)
		}
	case <-time.After(2 * time.Second):
		// It asked again (a new pending approval): single use holds.
		for _, pa := range c.PendingApprovals() {
			_, _, _ = c.DecideApproval(context.Background(), DecideRequest{SessionID: "s16", ApprovalID: pa.ActionID, Approve: false, Decider: owner})
		}
		<-done
	}
	_ = approvals.Approved
}
