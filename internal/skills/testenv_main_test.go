package skills

import (
	"os"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/testenv"
)

// TestMain runs this package's tests with the user config and cache dirs in a
// temporary home, so no test reads or writes the developer's real Gubern
// state (audit log, keys, databases).
func TestMain(m *testing.M) { os.Exit(testenv.RunIsolated(m)) }

func TestUserDirsAreIsolated(t *testing.T) { testenv.RequireIsolated(t) }
