package agentevents

import (
	"context"
	"slices"
	"time"
)

// Autonomy (owner decision Q-4; D17, D42). The run's autonomy level and,
// for L3 and L4, its authorization envelope travel in the context next to
// the chat's mode (its interaction intent). The server sets them after
// checking the caller; message text and client fields never can. Every
// tool call is checked against them (agents.levelGate).

type levelKey struct{}

// WithLevel returns ctx carrying the run's autonomy level ("L0".."L4").
func WithLevel(ctx context.Context, level string) context.Context {
	return context.WithValue(ctx, levelKey{}, level)
}

// LevelFrom returns the run's autonomy level, or "" when none was set (the
// level then follows the mode: LevelForMode).
func LevelFrom(ctx context.Context) string {
	l, _ := ctx.Value(levelKey{}).(string)
	return l
}

// EffectiveLevel is the level a run acts at: the one set, else the mode's.
// A run with neither (an internal caller with no chat, as before levels
// existed) reports "".
func EffectiveLevel(ctx context.Context) string {
	if l := LevelFrom(ctx); l != "" {
		return l
	}
	if m := ModeFrom(ctx); m != "" {
		return LevelForMode(m)
	}
	return ""
}

// Grant is an L3 or L4 authorization envelope: what an explicitly
// authorized run may do without asking. The model can't see or change it;
// only a person creates it, and it can be revoked at any time.
type Grant struct {
	ID          string    `json:"id"`
	Level       string    `json:"level"` // L3 (one run) or L4 (scheduled runs)
	SessionID   string    `json:"session_id"`
	PrincipalID string    `json:"principal_id"`
	Task        string    `json:"task"`
	Workspace   string    `json:"workspace,omitempty"`
	Operations  []string  `json:"operations"`         // tool names it may run without asking
	Commands    []string  `json:"commands,omitempty"` // exact commands run_terminal may run without asking
	Network     string    `json:"network"`            // "on" or "off"
	TokenBudget int       `json:"token_budget"`
	MaxSteps    int       `json:"max_steps"`
	MaxDepth    int       `json:"max_depth"`  // child-run depth below the run (0: none)
	MaxFanout   int       `json:"max_fanout"` // children per parent
	Check       string    `json:"check,omitempty"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// Permits reports whether the grant lets tool run without asking.
func (g *Grant) Permits(tool string) bool { return g != nil && slices.Contains(g.Operations, tool) }

// PermitsCommand reports whether command is one of the grant's exact
// pre-authorized commands.
func (g *Grant) PermitsCommand(command string) bool {
	return g != nil && command != "" && slices.Contains(g.Commands, command)
}

// GrantChecker re-checks a grant at each step: revoked or expired grants
// stop authorizing at once (the server's store implements it).
type GrantChecker interface {
	CheckGrant(id string) error
}

type grantKey struct{}

type grantVal struct {
	g     *Grant
	check GrantChecker
}

// WithGrant returns ctx carrying the run's authorization envelope and the
// checker that keeps it honest.
func WithGrant(ctx context.Context, g *Grant, check GrantChecker) context.Context {
	return context.WithValue(ctx, grantKey{}, grantVal{g: g, check: check})
}

// GrantFrom returns the run's grant and its checker (nil when none).
func GrantFrom(ctx context.Context) (*Grant, GrantChecker) {
	v, _ := ctx.Value(grantKey{}).(grantVal)
	return v.g, v.check
}
