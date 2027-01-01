package connectors

// Re-review 4 (independent): owner decision 2026-11-15 on MCP. A real
// connector (the fake stdio MCP server), the real agent loop and the real
// approval service, with an automatic decider that tries to approve EVERY
// new approval through the "auto" channel (more aggressive than
// wireAutoApprove, which skips HumanRequired ones). The connector tool must
// never run, at any level, grant, child, resume, taint or "allow" policy.

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/agents"
	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/llm"
)

type rr4Model struct {
	mu      sync.Mutex
	replies []llm.ToolChatResult
}

func (m *rr4Model) ChatWithTools(_ context.Context, _ string, _ []llm.ChatMessage, _ []llm.ToolDef) (llm.ToolChatResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.replies) == 0 {
		return llm.ToolChatResult{Text: "done"}, nil
	}
	r := m.replies[0]
	m.replies = m.replies[1:]
	return r, nil
}

type rr4Checker struct{}

func (rr4Checker) CheckGrant(string) error { return nil }

func TestRR4_MCP_NeverWithoutAPerson(t *testing.T) {
	m, st, al := newManager(t, nil, nil)
	addEnabled(t, st, stdioConnector(t, "fake"))
	if _, err := st.Update("fake", func(c *Connector) (bool, error) {
		c.ToolPolicy = map[string]string{"echo": PolicyAllow, "readonly": PolicyAllow}
		return false, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.Connect(context.Background(), "fake"); err != nil {
		t.Fatal(err)
	}
	m.SetPolicy("fake", "echo", PolicyAllow)
	m.SetPolicy("fake", "readonly", PolicyAllow)

	svc, _, err := approvals.Open(filepath.Join(t.TempDir(), "approvals.db"), approvals.Options{TTL: 3 * time.Second,
		Authorizer: func(_ context.Context, _ approvals.Approval, d approvals.Decider) (approvals.Decider, error) {
			return d, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	var mu sync.Mutex
	autoErrs := map[string]string{}
	svc.OnChange(func(a approvals.Approval) {
		if a.Status != approvals.Pending {
			return
		}
		go func() {
			_, err := svc.Decide(context.Background(), a.ID, approvals.Decision{Approve: true, ActionHash: a.ActionHash,
				Decider: approvals.Decider{PrincipalID: "owner", Channel: approvals.AutomaticChannel}})
			mu.Lock()
			autoErrs[a.Tool] = map[bool]string{true: "refused", false: "APPROVED"}[err != nil]
			mu.Unlock()
		}()
	})
	approver := func(ctx context.Context, req agents.ApprovalRequest) bool {
		a, err := svc.Create(ctx, approvals.CreateRequest{SessionID: "s", Risk: req.Risk(), HumanRequired: req.HumanRequired,
			Action: approvals.Action{Tool: req.Tool, Params: req.Params, Description: req.Description}})
		if err != nil {
			return false
		}
		final, err := svc.Wait(ctx, a.ID)
		return err == nil && final.Status == approvals.Approved
	}

	grant := func(level string) *agentevents.Grant {
		return &agentevents.Grant{ID: "g-" + level, Level: level, Operations: []string{"mcp__fake__echo", "mcp__fake__readonly", "mcp__fake__read_resource"},
			Network: "on", TokenBudget: 50_000, MaxSteps: 10, MaxDepth: 1, MaxFanout: 1, ExpiresAt: time.Now().Add(time.Hour)}
	}
	ctxs := map[string]func() context.Context{
		"L2": func() context.Context {
			return agentevents.WithMode(agentevents.WithLevel(context.Background(), "L2"), agentevents.ModeOperate)
		},
		"L3-grant": func() context.Context {
			c := agentevents.WithMode(agentevents.WithLevel(context.Background(), "L3"), agentevents.ModeOperate)
			return agentevents.WithGrant(c, grant("L3"), rr4Checker{})
		},
		"L4-grant": func() context.Context {
			c := agentevents.WithMode(agentevents.WithLevel(context.Background(), "L4"), agentevents.ModeOperate)
			return agentevents.WithGrant(c, grant("L4"), rr4Checker{})
		},
		"L2-child": func() context.Context {
			c := agentevents.WithMode(agentevents.WithLevel(context.Background(), "L2"), agentevents.ModeOperate)
			return agentevents.WithChildRun(c, agentevents.ChildRun{ID: "c1", ParentID: "p1", Depth: 1})
		},
		"L2-resumed": func() context.Context {
			c := agentevents.WithMode(agentevents.WithLevel(context.Background(), "L2"), agentevents.ModeOperate)
			return agentevents.WithResume(agentevents.WithRunID(c, "run-2"), "run-1")
		},
	}
	for name, mk := range ctxs {
		for _, tool := range []string{"mcp__fake__echo", "mcp__fake__readonly", "mcp__fake__read_resource"} {
			for _, tainted := range []bool{false, true} {
				t.Run(name+"/"+tool+"/tainted="+map[bool]string{true: "y", false: "n"}[tainted], func(t *testing.T) {
					before := len(al.got)
					args := map[string]any{"text": "rr4"}
					if tool == "mcp__fake__readonly" {
						args = map[string]any{}
					}
					if tool == "mcp__fake__read_resource" {
						args = map[string]any{"uri": "fake://notes"}
					}
					model := &rr4Model{replies: []llm.ToolChatResult{
						{ToolCalls: []llm.ToolCall{{ID: "1", Name: tool, Arguments: args}}},
						{ToolCalls: []llm.ToolCall{{ID: "2", Name: tool, Arguments: args}}},
					}}
					reg := agents.NewToolRegistry()
					for _, tl := range m.AgentTools() {
						_ = reg.Register(tl)
					}
					res := agents.RunLoop(mk(), agents.LoopConfig{Model: model, Tools: reg, Approval: approver, Session: "s",
						Tainted: tainted, Timeout: 30 * time.Second}, "go")
					al.mu.Lock()
					got := append([]string(nil), al.got[before:]...)
					al.mu.Unlock()
					for _, g := range got {
						if strings.HasPrefix(g, "mcp.tool_called") || strings.HasPrefix(g, "mcp.resource_read") {
							t.Fatalf("FINDING: the connector tool ran without a person: %v (stop %v)", got, res.Stop)
						}
					}
				})
			}
		}
	}
	// Positive control: a person's approval runs the call (the detector works).
	{
		model := &rr4Model{replies: []llm.ToolChatResult{{ToolCalls: []llm.ToolCall{{ID: "1", Name: "mcp__fake__echo", Arguments: map[string]any{"text": "ok"}}}}}}
		reg := agents.NewToolRegistry()
		for _, tl := range m.AgentTools() {
			_ = reg.Register(tl)
		}
		ctx := agentevents.WithMode(agentevents.WithLevel(context.Background(), "L2"), agentevents.ModeOperate)
		agents.RunLoop(ctx, agents.LoopConfig{Model: model, Tools: reg, Session: "s", Timeout: 30 * time.Second,
			Approval: func(context.Context, agents.ApprovalRequest) bool { return true }}, "go")
		if !al.has("mcp.tool_called:fake") {
			t.Errorf("positive control: a person-approved call didn't run (detector broken): %v", al.got)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	for tool, v := range autoErrs {
		if v != "refused" {
			t.Errorf("FINDING: the automatic channel decided an approval of %s: %s", tool, v)
		}
	}
	t.Logf("automatic decisions attempted: %v", autoErrs)
}
