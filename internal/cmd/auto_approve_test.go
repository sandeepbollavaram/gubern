package cmd

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agents"
	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/autoapprove"
	"github.com/sandeepbollavaram/vortex/internal/identity"
)

// serviceDecider is the runtime's decision path reduced to the service call
// (the coordinator adds running a parked action, tested in agents).
type serviceDecider struct{ svc *approvals.Service }

func (d serviceDecider) DecideApproval(ctx context.Context, r agents.DecideRequest) (string, approvals.Approval, error) {
	a, err := d.svc.Decide(ctx, r.ApprovalID, approvals.Decision{Approve: r.Approve, ActionHash: r.ActionHash, Decider: r.Decider, Reason: r.Reason})
	return "", a, err
}

func waitStatus(t *testing.T, svc *approvals.Service, id string, want approvals.Status) approvals.Approval {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		a, err := svc.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if a.Status == want || time.Now().After(deadline) {
			return a
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// D-AUTO1 end to end: the real service and authorizer, the switch, the hook.
func TestAutoApprove_DecidesAsTheOwnerOnlyWhileOn(t *testing.T) {
	dir := t.TempDir()
	ids, err := identity.Open(filepath.Join(dir, "identity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ids.Close() }()
	if _, err := ids.EnsureOwner(); err != nil {
		t.Fatal(err)
	}
	ada, err := ids.CreatePrincipal("", authz.Person, "operator", "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := ids.ApplyTemplate(ada.ID, "operator", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := ids.Claim("session", "ada-1", ada.ID); err != nil {
		t.Fatal(err)
	}
	var audited []string
	svc, _, err := approvals.Open(filepath.Join(dir, "approvals.db"), approvals.Options{
		TTL:        time.Minute,
		Authorizer: approvalAuthorizer(ids, false),
		Audit:      func(action string, a approvals.Approval) { audited = append(audited, action+":"+a.DecidedVia) },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = svc.Close() }()
	sw, err := autoapprove.Open(filepath.Join(dir, "auto-approve.json"))
	if err != nil {
		t.Fatal(err)
	}
	wireAutoApprove(svc, serviceDecider{svc}, sw, slog.New(slog.NewTextHandler(io.Discard, nil)))
	create := func(session, cmd string) approvals.Approval {
		t.Helper()
		a, err := svc.Create(context.Background(), approvals.CreateRequest{
			SessionID: session, Risk: "MEDIUM", Action: approvals.Action{Tool: "write_file", Params: map[string]any{"path": cmd}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}

	// Off (the default): nothing is decided for the person.
	off := create("ada-1", "echo off")
	time.Sleep(100 * time.Millisecond)
	if a, _ := svc.Get(off.ID); a.Status != approvals.Pending {
		t.Fatalf("decided while off: %s", a.Status)
	}

	// On, as the owner: approved at once, recorded as the owner via auto.
	if _, err := sw.Set(true, identity.OwnerID, "dashboard"); err != nil {
		t.Fatal(err)
	}
	on := create("ada-1", "echo on")
	a := waitStatus(t, svc, on.ID, approvals.Approved)
	if a.Status != approvals.Approved || a.DecidedVia != autoapprove.Channel || a.DecidedBy != identity.OwnerID {
		t.Fatalf("auto decision = %s via %q by %q", a.Status, a.DecidedVia, a.DecidedBy)
	}
	// F8 (owner, 2026-11-29): a shell command waits for a person even while
	// auto-approve is on.
	shell, err := svc.Create(context.Background(), approvals.CreateRequest{
		SessionID: "ada-1", Risk: "HIGH RISK", Action: approvals.Action{Tool: "run_command", Command: "echo shell"},
	})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	if a, _ := svc.Get(shell.ID); a.Status != approvals.Pending || !a.HumanRequired {
		t.Fatalf("auto-approve on: a shell command was %s (human_required %v), want pending for a person", a.Status, a.HumanRequired)
	}
	// The switch counts the decision just after it is recorded.
	for deadline := time.Now().Add(5 * time.Second); sw.Get().Decided < 1 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if sw.Get().Decided != 1 {
		t.Errorf("count = %d, want 1", sw.Get().Decided)
	}

	// On as Ada (an operator): her own session is approved, another's is
	// refused and waits for a person; never more than she could approve.
	if _, err := sw.Set(true, ada.ID, "dashboard"); err != nil {
		t.Fatal(err)
	}
	if _, err := ids.Claim("session", "bob-1", identity.OwnerID); err != nil {
		t.Fatal(err)
	}
	foreign := create("bob-1", "echo foreign")
	time.Sleep(150 * time.Millisecond)
	if a, _ := svc.Get(foreign.ID); a.Status != approvals.Pending {
		t.Fatalf("auto-approve decided beyond its owner's rights: %s", a.Status)
	}

	// Off again: the next one waits.
	if _, err := sw.Set(false, ada.ID, "mobile"); err != nil {
		t.Fatal(err)
	}
	after := create("ada-1", "echo after")
	time.Sleep(100 * time.Millisecond)
	if a, _ := svc.Get(after.ID); a.Status != approvals.Pending {
		t.Fatalf("decided after it was turned off: %s", a.Status)
	}

	found := false
	for _, e := range audited {
		if e == "approval.approved:auto" {
			found = true
		}
	}
	if !found {
		t.Errorf("no audited auto decision in %v", audited)
	}
}

// PC files never serve Gubern's state: the active data dir, and the OS-default
// per-user dirs even when APPDATA or XDG_* point elsewhere.
func TestPCFilesProtected_IncludesDefaultUserDirs(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home folder")
	}
	got := pcFilesProtected(filepath.Join(t.TempDir(), "data", "apikeys.json"))
	want := map[string]bool{
		filepath.Join(home, "AppData", "Local", "vortex"):   false,
		filepath.Join(home, "AppData", "Roaming", "gubern"): false,
		filepath.Join(home, ".config", "gubern"):            false,
	}
	for _, p := range got {
		if _, ok := want[p]; ok {
			want[p] = true
		}
	}
	for p, seen := range want {
		if !seen {
			t.Errorf("%s is not protected; got %v", p, got)
		}
	}
}

// R3 G-18: with auto-approve on, the mandatory escalation after untrusted
// content still waits for a person, through the real authorizer and hook;
// the person can then decide it (dashboard and phone use the same path). An ordinary approval is still decided.
func TestAutoApprove_NeverAnswersTheMandatoryEscalation(t *testing.T) {
	dir := t.TempDir()
	ids, err := identity.Open(filepath.Join(dir, "identity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ids.Close() }()
	if _, err := ids.EnsureOwner(); err != nil {
		t.Fatal(err)
	}
	if _, err := ids.Claim("session", "s-1", identity.OwnerID); err != nil {
		t.Fatal(err)
	}
	svc, _, err := approvals.Open(filepath.Join(dir, "approvals.db"), approvals.Options{
		TTL: time.Minute, Authorizer: approvalAuthorizer(ids, false),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = svc.Close() }()
	sw, err := autoapprove.Open(filepath.Join(dir, "auto-approve.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sw.Set(true, identity.OwnerID, "dashboard"); err != nil {
		t.Fatal(err)
	}
	wireAutoApprove(svc, serviceDecider{svc}, sw, slog.New(slog.NewTextHandler(io.Discard, nil)))

	esc, err := svc.Create(context.Background(), approvals.CreateRequest{
		SessionID: "s-1", Risk: "HIGH RISK", HumanRequired: true,
		Action: approvals.Action{Tool: "write_file", Description: "after reading external content, write evil.txt"},
	})
	if err != nil {
		t.Fatal(err)
	}
	plain, _ := svc.Create(context.Background(), approvals.CreateRequest{
		SessionID: "s-1", Risk: "MEDIUM", Action: approvals.Action{Tool: "write_file", Params: map[string]any{"path": "plain.txt"}},
	})
	if a := waitStatus(t, svc, plain.ID, approvals.Approved); a.Status != approvals.Approved {
		t.Fatalf("ordinary approval not auto-approved: %s", a.Status)
	}
	time.Sleep(200 * time.Millisecond)
	if a, _ := svc.Get(esc.ID); a.Status != approvals.Pending {
		t.Fatalf("auto-approve answered the mandatory escalation: %s via %s", a.Status, a.DecidedVia)
	}
	// Even a direct automatic decision (bypassing the hook) is refused.
	if _, _, err := (serviceDecider{svc}).DecideApproval(context.Background(), agents.DecideRequest{
		ApprovalID: esc.ID, Approve: true, Decider: approvals.Decider{PrincipalID: identity.OwnerID, Channel: autoapprove.Channel},
	}); !errors.Is(err, approvals.ErrHumanRequired) {
		t.Fatalf("direct automatic decision: %v", err)
	}
	// The person decides it from the dashboard or the phone.
	if _, _, err := (serviceDecider{svc}).DecideApproval(context.Background(), agents.DecideRequest{
		ApprovalID: esc.ID, Approve: true, ActionHash: esc.ActionHash, Decider: approvals.Decider{PrincipalID: identity.OwnerID, Channel: "dashboard"},
	}); err != nil {
		t.Fatalf("person's decision: %v", err)
	}
	if a, _ := svc.Get(esc.ID); a.Status != approvals.Approved || a.DecidedVia != "dashboard" {
		t.Fatalf("after the person: %s via %s", a.Status, a.DecidedVia)
	}
	if sw.Get().Decided != 1 {
		t.Errorf("auto count = %d, want 1 (the ordinary one only)", sw.Get().Decided)
	}
}
