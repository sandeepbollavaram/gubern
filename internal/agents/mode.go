package agents

import (
	"context"
	"errors"
	"fmt"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
)

// Chat modes (R3), set by the server per chat, never by message text:
//
//   - Ask: answers only; no tools at all.
//   - Assist: read and analyse; only read-class tools without side effects.
//   - Operate: may change files and run commands, each risky step still
//     behind its approval.
//
// The mode travels in the run's context (agentevents.WithMode) and is
// checked at every point a tool can run: the direct path
// (ExecuteLocalTool), the agent loop (runLoopCall, and the tools it offers),
// and the routes that change things (team, build, DevOps, pipeline,
// orchestration).

// ErrModeForbids is returned when the chat's mode doesn't allow an action.
var ErrModeForbids = errors.New("agents: this chat's mode doesn't allow that")

// ModeAllows reports whether mode lets tool run. An unknown mode or a tool
// without a spec is refused outside Operate.
func ModeAllows(mode string, tool Tool) error {
	switch mode {
	case "", agentevents.ModeOperate:
		return nil
	case agentevents.ModeAsk:
		return fmt.Errorf("%w: Ask mode uses no tools (%s)", ErrModeForbids, tool.Name())
	case agentevents.ModeAssist:
		s, ok := SpecFor(innerTool(tool))
		if ok && readOnlyOffers(s) {
			return nil
		}
		return fmt.Errorf("%w: Assist mode only reads; %s changes things (switch the chat to Operate)", ErrModeForbids, tool.Name())
	default:
		return fmt.Errorf("%w: unknown mode %q", ErrModeForbids, mode)
	}
}

// askFirstInReadOnly are the tools a read-only run (an Assist chat, L1) is
// offered although they aren't plain reads, because they never act without
// a person's approval of the exact request: research sends a model-written
// query to web search. The legacy keyword route ran research in Assist on
// the person's own words; on the one engine (R3 G-5) the model writes the
// query, so it is shown and approved first. Nothing on this list may change
// the machine or the workspace.
var askFirstInReadOnly = map[string]bool{"research": true}

// readOnlyOffers reports whether a read-only run may offer a tool: a plain
// read, or one of the always-approved external reads above.
func readOnlyOffers(s ToolSpec) bool {
	return (s.Risk == RiskRead && !s.SideEffect) || askFirstInReadOnly[s.Name]
}

// innerTool unwraps a policy wrapper so its spec is the wrapped tool's.
func innerTool(t Tool) Tool {
	if pt, ok := t.(policyTool); ok {
		return pt.inner
	}
	return t
}

// modeCheck is ModeAllows for the mode in ctx.
func modeCheck(ctx context.Context, tool Tool) error {
	return ModeAllows(agentevents.ModeFrom(ctx), tool)
}

// modeRefusal is the reply when a route that changes things is asked for in
// Ask or Assist mode.
func modeRefusal(mode, what string) string {
	return fmt.Sprintf("This chat is in %s mode, which doesn't %s. Switch the chat to Operate to do that.", modeLabel(mode), what)
}

func modeLabel(mode string) string {
	switch mode {
	case agentevents.ModeAsk:
		return "Ask"
	case agentevents.ModeAssist:
		return "Assist"
	default:
		return "Operate"
	}
}
