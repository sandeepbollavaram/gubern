package api

import (
	"net/http"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/autonomy"
)

// refuseWhileStopped writes 409 and returns false while the emergency stop
// is on. It is the stop check alone, for actions that aren't a matter of
// autonomy level (starting an MCP server, say).
func (s *Server) refuseWhileStopped(w http.ResponseWriter) bool {
	if st, ok := s.agentRuntime.(EmergencyStopper); ok && st.EmergencyState().Stopped {
		s.writeJSON(w, http.StatusConflict, map[string]string{
			"error":  "the emergency stop is on: nothing new starts until a person releases it at the PC",
			"reason": "emergency-stop",
		})
		return false
	}
	return true
}

// requireStartable is the start gate for routes that start agent work
// outside the chat loop (DevOps commands, orchestration, pipeline analysis):
// nothing new starts during the emergency stop, and the work needs L2
// (Operate) for the session, or for the person when there is none, the same
// rule Forge builds follow (E3 round 2, R2-6; round 3, R3-6). what names the
// work in the refusal. It writes the refusal and returns false when the
// request may not start.
func (s *Server) requireStartable(w http.ResponseWriter, r *http.Request, sessionID, what string) bool {
	if !s.refuseWhileStopped(w) {
		return false
	}
	auto, err := s.resolveAutonomy(r, sessionID, "", "", "", "")
	if err != nil {
		http.Error(w, "resolving the autonomy level failed", http.StatusInternalServerError)
		return false
	}
	if autonomy.Rank(auto.Level) < autonomy.Rank(agentevents.LevelL2) {
		s.writeJSON(w, http.StatusForbidden, map[string]string{
			"error":  what + " needs L2 (Operate); this is " + auto.Level + ". Raise your level first.",
			"reason": "level-too-low",
		})
		return false
	}
	return true
}
