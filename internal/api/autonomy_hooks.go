package api

import (
	"errors"
	"io"
	"net/http"
	"sync/atomic"
)

// hookRefusals counts refused webhook calls: an unauthenticated caller must
// not be able to grow the signed audit log, so refusals are counted and
// logged at most once a minute, and only accepted triggers are audited.
var hookRefusals atomic.Int64

var errHolderInactive = errors.New("the grant's person is disabled")

// handleAutonomyHook serves POST /api/autonomy/hooks/{grant} (E6): a webhook
// automation's trigger. It carries no API key: the grant's own token (header
// X-Gubern-Hook-Token, compared in constant time with the stored hash)
// starts one run of the task a person approved, inside the grant's
// envelope; at most one run a minute. The request body is read and dropped:
// it never reaches the model, so a caller can't add instructions.
func (s *Server) handleAutonomyHook(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, http.MaxBytesReader(w, r.Body, 64<<10))
	if s.autonomy == nil {
		http.NotFound(w, r)
		return
	}
	g, slot, err := s.autonomy.HookSlot(r.PathValue("grant"), r.Header.Get("X-Gubern-Hook-Token"))
	if err == nil && !s.grantHolderActive(g) {
		err = errHolderInactive // a disabled person's automation doesn't run (R3-4)
	}
	if err != nil {
		if n := hookRefusals.Add(1); n == 1 || n%100 == 0 {
			s.log.Warn("webhook trigger refused", "refused_so_far", n)
		}
		http.Error(w, "refused", http.StatusForbidden) // same answer for every reason
		return
	}
	if s.events == nil || s.agentRuntime == nil {
		http.Error(w, "agents aren't running on this server", http.StatusServiceUnavailable)
		return
	}
	// Nothing starts during an emergency stop, from a webhook either.
	if st, ok := s.agentRuntime.(EmergencyStopper); ok && st.EmergencyState().Stopped {
		http.Error(w, "an emergency stop is on", http.StatusServiceUnavailable)
		return
	}
	claimed, cerr := s.autonomy.ClaimSlot(g.ID, slot)
	if cerr != nil {
		http.Error(w, "the trigger couldn't be recorded", http.StatusServiceUnavailable)
		return
	}
	if !claimed {
		w.Header().Set("Retry-After", "60")
		http.Error(w, "this automation already ran this minute", http.StatusTooManyRequests)
		return
	}
	s.audit(g.PrincipalID, "autonomy.hook.triggered", "grant:"+g.ID, map[string]any{"slot": slot})
	go s.runScheduled(g, slot, 1)
	s.writeJSON(w, http.StatusAccepted, map[string]any{"grant": g.ID, "slot": slot})
}
