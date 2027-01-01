package agents

import (
	"context"
	"sort"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
)

// Capabilities is what a level lets the model do, computed by the server
// from the same rules levelGate and the loop enforce, so a client shows the
// effective permissions instead of working them out itself.
type Capabilities struct {
	Level  string `json:"level"`
	Intent string `json:"intent"`
	// Free runs without asking; Approval runs only after a person approves
	// the exact action; Prohibited never runs at this level.
	Free       []string `json:"free"`
	Approval   []string `json:"approval"`
	Prohibited []string `json:"prohibited"`
	// Commands are the exact commands pre-authorized by the envelope.
	Commands []string `json:"commands,omitempty"`
	Notes    []string `json:"notes"`
}

// specByName returns a tool's spec from its name (the built-in tools and
// the typed specialists); unknown names read as side-effecting.
func specByName(name string) ToolSpec {
	if s, ok := builtinSpecs[name]; ok {
		return s
	}
	for _, t := range describeSpecialists() {
		if t.Name() == name {
			if s, ok := SpecFor(t); ok {
				return s
			}
		}
	}
	return ToolSpec{Name: name, Risk: RiskExec, SideEffect: true}
}

type noDevOps struct{}

func (noDevOps) DevOps(context.Context, DevOpsCall) (string, error) { return "", nil }

// describeSpecialists builds the specialist tools only to read their specs.
func describeSpecialists() []Tool {
	return specialistTools(SpecialistFuncs{
		Research: func(context.Context, string, func(string)) (string, error) { return "", nil },
		BuildApp: func(context.Context, string, string) (string, error) { return "", nil },
		Pipeline: func(context.Context, string, func(string)) (string, error) { return "", nil },
		DevOps:   noDevOps{},
	}, "")
}

// DescribeLevel lists what each tool may do at level (with intent and, for
// L3/L4, the envelope g).
func DescribeLevel(level, intent string, g *agentevents.Grant) Capabilities {
	c := Capabilities{Level: level, Intent: intent, Free: []string{}, Approval: []string{}, Prohibited: []string{}}
	if g != nil {
		c.Commands = append([]string(nil), g.Commands...)
	}
	for _, name := range KnownToolNames() {
		s := specByName(name)
		read := s.Risk == RiskRead && !s.SideEffect
		switch {
		case intent == agentevents.ModeAsk:
			c.Prohibited = append(c.Prohibited, name)
		case level == agentevents.LevelL0:
			c.Prohibited = append(c.Prohibited, name)
		case level == agentevents.LevelL1:
			switch {
			case read:
				c.Free = append(c.Free, name)
			case askFirstInReadOnly[name]:
				c.Approval = append(c.Approval, name)
			default:
				c.Prohibited = append(c.Prohibited, name)
			}
		case level == agentevents.LevelL2:
			if read {
				c.Free = append(c.Free, name)
			} else {
				c.Approval = append(c.Approval, name)
			}
		case level == agentevents.LevelL3 || level == agentevents.LevelL4:
			switch {
			case g == nil:
				c.Prohibited = append(c.Prohibited, name)
			case read:
				c.Free = append(c.Free, name)
			case !g.Permits(name):
				c.Prohibited = append(c.Prohibited, name)
			case name == "run_terminal" || name == "run_command" || mandatoryApproval(name, s, g, nil):
				// Commands: only the exact pre-authorized ones run freely.
				c.Approval = append(c.Approval, name)
			default:
				c.Free = append(c.Free, name)
			}
		default:
			c.Prohibited = append(c.Prohibited, name)
		}
	}
	sort.Strings(c.Free)
	sort.Strings(c.Approval)
	sort.Strings(c.Prohibited)
	switch {
	case intent == agentevents.ModeAsk:
		c.Notes = append(c.Notes, "Ask answers only: no tools run, whatever the level.")
	case level == agentevents.LevelL0:
		c.Notes = append(c.Notes, "Manual: the model runs nothing and starts nothing. You start every action with a command (for example /ls, /read, /write, /run); each still passes approvals, the sandbox and the protected boundary.")
	case level == agentevents.LevelL1:
		c.Notes = append(c.Notes, "Assisted: the model reads and searches in the selected workspace; research shows its query for approval first; nothing that changes anything runs.")
	case level == agentevents.LevelL2:
		c.Notes = append(c.Notes, "Approval: every consequential action waits for your approval of exactly that action. Workspace trust settings (auto mode in the trusted root) can let routine edits there run without asking.")
	case g == nil:
		c.Notes = append(c.Notes, "L3 and L4 need an authorization envelope created by a person; without one nothing runs.")
	default:
		c.Notes = append(c.Notes, "Autonomous inside the envelope: listed operations run without asking; high-risk, destructive and external actions, and commands not pre-authorized, still wait for a person; anything else is refused. Revocation and expiry stop it at the next step.")
	}
	c.Notes = append(c.Notes,
		"After the run reads web or connector (MCP) content, every consequential action asks a person, and auto-approve can't answer.",
		"The emergency stop halts every run at any level.")
	return c
}
