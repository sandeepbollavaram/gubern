package agents

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/approvals"
)

// R3 (mission §2.5, audit 19 S-2): approving must name what is approved.
// An approve with no approval id and no action hash would take whatever is
// pending in the session, possibly an action the person never saw.
func TestDecideApproval_ApproveMustNameTheApproval(t *testing.T) {
	c, svc, dir := brokeredCoord(t, time.Minute)
	id := park(t, c, "s1", "bound.txt", "x")

	_, _, err := c.DecideApproval(context.Background(), DecideRequest{SessionID: "s1", Approve: true, Decider: owner})
	if !errors.Is(err, ErrApprovalUnbound) {
		t.Fatalf("unbound approve: err = %v, want ErrApprovalUnbound", err)
	}
	if a, _ := svc.Get(id); a.Status != approvals.Pending {
		t.Fatalf("status = %s after a refused unbound approve", a.Status)
	}
	if _, serr := os.Stat(filepath.Join(dir, "bound.txt")); serr == nil {
		t.Fatal("an unbound approve ran the action")
	}

	// Naming the approval id works (the record's action is immutable).
	if _, _, err := c.DecideApproval(context.Background(), DecideRequest{SessionID: "s1", ApprovalID: id, Approve: true, Decider: owner}); err != nil {
		t.Fatalf("bound approve: %v", err)
	}
	if _, serr := os.Stat(filepath.Join(dir, "bound.txt")); serr != nil {
		t.Fatalf("bound approve didn't run the action: %v", serr)
	}
}

// Rejecting without naming the approval stays allowed: it can't cause an effect.
func TestDecideApproval_UnboundRejectStillWorks(t *testing.T) {
	c, svc, dir := brokeredCoord(t, time.Minute)
	id := park(t, c, "s1", "r.txt", "x")
	if _, _, err := c.DecideApproval(context.Background(), DecideRequest{SessionID: "s1", Approve: false, Decider: owner}); err != nil {
		t.Fatalf("unbound reject: %v", err)
	}
	if a, _ := svc.Get(id); a.Status != approvals.Rejected {
		t.Fatalf("status = %s, want rejected", a.Status)
	}
	if _, serr := os.Stat(filepath.Join(dir, "r.txt")); serr == nil {
		t.Fatal("a rejected action ran")
	}
}
