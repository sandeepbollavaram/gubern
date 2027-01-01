package api

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/autonomy"
)

// ForgeJob mirrors a forge.Job for the API (kept here so api stays decoupled
// from the forge package).
type ForgeJob struct {
	ID              string          `json:"id"`
	Message         string          `json:"message"`
	State           string          `json:"state"`
	Progress        string          `json:"progress"`
	ProgressHistory []string        `json:"progress_history,omitempty"`
	Questions       []ForgeQuestion `json:"questions,omitempty"`
	Result          string          `json:"result,omitempty"`
	DurationMs      int64           `json:"duration_ms,omitempty"`
	Error           string          `json:"error,omitempty"`
}

// ForgeQuestion is a structured clarifying question for option-selection UIs.
type ForgeQuestion struct {
	Question string   `json:"question"`
	Options  []string `json:"options,omitempty"`
	Key      string   `json:"key"`
}

// ForgeRuntime is the subset of the forge job manager the API needs. The wiring
// in start.go adapts *forge.JobManager to this interface.
type ForgeRuntime interface {
	Submit(ctx context.Context, message, sessionID string, chatID int64) string
	Get(id string) (ForgeJob, bool)
	List() []ForgeJob
}

// SetForgeRuntime wires the forge job manager backing the /api/forge endpoints.
// When nil, those endpoints return 503.
func (s *Server) SetForgeRuntime(rt ForgeRuntime) { s.forgeRuntime = rt }

// forgeBuildRequest is the POST /api/forge/build body.
type forgeBuildRequest struct {
	Message   string `json:"message"`
	SessionID string `json:"session_id"`
	ChatID    int64  `json:"chat_id"`
}

// handleForgeBuild starts a build asynchronously and returns the job id.
func (s *Server) handleForgeBuild(w http.ResponseWriter, r *http.Request) {
	if s.forgeRuntime == nil {
		http.Error(w, "forge not configured", http.StatusServiceUnavailable)
		return
	}
	var req forgeBuildRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if req.Message == "" {
		http.Error(w, "message is required", http.StatusBadRequest)
		return
	}
	// A build attached to a session writes into it: the session must be the
	// caller's (or the caller holds agents:run on "*").
	if req.SessionID != "" {
		if !validSessionID(req.SessionID) {
			http.Error(w, "invalid session_id", http.StatusBadRequest)
			return
		}
		if !s.claim(w, r, authz.AgentsRun, resSession, req.SessionID) {
			return
		}
	}
	// A build generates code and runs a toolchain: nothing starts during
	// the emergency stop, and it needs L2 (Operate) for this chat or person,
	// like any change (D17, D42; E3 round 2, R2-6).
	if st, ok := s.agentRuntime.(EmergencyStopper); ok && st.EmergencyState().Stopped {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "the emergency stop is on: nothing new starts until a person releases it at the PC", "reason": "emergency-stop"})
		return
	}
	auto, aerr := s.resolveAutonomy(r, req.SessionID, "", "", "", req.Message)
	if aerr != nil {
		http.Error(w, "resolving the autonomy level failed", http.StatusInternalServerError)
		return
	}
	if autonomy.Rank(auto.Level) < autonomy.Rank(agentevents.LevelL2) {
		s.writeJSON(w, http.StatusForbidden, map[string]string{
			"error":  "a Forge build writes code and runs a build, which needs L2 (Operate); this is " + auto.Level + ". Raise the chat's level first.",
			"reason": "level-too-low",
		})
		return
	}
	id := s.forgeRuntime.Submit(r.Context(), req.Message, req.SessionID, req.ChatID)
	s.recordOwner(r, resJob, id)
	s.writeJSON(w, http.StatusOK, map[string]any{"job_id": id, "status": "started"})
}

// handleForgeStatus returns the status of a single job.
func (s *Server) handleForgeStatus(w http.ResponseWriter, r *http.Request) {
	if s.forgeRuntime == nil {
		http.Error(w, "forge not configured", http.StatusServiceUnavailable)
		return
	}
	id := r.PathValue("id")
	if !s.requireAccess(w, r, authz.RunsRead, resJob, id) {
		return
	}
	job, ok := s.forgeRuntime.Get(id)
	if !ok {
		http.Error(w, "job not found", http.StatusNotFound)
		return
	}
	s.writeJSON(w, http.StatusOK, job)
}

// handleForgeJobs returns recent build jobs.
func (s *Server) handleForgeJobs(w http.ResponseWriter, r *http.Request) {
	if s.forgeRuntime == nil {
		// Without Forge there are simply no builds: a list, not an error
		// (pages poll this; M-8). Starting a build still says it isn't
		// configured.
		s.writeJSON(w, http.StatusOK, map[string]any{"jobs": []ForgeJob{}, "configured": false})
		return
	}
	jobs := []ForgeJob{}
	for _, j := range s.forgeRuntime.List() {
		if s.canAccess(r, authz.RunsRead, resJob, j.ID) {
			jobs = append(jobs, j)
		}
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"jobs": jobs})
}
