package approvals

// Re-review 8 (independent): the approvals store after settlement.

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// Connector (MCP) tools are human-only because "a name can't tell a browser
// driver from anything else" (doc 38 §13.5). Their card shows the call's
// arguments (connectors.preview), so a browser-driving connector's typed
// value is on it; the card is never withheld after settlement.
func TestRR8_ConnectorCardKeptAfterSettlement(t *testing.T) {
	s, path := open(t, Options{})
	const typed = "RR8-mcp-typed-otp-771204"
	a, err := s.Create(context.Background(), CreateRequest{SessionID: "s1", Risk: "HIGH RISK", Action: Action{
		Tool:        "mcp_playwright_browser_type",
		Params:      map[string]any{"connector": "playwright", "tool": "browser_type", "arguments": map[string]any{"element": "Code", "text": typed}},
		Description: "call browser_type on MCP connector playwright",
		Preview:     "Connector: playwright\nTool: browser_type\nArguments: {\"element\":\"Code\",\"text\":\"" + typed + "\"}",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !a.HumanRequired {
		t.Fatalf("control: a connector approval isn't human-only")
	}
	if _, err := s.Decide(context.Background(), a.ID, Decision{Approve: true, ActionHash: a.ActionHash, Decider: api}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(a.ID)
	if strings.Contains(got.Preview, typed) || fileHolds(t, path, typed) {
		t.Errorf("FINDING: (Low, scope) a settled connector (MCP) approval keeps its card with the typed value (preview %q; in the file: %v). "+
			"Connector tools are treated as possible browser drivers for human-only decisions, but not for withholding.",
			got.Preview, fileHolds(t, path, typed))
	}
}

// Withholding must not loosen the binding: after settlement and a restart,
// reuse by hash takes only the approval for exactly that action, consume
// by id works once, and a different action's hash takes nothing.
func TestRR8_WithheldBindingSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "approvals.db")
	s, _, err := Open(path, Options{Authorizer: allowAll})
	if err != nil {
		t.Fatal(err)
	}
	mk := func(text string) CreateRequest {
		return CreateRequest{SessionID: "s1", Risk: "exec", RecordDescription: "type 6 characters into the field on https://bank.test (action ba_x)",
			Action: Action{Tool: "browser_type", Params: map[string]any{"bound": `{"text":"` + text + `"}`},
				Description: `type "` + text + `" into the focused field on https://bank.test`, Preview: "Exact text: " + text}}
	}
	ra, rb := mk("111111"), mk("222222")
	a, err := s.Create(context.Background(), ra)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Create(context.Background(), rb)
	if err != nil {
		t.Fatal(err)
	}
	// Same record description: after withholding, the two rows look alike
	// except for their hashes.
	for _, x := range []Approval{a, b} {
		if _, err := s.Decide(context.Background(), x.ID, Decision{Approve: true, ActionHash: x.ActionHash, Decider: api}); err != nil {
			t.Fatal(err)
		}
	}
	_ = s.Close()
	s, _, err = Open(path, Options{Authorizer: allowAll})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ga, _ := s.Get(a.ID)
	gb, _ := s.Get(b.ID)
	if ga.Description != gb.Description || strings.Contains(ga.Preview+gb.Preview, "111111") || strings.Contains(ga.Preview+gb.Preview, "222222") {
		t.Fatalf("control: not withheld: %+v %+v", ga, gb)
	}
	if HashAction(rb.Action) != b.ActionHash {
		t.Fatalf("hash mismatch")
	}
	// A third action (never approved) takes nothing.
	if _, err := s.Reuse(context.Background(), "s1", HashAction(mk("333333").Action), "run-x"); err == nil {
		t.Errorf("FINDING: reuse took an approval for an action nobody approved")
	}
	got, err := s.Reuse(context.Background(), "s1", HashAction(rb.Action), "run-2")
	if err != nil || got.ID != b.ID {
		t.Errorf("FINDING: reuse by hash after withholding and a restart took %q (want %q): %v", got.ID, b.ID, err)
	}
	if _, err := s.Reuse(context.Background(), "s1", HashAction(rb.Action), "run-3"); err == nil {
		t.Errorf("FINDING: the same approval was reused twice")
	}
	if c, err := s.Consume(context.Background(), a.ID, "run-1"); err != nil || c.ID != a.ID {
		t.Errorf("consume after withholding failed: %v", err)
	}
	if _, err := s.Consume(context.Background(), a.ID, "run-9"); err == nil {
		t.Errorf("FINDING: a withheld approval was consumed twice")
	}
	// The decision still names the exact action: the stored hash is the
	// hash of what was shown, not of the record description.
	if ga.ActionHash != HashAction(ra.Action) {
		t.Errorf("FINDING: the stored hash no longer matches the approved action")
	}
}

// A pending card must stay whole through every path that withholds (Open,
// Restore), so a person never approves blind.
func TestRR8_PendingCardSurvivesOpenAndRestore(t *testing.T) {
	s, path := open(t, Options{Clustered: false})
	a, err := s.Create(context.Background(), browserReq())
	if err != nil {
		t.Fatal(err)
	}
	var snap bytes.Buffer
	if err := s.Snapshot(&snap); err != nil {
		t.Fatal(err)
	}
	if err := s.Restore(bytes.NewReader(snap.Bytes())); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(a.ID)
	if got.Status != Pending || !strings.Contains(got.Preview, typedCanary) || got.Description != browserReq().Action.Description {
		t.Errorf("FINDING: a pending card was changed by Restore; the person would decide on %+v", got)
	}
	_ = path
}
