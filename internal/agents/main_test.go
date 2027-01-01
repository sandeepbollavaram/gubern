package agents

import (
	"os"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/testenv"
)

// TestMain keeps undo backups made by any test in this package out of the
// developer's real cache directory, and runs every test with the user config
// and cache dirs in a temporary home (memory stores and the like resolve from
// them).
func TestMain(m *testing.M) {
	_, cleanup, err := testenv.IsolateUserDirs()
	if err != nil {
		panic(err)
	}
	root, err := os.MkdirTemp("", "vortex-agents-backups-")
	if err != nil {
		panic(err)
	}
	backupRoot = func() (string, error) { return root, nil }
	// Most tests here predate autonomy levels and exercise approval-gated
	// tools with no level in the context, so they opt into L2 explicitly.
	// Production runs with no level get L1 (unsetLevel); tests of that
	// default use withUnsetLevelDefault.
	unsetLevel = agentevents.LevelL2
	code := m.Run()
	_ = os.RemoveAll(root)
	cleanup()
	os.Exit(code)
}

func TestUserDirsAreIsolated(t *testing.T) { testenv.RequireIsolated(t) }
