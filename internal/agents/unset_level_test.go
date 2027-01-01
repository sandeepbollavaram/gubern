package agents

import (
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
)

// withUnsetLevelDefault runs a test with the production level for a run
// that carries none (L1, decision D17; E3 review F5), not TestMain's L2
// opt-in for the older tests.
func withUnsetLevelDefault(t *testing.T) {
	t.Helper()
	old := unsetLevel
	unsetLevel = agentevents.LevelL1
	t.Cleanup(func() { unsetLevel = old })
}
