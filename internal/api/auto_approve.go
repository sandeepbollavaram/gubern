package api

import (
	"encoding/json"
	"net/http"

	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/autoapprove"
)

// AutoApprove is the owner's "auto-approve everything" switch (owner
// decision D-AUTO1; package autoapprove).
type AutoApprove interface {
	Get() autoapprove.Policy
	Set(enabled bool, principal, via string) (autoapprove.Policy, error)
}

// SetAutoApprove wires the switch behind /api/approvals/auto.
func (s *Server) SetAutoApprove(sw AutoApprove) { s.autoApprove = sw }

// autoApproveView is the switch as clients see it. Every client shows a
// warning while it is on; "available" is false on a server without it.
type autoApproveView struct {
	autoapprove.Policy
	Available bool `json:"available"`
}

func (s *Server) autoApproveView() autoApproveView {
	if s.autoApprove == nil {
		return autoApproveView{}
	}
	return autoApproveView{Policy: s.autoApprove.Get(), Available: true}
}

// handleAutoApproveGet serves GET /api/approvals/auto.
func (s *Server) handleAutoApproveGet(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, s.autoApproveView())
}

// autoApproveRequest is the PUT /api/approvals/auto body.
type autoApproveRequest struct {
	Enabled bool `json:"enabled"`
	// Via labels where the change came from (dashboard, cli, api, tui); a
	// paired device is always "mobile".
	Via string `json:"via,omitempty"`
}

var autoApproveChannels = map[string]bool{"api": true, "dashboard": true, "cli": true, "tui": true}

// handleAutoApproveSet serves PUT /api/approvals/auto.
//
// Turning it ON is allowed only at the PC: a person's own credential (the
// dashboard's browser session, a CLI or API key) holding system:manage, and
// never a paired phone, so a lost or stolen phone cannot switch approvals
// off for everything. Turning it OFF is allowed to anyone who may decide
// approvals, the phone included: stopping is always one tap away. Both are
// audited.
func (s *Server) handleAutoApproveSet(w http.ResponseWriter, r *http.Request) {
	if s.autoApprove == nil {
		http.Error(w, "auto-approve is not available on this server", http.StatusServiceUnavailable)
		return
	}
	var req autoApproveRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	via := req.Via
	if via == "" {
		via = "api"
	}
	if !autoApproveChannels[via] {
		http.Error(w, "via must be one of api, dashboard, cli, tui", http.StatusBadRequest)
		return
	}
	dev := deviceFrom(r.Context())
	if dev != "" {
		via = "mobile"
	}
	who := principalID(r)
	if req.Enabled {
		// On only at the PC, by a person (D-AUTO1): the dashboard's session
		// on this machine, never a device or an API key (E3 review F4).
		// Turning it off is allowed from anywhere.
		if dev != "" || s.atPC(r) != nil {
			s.deny(w, r, http.StatusForbidden, authz.ApprovalsDecide, "auto-approve-on-at-pc-only", who)
			return
		}
		sub := subjectFrom(r.Context())
		if sub == nil || sub.Kind != authz.Person || !s.holds(r, authz.SystemManage) {
			s.deny(w, r, http.StatusForbidden, authz.SystemManage, "auto-approve-needs-the-owner", who)
			return
		}
	}
	// Turning auto-approve on widens authority, so it fails closed without
	// an audit record (D19); turning it off never waits on the audit.
	if req.Enabled && !s.requireAudit(w, r, "approvals.auto_approve.intent", "policy:auto-approve", map[string]any{"via": via}) {
		return
	}
	p, err := s.autoApprove.Set(req.Enabled, who, via)
	if err != nil {
		s.log.Error("auto-approve switch failed", "err", err)
		http.Error(w, "could not change auto-approve", http.StatusInternalServerError)
		return
	}
	action := "approvals.auto_approve_off"
	if p.Enabled {
		action = "approvals.auto_approve_on"
	}
	s.audit(who, action, "policy:auto-approve", map[string]any{"via": via, "device": dev})
	s.log.Warn("auto-approve changed", "enabled", p.Enabled, "by", who, "via", via)
	s.writeJSON(w, http.StatusOK, autoApproveView{Policy: p, Available: true})
}
