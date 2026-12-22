package autonomy

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func l4Req() GrantRequest {
	r := l3Req()
	r.Level, r.Window = "L4", 24*time.Hour
	return r
}

// E6: an L4 automation has exactly one trigger; cron and webhook are
// validated; L3 has none.
func TestTriggers_Validation(t *testing.T) {
	cases := map[string]func(*GrantRequest){
		"no trigger":            func(r *GrantRequest) {},
		"interval and cron":     func(r *GrantRequest) { r.IntervalMin, r.Cron = 15, "0 9 * * *" },
		"cron and webhook":      func(r *GrantRequest) { r.Cron, r.EventSource = "0 9 * * *", "webhook" },
		"too frequent cron":     func(r *GrantRequest) { r.Cron = "*/5 * * * *" },
		"bad cron":              func(r *GrantRequest) { r.Cron = "0 25 * * *" },
		"unknown event source":  func(r *GrantRequest) { r.EventSource = "email" },
		"interval under 15 min": func(r *GrantRequest) { r.IntervalMin = 5 },
	}
	for name, mod := range cases {
		r := l4Req()
		mod(&r)
		if Validate(r, known) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for name, mod := range map[string]func(*GrantRequest){
		"interval": func(r *GrantRequest) { r.IntervalMin = 15 },
		"cron":     func(r *GrantRequest) { r.Cron = "0 9 * * 1-5" },
		"webhook":  func(r *GrantRequest) { r.EventSource = "webhook" },
	} {
		r := l4Req()
		mod(&r)
		if err := Validate(r, known); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	l3 := l3Req()
	l3.Cron = "0 9 * * *"
	if Validate(l3, known) == nil {
		t.Error("an L3 grant with a cron schedule was accepted")
	}
}

// A webhook automation: the token is returned once, stored only as a hash,
// compared in constant time; wrong, revoked or expired calls are refused;
// one slot per minute.
func TestTriggers_Webhook(t *testing.T) {
	s := openStore(t)
	r := l4Req()
	r.EventSource = "webhook"
	rec, err := s.CreateGrant(r, "owner", known)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(rec.HookToken, "gh_") || rec.Trigger != "webhook" {
		t.Fatalf("created %+v", rec)
	}
	again, _ := s.GetGrant(rec.ID)
	if again.HookToken != "" || again.hookHash == rec.HookToken || again.hookHash == "" {
		t.Fatal("the token is kept in clear, or not at all")
	}
	for _, tok := range []string{"", "gh_wrong", rec.HookToken + "x", strings.ToUpper(rec.HookToken)} {
		if _, _, err := s.HookSlot(rec.ID, tok); !errors.Is(err, ErrHookRefused) {
			t.Errorf("token %q accepted", tok)
		}
	}
	if _, _, err := s.HookSlot("g-nope", rec.HookToken); !errors.Is(err, ErrHookRefused) {
		t.Error("another grant id accepted the token")
	}
	g, slot, err := s.HookSlot(rec.ID, rec.HookToken)
	if err != nil || g.ID != rec.ID {
		t.Fatal(err)
	}
	if ok, _ := s.ClaimSlot(g.ID, slot); !ok {
		t.Fatal("first trigger not claimed")
	}
	if _, slot2, _ := s.HookSlot(rec.ID, rec.HookToken); slot2 == slot {
		if ok, _ := s.ClaimSlot(g.ID, slot2); ok {
			t.Fatal("a second trigger in the same minute ran")
		}
	}
	if slots, _, _ := s.Due(); slots[rec.ID] != 0 {
		t.Fatal("a webhook automation was scheduled by the clock")
	}
	if _, err := s.Revoke(rec.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.HookSlot(rec.ID, rec.HookToken); !errors.Is(err, ErrHookRefused) {
		t.Fatal("a revoked webhook still triggers")
	}
}

// A cron automation is due at its fire minute (once), never for a fire
// time before it existed, and a fire time missed by more than 10 minutes
// is skipped.
func TestTriggers_CronDue(t *testing.T) {
	s := openStore(t)
	base := time.Date(2026, 11, 20, 8, 50, 0, 0, time.Local)
	s.now = func() time.Time { return base }
	r := l4Req()
	r.Cron = "0 9 * * *"
	rec, err := s.CreateGrant(r, "owner", known)
	if err != nil {
		t.Fatal(err)
	}
	at := func(h, m int) map[string]int64 {
		s.now = func() time.Time { return time.Date(2026, 11, 20, h, m, 0, 0, time.Local) }
		slots, _, _ := s.Due()
		return slots
	}
	if _, due := at(8, 55)[rec.ID]; due {
		t.Fatal("due before its first fire time")
	}
	fire := time.Date(2026, 11, 20, 9, 0, 0, 0, time.Local).Unix() / 60
	if at(9, 0)[rec.ID] != fire || at(9, 7)[rec.ID] != fire {
		t.Fatal("not due at (or shortly after) its fire time")
	}
	if _, due := at(9, 30)[rec.ID]; due {
		t.Fatal("a fire time missed by 30 minutes still ran")
	}
	// Created after today's fire time: not due until tomorrow.
	s.now = func() time.Time { return time.Date(2026, 11, 20, 9, 5, 0, 0, time.Local) }
	late, _ := s.CreateGrant(r, "owner", known)
	if _, due := at(9, 6)[late.ID]; due {
		t.Fatal("ran a fire time from before the automation existed")
	}
	if n := NextFires("0 9 * * *", time.Date(2026, 11, 20, 10, 0, 0, 0, time.Local), 3); len(n) != 3 || n[0].Day() != 21 {
		t.Fatalf("next fires %v", n)
	}
}
