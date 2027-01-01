package approvals

// E3 core security review (2026-11-27): single use and the person-only rule
// under concurrency, at the service (every decision path ends here).

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
)

// Confirm: an approved approval is consumed exactly once across Consume and
// Reuse racing from many goroutines.
func TestE3_Approvals_ConsumeAndReuseRaceIsSingleUse(t *testing.T) {
	s, _ := open(t, Options{})
	ctx := context.Background()
	a, err := s.Create(ctx, req("make deploy"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Decide(ctx, a.ID, Decision{Approve: true, ActionHash: a.ActionHash, Decider: api}); err != nil {
		t.Fatal(err)
	}
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var err error
			if i%2 == 0 {
				_, err = s.Consume(ctx, a.ID, "run-a")
			} else {
				_, err = s.Reuse(ctx, a.SessionID, a.ActionHash, "run-b")
			}
			if err == nil {
				wins.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if n := wins.Load(); n != 1 {
		t.Fatalf("FINDING: one approval was used %d times", n)
	}
}

// Confirm: decisions racing (approve vs reject, many deciders) leave one
// final state, and a second approve after it is refused.
func TestE3_Approvals_DecideRaceOneWinner(t *testing.T) {
	s, _ := open(t, Options{})
	ctx := context.Background()
	a, err := s.Create(ctx, req("rm -r build"))
	if err != nil {
		t.Fatal(err)
	}
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, err := s.Decide(ctx, a.ID, Decision{Approve: i%3 != 0, ActionHash: a.ActionHash, Decider: api}); err == nil {
				wins.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if n := wins.Load(); n != 1 {
		t.Fatalf("FINDING: %d decisions succeeded on one approval", n)
	}
	if _, err := s.Decide(ctx, a.ID, Decision{Approve: true, Decider: api}); !errors.Is(err, ErrNotPending) {
		t.Fatalf("decide after final = %v", err)
	}
}

// Confirm: the automatic channel can't decide (or later consume) a
// person-only approval, whether it was flagged at creation or not, and a
// mismatched action hash never decides.
func TestE3_Approvals_AutoNeverDecidesPersonOnly(t *testing.T) {
	s, _ := open(t, Options{})
	ctx := context.Background()
	auto := Decider{PrincipalID: "owner", Channel: AutomaticChannel}
	for _, tool := range []string{"delete_file", "git_push", "browser_type", "browse", "mcp_github__create_issue", "mcp__x__y", "devops_restart_service", "skill_install", "config_change", "restore_checkpoint", "ollama_pull"} {
		a, err := s.Create(ctx, CreateRequest{SessionID: "s1", Risk: "HIGH", Action: Action{Tool: tool, Params: map[string]any{"x": 1}}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Decide(ctx, a.ID, Decision{Approve: true, ActionHash: a.ActionHash, Decider: auto}); !errors.Is(err, ErrForbidden) {
			t.Errorf("FINDING: auto-approve decided %s: %v", tool, err)
		}
	}
	a, _ := s.Create(ctx, CreateRequest{SessionID: "s1", Risk: "LOW", HumanRequired: true, Action: Action{Tool: "write_file", Params: map[string]any{"path": "a"}}})
	if _, err := s.Decide(ctx, a.ID, Decision{Approve: true, Decider: auto}); !errors.Is(err, ErrForbidden) {
		t.Errorf("FINDING: auto-approve decided a human_required write: %v", err)
	}
	b, _ := s.Create(ctx, req("ls"))
	if _, err := s.Decide(ctx, b.ID, Decision{Approve: true, ActionHash: HashAction(Action{Tool: "run_terminal", Params: map[string]any{"command": "rm -rf ~"}}), Decider: api}); !errors.Is(err, ErrActionMismatch) {
		t.Errorf("a different action's hash decided: %v", err)
	}
}

// F8, owner decision 2026-11-29: a generic shell command always needs a
// person. Auto-approve (D-AUTO1) never decides one, whatever the tool is
// called (an approval carrying a command fails closed), a person still
// can, and a row an earlier version let the automatic channel decide is
// never consumable, by id or by reuse. On Windows the default Job Object
// doesn't fence the file system, so without this an auto-approved command
// could change Gubern's protected files (D18) with no person involved.
func TestE3_Approvals_AutoDecidesShellCommands(t *testing.T) {
	s, _ := open(t, Options{})
	ctx := context.Background()
	auto := Decider{PrincipalID: "owner", Channel: AutomaticChannel}
	evil := `copy /y evil.cue "%APPDATA%\gubern\gubern.cue"`
	for _, act := range []Action{
		{Tool: "run_terminal", Params: map[string]any{"command": evil}},
		{Tool: "run_command", Params: map[string]any{"command": evil}},
		{Tool: "shell", Params: map[string]any{"command": evil}},
		// Forge builds run scripts the model wrote.
		{Tool: "build_app", Params: map[string]any{"request": "an app"}},
		// An unknown tool that carries a command fails closed.
		{Tool: "brand_new_tool", Params: map[string]any{"x": 1}, Command: evil},
	} {
		a, err := s.Create(ctx, CreateRequest{SessionID: "s1", Risk: "HIGH RISK", Action: act})
		if err != nil {
			t.Fatal(err)
		}
		if !a.HumanRequired {
			t.Errorf("%s: created without human_required", act.Tool)
		}
		if _, err := s.Decide(ctx, a.ID, Decision{Approve: true, ActionHash: a.ActionHash, Decider: auto}); !errors.Is(err, ErrHumanRequired) {
			t.Errorf("FINDING: auto-approve decided %s: %v", act.Tool, err)
		}
		// A person still decides it.
		if d, err := s.Decide(ctx, a.ID, Decision{Approve: true, ActionHash: a.ActionHash, Decider: api}); err != nil || d.Status != Approved {
			t.Errorf("%s: a person couldn't approve: %v", act.Tool, err)
		}
	}

	// A typed tool with no command is unchanged: auto-approve may decide it.
	w, _ := s.Create(ctx, CreateRequest{SessionID: "s1", Risk: "MEDIUM", Action: Action{Tool: "write_file", Params: map[string]any{"path": "a"}}})
	if w.HumanRequired {
		t.Error("write_file became person-only")
	}
	if _, err := s.Decide(ctx, w.ID, Decision{Approve: true, ActionHash: w.ActionHash, Decider: auto}); err != nil {
		t.Errorf("auto-approve could no longer decide write_file: %v", err)
	}

	// Defence in depth: rows stored as auto-decided (by an earlier version)
	// are never consumed, by id or by action-hash reuse.
	for _, act := range []Action{
		{Tool: "run_terminal", Params: map[string]any{"command": "whoami"}},
		{Tool: "odd_tool", Params: map[string]any{"y": 2}, Command: "whoami"},
	} {
		a, err := s.Create(ctx, CreateRequest{SessionID: "s2", Risk: "HIGH", Action: act})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE approvals SET status = 'approved', decided_via = ?, decided_by = 'owner', human_required = 0 WHERE id = ?`, AutomaticChannel, a.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Consume(ctx, a.ID, "run-1"); err == nil {
			t.Errorf("%s: an auto-decided shell approval was consumed by id", act.Tool)
		}
		if _, err := s.Reuse(ctx, "s2", a.ActionHash, "run-2"); err == nil {
			t.Errorf("%s: an auto-decided shell approval was reused", act.Tool)
		}
	}
}
