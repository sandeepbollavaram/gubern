package autonomy

import (
	"errors"
	"testing"
	"time"
)

func TestCron_ParseAndNext(t *testing.T) {
	loc := time.Local
	at := func(s string) time.Time { v, _ := time.ParseInLocation("2006-01-02 15:04", s, loc); return v }
	for _, tc := range []struct{ expr, from, want string }{
		{"*/15 * * * *", "2026-11-20 10:07", "2026-11-20 10:15"},
		{"0 9 * * 1-5", "2026-11-20 10:00", "2026-11-23 09:00"}, // Friday after 9 → Monday
		{"30 2 1 * *", "2026-11-20 10:00", "2026-12-01 02:30"},
		{"0 0 29 2 *", "2026-03-01 00:00", "2028-02-29 00:00"},
		{"5,35 8-10 * * *", "2026-11-20 10:36", "2026-11-21 08:05"},
		{"0 12 13 * 5", "2026-11-14 00:00", "2026-11-20 12:00"}, // the 13th OR a Friday
		{"0 0 * * 7", "2026-11-20 00:00", "2026-11-22 00:00"},   // 7 = Sunday
	} {
		c, err := ParseCron(tc.expr)
		if err != nil {
			t.Fatalf("%s: %v", tc.expr, err)
		}
		got, ok := c.Next(at(tc.from))
		if !ok || !got.Equal(at(tc.want)) {
			t.Errorf("%s from %s = %v, want %s", tc.expr, tc.from, got, tc.want)
		}
	}
	c, _ := ParseCron("0 9 * * *")
	if p, ok := c.Prev(at("2026-11-20 09:00")); !ok || !p.Equal(at("2026-11-20 09:00")) {
		t.Fatalf("prev at the fire minute: %v", p)
	}
	if p, ok := c.Prev(at("2026-11-20 08:59")); !ok || !p.Equal(at("2026-11-19 09:00")) {
		t.Fatalf("prev before it: %v", p)
	}
}

func TestCron_Refused(t *testing.T) {
	for _, e := range []string{"* * * * *", "*/2 * * * *", "0-4 * * * *", "61 * * * *", "0 9 * *", "0 9 31 2 *", "a b c d e", "0 9 * * 8", "*/0 * * * *", "5-1 * * * *", "*/5 * * * *"} {
		if _, err := ParseCron(e); !errors.Is(err, ErrBadCron) {
			t.Errorf("%q accepted", e)
		}
	}
	if _, err := ParseCron("*/15 * * * *"); err != nil {
		t.Errorf("every 15 minutes is allowed: %v", err)
	}
}
