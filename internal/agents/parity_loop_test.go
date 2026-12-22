package agents

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/llm"
)

// R3 G-5, first half: with agents.legacy_dispatch off, each keyword row of
// R3_PARITY.md that names a specialist reaches the same specialist through
// the agent loop and its typed tool (G-1), under the decision point, instead
// of the keyword handler. These run next to the parity tests that pin the
// legacy routes (parity_test.go), which keep running with the flag on.

type specialistSpy struct {
	mu                         sync.Mutex
	research, pipeline, builds []string
	buildSessions              []string
}

func (s *specialistSpy) funcs() (ResearchFunc, PipelineFunc, BuildAppFunc) {
	return func(_ context.Context, q string, _ func(string)) (string, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.research = append(s.research, q)
			return "report: " + q, nil
		}, func(_ context.Context, r string, _ func(string)) (string, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.pipeline = append(s.pipeline, r)
			return "analysed: " + r, nil
		}, func(_ context.Context, r, session string) (string, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.builds = append(s.builds, r)
			s.buildSessions = append(s.buildSessions, session)
			return "building: " + r, nil
		}
}

// loopCoord is a coordinator with the one engine on (legacy dispatch off),
// the specialists wired, and a model that answers with the given tool call.
func loopCoord(t *testing.T, spy *specialistSpy, ops DevOpsOps, toolCall llm.ToolChatResult, approve bool) (*Coordinator, *[]ApprovalRequest) {
	t.Helper()
	var asked []ApprovalRequest
	c, _ := agentCoord(t, toolGateway{&scriptedModel{replies: []llm.ToolChatResult{toolCall, {Text: "Done."}}}},
		func(_ context.Context, r ApprovalRequest) bool {
			asked = append(asked, r)
			return approve
		})
	c.cfg.Research, c.cfg.Pipeline, c.cfg.BuildApp = spy.funcs()
	c.SetSpecialistOps(ops, ToolPolicy{})
	c.SetLegacyDispatch(false)
	return c, &asked
}

func TestParityLoop_ResearchRow(t *testing.T) {
	spy := &specialistSpy{}
	c, asked := loopCoord(t, spy, nil, call("c1", "research", map[string]any{"query": "quantum error correction"}), true)
	if _, err := c.HandleMessage(context.Background(), "research quantum error correction", "p-res"); err != nil {
		t.Fatal(err)
	}
	if len(spy.research) != 1 || spy.research[0] != "quantum error correction" {
		t.Errorf("research calls = %v", spy.research)
	}
	if len(*asked) != 1 || (*asked)[0].Tool != "research" {
		t.Errorf("research didn't pass the decision point: %+v", *asked)
	}
}

func TestParityLoop_DevOpsRow(t *testing.T) {
	ops := &fakeDevOps{}
	c, asked := loopCoord(t, &specialistSpy{}, ops, call("c1", "devops_system_info", map[string]any{}), true)
	if _, err := c.HandleMessage(context.Background(), "server status", "p-dev"); err != nil {
		t.Fatal(err)
	}
	calls := ops.snapshot()
	if len(calls) != 1 || calls[0].Op != "devops_system_info" || calls[0].Approved {
		t.Errorf("devops calls = %+v", calls)
	}
	if len(*asked) != 0 {
		t.Errorf("a read asked for approval: %+v", *asked)
	}
}

func TestParityLoop_DevOpsChangeRow(t *testing.T) {
	ops := &fakeDevOps{}
	c, asked := loopCoord(t, &specialistSpy{}, ops, call("c1", "devops_restart_service", map[string]any{"service": "nginx"}), false)
	if _, err := c.HandleMessage(context.Background(), "restart service nginx", "p-dev2"); err != nil {
		t.Fatal(err)
	}
	if len(*asked) != 1 || (*asked)[0].Tool != "devops_restart_service" {
		t.Errorf("asked = %+v", *asked)
	}
	if n := len(ops.snapshot()); n != 0 {
		t.Errorf("rejected restart reached DevOps (%d calls)", n)
	}
}

func TestParityLoop_PipelineRow(t *testing.T) {
	spy := &specialistSpy{}
	c, _ := loopCoord(t, spy, nil, call("c1", "run_pipeline", map[string]any{"request": "chart sales.csv by month"}), true)
	if _, err := c.HandleMessage(context.Background(), "analyze sales.csv and chart it by month", "p-pipe"); err != nil {
		t.Fatal(err)
	}
	if len(spy.pipeline) != 1 || !strings.Contains(spy.pipeline[0], "sales.csv") {
		t.Errorf("pipeline calls = %v", spy.pipeline)
	}
}

func TestParityLoop_BuildRow(t *testing.T) {
	spy := &specialistSpy{}
	c, asked := loopCoord(t, spy, nil, call("c1", "build_app", map[string]any{"request": "a todo app"}), true)
	if _, err := c.HandleMessage(context.Background(), "build me a todo app", "p-build"); err != nil {
		t.Fatal(err)
	}
	if len(spy.builds) != 1 || spy.builds[0] != "a todo app" || spy.buildSessions[0] != "p-build" {
		t.Errorf("builds = %v sessions = %v", spy.builds, spy.buildSessions)
	}
	if len(*asked) != 1 || (*asked)[0].Tool != "build_app" {
		t.Errorf("build didn't pass the decision point: %+v", *asked)
	}
}

// The legacy handlers are not called when the one engine is on: a research
// message whose model declines to use a tool gets the model's answer, not the
// keyword handler's report.
func TestParityLoop_KeywordHandlerNotUsedWhenOneEngineIsOn(t *testing.T) {
	spy := &specialistSpy{}
	c, _ := loopCoord(t, spy, nil, llm.ToolChatResult{Text: "I can answer that directly."}, true)
	reply, err := c.HandleMessage(context.Background(), "research the history of Go", "p-none")
	if err != nil {
		t.Fatal(err)
	}
	if len(spy.research) != 0 {
		t.Errorf("keyword handler ran: %v", spy.research)
	}
	if !strings.Contains(reply, "I can answer that directly.") {
		t.Errorf("reply = %q", reply)
	}
}
