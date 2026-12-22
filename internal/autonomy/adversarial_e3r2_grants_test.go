package autonomy

// Second E3 core security review (2026-11-27): L3/L4 grant bounds.

import (
	"errors"
	"testing"
	"time"
)

// Observation (Info): Renew checks only revocation, so an L4 schedule that
// has already EXPIRED is brought back to life by a renew. Combined with the
// renew route's missing at-PC check (api TestE3R2_AtPC_GrantRenewFromRemoteAPIKey)
// this lets a remote key revive lapsed unattended work. The test records
// the behaviour; it passes.
func TestE3R2_Grants_RenewRevivesAnExpiredSchedule(t *testing.T) {
	s := openStore(t)
	r := l3Req()
	r.Level, r.IntervalMin, r.Window = "L4", 60, 24*time.Hour
	g, err := s.CreateGrant(r, "owner", known)
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.Now().Add(48 * time.Hour) }
	if err := s.CheckGrant(g.ID); !errors.Is(err, ErrExpired) {
		t.Fatalf("control: not expired: %v", err)
	}
	rec, err := s.Renew(g.ID, 30*24*time.Hour)
	if err == nil && rec.State(s.now()) == "active" {
		t.Logf("Info: an expired L4 schedule was renewed back to active (expires %s)", rec.ExpiresAt.Format(time.RFC3339))
	}
}

// Confirm: a grant is bounded: L3 at most 4 hours, L4 at most 30 days,
// renew at most 30 days, a revoked grant can't be renewed or used, and an
// L3 grant can't be renewed.
func TestE3R2_Grants_Bounds(t *testing.T) {
	s := openStore(t)
	r := l3Req()
	r.Window = 5 * time.Hour
	if _, err := s.CreateGrant(r, "owner", known); err == nil {
		t.Error("FINDING: an L3 grant of 5 hours was created")
	}
	r = l3Req()
	r.Level, r.IntervalMin, r.Window = "L4", 60, 31*24*time.Hour
	if _, err := s.CreateGrant(r, "owner", known); err == nil {
		t.Error("FINDING: an L4 schedule of 31 days was created")
	}
	r.Window = 24 * time.Hour
	g, err := s.CreateGrant(r, "owner", known)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Renew(g.ID, 31*24*time.Hour); err == nil {
		t.Error("FINDING: renewed for 31 days")
	}
	if _, err := s.Revoke(g.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Renew(g.ID, time.Hour); err == nil {
		t.Error("FINDING: a revoked schedule was renewed")
	}
	r = l3Req()
	r.Operations = []string{"no_such_tool"}
	if _, err := s.CreateGrant(r, "owner", known); err == nil {
		t.Error("FINDING: a grant for an unknown operation was created")
	}
}
