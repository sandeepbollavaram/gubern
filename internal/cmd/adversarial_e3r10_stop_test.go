package cmd

// Tenth E3 core security review (2026-11-28): effects that run after an
// approval outside an API handler. Each must write its intent first,
// consume its approval once, and refuse during the emergency stop. A test
// that shows a real problem FAILS with a message starting "FINDING:"; a
// test that confirms a property passes.

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agents"
)

// The DevOps approval (brokerApprovalFunc, session "devops") is waited on
// and acted on, but never consumed: after the remote command ran, the
// approval is still "approved and unused", so Reuse (the path a resumed run
// takes to pick up a decision made for exactly this action) and Consume
// both still accept it. Every other approval path claims its approval
// before acting (doc 38 §13.23 R16-2, §13.25 R18-3; R9-2, R9-3).
func TestE3R10_Approvals_DevOpsApprovalNeverConsumed(t *testing.T) {
	svc := pushService(t)
	fn := brokerApprovalFunc(svc, "devops")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan bool, 1)
	go func() {
		done <- fn(ctx, agents.ApprovalRequest{Tool: "devops", Description: "restart nginx on web-1"})
	}()
	a := rr12Pending(t, svc)
	approve(t, svc, a)
	if ok := <-done; !ok {
		t.Fatal("control: the DevOps approval wasn't granted")
	}
	// The caller (devops agent) has now run its command. Is the approval spent?
	if _, err := svc.Consume(context.Background(), a.ID, "second-use"); err == nil {
		t.Errorf("FINDING (Low): the DevOps approval %s was still consumable after brokerApprovalFunc returned true and the "+
			"action ran: brokerApprovalFunc (cmd/approvals.go) waits for Approved but never calls Consume, so the approval is "+
			"not single use (Reuse(session \"devops\", hash) would also accept it once)", a.ID)
	}
}

// configMaintenance (POST /api/maintenance/config) applies an approved
// change of Gubern's own configuration without consulting the emergency
// stop. On one node a decision can't land during the stop
// (Coordinator.DecideApproval refuses), but the stop is per node while
// approvals are replicated: an approval created on this node and decided
// on a peer (or decided just before the stop) is applied during this
// node's stop. runChangesBackend.restore, gitPushBackend.stopped and
// connectorsBackend check the stop; configMaintenance, localModelsBackend,
// auditKeyMaintenance and skillsBackend.finishInstall have no stop input at
// all. The decision is made here directly on the approval service, as a
// peer node's decision arrives.
func TestE3R10_Stop_ApprovedConfigChangeHasNoStopCheck(t *testing.T) {
	m, svc, _ := maintFixture(t)
	// The stop check start.go wires (added with the R10-5 fix): the stop is
	// on for this node.
	m.stopped = func() bool { return true }
	id, err := m.ProposeConfig(context.Background(), configV2, "maintenance-e3r10", "owner")
	if err != nil {
		t.Fatal(err)
	}
	a, _ := svc.Get(id)
	// The stop starts on this node now. Nothing in configMaintenance can
	// see it: the struct has no halted/stopped field to set.
	approve(t, svc, a)
	if waitFile(t, m.path, configV2) {
		b, _ := os.ReadFile(m.path)
		t.Errorf("FINDING (Low): an approved configuration change was applied by configMaintenance.apply with no emergency-stop "+
			"check (config now %q). The same holds for localModelsBackend.run, auditKeyMaintenance.apply and "+
			"skillsBackend.finishInstall: only restore, push and MCP enable check the stop (R8-4, R9-3, R9-5)", string(b))
	}
}
