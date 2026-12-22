package autonomy

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Cron schedules for L4 automations (E6 stage 1): a 5-field expression in
// local time ("minute hour day-of-month month day-of-week") with *, lists,
// ranges and steps. Standard semantics: when both day fields are
// restricted, a day matches either.

// MinCronGap is the shortest allowed gap between two fire times.
const MinCronGap = MinInterval * time.Minute

// ErrBadCron is an expression that can't be used.
var ErrBadCron = errors.New("autonomy: invalid cron expression")

// Cron is a parsed expression.
type Cron struct {
	expr                       string
	min, hour, dom, month, dow [64]bool
	domStar, dowStar           bool
}

// ParseCron parses expr and checks it fires no more often than MinCronGap.
func ParseCron(expr string) (Cron, error) {
	f := strings.Fields(expr)
	if len(f) != 5 {
		return Cron{}, fmt.Errorf("%w: want 5 fields (minute hour day month weekday), got %d", ErrBadCron, len(f))
	}
	c := Cron{expr: strings.Join(f, " ")}
	specs := []struct {
		dst    *[64]bool
		lo, hi int
		name   string
	}{{&c.min, 0, 59, "minute"}, {&c.hour, 0, 23, "hour"}, {&c.dom, 1, 31, "day"}, {&c.month, 1, 12, "month"}, {&c.dow, 0, 7, "weekday"}}
	for i, sp := range specs {
		if err := parseField(f[i], sp.lo, sp.hi, sp.dst); err != nil {
			return Cron{}, fmt.Errorf("%w: %s field %q: %v", ErrBadCron, sp.name, f[i], err)
		}
	}
	if c.dow[7] {
		c.dow[0] = true // 7 is Sunday too
	}
	c.domStar, c.dowStar = f[2] == "*", f[4] == "*"
	// The gap check: the closest two of the next fire times within a year.
	t := time.Date(2026, 1, 1, 0, 0, 0, 0, time.Local)
	prev, ok := c.Next(t)
	if !ok {
		return Cron{}, fmt.Errorf("%w: it never fires", ErrBadCron)
	}
	for i := 0; i < 400; i++ {
		n, ok := c.Next(prev)
		if !ok {
			break
		}
		if n.Sub(prev) < MinCronGap {
			return Cron{}, fmt.Errorf("%w: it fires more often than every %v", ErrBadCron, MinCronGap)
		}
		prev = n
	}
	return c, nil
}

func parseField(s string, lo, hi int, dst *[64]bool) error {
	for _, part := range strings.Split(s, ",") {
		step := 1
		if base, st, ok := strings.Cut(part, "/"); ok {
			n, err := strconv.Atoi(st)
			if err != nil || n < 1 {
				return fmt.Errorf("bad step %q", st)
			}
			part, step = base, n
		}
		a, b := lo, hi
		switch {
		case part == "*":
		case strings.Contains(part, "-"):
			x, y, _ := strings.Cut(part, "-")
			var e1, e2 error
			a, e1 = strconv.Atoi(x)
			b, e2 = strconv.Atoi(y)
			if e1 != nil || e2 != nil || a > b {
				return fmt.Errorf("bad range %q", part)
			}
		default:
			n, err := strconv.Atoi(part)
			if err != nil {
				return fmt.Errorf("bad value %q", part)
			}
			a, b = n, n
		}
		if a < lo || b > hi {
			return fmt.Errorf("out of range %d-%d", lo, hi)
		}
		for v := a; v <= b; v += step {
			dst[v] = true
		}
	}
	return nil
}

// String is the normalised expression.
func (c Cron) String() string { return c.expr }

func (c Cron) dayMatches(t time.Time) bool {
	d, w := c.dom[t.Day()], c.dow[int(t.Weekday())]
	switch {
	case c.domStar && c.dowStar:
		return true
	case c.domStar:
		return w
	case c.dowStar:
		return d
	}
	return d || w
}

// Next returns the first fire time strictly after t (within about four
// years), in t's location.
func (c Cron) Next(t time.Time) (time.Time, bool) {
	t = t.Truncate(time.Minute).Add(time.Minute)
	end := t.AddDate(4, 0, 1)
	for t.Before(end) {
		if !c.month[int(t.Month())] {
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, t.Location())
			continue
		}
		if !c.dayMatches(t) {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, t.Location())
			continue
		}
		if !c.hour[t.Hour()] {
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, t.Location())
			continue
		}
		if !c.min[t.Minute()] {
			t = t.Add(time.Minute)
			continue
		}
		return t, true
	}
	return time.Time{}, false
}

// Prev returns the latest fire time at or before t, searching back up to
// one day (enough for a scheduler that ticks every minute).
func (c Cron) Prev(t time.Time) (time.Time, bool) {
	t = t.Truncate(time.Minute)
	for i := 0; i < 24*60; i++ {
		if c.month[int(t.Month())] && c.dayMatches(t) && c.hour[t.Hour()] && c.min[t.Minute()] {
			return t, true
		}
		t = t.Add(-time.Minute)
	}
	return time.Time{}, false
}
