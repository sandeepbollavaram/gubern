package agents

import (
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/llm"
)

// F8 and Q-4 together (owner, 2026-11-29): a generic shell command always
// goes to a person, but a command the person listed word for word in an
// L3 grant at the PC is that approval already, and runs without asking.
// Anything added to it, or merely resembling it, asks.
func TestShellPolicy_EnvelopeExactCommandOnly(t *testing.T) {
	g := l3Grant("run_terminal")
	g.Commands = []string{"echo ok"}
	run := func(cmd string) (asked []ApprovalRequest, res LoopResult) {
		asked, _, res = levelRun(t, grantCtx(agentevents.LevelL3, g, &checker{}),
			call("c1", "run_terminal", map[string]any{"command": cmd}), llm.ToolChatResult{Text: "done"})
		return asked, res
	}
	asked, res := run("echo ok")
	if len(asked) != 0 {
		t.Fatalf("the pre-authorized command asked: %+v", asked)
	}
	if len(res.Steps) == 0 || res.Steps[0].Outcome != "ok" || !strings.Contains(res.Steps[0].Observed, "ok") {
		t.Fatalf("the pre-authorized command didn't run: %+v", res.Steps)
	}
	for _, other := range []string{"echo ok && whoami", "echo  ok", "echo ok; whoami", "echo OK", "echo ok | more"} {
		asked, _ := run(other)
		if len(asked) != 1 || !asked[0].HumanRequired {
			t.Errorf("%q: asked = %+v, want one person-only approval", other, asked)
		}
	}
}
