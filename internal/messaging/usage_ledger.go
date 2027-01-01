package messaging

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// The usage ledger records AI spend per calendar day (local time), so the
// daily budget means "today", survives a restart, and the dashboard can show
// history. It records what the gateway counted: requests that succeeded,
// their tokens as the provider reported them (or estimated, when a stream
// reports none), and their cost from the configured per-token rates. It is
// not a provider invoice.

// ledgerDays is how many days of history are kept.
const ledgerDays = 90

// ModelUsage is one model's usage on a day.
type ModelUsage struct {
	Model    string  `json:"model"`
	Requests int     `json:"requests"`
	Tokens   int     `json:"tokens"`
	USD      float64 `json:"usd"`
}

// DayUsage is one calendar day's usage.
type DayUsage struct {
	Date     string       `json:"date"` // YYYY-MM-DD, server local time
	Requests int          `json:"requests"`
	Tokens   int          `json:"tokens"`
	USD      float64      `json:"usd"`
	Models   []ModelUsage `json:"models,omitempty"`
}

type dayEntry struct {
	Requests int                    `json:"requests"`
	Tokens   int                    `json:"tokens"`
	USD      float64                `json:"usd"`
	Models   map[string]*ModelUsage `json:"models,omitempty"`
}

type usageLedger struct {
	mu   sync.Mutex
	days map[string]*dayEntry
	path string

	// Writes are coalesced: a burst of requests costs one write.
	dirty   bool
	writing bool
}

func newUsageLedger() *usageLedger { return &usageLedger{days: map[string]*dayEntry{}} }

func dayKey(t time.Time) string { return t.Local().Format("2006-01-02") }

// load reads the ledger at path and keeps it there from now on. A missing
// file is an empty ledger; a damaged one is kept aside and reported.
func (l *usageLedger) load(path string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.path = path
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var days map[string]*dayEntry
	if err := json.Unmarshal(b, &days); err != nil {
		// Don't lose it: move it aside and start a new ledger.
		_ = os.Rename(path, path+".damaged")
		return err
	}
	for k, d := range days {
		if d == nil {
			continue
		}
		if cur, ok := l.days[k]; ok {
			// Usage recorded before the load (startup) is added, not replaced.
			d.Requests += cur.Requests
			d.Tokens += cur.Tokens
			d.USD += cur.USD
			for m, u := range cur.Models {
				if d.Models == nil {
					d.Models = map[string]*ModelUsage{}
				}
				if e, ok := d.Models[m]; ok {
					e.Requests += u.Requests
					e.Tokens += u.Tokens
					e.USD += u.USD
				} else {
					d.Models[m] = u
				}
			}
		}
		l.days[k] = d
	}
	return nil
}

// add records one successful request.
func (l *usageLedger) add(at time.Time, model string, tokens int, usd float64) {
	l.mu.Lock()
	k := dayKey(at)
	d := l.days[k]
	if d == nil {
		d = &dayEntry{}
		l.days[k] = d
		l.pruneLocked(at)
	}
	d.Requests++
	d.Tokens += tokens
	d.USD += usd
	if model != "" {
		if d.Models == nil {
			d.Models = map[string]*ModelUsage{}
		}
		m := d.Models[model]
		if m == nil {
			m = &ModelUsage{Model: model}
			d.Models[model] = m
		}
		m.Requests++
		m.Tokens += tokens
		m.USD += usd
	}
	l.dirty = true
	start := l.path != "" && !l.writing
	if start {
		l.writing = true
	}
	l.mu.Unlock()
	if start {
		go l.flushLoop()
	}
}

// today returns the spend and request count for at's day.
func (l *usageLedger) today(at time.Time) (usd float64, requests int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if d := l.days[dayKey(at)]; d != nil {
		return d.USD, d.Requests
	}
	return 0, 0
}

// resetToday clears at's day.
func (l *usageLedger) resetToday(at time.Time) {
	l.mu.Lock()
	delete(l.days, dayKey(at))
	l.dirty = true
	l.mu.Unlock()
	l.flush()
}

// history returns the last n days ending with at's day, oldest first,
// including days with no usage.
func (l *usageLedger) history(at time.Time, n int) []DayUsage {
	if n <= 0 || n > ledgerDays {
		n = ledgerDays
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]DayUsage, 0, n)
	base := at.Local()
	for i := n - 1; i >= 0; i-- {
		k := base.AddDate(0, 0, -i).Format("2006-01-02")
		du := DayUsage{Date: k}
		if d := l.days[k]; d != nil {
			du.Requests, du.Tokens, du.USD = d.Requests, d.Tokens, d.USD
			for _, m := range d.Models {
				du.Models = append(du.Models, *m)
			}
			sort.Slice(du.Models, func(i, j int) bool {
				return du.Models[i].USD > du.Models[j].USD || (du.Models[i].USD == du.Models[j].USD && du.Models[i].Model < du.Models[j].Model)
			})
		}
		out = append(out, du)
	}
	return out
}

func (l *usageLedger) pruneLocked(at time.Time) {
	cutoff := at.Local().AddDate(0, 0, -ledgerDays).Format("2006-01-02")
	for k := range l.days {
		if k < cutoff {
			delete(l.days, k)
		}
	}
}

func (l *usageLedger) flushLoop() {
	for {
		time.Sleep(500 * time.Millisecond)
		l.mu.Lock()
		if !l.dirty {
			l.writing = false
			l.mu.Unlock()
			return
		}
		l.mu.Unlock()
		l.flush()
	}
}

// flush writes the ledger atomically (temp file, then rename).
func (l *usageLedger) flush() {
	l.mu.Lock()
	if l.path == "" || !l.dirty {
		l.mu.Unlock()
		return
	}
	b, err := json.Marshal(l.days)
	path := l.path
	l.dirty = false
	l.mu.Unlock()
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

// SetUsageLedger keeps the usage ledger at path: loaded now, written after
// each request. Without it usage lives only in memory.
func (g *AIGateway) SetUsageLedger(path string) error { return g.ledger.load(path) }

// FlushUsage writes pending usage at once (shutdown).
func (g *AIGateway) FlushUsage() { g.ledger.flush() }

// UsageHistory returns the last days of usage, oldest first.
func (g *AIGateway) UsageHistory(days int) []DayUsage { return g.ledger.history(g.now(), days) }
