package agents

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/llm"
)

// A removed workspace is closed to a run that starts in it (a schedule, a
// resumed run) and to one that was already going, whose next write is refused.
func TestRemovedWorkspaceIsClosedToRuns(t *testing.T) {
	other := t.TempDir()
	var open atomic.Bool
	open.Store(true)
	write := func(name string) llm.ToolChatResult {
		return llm.ToolChatResult{ToolCalls: []llm.ToolCall{{ID: name, Name: "write_file", Arguments: map[string]any{"path": name, "content": "x"}}}}
	}
	m := &scriptedModel{replies: []llm.ToolChatResult{write("first.txt"), write("second.txt"), {Text: "done"}}}
	c, _ := agentCoord(t, toolGateway{m}, func(context.Context, ApprovalRequest) bool { return true })
	c.SetWorkspaceTools(func(root string) (*ToolRegistry, error) {
		reg := NewToolRegistry()
		return reg, RegisterLocalTools(reg, LocalFSConfig{Root: root})
	})
	checked := 0
	c.SetWorkspaceCheck(func(dir string) error {
		if dir != other {
			t.Errorf("checked %q", dir)
		}
		checked++
		// Removed once the first file is there.
		if _, err := os.Stat(filepath.Join(other, "first.txt")); err == nil || !open.Load() {
			return ErrWorkspaceClosed
		}
		return nil
	})
	ctx := agentevents.WithWorkspace(context.Background(), other)
	reply, err := c.HandleMessage(ctx, "/agent write two files", "closed1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(other, "first.txt")); err != nil {
		t.Fatalf("the control write didn't happen: %v\n%s", err, reply)
	}
	if _, err := os.Stat(filepath.Join(other, "second.txt")); err == nil {
		t.Error("a run went on writing in a removed workspace")
	}
	if !strings.Contains(reply, "workspaces") || checked < 2 {
		t.Errorf("the run doesn't say why it stopped (%d checks): %s", checked, reply)
	}

	open.Store(false)
	before := len(m.seen)
	if _, err := c.HandleMessage(ctx, "/agent look around", "closed2"); err != nil {
		t.Fatal(err)
	}
	if len(m.seen) != before {
		t.Error("a run started in a removed workspace")
	}
	// The server's own folder is never closed.
	if _, err := c.HandleMessage(context.Background(), "/agent hello", "closed3"); err != nil || len(m.seen) == before {
		t.Errorf("the default folder: %v", err)
	}
}
