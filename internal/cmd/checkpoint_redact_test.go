package cmd

import (
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agents"
	"github.com/sandeepbollavaram/vortex/internal/llm"
)

// A run checkpoint never stores a secret (found by the G-5 regression: on
// the one engine a model reply holding a key reached events.db through the
// checkpoint), and redacting it never changes the live run.
func TestRedactCheckpoint(t *testing.T) {
	secret := "sk-ant-api03-" + strings.Repeat("Z", 40)
	args := map[string]any{"path": "a.txt", "content": "token=" + secret, "nested": []any{secret}}
	cp := agents.RunCheckpoint{Task: "use " + secret, State: agents.LoopState{Messages: []llm.ChatMessage{
		{Role: "user", Content: "the key is " + secret},
		{Role: "assistant", ToolCalls: []llm.ToolCall{{Name: "write_file", Arguments: args, RawArgs: `{"content":"` + secret + `"}`}}},
		{Role: "tool", Content: "printed " + secret},
	}}}
	got := redactCheckpoint(cp)
	b := strings.Join([]string{got.Task, got.State.Messages[0].Content, got.State.Messages[1].ToolCalls[0].RawArgs,
		got.State.Messages[2].Content}, "|")
	for _, v := range got.State.Messages[1].ToolCalls[0].Arguments {
		switch x := v.(type) {
		case string:
			b += "|" + x
		case []any:
			b += "|" + x[0].(string)
		}
	}
	if strings.Contains(b, secret) || !strings.Contains(b, "[REDACTED]") {
		t.Fatalf("redacted checkpoint = %s", b)
	}
	if !strings.Contains(cp.State.Messages[0].Content, secret) || !strings.Contains(args["content"].(string), secret) {
		t.Fatal("redaction changed the live run's messages")
	}
	if got.State.Messages[1].ToolCalls[0].Arguments["path"] != "a.txt" {
		t.Fatal("non-secret arguments were changed")
	}
}
