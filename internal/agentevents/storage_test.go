package agentevents

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

// Owner decision 2026-11-17 (doc 38 §13.14): stored events keep what
// happened, not what the agent saw or typed.
func TestForStorage_ObservedContentIsWithheld(t *testing.T) {
	page := strings.Repeat("private page text ", 10)
	ev := Event{Type: ToolEnd, Tool: "read_file", Label: "read_file notes.txt", Status: "ok", Output: page, StepID: "s1", At: 7}
	st, keep := ForStorage(ev)
	if !keep || st.Output != "" || st.Label != ev.Label || st.Status != "ok" || st.StepID != "s1" || st.At != 7 {
		t.Fatalf("stored %+v", st)
	}
	sum := sha256.Sum256([]byte(page))
	if len(st.Withheld) != 1 || st.Withheld[0].Field != "output" || st.Withheld[0].Bytes != len(page) || st.Withheld[0].SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("withheld %+v", st.Withheld)
	}
	if ev.Output != page {
		t.Fatal("ForStorage changed the live event")
	}

	// Short content: size only, no hash (a hash of a code can be guessed back).
	st, _ = ForStorage(Event{Type: ToolEnd, Output: "482913"})
	if st.Withheld[0].SHA256 != "" || st.Withheld[0].Bytes != 6 {
		t.Fatalf("short output %+v", st.Withheld)
	}

	// Live terminal chunks keep their place (sequence numbers) and size only.
	st, keep = ForStorage(Event{Type: ToolOutput, StepID: "s1", Text: strings.Repeat("secret build log ", 10)})
	if !keep || st.Text != "" || st.StepID != "s1" || len(st.Withheld) != 1 || st.Withheld[0].SHA256 != "" {
		t.Fatalf("tool_output stored as %+v", st)
	}

	// Browser steps: no screenshot, title or note.
	st, _ = ForStorage(Event{Type: BrowserStep, Label: "https://a.test/…#ab12", Text: "Inbox (3) – private", Image: "data:image/jpeg;base64," + strings.Repeat("A", 100), Output: "hosts: a.test", Browser: &BrowserInfo{Action: "click", Result: "executed"}})
	if st.Text != "" || st.Image != "" || st.Output != "" || st.Browser == nil || st.Browser.Result != "executed" || len(st.Withheld) != 3 {
		t.Fatalf("browser step %+v", st)
	}

	// The agent's own words are kept (they are what it did, not what it saw).
	for _, typ := range []Type{Text, PlanProposed, RunOutcome} {
		if st, _ := ForStorage(Event{Type: typ, Text: "I will open the report"}); st.Text == "" || st.Withheld != nil {
			t.Errorf("%s: %+v", typ, st)
		}
	}
}

func TestForStorage_ApprovalCards(t *testing.T) {
	typed := "hunter2-otp-551"
	// A browser card shows the typed value and page labels: the record keeps
	// the record description and the action hash, never the card.
	card := Pending{ActionID: "a1", ActionHash: "h1", Tool: "browser_type", Risk: "exec",
		Description: `type "` + typed + `" into the focused field on https://bank.test`,
		Preview:     "Field: Code\nText: " + typed, RecordDescription: "type 15 characters into the field on https://bank.test (action ba_1)"}
	st, _ := ForStorage(Event{Type: ApprovalRequired, Tool: "browser_type", Approval: &card})
	b, _ := json.Marshal(st)
	if strings.Contains(string(b), typed) || strings.Contains(string(b), "Field: Code") {
		t.Fatalf("the stored card holds its text: %s", b)
	}
	if st.Approval.ActionHash != "h1" || st.Approval.Description != card.RecordDescription || st.Approval.Tool != "browser_type" {
		t.Fatalf("stored card %+v", st.Approval)
	}
	for _, w := range st.Withheld {
		if w.SHA256 != "" {
			t.Errorf("a card field kept a hash (a short typed value could be guessed back): %+v", w)
		}
	}
	if card.Preview == "" || !strings.Contains(card.Description, typed) {
		t.Fatal("ForStorage changed the live card")
	}

	// A browser card without a record description still withholds.
	st, _ = ForStorage(Event{Type: ApprovalDecided, Approval: &Pending{Tool: "browser_click", Description: "click Pay Alice", Preview: "Target: Pay Alice"}})
	if st.Approval.Description != "browser_click (details withheld from the record)" || st.Approval.Preview != "" {
		t.Fatalf("%+v", st.Approval)
	}

	// Other tools' cards are the action the agent proposed (a command, a
	// diff): kept.
	diff := Pending{Tool: "write_file", Description: "write notes.txt", Preview: "+hello"}
	st, _ = ForStorage(Event{Type: ApprovalRequired, Approval: &diff})
	if st.Approval.Preview != "+hello" || st.Approval.Description != "write notes.txt" || st.Withheld != nil {
		t.Fatalf("%+v", st.Approval)
	}
}
