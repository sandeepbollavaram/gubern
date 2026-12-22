package cmd

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/audit"
)

func rotationFixture(t *testing.T) (auditKeyMaintenance, *approvals.Service) {
	t.Helper()
	dir := t.TempDir()
	l, err := audit.NewLog(filepath.Join(dir, "audit.log"), []byte("disposable-test-audit-key-0123456789"))
	if err != nil {
		t.Fatal(err)
	}
	_ = l.Append(context.Background(), "owner", "before", "x", nil)
	svc := pushService(t)
	return auditKeyMaintenance{log: l, keyPath: filepath.Join(dir, "audit-keys.json"), approvals: svc, logger: quietLog(), mu: &sync.Mutex{}}, svc
}

func waitKID(t *testing.T, m auditKeyMaintenance, want string) bool {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if m.log.CurrentKID() == want {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// A rotation runs only after a person approves it, once; the chain records
// the handover and still verifies; keys never appear in the state.
func TestAuditKeyRotation_ApprovedOnce(t *testing.T) {
	m, svc := rotationFixture(t)
	if _, err := m.ProposeRotation(context.Background(), "short", "s", "owner"); err == nil {
		t.Fatal("a rotation without a real reason was proposed")
	}
	id, err := m.ProposeRotation(context.Background(), "yearly key rotation", "s", "owner")
	if err != nil {
		t.Fatal(err)
	}
	a, _ := svc.Get(id)
	if !a.HumanRequired || a.Tool != "audit_key_rotate" {
		t.Fatalf("approval = %+v", a)
	}
	if m.log.CurrentKID() != "" {
		t.Fatal("rotated before approval")
	}
	// Auto-approve can't answer it.
	if _, err := svc.Decide(context.Background(), id, approvals.Decision{Approve: true, Decider: approvals.Decider{PrincipalID: "owner", Channel: approvals.AutomaticChannel}}); err == nil {
		t.Fatal("auto-approve decided a key rotation")
	}
	approve(t, svc, a)
	if !waitKID(t, m, "k1") {
		t.Fatal("the approved rotation didn't happen")
	}
	if err := m.log.Verify(); err != nil {
		t.Fatal(err)
	}
	st, _ := m.AuditKeys()
	if st.Current != "k1" || len(st.Keys) != 2 || st.Keys[1].Fingerprint == "" {
		t.Fatalf("state = %+v", st)
	}
	// The same approval can't rotate again.
	got, _ := svc.Get(id)
	if err := m.apply(got, "k1", "replay"); err == nil {
		t.Fatal("a used approval rotated again")
	}
}

// A proposal for a key that is no longer current is refused (stale).
func TestAuditKeyRotation_StaleRefused(t *testing.T) {
	m, svc := rotationFixture(t)
	id, _ := m.ProposeRotation(context.Background(), "first proposal here", "s", "owner")
	if _, err := audit.RotateKey(m.log, m.keyPath, "owner", "rotated meanwhile"); err != nil {
		t.Fatal(err)
	}
	a, _ := svc.Get(id)
	approve(t, svc, a)
	time.Sleep(300 * time.Millisecond)
	if m.log.CurrentKID() != "k1" {
		t.Fatalf("a stale proposal rotated again: %q", m.log.CurrentKID())
	}
}
