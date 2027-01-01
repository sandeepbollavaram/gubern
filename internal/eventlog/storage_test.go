package eventlog

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
)

// storeHolds reports whether the database files at path (with its
// write-ahead log) contain needle.
func storeHolds(t *testing.T, path, needle string) bool {
	t.Helper()
	for _, p := range []string{path, path + "-wal"} {
		b, err := os.ReadFile(p)
		if err == nil && strings.Contains(string(b), needle) {
			return true
		}
	}
	return false
}

// Owner decision 2026-11-17 (doc 38 §13.14): live viewers get the whole
// event; the store never receives observed content.
func TestStorage_LiveWholeStoredWithheld(t *testing.T) {
	l, path := openLog(t, Options{})
	run, _, _, err := l.StartRun(context.Background(), "s1", "p1", "")
	if err != nil {
		t.Fatal(err)
	}
	sub, err := l.Subscribe(run.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	page := "PAGECANARY " + strings.Repeat("account statement line ", 8)
	_, _ = l.Append(run.ID, agentevents.Event{Type: agentevents.ToolStart, StepID: "s", Tool: "read_file", Label: "read_file notes.txt"})
	_, _ = l.Append(run.ID, agentevents.Event{Type: agentevents.ToolOutput, StepID: "s", Text: "TERMCANARY"})
	_, _ = l.Append(run.ID, agentevents.Event{Type: agentevents.ToolEnd, StepID: "s", Tool: "read_file", Status: "ok", Output: page})
	got := []agentevents.Event{<-sub.Live, <-sub.Live, <-sub.Live}
	if got[1].Text != "TERMCANARY" || got[2].Output != page {
		t.Fatalf("a live viewer didn't get the whole event: %+v", got)
	}
	l.Finish(run.ID, StatusDone)
	replay, err := l.Subscribe(run.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var end *agentevents.Event
	for i, e := range replay.Replay {
		if e.Type == agentevents.ToolOutput && (e.Text != "" || len(e.Withheld) != 1) {
			t.Errorf("a terminal chunk was stored with content: %+v", e)
		}
		if e.Type == agentevents.ToolEnd {
			end = &replay.Replay[i]
		}
	}
	if end == nil || end.Output != "" || len(end.Withheld) != 1 || end.Withheld[0].SHA256 == "" || end.Seq != 4 { // run_started is 1
		t.Fatalf("stored tool_end %+v", end)
	}
	for _, needle := range []string{"PAGECANARY", "TERMCANARY"} {
		if storeHolds(t, path, needle) {
			t.Errorf("%s is in the store's files", needle)
		}
	}
}

// Events a previous version stored whole are scrubbed when the log opens,
// and the old page images go with them.
func TestStorage_EarlierRowsScrubbedOnOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.db")
	l, err := Open(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	run, _, _, err := l.StartRun(context.Background(), "s1", "p1", "")
	if err != nil {
		t.Fatal(err)
	}
	l.Finish(run.ID, StatusDone)
	old := []struct{ typ, data string }{
		{"tool_end", `{"type":"tool_end","tool":"read_file","status":"ok","output":"OLDCANARY file body","at":1}`},
		{"tool_output", `{"type":"tool_output","text":"OLDCANARY terminal","at":2}`},
		{"browser_step", `{"type":"browser_step","label":"https://a.test/","text":"OLDCANARY title","image":"data:image/jpeg;base64,QUJD","at":3}`},
		{"approval_required", `{"type":"approval_required","tool":"browser_type","approval":{"session_id":"s1","action_id":"a1","action_hash":"h","tool":"browser_type","risk":"exec","description":"type \"OLDCANARY\"","preview":"Text: OLDCANARY","created_at":"2026-11-01T00:00:00Z","expires_at":"2026-11-01T00:00:00Z"},"at":4}`},
		{"text", `{"type":"text","text":"the agent said hello","at":5}`},
	}
	for i, o := range old {
		if _, err := l.db.Exec(`INSERT INTO events (run_id, seq, type, at, data) VALUES (?,?,?,?,?)`, run.ID, 100+i, o.typ, i, o.data); err != nil {
			t.Fatal(err)
		}
	}
	_ = l.Close()
	if !storeHolds(t, path, "OLDCANARY") {
		t.Fatal("control failed: the old rows aren't in the files")
	}

	l, err = Open(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	var secure int
	if err := l.db.QueryRow(`PRAGMA secure_delete`).Scan(&secure); err != nil || secure != 1 {
		t.Fatalf("secure_delete is %d (%v)", secure, err)
	}
	sub, err := l.Subscribe(run.ID, 99)
	if err != nil {
		t.Fatal(err)
	}
	types := []string{}
	for _, e := range sub.Replay {
		types = append(types, string(e.Type))
		if e.Type == agentevents.ApprovalRequired && (e.Approval == nil || e.Approval.ActionHash != "h" || e.Approval.Preview != "") {
			t.Errorf("approval card %+v", e.Approval)
		}
	}
	if strings.Join(types, ",") != "tool_end,tool_output,browser_step,approval_required,text" {
		t.Errorf("rows after the scrub: %v", types)
	}
	if storeHolds(t, path, "OLDCANARY") {
		t.Error("old observed content survived the scrub in the store's files")
	}
	// Idempotent: a second open changes nothing.
	_ = l.Close()
	l, err = Open(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
}
