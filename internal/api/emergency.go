package api

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/authz"
)

// Emergency stop (decisions D12 and D42, R3 G-17). One call halts all agent
// work: every live run is cancelled, every pending approval is rejected, and
// nothing new runs (the runtime refuses) until a person releases it at the
// computer. Stopping narrows authority, so any principal that may decide
// approvals can stop (a paired phone included), and it never waits on the
// audit log. Releasing widens authority: it needs a person holding
// system:manage, not a device, and fails closed without an audit record
// (decision D19).

// EmergencyState is the emergency-stop state as clients see it.
type EmergencyState struct {
	Stopped bool      `json:"stopped"`
	By      string    `json:"by,omitempty"`
	Reason  string    `json:"reason,omitempty"`
	At      time.Time `json:"at,omitempty"`
}

// EmergencyStopper is implemented by the agent runtime adapter.
type EmergencyStopper interface {
	EmergencyStop(by, reason string) error
	EmergencyRelease(by string) error
	EmergencyState() EmergencyState
}

func (s *Server) stopper(w http.ResponseWriter) (EmergencyStopper, bool) {
	st, ok := s.agentRuntime.(EmergencyStopper)
	if !ok || s.agentRuntime == nil {
		http.Error(w, "the emergency stop needs the agent runtime", http.StatusServiceUnavailable)
		return nil, false
	}
	return st, true
}

// handleEmergencyGet serves GET /api/emergency-stop.
func (s *Server) handleEmergencyGet(w http.ResponseWriter, _ *http.Request) {
	st, ok := s.stopper(w)
	if !ok {
		return
	}
	s.writeJSON(w, http.StatusOK, st.EmergencyState())
}

// handleEmergencyStop serves POST /api/emergency-stop {"reason":...}.
func (s *Server) handleEmergencyStop(w http.ResponseWriter, r *http.Request) {
	st, ok := s.stopper(w)
	if !ok {
		return
	}
	var req struct {
		Reason string `json:"reason"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req) // a reason is optional
	who := principalID(r)
	if err := st.EmergencyStop(who, req.Reason); err != nil {
		// The stop is in force in memory even if it couldn't be saved.
		s.log.Error("emergency stop: saving its state failed", "err", err)
	}
	cancelled := 0
	if s.events != nil {
		cancelled = len(s.events.CancelAll())
	}
	rejected := 0
	if dec, ok := s.agentRuntime.(approvalDecider); ok && s.approvalStore != nil {
		pending, _ := s.approvalStore.List(approvals.Filter{Status: approvals.Pending})
		for _, a := range pending {
			if _, _, err := dec.DecideApproval(r.Context(), a.SessionID, a.ID, false, "",
				approvals.Decider{PrincipalID: who, Channel: "emergency-stop"}); err == nil {
				rejected++
			}
		}
	}
	s.audit(who, "agents.emergency_stop", "agents", map[string]any{
		"reason": req.Reason, "runs_cancelled": cancelled, "approvals_rejected": rejected, "device": deviceFrom(r.Context()),
	})
	s.log.Warn("EMERGENCY STOP", "by", who, "reason", req.Reason, "runs_cancelled", cancelled, "approvals_rejected", rejected)
	s.writeJSON(w, http.StatusOK, map[string]any{
		"state": st.EmergencyState(), "runs_cancelled": cancelled, "approvals_rejected": rejected,
	})
}

// handleEmergencyRelease serves POST /api/emergency-stop/release.
func (s *Server) handleEmergencyRelease(w http.ResponseWriter, r *http.Request) {
	st, ok := s.stopper(w)
	if !ok {
		return
	}
	who := principalID(r)
	// Only a person at the PC releases the stop: the dashboard's session on
	// this machine, not a paired device and not an API key from anywhere
	// (E3 review F4).
	if deviceFrom(r.Context()) != "" || s.atPC(r) != nil {
		s.deny(w, r, http.StatusForbidden, authz.SystemManage, "release-at-the-pc-only", who)
		return
	}
	sub := subjectFrom(r.Context())
	if sub == nil || sub.Kind != authz.Person {
		s.deny(w, r, http.StatusForbidden, authz.SystemManage, "release-needs-a-person", who)
		return
	}
	if !s.requireAudit(w, r, "agents.emergency_release.intent", "agents", nil) {
		return
	}
	if err := st.EmergencyRelease(who); err != nil {
		s.log.Error("emergency stop release failed", "err", err)
		http.Error(w, "could not release the emergency stop", http.StatusInternalServerError)
		return
	}
	s.audit(who, "agents.emergency_release", "agents", nil)
	s.writeJSON(w, http.StatusOK, st.EmergencyState())
}
