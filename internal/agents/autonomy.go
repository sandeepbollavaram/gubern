package agents

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/approvals"
)

// Autonomy levels L0–L4 (owner decision Q-4; D17, D42), enforced here for
// every tool call, next to the chat's interaction intent (its mode):
//
//	L0 Manual      only what the person directly commands runs (slash
//	               commands); the model runs no tools and starts no runs.
//	L1 Assisted    the model reads and searches; research asks first;
//	               nothing that changes anything runs (the default).
//	L2 Approval    the model may act; every consequential action waits for
//	               an action-bound approval.
//	L3 Autonomous  one explicitly authorized task, inside its grant: the
//	               operations it lists run without asking; anything else is
//	               refused; high-risk, destructive and external actions
//	               still wait for a person.
//	L4 Continuous  L3 for scheduled runs (internal/cmd scheduler).
//
// Narrower always wins: Ask (an intent) runs no tools at any level, and an
// unknown level runs nothing.

// Errors.
var (
	ErrManualLevel = errors.New("agents: L0 Manual: the model doesn't act here; run a command yourself (for example /ls, /read, /run)")
	ErrLevelL1     = errors.New("agents: L1 Assisted only reads (research asks first); raise the chat to L2 to change things")
	ErrNoGrant     = errors.New("agents: L3 and L4 need an authorization envelope (a grant) created by a person")
	ErrGrantScope  = errors.New("agents: this operation isn't in the run's authorization envelope")
	ErrGrantEnded  = errors.New("agents: the run's authorization envelope was revoked or has expired")
	ErrBadLevel    = errors.New("agents: unknown autonomy level")
)

// unsetLevel is the level of a run whose context carries none: L1
// Assisted, the default (D17). Only this package's older unit tests, which
// predate levels, set it to L2 (main_test.go).
var unsetLevel = agentevents.LevelL1

// levelGate decides whether the run's level lets tool run at all.
// userDirected marks a call the person typed (a slash command), as opposed
// to one the model chose.
func levelGate(ctx context.Context, tool Tool, userDirected bool) error {
	spec, _ := SpecFor(innerTool(tool))
	level := agentevents.EffectiveLevel(ctx)
	if level == "" {
		// A run that arrived with no level (an entry point that didn't
		// resolve one) runs at the safe default, never higher (decision
		// D17; E3 review F5).
		level = unsetLevel
	}
	switch level {
	case "", agentevents.LevelL2:
		return nil
	case agentevents.LevelL0:
		if userDirected {
			return nil
		}
		return ErrManualLevel
	case agentevents.LevelL1:
		if readOnlyOffers(spec) {
			return nil
		}
		return ErrLevelL1
	case agentevents.LevelL3, agentevents.LevelL4:
		g, err := liveGrant(ctx)
		if err != nil {
			return err
		}
		if userDirected || (spec.Risk == RiskRead && !spec.SideEffect) || g.Permits(tool.Name()) {
			return nil
		}
		return fmt.Errorf("%w: %s", ErrGrantScope, tool.Name())
	default:
		return ErrBadLevel
	}
}

// liveGrant returns the run's grant after re-checking it is still valid.
func liveGrant(ctx context.Context) (*agentevents.Grant, error) {
	g, chk := agentevents.GrantFrom(ctx)
	if g == nil {
		return nil, ErrNoGrant
	}
	if !time.Now().Before(g.ExpiresAt) {
		return nil, ErrGrantEnded
	}
	if chk != nil {
		if err := chk.CheckGrant(g.ID); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrGrantEnded, err)
		}
	}
	return g, nil
}

// grantLevel reports whether the run acts under an envelope (L3, L4).
func grantLevel(ctx context.Context) bool {
	l := agentevents.EffectiveLevel(ctx)
	return l == agentevents.LevelL3 || l == agentevents.LevelL4
}

// humanOnly: only a person may approve this tool (browser interactions,
// Gubern's or a connector's); the approvals service applies the same rule.
func humanOnly(name string, spec ToolSpec) bool {
	return spec.HumanOnly || approvals.HumanOnlyTool(name)
}

// mandatoryApproval reports whether a call needs a person even inside an
// L3/L4 envelope: high and critical risk, external effects (research, MCP
// actions), and any command that isn't one of the envelope's exact
// pre-authorized commands.
func mandatoryApproval(name string, spec ToolSpec, g *agentevents.Grant, params map[string]any) bool {
	// Human-only tools (browser interactions) are never run on an envelope's
	// authority, whatever the envelope lists (BR-H3).
	if humanOnly(name, spec) {
		return true
	}
	// Ask-always actions ask at every level, an envelope's too (doc 38
	// §13.24 I2).
	if approvals.AskAlwaysTool(name) {
		return true
	}
	if name == "run_terminal" || name == "run_command" {
		cmd, _ := params["command"].(string)
		// Only ASCII spaces and tabs are trimmed: shells treat them as
		// separators, so the trimmed and untrimmed strings run the same
		// thing. strings.TrimSpace also removes Unicode spaces (NBSP, NEL,
		// U+2028), which a shell may pass on as part of an argument, so a
		// different command would run on the grant's authority (FG-6).
		return !g.PermitsCommand(strings.Trim(cmd, " \t"))
	}
	if r := RiskFor(name); r == RiskHigh || r == RiskCritical {
		return true
	}
	// research and run_pipeline reach outside the machine (a URL the model
	// chose), which an envelope never covers, whatever its network setting
	// (sixth E3 review, R6-5).
	if name == "research" || name == "run_pipeline" || (strings.HasPrefix(name, "mcp__") && spec.SideEffect) {
		return true
	}
	return false
}

// mandatoryRequest is the approval asked for a mandatory call inside an
// envelope. Only a person may decide it.
func mandatoryRequest(name string, params map[string]any) ApprovalRequest {
	const why = " (high-risk, external or not pre-authorized, so a person decides)"
	return ApprovalRequest{
		HumanRequired:    true,
		Tool:             name,
		Description:      "the authorized run wants to " + name + describeParams(params) + why,
		AuditDescription: recordDescription(name, "the authorized run wants to "+name, params, why),
		Preview:          fullArgs(params), // every argument in full (R10-1)
		Params:           params,
	}
}

// runTimeout, runTokens and runSteps bound a run: the defaults, narrowed by
// the run's envelope (never widened).
func runTimeout(g *agentevents.Grant) time.Duration {
	d := AgentRunTimeout - 5*time.Second
	if g != nil {
		if left := time.Until(g.ExpiresAt); left < d {
			d = left
		}
	}
	return d
}

func runTokens(g *agentevents.Grant) int {
	n := 250_000
	if g != nil && g.TokenBudget > 0 && g.TokenBudget < n {
		n = g.TokenBudget
	}
	return n
}

func runSteps(g *agentevents.Grant) int {
	if g != nil && g.MaxSteps > 0 && g.MaxSteps < 20 {
		return g.MaxSteps
	}
	return 0 // the loop's default
}
