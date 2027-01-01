package agents

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/llm"
)

func p05bTwoWrites() *scriptedModel {
	return &scriptedModel{replies: []llm.ToolChatResult{
		call("1", "write_file", map[string]any{"path": "first.txt", "content": "x"}),
		call("2", "write_file", map[string]any{"path": "second.txt", "content": "x"}),
		{Text: "done"}, {Text: "tested"}, {Text: "VERDICT: APPROVE"},
	}}
}

// A /team run goes on writing after its workspace is removed.
func TestP05b_TeamRunInRemovedWorkspace(t *testing.T) {
	other := t.TempDir()
	c, _ := agentCoord(t, toolGateway{p05bTwoWrites()}, func(context.Context, ApprovalRequest) bool { return true })
	c.SetWorkspaceTools(func(root string) (*ToolRegistry, error) {
		reg := NewToolRegistry()
		return reg, RegisterLocalTools(reg, LocalFSConfig{Root: root})
	})
	c.SetWorkspaceCheck(func(string) error {
		if _, err := os.Stat(filepath.Join(other, "first.txt")); err == nil {
			return ErrWorkspaceClosed
		}
		return nil
	})
	reply, err := c.HandleMessage(agentevents.WithWorkspace(context.Background(), other), "/team write two files", "p05bteam")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(other, "first.txt")); err != nil {
		t.Fatalf("control: %v\n%s", err, reply)
	}
	if _, err := os.Stat(filepath.Join(other, "second.txt")); err == nil {
		t.Error("FINDING: a /team run went on writing after its workspace was removed")
	}
}

// A /team run that is going when the emergency stop starts.
func TestP05b_TeamRunIgnoresEmergencyStop(t *testing.T) {
	m := p05bTwoWrites()
	var c *Coordinator
	var dir string
	c, dir = agentCoord(t, toolGateway{m}, func(context.Context, ApprovalRequest) bool { return true })
	c.SetWorkspaceTools(func(root string) (*ToolRegistry, error) {
		reg := NewToolRegistry()
		return reg, RegisterLocalTools(reg, LocalFSConfig{Root: root})
	})
	sunk := agentevents.WithSink(context.Background(), func(_ agentevents.Event) {
		if _, err := os.Stat(filepath.Join(dir, "first.txt")); err == nil && !c.Halted() {
			_ = c.Halt("p05b", "test")
		}
	})
	reply, err := c.HandleMessage(sunk, "/team write two files", "p05bhalt")
	if err != nil {
		t.Fatal(err)
	}
	if !c.Halted() {
		t.Fatalf("control: never stopped\n%s", reply)
	}
	if _, err := os.Stat(filepath.Join(dir, "second.txt")); err == nil {
		t.Error("FINDING: a /team run wrote a file after the emergency stop")
	}
}
