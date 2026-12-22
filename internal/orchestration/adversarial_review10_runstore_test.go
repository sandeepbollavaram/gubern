package orchestration

// Re-review 10 (independent, fresh context): Option 3 (doc 38 §13.14-13.16)
// says no tool results reach a persisted store. §13.16 leaves "the
// orchestration RunStore (sub-agent results)" open, judged to hold
// model-written summaries. This test runs an orchestration the way
// cmd/start.go wires it (each task a child agent-loop run through
// Coordinator.RunChild) from a channel without an event sink (Telegram,
// WhatsApp, Slack, Discord, the TUI), and reads the raw orchestration.db.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/agents"
	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/llm"
)

// rr10Model: the planner's Complete gets no JSON (a one-task fallback
// plan); the child run's model searches the workspace, then answers with
// words that quote nothing.
type rr10Model struct {
	mu sync.Mutex
	n  int
}

func (m *rr10Model) Complete(context.Context, string, string) (string, error) { return "no plan", nil }
func (m *rr10Model) ChatWithTools(_ context.Context, _ string, msgs []llm.ChatMessage, _ []llm.ToolDef) (llm.ToolChatResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.n++
	if m.n == 1 {
		return llm.ToolChatResult{ToolCalls: []llm.ToolCall{{ID: "c1", Name: "search_files",
			Arguments: map[string]any{"pattern": "salary"}, RawArgs: `{"pattern":"salary"}`}}}, nil
	}
	return llm.ToolChatResult{Text: "I found the line you asked about."}, nil
}

func TestRR10_OrchestrationRunStoreKeepsChildToolOutput(t *testing.T) {
	const canary = "RR10ORCHCANARY-salary-figure-48213"
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "notes.txt"), []byte("salary: "+canary+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	reg := agents.NewToolRegistry()
	if err := agents.RegisterLocalTools(reg, agents.LocalFSConfig{Root: ws}); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(t.TempDir(), "orchestration.db")
	store, err := NewRunStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	var coord *agents.Coordinator
	router := AgentRouterFunc(func(ctx context.Context, agentType, input string) (string, error) {
		return coord.RunChild(ctx, agentType, input) // as cmd/start.go's router does
	})
	model := &rr10Model{}
	orch := NewOrchestrationAgent(model, router, nil)
	orch.SetStore(store)
	coord, err = agents.NewCoordinator(agents.CoordinatorConfig{Bus: agents.NewBus(), AIGateway: model, LocalTools: reg, WorkingDir: ws,
		Approval: func(context.Context, agents.ApprovalRequest) bool { return true },
		Orchestrate: func(ctx context.Context, goal string, progress func(string)) (string, error) {
			return orch.Run(ctx, goal, progress)
		}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := authz.WithPrincipal(context.Background(), "owner")
	ctx = agentevents.WithMode(ctx, "operate")
	reply, err := coord.HandleMessage(ctx, "/orchestrate find the salary line in my notes", "telegram:1")
	if err != nil {
		t.Fatal(err)
	}
	if model.n < 2 {
		t.Fatalf("control: the child run didn't call the model twice (n=%d); reply: %s", model.n, reply)
	}
	_ = store.Close()
	b, _ := os.ReadFile(dbPath)
	w, _ := os.ReadFile(dbPath + "-wal")
	if strings.Contains(string(b)+string(w), canary) {
		t.Errorf("FINDING: an orchestration's stored task result keeps what a child run's tool returned (here search_files' matching line). "+
			"RunChild returns handleAgentLoop's whole transcript; without an event sink the loop's step lines (toolDoneLine: search matches, "+
			"command stdout, diffs) are in it, and the orchestrator stores it as tasks.result, in the run's shared memory (task:<id>) and in "+
			"the run's final summary (orchestration.db, kept for resume and /api/orchestration listings). The agent's own answer quoted nothing. Reply: %s",
			reply)
	}
}
