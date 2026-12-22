package agents

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
)

// Decision D17: channel messages run in Assist unless their channel is
// configured otherwise; a mode the server already chose is kept.
func TestChannelMode_DefaultsAndOverrides(t *testing.T) {
	c, _ := localCoord(t, nil)
	rt, err := NewRuntime(RuntimeConfig{Bus: NewBus(), Coordinator: c})
	if err != nil {
		t.Fatal(err)
	}
	if got := rt.ChannelMode("telegram"); got != agentevents.ModeAssist {
		t.Errorf("unconfigured = %q, want assist", got)
	}
	rt.SetChannelModes("ask", map[string]string{"telegram": "operate", "discord": "bogus"})
	for ch, want := range map[string]string{"telegram": "operate", "discord": "ask", "slack": "ask"} {
		if got := rt.ChannelMode(ch); got != want {
			t.Errorf("%s = %q, want %q", ch, got, want)
		}
	}
	rt.SetChannelModes("nonsense", nil)
	if got := rt.ChannelMode("whatsapp"); got != agentevents.ModeAssist {
		t.Errorf("invalid default = %q, want assist", got)
	}
	kept := rt.ChannelContext(agentevents.WithMode(context.Background(), agentevents.ModeOperate), "telegram")
	if agentevents.ModeFrom(kept) != agentevents.ModeOperate {
		t.Error("a mode the server set was replaced")
	}
}

// A channel message under the default can't change files.
func TestChannelMode_DefaultChannelCantWrite(t *testing.T) {
	c, dir := localCoord(t, func(context.Context, ApprovalRequest) bool { return true })
	rt, err := NewRuntime(RuntimeConfig{Bus: NewBus(), Coordinator: c})
	if err != nil {
		t.Fatal(err)
	}
	ctx := rt.ChannelContext(context.Background(), "telegram")
	if _, err := c.HandleMessage(ctx, "/write note.txt hello", "telegram:1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "note.txt")); err == nil {
		t.Fatal("a channel message wrote a file under the Assist default")
	}
	// Configured to operate, a sender not linked to any person still runs
	// at the default (E3 round 2, R2-8): no write.
	rt.SetChannelModes("assist", map[string]string{"telegram": "operate"})
	if _, err := c.HandleMessage(rt.ChannelContextFor(context.Background(), "telegram", "1"), "/write note.txt hello", "telegram:1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "note.txt")); err == nil {
		t.Fatal("an unlinked sender wrote a file at the operate channel's level")
	}
	// A sender linked to a person who chose L2: the same message writes
	// (behind its approval); a person who chose L1 caps the channel.
	rt.SetChannelPersonLevel(func(channel, subject string) (string, bool) {
		if subject == "2" {
			return "L1", true
		}
		return "L2", subject == "1"
	})
	if _, err := c.HandleMessage(rt.ChannelContextFor(context.Background(), "telegram", "1"), "/write note.txt hello", "telegram:1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "note.txt")); err != nil {
		t.Fatalf("operate channel, L2 person, didn't write: %v", err)
	}
	if lvl := agentevents.EffectiveLevel(rt.ChannelContextFor(context.Background(), "telegram", "2")); lvl != "L1" {
		t.Fatalf("a person at L1 on an operate channel runs at %s, want L1", lvl)
	}
}
