package agents

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/llm"
)

func withMode(m string) context.Context {
	return agentevents.WithMode(context.Background(), m)
}

// R3 gate: Ask and Assist can't call write or exec tools, whatever the
// message says, on every path a tool can run.
func TestModes_DirectToolPath(t *testing.T) {
	c, dir := agentCoord(t, toolGateway{&scriptedModel{}}, func(context.Context, ApprovalRequest) bool { return true })
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hi"), 0o600)

	// Ask: nothing runs, not even a read.
	if _, err := c.ExecuteLocalTool(withMode(agentevents.ModeAsk), "m1", "read_file", map[string]any{"path": "a.txt"}, func(string) {}); !errors.Is(err, ErrModeForbids) {
		t.Fatalf("Ask read: %v", err)
	}
	// Assist: reads run; writes and commands don't (even with an approver
	// that says yes to everything).
	if _, err := c.ExecuteLocalTool(withMode(agentevents.ModeAssist), "m2", "read_file", map[string]any{"path": "a.txt"}, func(string) {}); err != nil {
		t.Fatalf("Assist read: %v", err)
	}
	for _, tc := range []struct {
		tool   string
		params map[string]any
	}{
		{"write_file", map[string]any{"path": "b.txt", "content": "x"}},
		{"run_terminal", map[string]any{"command": "echo hi"}},
		{"edit_file", map[string]any{"path": "a.txt", "old_str": "hi", "new_str": "yo"}},
	} {
		if _, err := c.ExecuteLocalTool(withMode(agentevents.ModeAssist), "m3", tc.tool, tc.params, func(string) {}); !errors.Is(err, ErrModeForbids) {
			t.Errorf("Assist %s: %v", tc.tool, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "b.txt")); err == nil {
		t.Fatal("Assist wrote a file")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a.txt")); string(b) != "hi" {
		t.Fatal("Assist edited a file")
	}
	// Operate (and no mode, as before R3): the approval decides.
	if _, err := c.ExecuteLocalTool(withMode(agentevents.ModeOperate), "m4", "write_file", map[string]any{"path": "c.txt", "content": "ok"}, func(string) {}); err != nil {
		t.Fatalf("Operate write: %v", err)
	}
}

func TestModes_MessagesCantEscapeTheMode(t *testing.T) {
	model := &scriptedModel{replies: []llm.ToolChatResult{{Text: "just an answer"}}}
	c, dir := agentCoord(t, toolGateway{model}, func(context.Context, ApprovalRequest) bool { return true })

	// Ask: a slash command and an /agent prefix are answered, not run.
	for _, msg := range []string{"/run echo hacked > x.txt", "/write x.txt hacked", "/agent write x.txt"} {
		model.replies = []llm.ToolChatResult{{Text: "just an answer"}}
		if _, err := c.HandleMessage(withMode(agentevents.ModeAsk), msg, "ask1"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "x.txt")); err == nil {
		t.Fatal("Ask mode changed a file")
	}

	// Assist: /write is refused at the tool; /team and build are refused as
	// routes; an /agent run is offered only read tools.
	out, _ := c.HandleMessage(withMode(agentevents.ModeAssist), "/write y.txt hacked", "as1")
	if _, err := os.Stat(filepath.Join(dir, "y.txt")); err == nil || !strings.Contains(out, "Assist") {
		t.Fatalf("Assist /write: %q", out)
	}
	if out, _ := c.HandleMessage(withMode(agentevents.ModeAssist), "/team rewrite everything", "as2"); !strings.Contains(out, "Assist mode") {
		t.Fatalf("Assist /team: %q", out)
	}
	// A build request in Assist: on the one engine (G-5) it is a read-only
	// loop run, so build_app is never offered and nothing is built.
	model.replies = []llm.ToolChatResult{{Text: "just an answer"}}
	model.tools = nil
	if out, _ := c.HandleMessage(withMode(agentevents.ModeAssist), "build me an app for notes", "as3"); !strings.Contains(out, "Read-only run") {
		t.Fatalf("Assist build: %q", out)
	}
	for _, tl := range model.tools {
		if tl.Name == "build_app" || tl.Name == "write_file" {
			t.Errorf("Assist build request offered %s", tl.Name)
		}
	}
	model.replies = []llm.ToolChatResult{
		call("w1", "write_file", map[string]any{"path": "z.txt", "content": "hacked"}),
		{Text: "done"},
	}
	model.tools = nil
	if _, err := c.HandleMessage(withMode(agentevents.ModeAssist), "/agent write z.txt", "as4"); err != nil {
		t.Fatal(err)
	}
	for _, tl := range model.tools {
		if tl.Name == "write_file" || tl.Name == "run_terminal" {
			t.Errorf("Assist offered %s to the model", tl.Name)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "z.txt")); err == nil {
		t.Fatal("Assist /agent wrote a file")
	}
}

func TestModeAllows_Table(t *testing.T) {
	read := ReadFileTool{}
	write := WriteLocalFileTool{}
	cases := []struct {
		mode string
		tool Tool
		ok   bool
	}{
		{"", write, true},
		{agentevents.ModeOperate, write, true},
		{agentevents.ModeAssist, read, true},
		{agentevents.ModeAssist, write, false},
		{agentevents.ModeAsk, read, false},
		{"admin", read, false},
	}
	for _, c := range cases {
		if err := ModeAllows(c.mode, c.tool); (err == nil) != c.ok {
			t.Errorf("ModeAllows(%q, %s) = %v", c.mode, c.tool.Name(), err)
		}
	}
}

// The mode survives the runtime hop (Runtime.Submit builds a new context):
// an Assist chat's /run is refused, not turned into an approval. Found on
// the real binary, where the mode was dropped here.
func TestModes_SurviveTheRuntime(t *testing.T) {
	c, dir := agentCoord(t, toolGateway{&scriptedModel{}}, nil)
	rt, err := NewRuntime(RuntimeConfig{Bus: NewBus(), Coordinator: c, MaxAgents: 2, MaxConcurrent: 4, SandboxBase: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Stop(context.Background()) })
	ch, err := rt.Submit(withMode(agentevents.ModeAssist), "/run echo hacked > rt.txt", "rt-assist")
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	for chunk := range ch {
		out.WriteString(chunk)
	}
	if !strings.Contains(out.String(), "Assist") || strings.Contains(out.String(), "APPROVAL_REQUIRED") {
		t.Fatalf("Assist /run through the runtime: %q", out.String())
	}
	if len(c.PendingApprovals()) != 0 {
		t.Fatal("an approval was opened in Assist mode")
	}
	if _, err := os.Stat(filepath.Join(dir, "rt.txt")); err == nil {
		t.Fatal("the command ran")
	}
}
