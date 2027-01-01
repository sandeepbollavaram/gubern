package agentevents

import (
	"errors"
	"testing"
)

// Q-4 legacy mapping: never to a higher level; unavailable levels refused.
func TestAutonomyLevels(t *testing.T) {
	for lvl, mode := range map[string]string{"L1": ModeAssist, "l1": ModeAssist, " L2 ": ModeOperate} {
		if got, err := ModeForLevel(lvl); err != nil || got != mode {
			t.Errorf("%q → %q %v, want %q", lvl, got, err, mode)
		}
	}
	for _, lvl := range []string{"L0", "L3", "L4"} {
		if _, err := ModeForLevel(lvl); !errors.Is(err, ErrLevelUnavailable) {
			t.Errorf("%s: %v, want unavailable", lvl, err)
		}
	}
	for _, lvl := range []string{"", "L5", "operate", "2"} {
		if _, err := ModeForLevel(lvl); !errors.Is(err, ErrLevelUnknown) {
			t.Errorf("%q: %v, want unknown", lvl, err)
		}
	}
	for mode, lvl := range map[string]string{ModeAsk: "L1", ModeAssist: "L1", ModeOperate: "L2", "": "L1", "admin": "L1"} {
		if got := LevelForMode(mode); got != lvl {
			t.Errorf("mode %q → %s, want %s", mode, got, lvl)
		}
	}
}
