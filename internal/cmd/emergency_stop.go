package cmd

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/sandeepbollavaram/vortex/internal/api"
)

// emergencyStopPath is the emergency-stop state beside the other owner
// switches, so a stop survives a restart (R3 G-17).
func emergencyStopPath(keyStorePath string) string {
	return filepath.Join(filepath.Dir(keyStorePath), "emergency-stop.json")
}

// haltFileStopped reports the emergency stop from its durable file, read at
// each call: it holds before the coordinator loads it at start-up and
// follows every stop and release after (the coordinator writes the file
// on each). Unreadable or invalid means stopped, as the coordinator treats
// it.
func haltFileStopped(path string) func() bool {
	return func() bool {
		b, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			return false
		}
		if err != nil {
			return true
		}
		var st struct {
			Stopped bool `json:"stopped"`
		}
		if err := json.Unmarshal(b, &st); err != nil {
			return true
		}
		return st.Stopped
	}
}

// EmergencyStop starts the emergency stop (api.EmergencyStopper).
func (a *agentRuntimeAdapter) EmergencyStop(by, reason string) error {
	return a.rt.Coordinator().Halt(by, reason)
}

// EmergencyRelease ends the emergency stop.
func (a *agentRuntimeAdapter) EmergencyRelease(by string) error {
	return a.rt.Coordinator().Release(by)
}

// EmergencyState reports the emergency stop.
func (a *agentRuntimeAdapter) EmergencyState() api.EmergencyState {
	st := a.rt.Coordinator().HaltState()
	return api.EmergencyState{Stopped: st.Stopped, By: st.By, Reason: st.Reason, At: st.At}
}
