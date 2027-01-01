package approvals

// Second E3 core security review (2026-11-27): the person-only rule for
// ask-always actions at the service, where every decision path ends.

import (
	"context"
	"testing"
)

// Security rule: "Destructive and outward actions always ask: delete_file,
// git push, publishing, sending, installs, network widening ... and applies
// at every autonomy level", and auto-approve skips the human, never the
// guardrails. The per-run network widening approval (agents/run_network.go,
// tool "network_access": "let this run's commands reach the network") is
// created without HumanRequired and is not in AskAlwaysTool, so the owner's
// auto-approve decides it. (exe_upgrade is also absent from AskAlwaysTool,
// but its only creator sets HumanRequired: covered.)
func TestE3R2_Approvals_AutoDecidesNetworkWidening(t *testing.T) {
	s, _ := open(t, Options{})
	ctx := context.Background()
	auto := Decider{PrincipalID: "owner", Channel: AutomaticChannel}
	var decided []string
	for _, tool := range []string{"network_access"} {
		a, err := s.Create(ctx, CreateRequest{SessionID: "s-" + tool, Risk: "HIGH RISK", Action: Action{
			Tool: tool, Params: map[string]any{"network": "on"}, Description: "let this run's commands reach the network",
		}})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := s.Decide(ctx, a.ID, Decision{Approve: true, ActionHash: a.ActionHash, Decider: auto}); err == nil && got.Status == Approved {
			decided = append(decided, tool)
		}
	}
	if len(decided) > 0 {
		t.Errorf("FINDING: auto-approve decided %v; network widening is ask_always but "+
			"network_access is neither HumanRequired at creation nor in AskAlwaysTool", decided)
	}
}

// Confirm: every ask-always and human-only tool the codebase creates
// approvals for is refused to auto-approve, including the flag-less row a
// replica or an older build stored.
func TestE3R2_Approvals_AskAlwaysToolsRefuseAuto(t *testing.T) {
	s, _ := open(t, Options{})
	ctx := context.Background()
	auto := Decider{PrincipalID: "owner", Channel: AutomaticChannel}
	for _, tool := range []string{"git_push", "skill_install", "ollama_pull", "ollama_remove", "config_change",
		"restore_checkpoint", "delete_file", "devops", "devops_command", "mcp_enable", "mcp_x_send", "browse", "browser_click"} {
		a, err := s.Create(ctx, CreateRequest{SessionID: "s-" + tool, Risk: "HIGH RISK", Action: Action{Tool: tool, Params: map[string]any{"x": 1}}})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := s.Decide(ctx, a.ID, Decision{Approve: true, ActionHash: a.ActionHash, Decider: auto}); err == nil && got.Status == Approved {
			t.Errorf("FINDING: auto-approve decided the ask-always/human-only tool %q", tool)
		}
	}
}
