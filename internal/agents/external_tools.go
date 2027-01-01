package agents

import "context"

// External tools (Phase 5, MCP connectors). They come from outside Gubern,
// so they gate themselves: Execute returns an *ApprovalError until a human
// approves (unless the operator set the tool to "allow"), and the approval
// flow then calls ExecuteApproved with the same parameters. The approval
// service's action hash covers those parameters, so what runs is what was
// approved.

// ApprovalGated is a tool that asks for approval itself.
type ApprovalGated interface {
	Tool
	ExecuteApproved(ctx context.Context, params map[string]any) (any, error)
}

// ApprovalPreparer is an approval-gated tool that builds its own approval
// request for every call: a preview of exactly what will happen and, in
// Params, a binding (for the browser: the session, page and target element)
// that ExecuteApproved checks again before acting. For these tools the loop
// never runs a call without a decision on that request, whatever the path:
// after untrusted content (G-18) and inside an L3/L4 envelope (Q-4) it asks
// with the tool's own request (a person decides), and it executes with the
// request's Params, which the approval's action hash covers.
type ApprovalPreparer interface {
	ApprovalGated
	PrepareApproval(ctx context.Context, params map[string]any) (ApprovalRequest, error)
}

// asksForApproval reports whether t declares that Execute always asks
// (returns an ApprovalError) and never acts by itself.
func asksForApproval(t Tool) bool {
	if pt, ok := t.(policyTool); ok {
		t = pt.inner
	}
	a, ok := t.(interface{ AsksForApproval() bool })
	return ok && a.AsksForApproval()
}

// approvalPreparer finds an ApprovalPreparer behind the policy wrapper.
func approvalPreparer(t Tool) (ApprovalPreparer, bool) {
	if pt, ok := t.(policyTool); ok {
		if pt.deny {
			return nil, false
		}
		t = pt.inner
	}
	p, ok := t.(ApprovalPreparer)
	return p, ok
}

// ApprovalAlwaysRequired reports whether this build ignores approval
// waivers (release builds do; audit I6). External tools honour it too.
func ApprovalAlwaysRequired() bool { return approvalAlwaysRequired }

// SafeEnv is the scrubbed environment agent-run processes get: enough to
// run, and none of the server's secrets.
func SafeEnv() []string { return scrubbedEnv() }

// SetExternalTools adds a provider of tools for /agent and /team runs,
// asked at the start of each run (MCP connectors, the browser). They are
// never offered to read-only runs.
func (c *Coordinator) SetExternalTools(tools func() []Tool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.externalTools = append(c.externalTools, tools)
}

// withExternalTools returns base plus the external tools, as a new registry
// for one run; base is returned unchanged when there are none.
func (c *Coordinator) withExternalTools(base *ToolRegistry) *ToolRegistry {
	c.mu.Lock()
	fns := append([]func() []Tool(nil), c.externalTools...)
	c.mu.Unlock()
	var extra []Tool
	for _, fn := range fns {
		extra = append(extra, fn()...)
	}
	if len(extra) == 0 {
		return base
	}
	reg := NewToolRegistry()
	if base != nil {
		for _, name := range base.List() {
			if t, err := base.Get(name); err == nil {
				_ = reg.Register(t)
			}
		}
	}
	for _, t := range extra {
		// A name already taken (a first-party tool) is never replaced.
		if _, err := reg.Get(t.Name()); err == nil {
			continue
		}
		_ = reg.Register(t)
	}
	return reg
}
