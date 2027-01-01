package approvals

import (
	"context"
	"errors"
	"testing"
)

// Browser interactions are human-only whatever the caller asks (BR-H3):
// created as HumanRequired, and the automatic channel can't decide them.
func TestHumanOnlyTools(t *testing.T) {
	svc, _ := open(t, Options{})
	ctx := context.Background()
	for _, tool := range []string{"browser_open", "browser_click", "browser_type", "browse"} {
		a, err := svc.Create(ctx, CreateRequest{SessionID: "s", Risk: "MEDIUM RISK", HumanRequired: false,
			Action: Action{Tool: tool, Params: map[string]any{"x": tool}}})
		if err != nil {
			t.Fatal(err)
		}
		if !a.HumanRequired {
			t.Fatalf("%s created without HumanRequired", tool)
		}
		if _, err := svc.Decide(ctx, a.ID, Decision{Approve: true, Decider: Decider{PrincipalID: "owner", Channel: AutomaticChannel}}); !errors.Is(err, ErrHumanRequired) {
			t.Fatalf("%s decided automatically: %v", tool, err)
		}
		if _, err := svc.Decide(ctx, a.ID, Decision{Approve: true, Decider: Decider{PrincipalID: "owner", Channel: "dashboard"}}); err != nil {
			t.Fatalf("%s: a person couldn't decide: %v", tool, err)
		}
	}
	// Non-browser tools keep their own setting.
	a, _ := svc.Create(ctx, CreateRequest{SessionID: "s", Risk: "LOW RISK", Action: Action{Tool: "write_file", Params: map[string]any{"p": "x"}}})
	if a.HumanRequired || HumanOnlyTool("browser") || HumanOnlyTool("mybrowser_x") {
		t.Fatal("human-only applied to something that isn't a browser tool")
	}
}

// An approval of a browser tool decided by the automatic channel (one stored
// before Decide refused that) is never consumed or reused.
func TestHumanOnly_LegacyAutoDecisionNotConsumable(t *testing.T) {
	svc, _ := open(t, Options{})
	ctx := context.Background()
	mk := func(tool, via string) Approval {
		a, err := svc.Create(ctx, CreateRequest{SessionID: "s", Risk: "MEDIUM RISK",
			Action: Action{Tool: tool, Params: map[string]any{"via": via}}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Decide(ctx, a.ID, Decision{Approve: true, Decider: Decider{PrincipalID: "owner", Channel: "dashboard"}}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.db.Exec(`UPDATE approvals SET decided_via = ? WHERE id = ?`, via, a.ID); err != nil {
			t.Fatal(err)
		}
		return a
	}
	for _, tool := range []string{"browser_click", "browse"} {
		a := mk(tool, AutomaticChannel)
		if _, err := svc.Consume(ctx, a.ID, "run-1"); !errors.Is(err, ErrNotConsumable) {
			t.Fatalf("%s: an automatically decided approval was consumed: %v", tool, err)
		}
		if _, err := svc.Reuse(ctx, "s", a.ActionHash, "run-2"); !errors.Is(err, ErrNotConsumable) {
			t.Fatalf("%s: an automatically decided approval was reused: %v", tool, err)
		}
	}
	// A person's decision, and other tools' automatic decisions, still work.
	if _, err := svc.Consume(ctx, mk("browser_click", "dashboard").ID, "run-3"); err != nil {
		t.Fatalf("a person's approval wasn't consumable: %v", err)
	}
	if _, err := svc.Consume(ctx, mk("write_file", AutomaticChannel).ID, "run-4"); err != nil {
		t.Fatalf("another tool's automatic approval wasn't consumable: %v", err)
	}
}

// Every connector (MCP) tool is human-only, whatever its name (owner
// decision 2026-11-15, doc 38 §13.5); Gubern's other tools keep their own
// setting.
func TestHumanOnly_ConnectorBrowserTools(t *testing.T) {
	for _, tool := range []string{"mcp__playwright__browser_click", "mcp__puppeteer__click", "mcp_chrome_devtools__click",
		"mcp__x__browser_navigate", "mcp__automation__fill_form", "mcp__github__create_issue", "mcp__slack__send", "mcp__x__anything"} {
		if !HumanOnlyTool(tool) {
			t.Errorf("%s isn't human-only", tool)
		}
	}
	for _, tool := range []string{"write_file", "run_terminal", "research", "browserish", "mcp"} {
		if HumanOnlyTool(tool) {
			t.Errorf("%s is human-only", tool)
		}
	}
	svc, _ := open(t, Options{})
	ctx := context.Background()
	a, err := svc.Create(ctx, CreateRequest{SessionID: "s", Risk: "MEDIUM RISK", Action: Action{Tool: "mcp__playwright__browser_click", Params: map[string]any{"ref": "e1"}}})
	if err != nil || !a.HumanRequired {
		t.Fatalf("created without HumanRequired: %v", err)
	}
	if _, err := svc.Decide(ctx, a.ID, Decision{Approve: true, Decider: Decider{PrincipalID: "owner", Channel: AutomaticChannel}}); !errors.Is(err, ErrHumanRequired) {
		t.Fatalf("decided automatically: %v", err)
	}
}
