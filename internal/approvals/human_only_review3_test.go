package approvals

import (
	"context"
	"testing"
)

// Third re-review, BR-H3: the MCP name rule. HumanOnlyTool recognises a
// connector's browser tools only by words in the connector id or tool name;
// browser-automation MCP servers whose tools and connector id carry none of
// those words are decided by auto-approve.
func TestRR3_H3_MCPNameRule(t *testing.T) {
	svc, _ := open(t, Options{})
	ctx := context.Background()
	caught := []string{"mcp__playwright__browser_click", "mcp__puppeteer__puppeteer_click", "mcp__chrome-devtools__click",
		"mcp__x__BROWSER_NAVIGATE", "mcp__browser-use__act"}
	evasive := []string{
		"mcp__stagehand__stagehand_act",      // Browserbase Stagehand, connector named "stagehand"
		"mcp__devtools__navigate_page",       // Chrome DevTools MCP registered as "devtools"
		"mcp__web__click",                    // any automation server registered as "web"
		"mcp__pw__navigate",                  // Playwright MCP registered as "pw" (tools renamed by a wrapper)
		"mcp__steel__navigate",               // Steel
		"mcp__automation__fill_form",         // generic
		"mcp__agent-desktop__computer_click", // computer-use style browser driver
	}
	for _, tool := range caught {
		if !HumanOnlyTool(tool) {
			t.Errorf("%s: expected the name rule to catch it", tool)
		}
	}
	for _, tool := range evasive {
		a, err := svc.Create(ctx, CreateRequest{SessionID: "s", Risk: "HIGH RISK",
			Action: Action{Tool: tool, Params: map[string]any{"url": "https://bank.example/transfer"}}})
		if err != nil {
			t.Fatal(err)
		}
		_, err = svc.Decide(ctx, a.ID, Decision{Approve: true, ActionHash: a.ActionHash, Decider: Decider{PrincipalID: "owner", Channel: AutomaticChannel}})
		if err == nil {
			t.Logf("FINDING (BR-H3, name rule): %s (browser automation by function) was decided by the automatic channel", tool)
		}
	}
}
