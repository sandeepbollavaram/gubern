package cmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/audit"
)

const (
	configV1 = "cluster: { name: \"maint\" }\ntls: { provider: \"internal\", acme_email: \"a@example.com\" }\n"
	configV2 = "cluster: { name: \"maint-two\" }\ntls: { provider: \"internal\", acme_email: \"a@example.com\" }\n"
)

func maintFixture(t *testing.T) (configMaintenance, *approvals.Service, *atomic.Int32) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "gubern.cue")
	if err := os.WriteFile(path, []byte(configV1), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := pushService(t)
	reloads := &atomic.Int32{}
	m := configMaintenance{path: path, approvals: svc, log: quietLog(), reload: func() error { reloads.Add(1); return nil }}
	return m, svc, reloads
}

func waitFile(t *testing.T, path, want string) bool {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b, _ := os.ReadFile(path); string(b) == want {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// R3 G-15b: invalid or unchanged proposals are refused before any approval.
func TestMaintenance_RefusesBadProposals(t *testing.T) {
	m, svc, _ := maintFixture(t)
	if _, err := m.ProposeConfig(context.Background(), "cluster: { name: 12345 }\n", "s", "owner"); !errors.Is(err, errConfigInvalid) {
		t.Fatalf("invalid: err = %v", err)
	}
	if _, err := m.ProposeConfig(context.Background(), configV1, "s", "owner"); !errors.Is(err, errConfigUnchanged) {
		t.Fatalf("unchanged: err = %v", err)
	}
	if list, _ := svc.List(approvals.Filter{}); len(list) != 0 {
		t.Fatalf("approvals opened for bad proposals: %d", len(list))
	}
}

// An approved change is applied atomically, with a rollback copy, reloaded,
// and its approval is used once.
func TestMaintenance_AppliesAnApprovedChange(t *testing.T) {
	m, svc, reloads := maintFixture(t)
	id, err := m.ProposeConfig(context.Background(), configV2, "s", "owner")
	if err != nil {
		t.Fatal(err)
	}
	a, _ := svc.Get(id)
	if a.Tool != "config_change" || !strings.Contains(a.Preview, "+ cluster: { name: \"maint-two\" }") || !strings.Contains(a.Preview, "- cluster: { name: \"maint\" }") {
		t.Fatalf("approval = %+v", a)
	}
	if b, _ := os.ReadFile(m.path); string(b) != configV1 {
		t.Fatal("the change was applied before approval")
	}
	approve(t, svc, a)
	if !waitFile(t, m.path, configV2) {
		t.Fatal("the approved change wasn't applied")
	}
	if b, _ := os.ReadFile(m.path + ".bak"); string(b) != configV1 {
		t.Errorf("rollback copy = %q", b)
	}
	if reloads.Load() != 1 {
		t.Errorf("reloads = %d, want 1", reloads.Load())
	}
	if got, _ := svc.Get(id); got.ConsumedBy == "" {
		t.Error("the approval wasn't marked used")
	}
}

// The file changed after the proposal: the approval doesn't cover it.
func TestMaintenance_RefusesWhenTheFileChangedMeanwhile(t *testing.T) {
	m, svc, reloads := maintFixture(t)
	id, err := m.ProposeConfig(context.Background(), configV2, "s", "owner")
	if err != nil {
		t.Fatal(err)
	}
	manual := configV1 + "// edited by hand\n"
	_ = os.WriteFile(m.path, []byte(manual), 0o600)
	a, _ := svc.Get(id)
	approve(t, svc, a)
	time.Sleep(300 * time.Millisecond)
	if b, _ := os.ReadFile(m.path); string(b) != manual {
		t.Fatalf("the stale proposal overwrote a newer config: %q", b)
	}
	if reloads.Load() != 0 {
		t.Error("reloaded after a refused change")
	}
}

// Decision D19: without its audit record the change isn't applied, and the
// approval stays unused.
func TestMaintenance_NotAppliedWhileAuditIsDown(t *testing.T) {
	m, svc, _ := maintFixture(t)
	logPath := filepath.Join(t.TempDir(), "audit.log")
	al, err := audit.NewLog(logPath, []byte("k"))
	if err != nil {
		t.Fatal(err)
	}
	_ = al.Append(context.Background(), "t", "setup", "x", nil)
	_ = os.Chmod(logPath, 0o444)
	t.Cleanup(func() { _ = os.Chmod(logPath, 0o644) })
	if al.Append(context.Background(), "t", "probe", "x", nil) == nil {
		t.Skip("this platform still lets the process write a read-only file")
	}
	m.audit = al
	id, err := m.ProposeConfig(context.Background(), configV2, "s", "owner")
	if err != nil {
		t.Fatal(err)
	}
	a, _ := svc.Get(id)
	approve(t, svc, a)
	time.Sleep(300 * time.Millisecond)
	if b, _ := os.ReadFile(m.path); string(b) != configV1 {
		t.Fatal("an unrecorded config change was applied")
	}
	if got, _ := svc.Get(id); got.ConsumedBy != "" {
		t.Error("the approval was used by a change that never happened")
	}
}

func TestLineDiff(t *testing.T) {
	d := lineDiff("a\nb\nc", "a\nB\nc\nd", 1000)
	for _, want := range []string{"- b", "+ B", "+ d"} {
		if !strings.Contains(d, want) {
			t.Errorf("diff lacks %q:\n%s", want, d)
		}
	}
	if strings.Contains(d, "- a") || strings.Contains(d, "+ a") {
		t.Errorf("unchanged line shown as changed:\n%s", d)
	}
}
