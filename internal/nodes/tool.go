package nodes

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sandeepbollavaram/vortex/internal/agents"
)

// ToolName is the tool that runs a command on an execution node.
const ToolName = "node_run"

// Tool is node_run. Every call asks a person: it prepares its own approval
// (the node and the exact command), it is human-only, and it never acts from
// Execute.
type Tool struct{ Hub *Hub }

var (
	_ agents.ApprovalPreparer = Tool{}
	_ agents.Specced          = Tool{}
)

// Name returns the tool name.
func (Tool) Name() string { return ToolName }

// Description tells the model what the tool does.
func (Tool) Description() string {
	return "Run one shell command on another enrolled machine (an execution node), inside that node's workspace, with no network. A person approves every call."
}

// Spec describes the tool for the model and the decision point.
func (t Tool) Spec() agents.ToolSpec {
	str := func(d string) map[string]any { return map[string]any{"type": "string", "description": d} }
	var names []string
	if t.Hub != nil {
		for _, v := range t.Hub.List() {
			if v.RevokedAt == nil {
				names = append(names, v.Name)
			}
		}
	}
	nodeDesc := "The node's name."
	if len(names) > 0 {
		nodeDesc += " Enrolled: " + strings.Join(names, ", ") + "."
	}
	return agents.ToolSpec{
		Name: ToolName, Description: t.Description(), Risk: agents.RiskExec, SideEffect: true, HumanOnly: true,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"node":    str(nodeDesc),
				"command": str("The command line to run."),
				"cwd":     str("A folder inside the node's workspace, relative to it."),
				"timeout": map[string]any{"type": "integer", "description": "Seconds, at most 600 (default 30)."},
			},
			"required": []string{"node", "command"},
		},
	}
}

// AsksForApproval says Execute never acts by itself.
func (Tool) AsksForApproval() bool { return true }

// Execute only asks for approval.
func (t Tool) Execute(ctx context.Context, params map[string]any) (any, error) {
	req, err := t.PrepareApproval(ctx, params)
	if err != nil {
		return nil, err
	}
	return nil, &agents.ApprovalError{Request: req}
}

// PrepareApproval builds the card for one call and binds it to the node and
// the exact command.
func (t Tool) PrepareApproval(_ context.Context, params map[string]any) (agents.ApprovalRequest, error) {
	var none agents.ApprovalRequest
	if t.Hub == nil {
		return none, errors.New("nodes: execution nodes are off")
	}
	want, _ := params["node"].(string)
	if id, _ := params["node_id"].(string); id != "" {
		want = id // a request prepared before: the same node, not the name
	}
	n, err := t.Hub.Find(strings.TrimSpace(want))
	if err != nil {
		return none, err
	}
	c, err := callFrom(params)
	if err != nil {
		return none, err
	}
	where := c.Cwd
	if where == "" {
		where = "."
	}
	return agents.ApprovalRequest{
		Tool:        ToolName,
		Command:     c.Command,
		Description: fmt.Sprintf("run on node %q (%s): %s", n.Name, n.ID, c.Command),
		Preview:     fmt.Sprintf("Machine: %s (%s)\nFolder in its workspace: %s\nTime limit: %d s\nNetwork: off\n\n%s", n.Name, n.ID, where, c.TimeoutSeconds, c.Command),
		Params: sessionParams(params, map[string]any{
			"node": n.Name, "node_id": n.ID, "command": c.Command, "cwd": c.Cwd, "timeout": float64(c.TimeoutSeconds),
		}),
		HumanRequired: true,
	}, nil
}

// sessionParams keeps the chat the call belongs to, which the runtime adds.
func sessionParams(from, to map[string]any) map[string]any {
	if v, _ := from["session_id"].(string); v != "" {
		to["session_id"] = v
	}
	return to
}

func callFrom(params map[string]any) (Call, error) {
	c := Call{TimeoutSeconds: defaultTimeout}
	c.Command, _ = params["command"].(string)
	if strings.TrimSpace(c.Command) == "" || len(c.Command) > maxCommand || strings.ContainsRune(c.Command, 0) {
		return Call{}, errors.New("nodes: the command is empty or too long")
	}
	c.Cwd, _ = params["cwd"].(string)
	if err := checkRelative(c.Cwd); err != nil {
		return Call{}, err
	}
	switch v := params["timeout"].(type) {
	case float64:
		if v >= 1 {
			c.TimeoutSeconds = int(min(v, maxTimeout))
		}
	case int:
		if v >= 1 {
			c.TimeoutSeconds = min(v, maxTimeout)
		}
	}
	return c, nil
}

// ExecuteApproved sends the approved call. params are the ones the person
// approved (the approval's action hash covers them).
func (t Tool) ExecuteApproved(ctx context.Context, params map[string]any) (any, error) {
	if t.Hub == nil {
		return nil, errors.New("nodes: execution nodes are off")
	}
	id, _ := params["node_id"].(string)
	name, _ := params["node"].(string)
	if id == "" {
		return nil, errors.New("nodes: this call wasn't prepared for approval")
	}
	n, err := t.Hub.Find(id)
	if err != nil {
		return nil, err
	}
	if n.ID != id || n.Name != name {
		return nil, errors.New("nodes: the node isn't the one that was approved")
	}
	c, err := callFrom(params)
	if err != nil {
		return nil, err
	}
	if session, _ := params["session_id"].(string); session != "" {
		ctx = WithProvenance(ctx, session)
	}
	res, err := t.Hub.Dispatch(ctx, n.ID, c)
	if err != nil {
		return nil, err
	}
	if res.Status != "done" {
		return nil, fmt.Errorf("nodes: the node %s the command: %s", res.Status, res.Reason)
	}
	return map[string]any{
		"node": n.Name, "stdout": res.Stdout, "stderr": res.Stderr, "exit_code": res.ExitCode, "sandbox": res.Sandbox,
	}, nil
}
