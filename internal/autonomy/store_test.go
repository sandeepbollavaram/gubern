package autonomy

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
)

func openStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "autonomy.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func known(n string) bool { return n == "write_file" || n == "read_file" || n == "run_terminal" }

func l3Req() GrantRequest {
	return GrantRequest{Grant: agentevents.Grant{Level: "L3", SessionID: "s1", PrincipalID: "owner", Task: "fix the build",
		Operations: []string{"write_file"}, Network: "off", TokenBudget: 50_000, MaxSteps: 10, MaxDepth: 1, MaxFanout: 2},
		Window: time.Hour}
}

// Settings: L0–L2 only; unknown stored values never grant anything.
func TestSettings(t *testing.T) {
	s := openStore(t)
	if _, _, err := s.Set(KindSession, "s1", "L3", "", "owner"); !errors.Is(err, ErrLevel) {
		t.Fatalf("L3 as a setting: %v", err)
	}
	if _, _, err := s.Set(KindSession, "s1", "L2", "operate", "owner"); err != nil {
		t.Fatal(err)
	}
	prev, had, _ := s.Set(KindSession, "s1", "L0", "", "owner")
	if !had || prev.Level != "L2" {
		t.Fatalf("prev = %+v %v", prev, had)
	}
	// A value written by something else (or a newer binary) reads as L1.
	_, _ = s.db.Exec(`UPDATE settings SET level = 'L9', intent = 'root' WHERE key = 's1'`)
	st, _, _ := s.Get(KindSession, "s1")
	if st.Level != "L1" || st.Intent != "" {
		t.Fatalf("unknown stored value = %+v, want L1 and no intent", st)
	}
}

// Envelopes are never unbounded.
func TestValidate_Limits(t *testing.T) {
	bad := map[string]func(*GrantRequest){
		"level":     func(r *GrantRequest) { r.Level = "L2" },
		"ops":       func(r *GrantRequest) { r.Operations = nil },
		"unknown":   func(r *GrantRequest) { r.Operations = []string{"format_disk"} },
		"tokens":    func(r *GrantRequest) { r.TokenBudget = 5_000_000 },
		"steps":     func(r *GrantRequest) { r.MaxSteps = 0 },
		"depth":     func(r *GrantRequest) { r.MaxDepth = 9 },
		"fanout":    func(r *GrantRequest) { r.MaxFanout = 99 },
		"network":   func(r *GrantRequest) { r.Network = "any" },
		"no time":   func(r *GrantRequest) { r.Window = 0 },
		"l3 long":   func(r *GrantRequest) { r.Window = 5 * time.Hour },
		"l3 sched":  func(r *GrantRequest) { r.IntervalMin = 60 },
		"retries":   func(r *GrantRequest) { r.MaxRetries = 7 },
		"no task":   func(r *GrantRequest) { r.Task = " " },
		"events":    func(r *GrantRequest) { r.EventSource = "webhook" },
		"l4 often":  func(r *GrantRequest) { r.Level, r.IntervalMin, r.Window = "L4", 5, 24*time.Hour },
		"l4 long":   func(r *GrantRequest) { r.Level, r.IntervalMin, r.Window = "L4", 60, 31*24*time.Hour },
		"no person": func(r *GrantRequest) { r.PrincipalID = "" },
	}
	for name, mod := range bad {
		r := l3Req()
		mod(&r)
		if err := Validate(r, known); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := Validate(l3Req(), known); err != nil {
		t.Fatal(err)
	}
}

// An L3 grant authorizes one run of exactly its task, in its chat, by its
// person; revocation ends it.
func TestGrant_UseOnceMatchAndRevoke(t *testing.T) {
	s := openStore(t)
	g, err := s.CreateGrant(l3Req(), "owner", known)
	if err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string][3]string{
		"other task":   {"owner", "s1", "fix the build and push"},
		"other chat":   {"owner", "s2", "fix the build"},
		"other person": {"mallory", "s1", "fix the build"},
	} {
		if _, err := s.UseGrant(g.ID, args[0], args[1], args[2]); !errors.Is(err, ErrMismatch) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := s.UseGrant(g.ID, "owner", "s1", "  fix the build "); err != nil {
		t.Fatalf("the authorized run: %v", err)
	}
	if _, err := s.UseGrant(g.ID, "owner", "s1", "fix the build"); !errors.Is(err, ErrUsed) {
		t.Fatalf("replay: %v", err)
	}
	g2, _ := s.CreateGrant(l3Req(), "owner", known)
	if err := s.CheckGrant(g2.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Revoke(g2.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckGrant(g2.ID); !errors.Is(err, ErrRevoked) {
		t.Fatalf("after revoke: %v", err)
	}
	if _, err := s.UseGrant(g2.ID, "owner", "s1", "fix the build"); !errors.Is(err, ErrRevoked) {
		t.Fatalf("use after revoke: %v", err)
	}
	if _, err := s.Renew(g2.ID, time.Hour); err == nil {
		t.Fatal("renewed an L3 grant")
	}
}

// Expiry ends a grant without anyone acting.
func TestGrant_Expires(t *testing.T) {
	s := openStore(t)
	g, _ := s.CreateGrant(l3Req(), "owner", known)
	s.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if err := s.CheckGrant(g.ID); !errors.Is(err, ErrExpired) {
		t.Fatalf("after its window: %v", err)
	}
}

// L4: each slot runs once; a clean failure is retried within the limit; an
// interrupted slot is never retried; renewal is bounded; revoked schedules
// aren't due.
func TestSchedule_SlotsRetriesAndRenewal(t *testing.T) {
	s := openStore(t)
	r := l3Req()
	r.Level, r.IntervalMin, r.Window, r.MaxRetries = "L4", 60, 24*time.Hour, 1
	g, err := s.CreateGrant(r, "owner", known)
	if err != nil {
		t.Fatal(err)
	}
	slots, due, _ := s.Due()
	if len(due) != 1 {
		t.Fatalf("due = %d", len(due))
	}
	slot := slots[g.ID]
	if ok, _ := s.ClaimSlot(g.ID, slot); !ok {
		t.Fatal("first claim refused")
	}
	if ok, _ := s.ClaimSlot(g.ID, slot); ok {
		t.Fatal("a slot was claimed twice (duplicate side effects)")
	}
	_ = s.FinishSlot(g.ID, slot, "r-1", "failed", "check failed")
	if ok, _ := s.Retry(g.ID, slot, g.Retries); !ok {
		t.Fatal("a clean failure wasn't retried")
	}
	_ = s.FinishSlot(g.ID, slot, "r-2", "failed", "check failed")
	if ok, _ := s.Retry(g.ID, slot, g.Retries); ok {
		t.Fatal("retried beyond the limit")
	}
	// Interrupted by a restart: never retried.
	if ok, _ := s.ClaimSlot(g.ID, slot+1); !ok {
		t.Fatal("next slot")
	}
	_ = s.InterruptRunning()
	if ok, _ := s.Retry(g.ID, slot+1, 3); ok {
		t.Fatal("an interrupted slot was retried")
	}
	h, _ := s.History(g.ID, 10)
	if len(h) != 2 || h[0].Status != "interrupted" || h[1].Attempts != 2 {
		t.Fatalf("history = %+v", h)
	}
	if _, err := s.Renew(g.ID, 40*24*time.Hour); err == nil {
		t.Fatal("renewed past 30 days")
	}
	if _, err := s.Renew(g.ID, 7*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	_, _ = s.Revoke(g.ID, "owner")
	if _, due, _ := s.Due(); len(due) != 0 {
		t.Fatal("a revoked schedule is still due")
	}
}
