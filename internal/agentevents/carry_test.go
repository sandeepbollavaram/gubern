package agentevents

import (
	"context"
	"testing"
)

// CarryRun moves every run value from the request onto the runtime's
// context. A value left behind silently changes how the run behaves: the
// chat mode once fell off here and an Assist chat ran as Operate.
func TestCarryRun_CarriesEveryRunValue(t *testing.T) {
	src := context.Background()
	src = WithSink(src, func(Event) {})
	src = WithRunID(src, "r1")
	src = WithResume(src, "r0")
	src = WithWorkspace(src, "/ws")
	src = WithNetworkRequest(src, "off")
	src = WithMode(src, ModeAssist)
	dst := CarryRun(context.Background(), src)
	if SinkFrom(dst) == nil || RunIDFrom(dst) != "r1" || ResumeFrom(dst) != "r0" || WorkspaceFrom(dst) != "/ws" ||
		NetworkRequestFrom(dst) != "off" || ModeFrom(dst) != ModeAssist {
		t.Fatalf("lost a run value: sink=%v run=%q resume=%q ws=%q net=%q mode=%q",
			SinkFrom(dst) != nil, RunIDFrom(dst), ResumeFrom(dst), WorkspaceFrom(dst), NetworkRequestFrom(dst), ModeFrom(dst))
	}
}

// The run's principal survives the hop to the runtime's context (browser
// sessions are bound to it; found on the real binary).
func TestCarryRun_Principal(t *testing.T) {
	src := WithPrincipal(context.Background(), "owner")
	if got := PrincipalFrom(CarryRun(context.Background(), src)); got != "owner" {
		t.Fatalf("principal = %q", got)
	}
}
