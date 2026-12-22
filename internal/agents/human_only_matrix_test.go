package agents

import (
	"context"
	"fmt"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/llm"
)

// The BR-H3 matrix: no human-only tool (browser interactions) ever runs on
// an approval that wasn't a person's. The approver below models the
// production approval service: auto-approve may decide only requests that
// aren't human-required. Tools deliberately "forget" HumanRequired in their
// own requests, so the loop's enforcement is what's tested.

type hoPreparer struct{ ran int }

func (*hoPreparer) Name() string        { return "browser_click" }
func (*hoPreparer) Description() string { return "click" }
func (*hoPreparer) Spec() ToolSpec {
	return ToolSpec{Name: "browser_click", Description: "click", Risk: RiskExec, SideEffect: true, HumanOnly: true,
		Parameters: obj([]string{"x"}, map[string]any{"x": str("x")})}
}
func (p *hoPreparer) req(params map[string]any) ApprovalRequest {
	return ApprovalRequest{Tool: "browser_click", Description: "click", Params: map[string]any{"x": params["x"], "bound": "b"}, RiskLevel: RiskMedium}
}
func (p *hoPreparer) Execute(_ context.Context, params map[string]any) (any, error) {
	return nil, &ApprovalError{Request: p.req(params)}
}
func (p *hoPreparer) PrepareApproval(_ context.Context, params map[string]any) (ApprovalRequest, error) {
	return p.req(params), nil
}
func (p *hoPreparer) ExecuteApproved(context.Context, map[string]any) (any, error) {
	p.ran++
	return "ok", nil
}

type hoGated struct{ ran int }

func (*hoGated) Name() string        { return "browse" }
func (*hoGated) Description() string { return "browse" }
func (*hoGated) Spec() ToolSpec {
	return ToolSpec{Name: "browse", Description: "browse", Risk: RiskExec, SideEffect: true, HumanOnly: true,
		Parameters: obj([]string{"url"}, map[string]any{"url": str("u")})}
}
func (*hoGated) Execute(_ context.Context, params map[string]any) (any, error) {
	return nil, &ApprovalError{Request: ApprovalRequest{Tool: "browse", Description: "open", Params: params}}
}
func (g *hoGated) ExecuteApproved(context.Context, map[string]any) (any, error) {
	g.ran++
	return "page text", nil
}

// hoConnector is a connector's browser tool: its spec doesn't say
// HumanOnly; the name rule (approvals.HumanOnlyTool) must still apply.
type hoConnector struct{ ran int }

func (*hoConnector) Name() string        { return "mcp__playwright__browser_click" }
func (*hoConnector) Description() string { return "click" }
func (*hoConnector) Spec() ToolSpec {
	return ToolSpec{Name: "mcp__playwright__browser_click", Description: "click", Risk: RiskExec, SideEffect: true,
		Parameters: obj([]string{"ref"}, map[string]any{"ref": str("r")})}
}
func (*hoConnector) Execute(_ context.Context, params map[string]any) (any, error) {
	return nil, &ApprovalError{Request: ApprovalRequest{Tool: "mcp__playwright__browser_click", Description: "click", Params: params}}
}
func (c *hoConnector) ExecuteApproved(context.Context, map[string]any) (any, error) {
	c.ran++
	return "ok", nil
}

// hoAnyConnector is any connector tool (not a browser), here one that
// would run straight from Execute (the old "allow" waiver): every
// connector tool is human-only (owner decision 2026-11-15), so the loop
// asks a person before it runs, at every level and on every path.
type hoAnyConnector struct{ ran int }

func (*hoAnyConnector) Name() string        { return "mcp__github__create_issue" }
func (*hoAnyConnector) Description() string { return "create issue" }
func (*hoAnyConnector) Spec() ToolSpec {
	return ToolSpec{Name: "mcp__github__create_issue", Description: "create issue", Risk: RiskExec, SideEffect: true,
		Parameters: obj([]string{"title"}, map[string]any{"title": str("t")})}
}
func (c *hoAnyConnector) Execute(context.Context, map[string]any) (any, error) {
	c.ran++
	return "created", nil
}
func (c *hoAnyConnector) ExecuteApproved(context.Context, map[string]any) (any, error) {
	c.ran++
	return "created", nil
}

func TestHumanOnlyMatrix(t *testing.T) {
	levels := []string{"L0", "L1", "L2", "L3", "L4"}
	contexts := map[string]func(context.Context) context.Context{
		"normal": func(c context.Context) context.Context { return c },
		"child": func(c context.Context) context.Context {
			return agentevents.WithChildRun(c, agentevents.ChildRun{ID: "c1", ParentID: "p1", Depth: 1})
		},
		"resumed": func(c context.Context) context.Context { return agentevents.WithResume(c, "old-run") },
		"team":    func(c context.Context) context.Context { return agentevents.WithRunID(c, "team-role-tester") },
	}
	cases := 0
	for _, level := range levels {
		for cname, cf := range contexts {
			for _, tool := range []string{"browser_click", "browse", "mcp__playwright__browser_click", "mcp__github__create_issue"} {
				for _, auto := range []bool{true, false} {
					name := fmt.Sprintf("%s/%s/%s/auto=%v", level, cname, tool, auto)
					t.Run(name, func(t *testing.T) {
						cases++
						reg := NewToolRegistry()
						p, g, mc, ac := &hoPreparer{}, &hoGated{}, &hoConnector{}, &hoAnyConnector{}
						_ = reg.Register(p)
						_ = reg.Register(g)
						_ = reg.Register(mc)
						_ = reg.Register(ac)
						args := map[string]any{"x": "1"}
						switch tool {
						case "browse":
							args = map[string]any{"url": "https://example.com"}
						case "mcp__playwright__browser_click":
							args = map[string]any{"ref": "e1"}
						case "mcp__github__create_issue":
							args = map[string]any{"title": "x"}
						}
						// first and subsequent action of the same tool
						m := &scriptedModel{replies: []llm.ToolChatResult{call("c1", tool, args), call("c2", tool, args), {Text: "done"}}}
						var ctx context.Context
						if level == "L3" || level == "L4" {
							ctx = grantCtx(level, l3Grant(tool), &checker{})
						} else {
							ctx = agentevents.WithLevel(context.Background(), level)
							if mode, err := agentevents.ModeForLevel(level); err == nil {
								ctx = agentevents.WithMode(ctx, mode)
							}
						}
						ctx = cf(ctx)
						asked, humanOnly, personApproved := 0, 0, 0
						RunLoop(ctx, LoopConfig{Model: m, Tools: reg, Session: "s",
							Approval: func(_ context.Context, r ApprovalRequest) bool {
								asked++
								if r.HumanRequired {
									humanOnly++
								}
								if auto {
									return !r.HumanRequired // auto-approve: only what isn't human-only
								}
								personApproved++
								return true // a person approves
							}}, "go")
						ran := p.ran + g.ran + mc.ran + ac.ran
						if humanOnly != asked {
							t.Fatalf("asked %d, human-only %d: a browser approval was answerable by auto-approve", asked, humanOnly)
						}
						if auto && ran != 0 {
							t.Fatalf("ran %d times with auto-approve only", ran)
						}
						if !auto && ran > personApproved {
							t.Fatalf("ran %d times on %d person approvals", ran, personApproved)
						}
						if (level == "L0" || level == "L1") && ran != 0 {
							t.Fatalf("%s ran a browser interaction", level)
						}
					})
				}
			}
		}
	}
	if cases != 5*4*4*2 {
		t.Fatalf("matrix incomplete: %d", cases)
	}
}
