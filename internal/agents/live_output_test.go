package agents

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/llm"
)

type eventLog struct {
	mu sync.Mutex
	ev []agentevents.Event
}

func (l *eventLog) sink(e agentevents.Event) {
	l.mu.Lock()
	l.ev = append(l.ev, e)
	l.mu.Unlock()
}

func (l *eventLog) all() []agentevents.Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]agentevents.Event(nil), l.ev...)
}

// Live terminal: an approved command streams its output as tool_output for
// the step in the context, before the command returns.
func TestRunTerminal_StreamsOutputLive(t *testing.T) {
	cfg, _ := localCfg(t)
	log := &eventLog{}
	ctx := agentevents.WithStep(agentevents.WithSink(context.Background(), log.sink), "s1", "step-7")
	if _, err := (RunTerminalTool{cfg: cfg, approved: true}).Execute(ctx, map[string]any{"command": "echo live-line"}); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	for _, e := range log.all() {
		if e.Type == agentevents.ToolOutput && e.StepID == "step-7" && e.SessionID == "s1" {
			out.WriteString(e.Text)
		}
	}
	if !strings.Contains(out.String(), "live-line") {
		t.Fatalf("no live output; events %+v", log.all())
	}
}

// Agent-loop steps travel as tool_start/tool_end events for the apps (R3:
// every chat is a run with events), paired by step id, and the step lines
// aren't repeated as text.
func TestAgentLoop_StepsAreEvents(t *testing.T) {
	model := &scriptedModel{replies: []llm.ToolChatResult{
		call("c1", "read_file", map[string]any{"path": "notes.txt"}),
		{Text: "Read it."},
	}}
	c, dir := agentCoord(t, toolGateway{model}, nil)
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	log := &eventLog{}
	reply, err := c.HandleMessage(agentevents.WithSink(context.Background(), log.sink), "/agent read the notes", "ev1")
	if err != nil {
		t.Fatal(err)
	}
	var start, end *agentevents.Event
	for _, e := range log.all() {
		switch {
		case e.Type == agentevents.ToolStart && e.Tool == "read_file":
			start = &e
		case e.Type == agentevents.ToolEnd && e.Tool == "read_file":
			end = &e
		}
	}
	if start == nil || end == nil || start.StepID == "" || start.StepID != end.StepID || end.Status != "ok" {
		t.Fatalf("start %+v end %+v", start, end)
	}
	if !strings.Contains(end.Output, "hello") {
		t.Errorf("tool_end output = %q", end.Output)
	}
	if strings.Contains(reply, "Reading file") {
		t.Errorf("the step line was repeated as text with events on: %q", reply)
	}
}
