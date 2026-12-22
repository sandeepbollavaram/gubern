package cmd

// Eighth E3 core security review (2026-11-28): the emergency stop against
// work that starts outside the agent runtime. A test that shows a real
// problem FAILS with a message starting "FINDING:".

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agents"
)

// The emergency stop rejects PENDING approvals and makes the coordinator
// refuse new approvals, but an approval that was already approved and not
// yet consumed stays approved (push() refuses before consuming when the
// audit can't be written, on purpose, "so Recover retries it at the next
// start"). At start, gitPushBackend.Recover pushes every such approval; it
// is started unconditionally in start.go and neither it nor push() reads
// the persisted emergency-stop state. So a push leaves the machine while
// the stop (which survives restarts) is still on.
func TestE3R8_Stop_RecoveredPushRunsDuringPersistedEmergencyStop(t *testing.T) {
	dir, remote := pushRepo(t)
	svc := pushService(t)
	a := leftBehind(t, svc, dir)
	approve(t, svc, a)
	head := gitIn(t, dir, "rev-parse", "HEAD")

	// The stop was on when the process ended (the file start.go loads into
	// the coordinator with SetHaltFile).
	keyStore := filepath.Join(t.TempDir(), "keys.json")
	stop, _ := json.Marshal(agents.HaltState{Stopped: true, By: "owner", Reason: "incident", At: time.Now()})
	if err := os.WriteFile(emergencyStopPath(keyStore), stop, 0o600); err != nil {
		t.Fatal(err)
	}

	// The stop check start.go wires (added with the R8-4 fix).
	b := gitPushBackend{approvals: svc, log: quietLog(), stopped: haltFileStopped(emergencyStopPath(keyStore))}
	b.Recover(context.Background()) // what start.go runs at every start
	if got := gitIn(t, remote, "rev-parse", "main"); got == head {
		t.Errorf("FINDING: with the emergency stop persisted as on (%s), the start-up recovery pushed the approved commit %s "+
			"to the remote: gitPushBackend.Recover/push never consult the stop, and the stop leaves approved-unused approvals approved",
			emergencyStopPath(keyStore), head[:12])
	}
}
