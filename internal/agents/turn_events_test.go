package agents

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/llm"
)

type eventRecorder struct {
	mu  sync.Mutex
	evs []agentevents.Event
}

func (r *eventRecorder) sink(e agentevents.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.evs = append(r.evs, e)
}

func (r *eventRecorder) ofType(t agentevents.Type) []agentevents.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []agentevents.Event
	for _, e := range r.evs {
		if e.Type == t {
			out = append(out, e)
		}
	}
	return out
}

// R3 step 5: every model turn is visible as started → finished, and a turn
// that proposes tool calls is followed by plan_proposed, in that order and
// before the proposed tool runs.
func TestRunLoop_EmitsModelTurnAndPlanEvents(t *testing.T) {
	reg, dir := loopWorkspace(t)
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module demo"), 0o600)
	first := call("c1", "read_file", map[string]any{"path": "go.mod"})
	first.Text, first.Provider, first.Model, first.Tokens = "I'll read go.mod first.", "ollama", "qwen", 42
	m := &scriptedModel{replies: []llm.ToolChatResult{first, {Text: "The module is demo.", Tokens: 7}}}
	rec := &eventRecorder{}
	ctx := agentevents.WithSink(context.Background(), rec.sink)

	res := RunLoop(ctx, LoopConfig{Model: m, Tools: reg, Session: "s1"}, "what module is this?")
	if res.Stop != LoopDone {
		t.Fatalf("res = %+v", res)
	}

	started := rec.ofType(agentevents.ModelTurnStarted)
	finished := rec.ofType(agentevents.ModelTurnFinished)
	plans := rec.ofType(agentevents.PlanProposed)
	if len(started) != 2 || len(finished) != 2 || len(plans) != 1 {
		t.Fatalf("started=%d finished=%d plans=%d, want 2/2/1", len(started), len(finished), len(plans))
	}
	if started[0].Turn != 1 || started[1].Turn != 2 || started[0].SessionID != "s1" {
		t.Errorf("turn numbering/session: %+v", started)
	}
	if f := finished[0]; f.Label != "ollama/qwen" || f.Status != "tool_calls" || f.Tokens != 42 {
		t.Errorf("first finished = %+v", f)
	}
	if f := finished[1]; f.Status != "end" || f.Tokens != 7 {
		t.Errorf("second finished = %+v", f)
	}
	if p := plans[0]; p.Label != "read_file" || p.Turn != 1 || p.Text != "I'll read go.mod first." {
		t.Errorf("plan = %+v", p)
	}

	// Order: plan_proposed comes before the tool it proposes starts.
	var order []agentevents.Type
	for _, e := range rec.evs {
		switch e.Type {
		case agentevents.ModelTurnStarted, agentevents.ModelTurnFinished, agentevents.PlanProposed, agentevents.ToolStart:
			order = append(order, e.Type)
		}
	}
	want := []agentevents.Type{
		agentevents.ModelTurnStarted, agentevents.ModelTurnFinished, agentevents.PlanProposed, agentevents.ToolStart,
		agentevents.ModelTurnStarted, agentevents.ModelTurnFinished,
	}
	if len(order) != len(want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("order = %v, want %v", order, want)
		}
	}
}

// A proposed plan is not an approval: a write proposed in plan_proposed still
// stops for approval at the decision point.
func TestRunLoop_PlanProposedDoesNotApprove(t *testing.T) {
	reg, dir := loopWorkspace(t)
	m := &scriptedModel{replies: []llm.ToolChatResult{
		call("c1", "write_file", map[string]any{"path": "x.txt", "content": "hi"}),
	}}
	rec := &eventRecorder{}
	// No approver: the write must be refused even though it was proposed.
	res := RunLoop(agentevents.WithSink(context.Background(), rec.sink), LoopConfig{Model: m, Tools: reg, Session: "s"}, "write x")
	if len(rec.ofType(agentevents.PlanProposed)) != 1 {
		t.Fatal("no plan_proposed for the write")
	}
	if len(res.Steps) == 0 || res.Steps[0].Outcome != "rejected" {
		t.Fatalf("steps = %+v, want the proposed write rejected (plan_proposed must not approve)", res.Steps)
	}
	if _, err := os.Stat(filepath.Join(dir, "x.txt")); err == nil {
		t.Fatal("the proposed write ran without approval")
	}
}

func TestRunLoop_ModelErrorTurnIsReported(t *testing.T) {
	reg, _ := loopWorkspace(t)
	m := &scriptedModel{err: errors.New("provider down")}
	rec := &eventRecorder{}
	RunLoop(agentevents.WithSink(context.Background(), rec.sink), LoopConfig{Model: m, Tools: reg}, "hi")
	f := rec.ofType(agentevents.ModelTurnFinished)
	if len(f) != 1 || f[0].Status != "error" {
		t.Fatalf("finished = %+v, want one error turn", f)
	}
	if len(rec.ofType(agentevents.PlanProposed)) != 0 {
		t.Error("a failed turn proposed a plan")
	}
}

func TestCapText(t *testing.T) {
	if got := capText("short", 10); got != "short" {
		t.Errorf("got %q", got)
	}
	got := capText(strings.Repeat("é", 10), 5) // 2-byte runes: cut must not split one
	if !strings.HasSuffix(got, " …") || !strings.HasPrefix(got, "éé") || strings.Contains(got, "�") {
		t.Errorf("got %q", got)
	}
}
