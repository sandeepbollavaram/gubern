package agentevents

import (
	"context"
	"errors"
	"strings"
)

// Chat modes (R3). The server records one per chat and puts it in the run's
// context; message text can't set it.
const (
	ModeAsk     = "ask"
	ModeAssist  = "assist"
	ModeOperate = "operate"
)

// ValidMode reports whether m is a known mode.
func ValidMode(m string) bool { return m == ModeAsk || m == ModeAssist || m == ModeOperate }

type modeKey struct{}

// WithMode returns ctx carrying the chat's mode.
func WithMode(ctx context.Context, mode string) context.Context {
	return context.WithValue(ctx, modeKey{}, mode)
}

// ModeFrom returns the mode in ctx, or "" (no mode recorded: Operate, the
// behaviour before R3).
func ModeFrom(ctx context.Context) string {
	m, _ := ctx.Value(modeKey{}).(string)
	return m
}

// Autonomy levels (owner decision Q-4, D17, D42). autonomy_level is the
// canonical field; the mode is kept as its backward-compatible alias. Only
// the levels the server enforces today are accepted:
//
//	L1 Assisted = assist (reads; consequential actions are refused, research asks first)
//	L2 Approval = operate (consequential actions each need an action-bound approval)
//
// L0 Manual (user-directed commands, no model-initiated follow-ups), L3
// Autonomous (a bounded run grant) and L4 Continuous (a bounded schedule
// grant) are refused as not available yet: mapping them onto another level
// would present behaviour the server doesn't enforce. Ask (answers only, no
// tools) is an interaction intent, not a level; its level is reported as L1,
// the lowest it can be given that it never acts.
const (
	LevelL0 = "L0"
	LevelL1 = "L1"
	LevelL2 = "L2"
	LevelL3 = "L3"
	LevelL4 = "L4"
)

// ErrLevelUnavailable: a level the server doesn't enforce yet.
var ErrLevelUnavailable = errors.New("this autonomy level isn't available yet (only L1 Assisted and L2 Approval are enforced)")

// ErrLevelUnknown: not an autonomy level.
var ErrLevelUnknown = errors.New(`autonomy_level must be "L1" or "L2" (L0, L3 and L4 aren't available yet)`)

// ModeForLevel returns the mode that enforces level.
func ModeForLevel(level string) (string, error) {
	switch strings.ToUpper(strings.TrimSpace(level)) {
	case LevelL1:
		return ModeAssist, nil
	case LevelL2:
		return ModeOperate, nil
	case LevelL0, LevelL3, LevelL4:
		return "", ErrLevelUnavailable
	default:
		return "", ErrLevelUnknown
	}
}

// LevelForMode reports a mode's autonomy level. Legacy mapping (Q-4): Ask
// and Assist are L1 at most, Operate is L2; anything unknown reports L1, the
// lowest acting level, and never a higher one.
func LevelForMode(mode string) string {
	if mode == ModeOperate {
		return LevelL2
	}
	return LevelL1
}
