package eventlog

// Re-review 8 (independent): the scrub at open (scrubStored) applies only
// today's ForStorage rule, to rows that match its LIKE patterns.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
)

// Before doc 38 §13.13 (review 7, N2), browser_step events carried the raw
// page URL (Label and browser.url) and the classification reason quoted the
// control's label (browser.detail), and the link target origin was kept raw
// (browser.new_origin). A page can echo typed text into all of them. Rows
// stored then are still in an owner's events.db (retention: 7 days after the
// run ended). The scrub at open withholds the title (text) but nothing else.
func TestRR8_ScrubAtOpenLeavesPreReview7StepFields(t *testing.T) {
	l, path := openLog(t, Options{})
	run, _, _, err := l.StartRun(context.Background(), "s1", "p1", "")
	if err != nil {
		t.Fatal(err)
	}
	const typed = "RR8OLDROWTYPED-31337"
	old := agentevents.Event{Type: agentevents.BrowserStep, RunID: run.ID, Seq: 2, Tool: "browser_click", Status: "previewed",
		Label: "http://bank.test/search?q=" + typed, Text: "Checking " + typed,
		Browser: &agentevents.BrowserInfo{Session: "bs_x", Action: "click", URL: "http://bank.test/search?q=" + typed, Origin: "http://bank.test",
			Result: "previewed", NewOrigin: "http://" + strings.ToLower(typed) + ".evil.test",
			Detail: `click at (10, 20) — the control is labelled "Pay ` + typed + `"`}}
	b, _ := json.Marshal(old)
	// As an earlier version stored it (whole).
	if _, err := l.db.Exec(`INSERT INTO events (run_id, seq, type, at, data) VALUES (?,?,?,?,?)`, run.ID, 2, string(old.Type), 1, string(b)); err != nil {
		t.Fatal(err)
	}
	l.mu.Lock()
	l.live[run.ID].run.LastSeq = 2
	l.mu.Unlock()
	l.Finish(run.ID, StatusDone)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	l2, err := Open(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer l2.Close()
	sub, err := l2.Subscribe(run.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range sub.Replay {
		if e.Type != agentevents.BrowserStep {
			continue
		}
		if e.Text != "" {
			t.Errorf("the title wasn't withheld at open: %q", e.Text)
		}
		got, _ := json.Marshal(e)
		if strings.Contains(string(got), typed) {
			t.Errorf("FINDING: after the scrub at open, a browser_step row stored by an earlier version still keeps page-built text "+
				"(typed text echoed into the URL query, the control's label and a hostname) in label, browser.url, browser.detail and "+
				"browser.new_origin: %s", got)
		}
	}
	if storeHolds(t, path, typed) {
		t.Logf("raw events.db files still hold the typed text after the scrub")
	}
}

// A row whose JSON spells a field name with an escape unmarshals into the
// field but doesn't match the scrub's LIKE patterns. Only Gubern's own
// json.Marshal writes rows (it never escapes keys), so this needs write
// access to events.db: informational, the test records the behaviour and
// passes.
func TestRR8_ScrubAtOpenEscapedKeyIsNotMatched(t *testing.T) {
	l, path := openLog(t, Options{})
	run, _, _, err := l.StartRun(context.Background(), "s1", "p1", "")
	if err != nil {
		t.Fatal(err)
	}
	const canary = "RR8ESCAPEDKEYCANARY"
	data := `{"type":"tool_end","run_id":"` + run.ID + `","seq":2,"\u006futput":"` + canary + `","at":1}`
	var probe agentevents.Event
	if err := json.Unmarshal([]byte(data), &probe); err != nil || probe.Output != canary {
		t.Fatalf("control: the escaped key doesn't decode into Output: %v %+v", err, probe)
	}
	if _, err := l.db.Exec(`INSERT INTO events (run_id, seq, type, at, data) VALUES (?,?,?,?,?)`, run.ID, 2, "tool_end", 1, data); err != nil {
		t.Fatal(err)
	}
	l.mu.Lock()
	l.live[run.ID].run.LastSeq = 2
	l.mu.Unlock()
	l.Finish(run.ID, StatusDone)
	_ = l.Close()
	l2, err := Open(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer l2.Close()
	sub, _ := l2.Subscribe(run.ID, 0)
	seen := false
	for _, e := range sub.Replay {
		if e.Type == "tool_end" {
			seen = true
			t.Logf("replayed tool_end after open: output=%q withheld=%+v", e.Output, e.Withheld)
		}
		if e.Output == canary {
			t.Logf("INFO: a row with an escaped key (\\u006futput) evades the scrub's LIKE patterns and replays its output (only reachable by writing events.db directly)")
		}
	}
	if !seen {
		t.Logf("the crafted row wasn't replayed")
	}
}
