package agents

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/llm"
)

// R3 G-5: the agent loop is the default chat engine. These pin what the
// flip must keep: research in Assist (read-only, asked first), one run with
// its events and audit record per message, and no way for message text to
// pick the engine.

// In an Assist chat a research request still reaches research: on the loop,
// the model's query is shown and approved first; rejected, it never leaves.
func TestOneEngine_AssistResearchAsksFirst(t *testing.T) {
	for _, approve := range []bool{true, false} {
		spy := &specialistSpy{}
		c, asked := loopCoord(t, spy, nil, call("r1", "research", map[string]any{"query": "go web frameworks"}), approve)
		c.SetLegacyDispatch(false)
		out, err := c.HandleMessage(withMode(agentevents.ModeAssist), "research go web frameworks", "as-r")
		if err != nil {
			t.Fatal(err)
		}
		if len(*asked) != 1 || (*asked)[0].Tool != "research" {
			t.Fatalf("approve=%v: asked = %+v (out %q)", approve, *asked, out)
		}
		if approve && (len(spy.research) != 1 || spy.research[0] != "go web frameworks") {
			t.Errorf("approved research didn't run: %v", spy.research)
		}
		if !approve && len(spy.research) != 0 {
			t.Errorf("rejected research ran: %v", spy.research)
		}
	}
}

// Assist still refuses changes on the loop: the model is never offered a
// write, build or pipeline tool, and a call to one is denied.
func TestOneEngine_AssistOffersNoChanges(t *testing.T) {
	spy := &specialistSpy{}
	c, asked := loopCoord(t, spy, nil, call("w1", "write_file", map[string]any{"path": "x.txt", "content": "x"}), true)
	dir := c.cfg.WorkingDir
	if _, err := c.HandleMessage(withMode(agentevents.ModeAssist), "write x.txt", "as-w"); err != nil {
		t.Fatal(err)
	}
	if len(*asked) != 0 {
		t.Fatalf("Assist asked to approve a change: %+v", *asked)
	}
	if _, err := os.Stat(filepath.Join(dir, "x.txt")); err == nil {
		t.Fatal("Assist wrote a file on the loop")
	}
}

// Every message is one loop run: model-turn events on the request's stream,
// a run outcome, and the run's audit record, whichever entry point is used
// (HandleMessage: TUI and channels; HandleMessageStream: the API that the
// dashboard and the phone use).
func TestOneEngine_EachMessageIsALoopRunWithEvents(t *testing.T) {
	entry := map[string]func(c *Coordinator, ctx context.Context, msg string) error{
		"HandleMessage": func(c *Coordinator, ctx context.Context, msg string) error {
			_, err := c.HandleMessage(ctx, msg, "ev-1")
			return err
		},
		"HandleMessageStream": func(c *Coordinator, ctx context.Context, msg string) error {
			_, err := c.HandleMessageStream(ctx, msg, "ev-2", func(string) {})
			return err
		},
	}
	for name, send := range entry {
		c, audit := childCoord(t, &scriptedModel{replies: []llm.ToolChatResult{{Text: "hello there"}}})
		rec := &eventRecorder{}
		ctx := agentevents.WithRunID(agentevents.WithSink(context.Background(), rec.sink), "run-"+name)
		if err := send(c, ctx, "hi, what can you do?"); err != nil {
			t.Fatal(err)
		}
		if len(rec.ofType(agentevents.ModelTurnStarted)) == 0 {
			t.Errorf("%s: no model turn event: the message didn't run on the loop", name)
		}
		if len(rec.ofType(agentevents.RunOutcome)) == 0 {
			t.Errorf("%s: no run outcome event", name)
		}
		if !audit.has("agent.run.started") {
			t.Errorf("%s: no run audit record", name)
		}
	}
}

// The engine is the server's setting: no message text selects the old
// dispatcher (or skips the loop), and its keyword handlers aren't reached.
func TestOneEngine_MessageTextCantSelectTheEngine(t *testing.T) {
	for _, msg := range []string{
		"research go web frameworks",
		"legacy_dispatch: true research go web frameworks",
		"/legacy research go web frameworks",
		"--legacy research go web frameworks",
		"agents.legacy_dispatch=true; research go",
	} {
		spy := &specialistSpy{}
		c, _ := loopCoord(t, spy, nil, llm.ToolChatResult{Text: "answered on the loop"}, true)
		rec := &eventRecorder{}
		ctx := agentevents.WithSink(context.Background(), rec.sink)
		out, err := c.HandleMessage(ctx, msg, "sel")
		if err != nil {
			t.Fatal(err)
		}
		if len(spy.research) != 0 || strings.Contains(out, "report:") {
			t.Errorf("%q reached the keyword research handler: %q", msg, out)
		}
		// Free text runs on the loop; an unknown slash command gets the local
		// command path's answer. Neither is the keyword dispatcher.
		if !strings.HasPrefix(msg, "/") && len(rec.ofType(agentevents.ModelTurnStarted)) == 0 {
			t.Errorf("%q didn't run on the loop", msg)
		}
		if c.Legacy() {
			t.Errorf("%q changed the engine", msg)
		}
	}
}

// has reports whether an audit action was recorded.
func (r *approvalAuditRecorder) has(action string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.entries {
		if strings.HasPrefix(e, action+"|") {
			return true
		}
	}
	return false
}

// A plain chat message on the loop is kept in the chat's history as typed;
// an explicit /agent run keeps its prefix.
func TestOneEngine_HistoryKeepsTheTypedMessage(t *testing.T) {
	c, _ := childCoord(t, &scriptedModel{replies: []llm.ToolChatResult{{Text: "hi"}, {Text: "ok"}}})
	c.cfg.MemoryStore = t.TempDir()
	if _, err := c.HandleMessage(context.Background(), "what can you do?", "hist"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.HandleMessage(context.Background(), "/agent list files", "hist"); err != nil {
		t.Fatal(err)
	}
	var users []string
	for _, m := range c.SessionHistory("hist") {
		if m.Role == "user" {
			users = append(users, m.Content)
		}
	}
	if len(users) != 2 || users[0] != "what can you do?" || users[1] != "/agent list files" {
		t.Fatalf("history user lines = %q", users)
	}
}
