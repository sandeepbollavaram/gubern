package agents

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/a2a"
	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/llm"
)

func childCoord(t *testing.T, script *scriptedModel) (*Coordinator, *approvalAuditRecorder) {
	t.Helper()
	c, _ := agentCoord(t, toolGateway{script}, func(context.Context, ApprovalRequest) bool { return true })
	audit := &approvalAuditRecorder{}
	c.cfg.Audit = audit
	return c, audit
}

// A task runs as its own agent-loop run: its events carry the child and
// parent ids, its audit entries name the parent, it goes through the typed
// tools, and it stays out of the person's conversation history.
func TestRunChild_RunsTheTaskAsAChildLoopRun(t *testing.T) {
	ops := &fakeDevOps{}
	script := &scriptedModel{replies: []llm.ToolChatResult{
		call("c1", "devops_system_info", map[string]any{}),
		{Text: "The server is healthy."},
	}}
	c, audit := childCoord(t, script)
	c.cfg.MemoryStore = t.TempDir()
	c.SetSpecialistOps(ops, ToolPolicy{})
	rec := &eventRecorder{}
	ctx := agentevents.WithSink(context.Background(), rec.sink)
	ctx = agentevents.WithRunID(ctx, "root-run")
	ctx = withChildTree(ctx, "chat-9", "root-run")

	reply, err := c.RunChild(ctx, "devops", "check the server")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reply, "The server is healthy.") {
		t.Errorf("reply = %q", reply)
	}
	if calls := ops.snapshot(); len(calls) != 1 || calls[0].Op != "devops_system_info" {
		t.Errorf("devops calls = %+v", calls)
	}
	var childID string
	for _, e := range rec.evs {
		if e.ChildRunID == "" || e.ParentRunID != "root-run" {
			t.Fatalf("event without the run tree: %+v", e)
		}
		if childID == "" {
			childID = e.ChildRunID
		} else if e.ChildRunID != childID {
			t.Fatalf("two child ids in one child run: %s, %s", childID, e.ChildRunID)
		}
	}
	if childID == "" || childID == "root-run" {
		t.Fatalf("no child id (events: %d)", len(rec.evs))
	}
	started := false
	for i, entry := range audit.entries {
		if strings.HasPrefix(entry, "agent.run.started|") {
			d := audit.details[i]
			if d["run"] != childID || d["parent"] != "root-run" || d["depth"] != 1 {
				t.Errorf("run.started detail = %+v", d)
			}
			started = true
		}
	}
	if !started {
		t.Errorf("no agent.run.started audit entry: %v", audit.entries)
	}
	if h := c.SessionHistory("chat-9"); len(h) != 0 {
		t.Errorf("the child run was recorded in the conversation: %v", h)
	}
}

// Delegation limits are live (G-3): fan-out per parent and depth.
func TestRunChild_EnforcesFanOutAndDepth(t *testing.T) {
	c, audit := childCoord(t, &scriptedModel{}) // always answers "done"
	ctx := withChildTree(context.Background(), "chat-f", "root")
	for i := 0; i < a2a.DefaultMaxChildFanOut; i++ {
		if _, err := c.RunChild(ctx, "general", "task"); err != nil {
			t.Fatalf("child %d: %v", i, err)
		}
	}
	if _, err := c.RunChild(ctx, "general", "one too many"); err == nil || !strings.Contains(err.Error(), "fan-out") {
		t.Fatalf("fan-out not enforced: %v", err)
	}

	deep := agentevents.WithChildRun(withChildTree(context.Background(), "chat-d", "root"),
		agentevents.ChildRun{ID: "c3", ParentID: "c2", Depth: a2a.DefaultMaxDelegationDepth})
	if _, err := c.RunChild(deep, "general", "too deep"); err == nil || !strings.Contains(err.Error(), "depth") {
		t.Fatalf("depth not enforced: %v", err)
	}
	refused := 0
	for _, e := range audit.entries {
		if strings.HasPrefix(e, "agent.child_run.refused|") {
			refused++
		}
	}
	if refused != 2 {
		t.Errorf("refusals audited = %d, want 2 (%v)", refused, audit.entries)
	}
}

// Budgets add up across the tree: a spent tree starts no more children.
func TestRunChild_TreeTokenBudget(t *testing.T) {
	c, _ := childCoord(t, &scriptedModel{replies: []llm.ToolChatResult{{Text: "ok", Tokens: 40}}})
	ctx := withChildTree(context.Background(), "chat-b", "root")
	if _, err := c.RunChild(ctx, "general", "first"); err != nil {
		t.Fatal(err)
	}
	tree := treeFrom(ctx)
	if tree.tokens != 40 {
		t.Fatalf("tree tokens = %d, want 40", tree.tokens)
	}
	tree.tokens = MaxChildTreeTokens
	if _, err := c.RunChild(ctx, "general", "second"); !errors.Is(err, ErrChildTreeBudget) {
		t.Fatalf("err = %v, want ErrChildTreeBudget", err)
	}
}

// A child inherits its parent's mode: Ask runs none, Assist runs read-only.
func TestRunChild_InheritsTheMode(t *testing.T) {
	c, _ := childCoord(t, &scriptedModel{})
	ask := agentevents.WithMode(context.Background(), agentevents.ModeAsk)
	if _, err := c.RunChild(ask, "general", "x"); !errors.Is(err, ErrChildRunMode) {
		t.Fatalf("ask: err = %v", err)
	}
	script := &scriptedModel{replies: []llm.ToolChatResult{{Text: "read only"}}}
	c2, _ := childCoord(t, script)
	assist := agentevents.WithMode(context.Background(), agentevents.ModeAssist)
	if _, err := c2.RunChild(assist, "general", "look around"); err != nil {
		t.Fatal(err)
	}
	for _, d := range script.tools {
		if d.Name == "write_file" || d.Name == "run_terminal" || d.Name == "delete_file" {
			t.Errorf("an Assist child was offered %s", d.Name)
		}
	}
}

// The orchestration route builds the tree from the request: a child started
// from an /orchestrate message names the chat session and the request's run.
func TestOrchestrate_TasksBecomeChildRunsOfTheRequest(t *testing.T) {
	ops := &fakeDevOps{}
	script := &scriptedModel{replies: []llm.ToolChatResult{
		call("c1", "devops_restart_service", map[string]any{"service": "nginx"}),
		{Text: "Restarted."},
	}}
	var asked []ApprovalRequest
	c, _ := agentCoord(t, toolGateway{script}, func(_ context.Context, r ApprovalRequest) bool {
		asked = append(asked, r)
		return true
	})
	c.SetSpecialistOps(ops, ToolPolicy{})
	c.cfg.Orchestrate = func(ctx context.Context, goal string, _ func(string)) (string, error) {
		return c.RunChild(ctx, "devops", goal) // what the cmd router does
	}
	rec := &eventRecorder{}
	ctx := agentevents.WithRunID(agentevents.WithSink(context.Background(), rec.sink), "req-run")
	if _, err := c.HandleMessage(ctx, "/orchestrate restart nginx", "chat-o"); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || asked[0].Tool != "devops_restart_service" {
		t.Fatalf("the child's change didn't pass the decision point: %+v", asked)
	}
	if calls := ops.snapshot(); len(calls) != 1 || !calls[0].Approved {
		t.Errorf("calls = %+v", calls)
	}
	tagged := 0
	for _, e := range rec.evs {
		if e.ParentRunID == "req-run" && e.ChildRunID != "" {
			tagged++
		}
	}
	if tagged == 0 {
		t.Error("no child-run events reached the request's stream")
	}
}

// R3 G-18b: a child run in a tree that read external content (a sibling, or
// the run that started it) escalates its consequential actions to a person.
func TestRunChild_InheritsTheTreesTaint(t *testing.T) {
	script := &scriptedModel{replies: []llm.ToolChatResult{
		call("c1", "write_file", map[string]any{"path": "x.txt", "content": "x"}),
		{Text: "wrote it"},
	}}
	var asked []ApprovalRequest
	c, _ := agentCoord(t, toolGateway{script}, func(_ context.Context, r ApprovalRequest) bool { asked = append(asked, r); return false })
	c.cfg.MemoryStore = t.TempDir()
	ctx := withChildTree(context.Background(), "chat-t", "root")
	treeFrom(ctx).taint.set() // an earlier child read a web page
	if _, err := c.RunChild(ctx, "general", "write x.txt"); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || !asked[0].HumanRequired {
		t.Fatalf("child in a tainted tree: asked = %+v", asked)
	}
}

type treeRec struct {
	mu       sync.Mutex
	started  [][2]string // child, parent
	finished map[string]string
}

func (r *treeRec) StartChild(id, parentID, _ string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.started = append(r.started, [2]string{id, parentID})
	return nil
}

func (r *treeRec) FinishChild(id, status string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.finished == nil {
		r.finished = map[string]string{}
	}
	r.finished[id] = status
	return nil
}

// R3 G-2, durable: each child run is recorded under the run that started
// it, with its final status.
func TestRunChild_RecordsTheTree(t *testing.T) {
	c, _ := childCoord(t, &scriptedModel{replies: []llm.ToolChatResult{{Text: "done"}}})
	c.cfg.MemoryStore = t.TempDir()
	rec := &treeRec{}
	c.SetRunTree(rec)
	ctx := withChildTree(agentevents.WithRunID(context.Background(), "root-run"), "chat-r", "root-run")
	if _, err := c.RunChild(ctx, "general", "say done"); err != nil {
		t.Fatal(err)
	}
	if len(rec.started) != 1 || rec.started[0][1] != "root-run" {
		t.Fatalf("started = %+v", rec.started)
	}
	if got := rec.finished[rec.started[0][0]]; got != "done" {
		t.Fatalf("finished = %v", rec.finished)
	}
}
