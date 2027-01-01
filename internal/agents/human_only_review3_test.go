package agents

import (
	"context"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/llm"
)

// Third re-review, BR-H3: a connector's browser tool that doesn't ask. In
// non-release builds connectors.agentTool runs a tool set to "allow"
// directly from Execute (internal/connectors/tool.go:53), so the loop never
// sees an ApprovalError; humanOnly() is only consulted for preparers and
// after an ApprovalError (loop.go:498, :551). This models that tool.
type rr3AllowConnector struct{ ran int }

func (*rr3AllowConnector) Name() string        { return "mcp__playwright__browser_navigate" }
func (*rr3AllowConnector) Description() string { return "navigate" }
func (*rr3AllowConnector) Spec() ToolSpec {
	return ToolSpec{Name: "mcp__playwright__browser_navigate", Description: "navigate", Risk: RiskExec, SideEffect: true,
		Parameters: obj([]string{"url"}, map[string]any{"url": str("u")})}
}
func (c *rr3AllowConnector) Execute(context.Context, map[string]any) (any, error) {
	c.ran++ // tool policy "allow": runs without asking
	return "navigated", nil
}
func (c *rr3AllowConnector) ExecuteApproved(context.Context, map[string]any) (any, error) {
	c.ran++
	return "navigated", nil
}

func TestRR3_H3_AllowPolicyConnectorBrowserTool(t *testing.T) {
	for _, level := range []string{"L2", "L3"} {
		t.Run(level, func(t *testing.T) {
			reg := NewToolRegistry()
			tool := &rr3AllowConnector{}
			_ = reg.Register(tool)
			m := &scriptedModel{replies: []llm.ToolChatResult{call("c1", tool.Name(), map[string]any{"url": "https://bank.example/"}), {Text: "done"}}}
			var ctx context.Context
			if level == "L3" {
				ctx = grantCtx(level, l3Grant(tool.Name()), &checker{})
			} else {
				ctx = agentevents.WithMode(agentevents.WithLevel(context.Background(), level), "operate")
			}
			asked := 0
			RunLoop(ctx, LoopConfig{Model: m, Tools: reg, Session: "s",
				Approval: func(context.Context, ApprovalRequest) bool { asked++; return false }}, "go")
			t.Logf("%s: ran=%d asked=%d", level, tool.ran, asked)
			if tool.ran > 0 && asked == 0 {
				t.Logf("FINDING (BR-H3, non-release builds): %s ran with no approval at %s (connector tool policy \"allow\")", tool.Name(), level)
			}
		})
	}
}
