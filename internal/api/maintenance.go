package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/sandeepbollavaram/vortex/internal/authz"
)

// The maintenance path for Gubern's own configuration (decision D18, R3
// G-15b). Agent and PC-file tools can't change the active configuration;
// this API can, only through a validated, approved, audited change.

// ConfigMaintainer is implemented by the maintenance backend (internal/cmd).
type ConfigMaintainer interface {
	CurrentConfig() (text, sha256 string, err error)
	ProposeConfig(ctx context.Context, text, sessionID, requestedBy string) (approvalID string, err error)
}

// SetConfigMaintainer wires the maintenance backend.
func (s *Server) SetConfigMaintainer(m ConfigMaintainer) { s.configMaintainer = m }

// handleMaintenanceConfigGet serves GET /api/maintenance/config.
func (s *Server) handleMaintenanceConfigGet(w http.ResponseWriter, _ *http.Request) {
	if s.configMaintainer == nil {
		http.Error(w, "maintenance is not available on this server", http.StatusServiceUnavailable)
		return
	}
	text, hash, err := s.configMaintainer.CurrentConfig()
	if err != nil {
		http.Error(w, "could not read the configuration", http.StatusInternalServerError)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"text": text, "sha256": hash})
}

// handleMaintenanceConfigPropose serves POST /api/maintenance/config
// {"text": ...}: it validates the proposal and opens the approval that will
// apply it. Only a person may propose.
func (s *Server) handleMaintenanceConfigPropose(w http.ResponseWriter, r *http.Request) {
	if s.configMaintainer == nil {
		http.Error(w, "maintenance is not available on this server", http.StatusServiceUnavailable)
		return
	}
	who := principalID(r)
	if sub := subjectFrom(r.Context()); sub == nil || sub.Kind != authz.Person {
		s.deny(w, r, http.StatusForbidden, authz.SystemManage, "maintenance-needs-a-person", who)
		return
	}
	var req struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil || strings.TrimSpace(req.Text) == "" {
		http.Error(w, `body must be {"text": "<the whole new configuration>"}`, http.StatusBadRequest)
		return
	}
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	session := "maintenance-" + hex.EncodeToString(b)
	s.recordOwner(r, resSession, session)
	id, err := s.configMaintainer.ProposeConfig(r.Context(), req.Text, session, who)
	if err != nil {
		s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error(), "reason": "config-rejected"})
		return
	}
	s.audit(who, "config.change_proposed", "config", map[string]any{"approval": id, "device": deviceFrom(r.Context())})
	s.writeJSON(w, http.StatusAccepted, map[string]any{"approval_id": id, "session_id": session})
}
