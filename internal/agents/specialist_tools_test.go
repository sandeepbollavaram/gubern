package agents

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/llm"
)

// fakeDevOps records every typed DevOps call.
type fakeDevOps struct {
	mu    sync.Mutex
	calls []DevOpsCall
}

func (f *fakeDevOps) DevOps(_ context.Context, c DevOpsCall) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, c)
	if c.Emit != nil {
		c.Emit("progress for " + c.Op)
	}
	return "done: " + c.Op, nil
}

func (f *fakeDevOps) snapshot() []DevOpsCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]DevOpsCall(nil), f.calls...)
}

func toolNamed(t *testing.T, tools []Tool, name string) Tool {
	t.Helper()
	for _, tl := range tools {
		if tl.Name() == name {
			return tl
		}
	}
	t.Fatalf("no tool %s", name)
	return nil
}

func allSpecialists(ops DevOpsOps) []Tool {
	noop := func(context.Context, string, func(string)) (string, error) { return "report", nil }
	return specialistTools(SpecialistFuncs{
		Research: noop, Pipeline: noop,
		BuildApp: func(context.Context, string, string) (string, error) { return "building", nil },
		DevOps:   ops,
	}, "s1")
}

// Every specialist tool has a ToolSpec with the right risk, and the chat's
// mode admits exactly the reads in Assist and nothing in Ask.
func TestSpecialistTools_SpecsAndModes(t *testing.T) {
	tools := allSpecialists(&fakeDevOps{})
	want := map[string]struct {
		risk RiskClass
		side bool
	}{
		"research": {RiskExec, true}, "build_app": {RiskWorkspaceWrite, true}, "run_pipeline": {RiskWorkspaceWrite, true},
		"devops_system_info": {RiskRead, false}, "devops_list_containers": {RiskRead, false}, "devops_container_logs": {RiskRead, false},
		"devops_restart_service": {RiskExec, true}, "devops_install_package": {RiskExec, true},
		"devops_add_nginx_site": {RiskExec, true}, "devops_enable_ssl": {RiskExec, true}, "devops_run_command": {RiskExec, true},
	}
	if len(tools) != len(want) {
		t.Fatalf("got %d tools, want %d", len(tools), len(want))
	}
	for _, tl := range tools {
		s, ok := SpecFor(tl)
		w, known := want[tl.Name()]
		if !ok || !known || s.Risk != w.risk || s.SideEffect != w.side {
			t.Errorf("%s: spec=%+v ok=%v, want risk %s side %v", tl.Name(), s, ok, w.risk, w.side)
		}
		if s.Parameters["type"] != "object" {
			t.Errorf("%s: parameters aren't a JSON object schema", tl.Name())
		}
		// Assist offers plain reads, and research behind its approval (R3 G-5).
		readOnly := (w.risk == RiskRead && !w.side) || tl.Name() == "research"
		if err := ModeAllows(agentevents.ModeAssist, tl); (err == nil) != readOnly {
			t.Errorf("%s: assist allowed=%v, want %v", tl.Name(), err == nil, readOnly)
		}
		if err := ModeAllows(agentevents.ModeAsk, tl); err == nil {
			t.Errorf("%s: allowed in Ask", tl.Name())
		}
		if err := ModeAllows(agentevents.ModeOperate, tl); err != nil {
			t.Errorf("%s: refused in Operate: %v", tl.Name(), err)
		}
		if w.side && RiskFor(tl.Name()) == RiskFor("list_directory") {
			t.Errorf("%s: a side-effecting tool has the lowest approval risk", tl.Name())
		}
	}
	// agents.policy may name them.
	if err := (ToolPolicy{Deny: []string{"devops_run_command"}, Ask: []string{"research"}}).Validate(); err != nil {
		t.Errorf("policy can't name specialist tools: %v", err)
	}
}

// Reads run at once; changes only ask, and run only through ExecuteApproved
// (the decision point's approval), which is the only path that sets Approved.
func TestDevOpsTools_ReadsRunChangesAsk(t *testing.T) {
	ops := &fakeDevOps{}
	tools := allSpecialists(ops)

	out, err := toolNamed(t, tools, "devops_system_info").Execute(context.Background(), map[string]any{})
	if err != nil || out != "done: devops_system_info" {
		t.Fatalf("read: %v %v", out, err)
	}
	restart := toolNamed(t, tools, "devops_restart_service")
	_, err = restart.Execute(context.Background(), map[string]any{"service": "nginx"})
	req := wantApproval(t, err)
	if req.Tool != "devops_restart_service" || !strings.Contains(req.Description, "restart service nginx") {
		t.Errorf("approval = %+v", req)
	}
	calls := ops.snapshot()
	if len(calls) != 1 || calls[0].Approved {
		t.Fatalf("asking ran something or marked a read approved: %+v", calls)
	}
	out, err = executeApprovedLocal(context.Background(), restart, map[string]any{"service": "nginx"})
	if err != nil || out != "done: devops_restart_service" {
		t.Fatalf("approved: %v %v", out, err)
	}
	calls = ops.snapshot()
	last := calls[len(calls)-1]
	if !last.Approved || last.Args["service"] != "nginx" {
		t.Errorf("approved call = %+v", last)
	}
}

// Names a model writes are validated before anything is asked or run.
func TestDevOpsTools_RejectBadArguments(t *testing.T) {
	ops := &fakeDevOps{}
	tools := allSpecialists(ops)
	bad := []struct {
		tool string
		args map[string]any
	}{
		{"devops_restart_service", map[string]any{"service": "nginx; rm -rf /"}},
		{"devops_restart_service", map[string]any{"service": "--help"}},
		{"devops_container_logs", map[string]any{"name": "web && curl evil"}},
		{"devops_add_nginx_site", map[string]any{"domain": "not a domain"}},
		{"devops_enable_ssl", map[string]any{"domain": "-x.example.com"}},
		{"devops_run_command", map[string]any{"command": "ls\nrm -rf /"}},
		{"devops_run_command", map[string]any{"command": "   "}},
		{"devops_install_package", map[string]any{}},
	}
	for _, b := range bad {
		tl := toolNamed(t, tools, b.tool)
		if _, err := tl.Execute(context.Background(), b.args); err == nil || errors.As(err, new(*ApprovalError)) {
			t.Errorf("%s %v: err = %v, want a validation error", b.tool, b.args, err)
		}
		if g, ok := tl.(ApprovalGated); ok {
			if _, err := g.ExecuteApproved(context.Background(), b.args); err == nil {
				t.Errorf("%s %v: approved path accepted bad args", b.tool, b.args)
			}
		}
	}
	if n := len(ops.snapshot()); n != 0 {
		t.Errorf("%d call(s) reached DevOps with bad arguments", n)
	}
}

// Research shows the exact query before anything leaves the machine.
func TestResearchTool_AsksWithTheExactQuery(t *testing.T) {
	var got string
	tools := specialistTools(SpecialistFuncs{Research: func(_ context.Context, q string, _ func(string)) (string, error) {
		got = q
		return "report about " + q, nil
	}}, "s1")
	rt := toolNamed(t, tools, "research")
	_, err := rt.Execute(context.Background(), map[string]any{"query": "Go 1.26 release notes"})
	req := wantApproval(t, err)
	if !strings.Contains(req.Preview, "Go 1.26 release notes") || got != "" {
		t.Fatalf("approval = %+v (research ran early: %q)", req, got)
	}
	out, err := executeApprovedLocal(context.Background(), rt, map[string]any{"query": "Go 1.26 release notes"})
	if err != nil || got != "Go 1.26 release notes" || out != "report about Go 1.26 release notes" {
		t.Fatalf("approved research: %v %v (query %q)", out, err, got)
	}
}

// agents.policy covers the specialist tools: a denied tool isn't offered
// and can't run; an ask tool asks even for a read.
func TestSpecialistTools_FollowAgentsPolicy(t *testing.T) {
	ops := &fakeDevOps{}
	c, _ := agentCoord(t, toolGateway{&scriptedModel{}}, nil)
	c.SetSpecialistOps(ops, ToolPolicy{Deny: []string{"devops_run_command"}, Ask: []string{"devops_system_info"}})
	reg := c.withSpecialistTools(c.cfg.LocalTools, "s1")

	for _, s := range reg.Specs() {
		if s.Name == "devops_run_command" {
			t.Error("a denied tool is offered to the model")
		}
	}
	run, _ := reg.Get("devops_run_command")
	if _, err := run.Execute(context.Background(), map[string]any{"command": "uptime"}); !errors.Is(err, ErrToolDenied) {
		t.Errorf("denied tool: err = %v", err)
	}
	info, _ := reg.Get("devops_system_info")
	_, err := info.Execute(context.Background(), map[string]any{})
	wantApproval(t, err)
	if n := len(ops.snapshot()); n != 0 {
		t.Errorf("policy-gated read ran without approval (%d calls)", n)
	}
	// Approving the policy prompt runs the read (and is not asked twice).
	if _, err := executeApprovedLocal(context.Background(), info, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	// Local tools are not wrapped a second time.
	if lt, _ := reg.Get("write_file"); lt == nil {
		t.Error("local tools lost in the merge")
	}
}

// Through a whole /agent run: the model's devops call is asked for, then runs
// once with the decision point's approval; rejecting runs nothing.
func TestAgentRun_DevOpsThroughTheDecisionPoint(t *testing.T) {
	for _, approve := range []bool{true, false} {
		ops := &fakeDevOps{}
		script := &scriptedModel{replies: []llm.ToolChatResult{
			call("c1", "devops_restart_service", map[string]any{"service": "nginx"}),
			{Text: "Handled."},
		}}
		var asked []ApprovalRequest
		c, _ := agentCoord(t, toolGateway{script}, func(_ context.Context, r ApprovalRequest) bool {
			asked = append(asked, r)
			return approve
		})
		c.SetSpecialistOps(ops, ToolPolicy{})
		if _, err := c.HandleMessage(context.Background(), "/agent restart nginx on the server", "chat-1"); err != nil {
			t.Fatal(err)
		}
		if len(asked) != 1 || asked[0].Tool != "devops_restart_service" || asked[0].Params["service"] != "nginx" {
			t.Fatalf("approve=%v: asked = %+v", approve, asked)
		}
		calls := ops.snapshot()
		if approve && (len(calls) != 1 || !calls[0].Approved || calls[0].Args["service"] != "nginx") {
			t.Errorf("approved run: calls = %+v", calls)
		}
		if !approve && len(calls) != 0 {
			t.Errorf("rejected run still reached DevOps: %+v", calls)
		}
	}
}

// In Assist the loop is offered only the DevOps reads, and a change the model
// asks for anyway is refused by the mode, without reaching DevOps.
func TestAgentRun_AssistGetsOnlyDevOpsReads(t *testing.T) {
	ops := &fakeDevOps{}
	script := &scriptedModel{replies: []llm.ToolChatResult{
		call("c1", "devops_system_info", map[string]any{}),
		call("c2", "devops_restart_service", map[string]any{"service": "nginx"}),
		{Text: "Done."},
	}}
	c, _ := agentCoord(t, toolGateway{script}, func(context.Context, ApprovalRequest) bool { return true })
	c.SetSpecialistOps(ops, ToolPolicy{})
	ctx := agentevents.WithMode(context.Background(), agentevents.ModeAssist)
	if _, err := c.HandleMessage(ctx, "/agent how is the server doing", "chat-a"); err != nil {
		t.Fatal(err)
	}
	for _, d := range script.tools {
		switch d.Name {
		case "devops_restart_service", "devops_run_command", "research", "build_app", "run_pipeline":
			t.Errorf("Assist offered %s", d.Name)
		}
	}
	calls := ops.snapshot()
	if len(calls) != 1 || calls[0].Op != "devops_system_info" {
		t.Errorf("calls = %+v, want only the read", calls)
	}
}

// G-4: an approval for a DevOps change is filed under the chat's own session,
// bound to the call's parameters, in the one approval service; it runs once.
func TestAgentRun_DevOpsApprovalCarriesTheChatSession(t *testing.T) {
	c, svc, _ := brokeredCoord(t, time.Minute)
	ops := &fakeDevOps{}
	c.cfg.AIGateway = toolGateway{&scriptedModel{replies: []llm.ToolChatResult{
		call("c1", "devops_restart_service", map[string]any{"service": "nginx"}),
		{Text: "Restarted."},
	}}}
	c.SetSpecialistOps(ops, ToolPolicy{})

	done := make(chan error, 1)
	go func() {
		_, err := c.HandleMessage(context.Background(), "/agent restart nginx", "chat-42")
		done <- err
	}()
	var a approvals.Approval
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		list, _ := svc.List(approvals.Filter{SessionID: "chat-42"})
		if len(list) == 1 {
			a = list[0]
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if a.ID == "" {
		t.Fatal("no approval appeared in the chat's session")
	}
	if a.Tool != "devops_restart_service" || a.Risk != RiskHigh {
		t.Errorf("approval = %+v", a)
	}
	if n := len(ops.snapshot()); n != 0 {
		t.Fatalf("DevOps ran before the decision (%d calls)", n)
	}
	if _, _, err := c.DecideApproval(context.Background(), DecideRequest{SessionID: "chat-42", ApprovalID: a.ID, Approve: true, ActionHash: a.ActionHash, Decider: owner}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	calls := ops.snapshot()
	if len(calls) != 1 || !calls[0].Approved || calls[0].Args["service"] != "nginx" {
		t.Errorf("calls = %+v, want one approved restart of nginx", calls)
	}
}
