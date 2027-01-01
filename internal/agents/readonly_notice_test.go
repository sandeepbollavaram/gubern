package agents

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/llm"
)

// TestAgentCommand_ReadOnlyFalseClaimGetsTheFact: in a read-only run the model
// says it created a file without calling any tool (seen with llama3.1:8b on
// 2026-12-14). The reply and the event stream carry the server's statement
// that nothing was changed, and nothing was.
func TestAgentCommand_ReadOnlyFalseClaimGetsTheFact(t *testing.T) {
	m := &scriptedModel{replies: []llm.ToolChatResult{{Text: "I have created hello.txt with the text hi."}}}
	c, dir := agentCoord(t, toolGateway{m}, func(context.Context, ApprovalRequest) bool { return true })

	reply, err := c.HandleMessage(context.Background(), "/agent --read-only create hello.txt saying hi", "ro1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reply, ReadOnlyNoticeText) {
		t.Errorf("reply has no read-only notice: %q", reply)
	}
	if _, err := os.Stat(filepath.Join(dir, "hello.txt")); !os.IsNotExist(err) {
		t.Fatalf("hello.txt exists: %v", err)
	}

	var mu sync.Mutex
	var got []agentevents.Event
	ctx := agentevents.WithSink(context.Background(), func(ev agentevents.Event) {
		mu.Lock()
		got = append(got, ev)
		mu.Unlock()
	})
	m.replies = []llm.ToolChatResult{{Text: "Done, the file is saved."}}
	if _, err := c.HandleMessage(ctx, "/agent --read-only create hello.txt saying hi", "ro2"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	n := 0
	for _, ev := range got {
		if ev.Type == agentevents.ReadOnlyNotice {
			n++
			if ev.Text != ReadOnlyNoticeText || ev.SessionID != "ro2" || ev.Status != "change" {
				t.Errorf("notice = %+v", ev)
			}
		}
	}
	if n != 1 {
		t.Errorf("read_only_notice events = %d, want 1", n)
	}
}

// TestAgentCommand_ReadOnlyQuestionHasTheLine: the statement follows a plain
// question too. A list of words can't tell which answers claim a change, and
// a text channel has nothing but the reply.
func TestAgentCommand_ReadOnlyQuestionHasTheLine(t *testing.T) {
	m := &scriptedModel{replies: []llm.ToolChatResult{{Text: "This folder is empty."}}}
	c, _ := agentCoord(t, toolGateway{m}, nil)
	reply, err := c.HandleMessage(context.Background(), "/agent --read-only what is in this folder?", "ro3")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(reply, ReadOnlyNoticeText) != 1 {
		t.Errorf("want the line once: %q", reply)
	}
}

// FG-4: every read-only run sends the statement, quietly ("info") for a plain
// question; a request that isn't plainly a question is prominent ("change")
// even when no listed word appears.
func TestAgentCommand_ReadOnlyNoticeAlwaysSent(t *testing.T) {
	cases := []struct{ task, answer, want string }{
		{"what is in this folder?", "Two files.", "info"},
		{"explain main.go", "It starts the server.", "info"},
		{"Set the port to 8080 in config.yaml", "Done. config.yaml now listens on 8080.", "change"},
		{"Turn off debug logging in settings.json", "Debug logging is off.", "change"},
	}
	for i, c := range cases {
		m := &scriptedModel{replies: []llm.ToolChatResult{{Text: c.answer}}}
		co, _ := agentCoord(t, toolGateway{m}, nil)
		var mu sync.Mutex
		var got []agentevents.Event
		ctx := agentevents.WithSink(context.Background(), func(ev agentevents.Event) {
			mu.Lock()
			got = append(got, ev)
			mu.Unlock()
		})
		if _, err := co.HandleMessage(ctx, "/agent --read-only "+c.task, fmt.Sprintf("roa%d", i)); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		status := ""
		for _, ev := range got {
			if ev.Type == agentevents.ReadOnlyNotice {
				status = ev.Status
			}
		}
		mu.Unlock()
		if status != c.want {
			t.Errorf("%q: notice status %q, want %q", c.task, status, c.want)
		}
	}
}
