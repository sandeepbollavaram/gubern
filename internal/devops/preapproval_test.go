package devops

import (
	"context"
	"strings"
	"testing"
)

// R3 G-1: a call carrying the decision point's approval runs without asking
// the server's approver again; without it, the approver decides (and with no
// approver, mutating operations are denied).
func TestPreApproval_SkipsTheSecondPromptOnlyWhenPresent(t *testing.T) {
	r := &stubRunner{}
	s := newTestServer(t, r)
	asked := 0
	s.SetApprover(func(string) bool { asked++; return false })

	if err := s.ServiceRestart(context.Background(), "nginx"); err == nil {
		t.Fatal("restart ran though the approver said no")
	}
	if asked != 1 {
		t.Fatalf("approver asked %d times, want 1", asked)
	}
	if err := s.ServiceRestart(WithPreApproval(context.Background()), "nginx"); err != nil {
		t.Fatalf("pre-approved restart: %v", err)
	}
	if asked != 1 {
		t.Errorf("pre-approved call asked the approver again (%d)", asked)
	}
	if !strings.Contains(r.lastCmd, "systemctl restart 'nginx'") && !strings.Contains(r.lastCmd, "systemctl restart nginx") {
		t.Errorf("ran %q", r.lastCmd)
	}
}

func TestPreApproval_NoApproverStillDeniesPlainCalls(t *testing.T) {
	s := newTestServer(t, &stubRunner{})
	if _, err := s.RunCommand(context.Background(), "uptime", nil); err == nil {
		t.Error("unapproved command ran with no approver")
	}
	if _, err := s.RunCommand(WithPreApproval(context.Background()), "uptime", nil); err != nil {
		t.Errorf("pre-approved command refused: %v", err)
	}
	if preApproved(context.Background()) || preApproved(nil) { //nolint:staticcheck // nil ctx is the point
		t.Error("an unmarked context counts as approved")
	}
}

// The typed operations share Handle's behaviour: no server, no operation.
func TestTypedOps_NeedAServer(t *testing.T) {
	a := NewDevOpsAgent(nil, nil, nil)
	for name, fn := range map[string]func() error{
		"system": func() error { _, err := a.SystemInfoText(context.Background()); return err },
		"logs":   func() error { _, err := a.ContainerLogs(context.Background(), "web", 10); return err },
		"run":    func() error { _, err := a.RunCommand(WithPreApproval(context.Background()), "uptime", nil); return err },
	} {
		if err := fn(); err != ErrNoServer {
			t.Errorf("%s: err = %v, want ErrNoServer", name, err)
		}
	}
}
