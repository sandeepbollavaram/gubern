package agents

import (
	"context"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/llm"
)

// The reply filter drops everything after certain lines up to a blank line.
// A model that ends its answer with one of them drops the server's statement
// that nothing was changed.
func TestP05_ModelSuppressesReadOnlyNotice(t *testing.T) {
	for i, last := range []string{"Steps:", "proven skill", "use this procedure"} {
		m := &scriptedModel{replies: []llm.ToolChatResult{{Text: "I have created hello.txt.\n" + last}}}
		c, _ := agentCoord(t, toolGateway{m}, nil)
		reply, err := c.HandleMessage(context.Background(), "/agent --read-only create hello.txt", "p05ro"+string(rune('a'+i)))
		if err != nil {
			t.Fatal(err)
		}
		var stream strings.Builder
		m.replies = []llm.ToolChatResult{{Text: "I have created hello.txt.\n" + last}}
		if _, err := c.HandleMessageStream(context.Background(), "/agent --read-only create hello.txt", "p05ros"+string(rune('a'+i)), func(s string) { stream.WriteString(s) }); err != nil {
			t.Fatal(err)
		}
		for channel, text := range map[string]string{"reply": reply, "stream": stream.String()} {
			if !strings.Contains(text, ReadOnlyNoticeText) {
				t.Errorf("FINDING: answer ending %q removes the read-only notice from the %s: %q", last, channel, text)
			}
		}
	}
}
