package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/models"
)

// ModelRegistry is the model registry and the owner's model policy (E5a
// stage 1), implemented in internal/cmd over the AI gateway and the
// settings file.
type ModelRegistry interface {
	Registry() []models.Entry
	Settings() models.Settings
	// Probe asks local model servers what their models can do.
	Probe(ctx context.Context) (int, error)
	// Evaluate measures one local model's tool calling (E5b).
	Evaluate(ctx context.Context, id string) (models.Evaluation, error)
	SetRoles(by string, roles map[string][]string) (models.Settings, error)
	SetOffline(by string, on bool) (models.Settings, error)
}

// SetModels wires the model registry behind /api/models.
func (s *Server) SetModels(m ModelRegistry) { s.models = m }

func (s *Server) modelsReady(w http.ResponseWriter) bool {
	if s.models == nil {
		http.Error(w, "no AI models are configured on this server", http.StatusServiceUnavailable)
		return false
	}
	return true
}

func (s *Server) modelsView() map[string]any {
	reg := s.models.Registry()
	if reg == nil {
		reg = []models.Entry{}
	}
	return map[string]any{"models": reg, "settings": s.models.Settings(), "roles": models.KnownRoles}
}

// handleModels serves GET /api/models: every model with evidence-labelled
// facts, and the policy in force.
func (s *Server) handleModels(w http.ResponseWriter, _ *http.Request) {
	if s.models == nil {
		// No AI provider yet: an empty registry that says so, not an error
		// (the Models page shows how to set one up; M-8). Changing roles,
		// offline or probing still say nothing is configured.
		s.writeJSON(w, http.StatusOK, map[string]any{"models": []models.Entry{}, "roles": models.KnownRoles, "configured": false})
		return
	}
	s.writeJSON(w, http.StatusOK, s.modelsView())
}

// handleModelsProbe serves POST /api/models/probe: local servers only.
func (s *Server) handleModelsProbe(w http.ResponseWriter, r *http.Request) {
	if !s.modelsReady(w) {
		return
	}
	n, err := s.models.Probe(r.Context())
	body := s.modelsView()
	body["probed"] = n
	if err != nil {
		body["probe_error"] = err.Error()
	}
	s.writeJSON(w, http.StatusOK, body)
}

// evaluationWait bounds one evaluation (five cases on a local model).
const evaluationWait = 5 * time.Minute

// handleModelsEvaluate serves POST /api/models/evaluate {"model":
// "provider/model"}: the tool-calling cases against a local model, whose
// result changes which models runs may use. Audited before and after; not
// during the emergency stop.
func (s *Server) handleModelsEvaluate(w http.ResponseWriter, r *http.Request) {
	if !s.modelsReady(w) {
		return
	}
	var req struct {
		Model string `json:"model"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&req); err != nil || req.Model == "" || len(req.Model) > 200 {
		http.Error(w, `body must be {"model": "provider/model"}`, http.StatusBadRequest)
		return
	}
	if !s.refuseWhileStopped(w) {
		return
	}
	if !s.requireAudit(w, r, "models.evaluate.intent", "model:"+req.Model, nil) {
		return
	}
	allowLongResponse(w)
	ctx, cancel := context.WithTimeout(r.Context(), evaluationWait)
	defer cancel()
	ev, err := s.models.Evaluate(ctx, req.Model)
	if err != nil {
		status, reason := http.StatusBadGateway, "evaluation-failed"
		switch {
		case errors.Is(err, models.ErrBadModelID):
			status, reason = http.StatusBadRequest, "bad-model"
		case errors.Is(err, models.ErrUnknownModel):
			status, reason = http.StatusNotFound, "unknown-model"
		case errors.Is(err, models.ErrNotLocal):
			status, reason = http.StatusConflict, "local-only"
		case errors.Is(err, models.ErrEvaluating):
			status, reason = http.StatusConflict, "evaluation-running"
		}
		s.writeJSON(w, status, map[string]string{"error": err.Error(), "reason": reason})
		return
	}
	s.audit(principalID(r), "models.evaluate", "model:"+req.Model, map[string]any{"passed": ev.Passed, "total": ev.Total, "tool_calls_ok": ev.ToolCallsOK})
	body := s.modelsView()
	body["evaluation"] = ev
	s.writeJSON(w, http.StatusOK, body)
}

// handleModelsRoles serves PUT /api/models/roles {"roles": {...}}: which
// models each kind of work uses. Audited before it applies.
func (s *Server) handleModelsRoles(w http.ResponseWriter, r *http.Request) {
	if !s.modelsReady(w) {
		return
	}
	var req struct {
		Roles map[string][]string `json:"roles"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		http.Error(w, `body must be {"roles": {"<role>": ["provider/model", ...]}}`, http.StatusBadRequest)
		return
	}
	if err := models.ValidateRoles(req.Roles); err != nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error(), "reason": "bad-roles"})
		return
	}
	if !s.requireAudit(w, r, "models.roles.intent", "policy:models", map[string]any{"roles": req.Roles}) {
		return
	}
	set, err := s.models.SetRoles(principalID(r), req.Roles)
	if err != nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error(), "reason": "bad-roles"})
		return
	}
	s.audit(principalID(r), "models.roles", "policy:models", map[string]any{"roles": set.Roles, "device": deviceFrom(r.Context())})
	s.writeJSON(w, http.StatusOK, s.modelsView())
}

// handleModelsOffline serves PUT /api/models/offline {"offline": bool}.
// Turning strict offline on narrows egress; turning it off widens it, so
// that needs a person with system:manage, never from a paired device (an
// interface can't grant itself more). Audited before it applies.
func (s *Server) handleModelsOffline(w http.ResponseWriter, r *http.Request) {
	if !s.modelsReady(w) {
		return
	}
	var req struct {
		Offline *bool `json:"offline"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&req); err != nil || req.Offline == nil {
		http.Error(w, `body must be {"offline": true|false}`, http.StatusBadRequest)
		return
	}
	who := principalID(r)
	if !*req.Offline {
		if deviceFrom(r.Context()) != "" {
			s.deny(w, r, http.StatusForbidden, authz.SystemManage, "offline-off-at-pc-only", who)
			return
		}
		if sub := subjectFrom(r.Context()); sub == nil || sub.Kind != authz.Person {
			s.deny(w, r, http.StatusForbidden, authz.SystemManage, "offline-off-needs-a-person", who)
			return
		}
	}
	if !s.requireAudit(w, r, "models.offline.intent", "policy:models", map[string]any{"offline": *req.Offline}) {
		return
	}
	if _, err := s.models.SetOffline(who, *req.Offline); err != nil {
		if errors.Is(err, models.ErrBadModelID) || errors.Is(err, models.ErrUnknownRole) {
			s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		http.Error(w, "could not change the offline setting", http.StatusInternalServerError)
		return
	}
	s.audit(who, "models.offline_"+map[bool]string{true: "on", false: "off"}[*req.Offline], "policy:models", map[string]any{"device": deviceFrom(r.Context())})
	s.writeJSON(w, http.StatusOK, s.modelsView())
}
