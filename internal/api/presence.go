package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/presence"
)

// At-PC user verification (internal/presence). When a presence service is
// wired, privileged at-PC operations need a WebAuthn confirmation (Windows
// Hello, user verification required) bound to exactly that operation, and
// the API-key step-up no longer counts. When none is wired (the default,
// until a real Windows Hello ceremony has been verified on the machine), the
// API-key step-up stays, with its stated limits (atpc.go).
//
// The flow, for an operation op:
//  1. the dashboard POSTs the operation; the server builds op from the
//     request and the current state, and answers 403 presence-required with
//     a presence_id and a confirm_url on the dedicated listener;
//  2. the person opens the confirm page, reads op and confirms it with the
//     authenticator; the listener verifies the assertion;
//  3. the dashboard POSTs the operation again with the presence_id; the
//     server rebuilds op, and the presence is consumed once, only if op's
//     hash is the one confirmed, from the same session and owner.
//
// The confirmation never replaces the operation's own approval: audit-key
// rotation still needs a person to approve it afterwards.

// SetPresence wires at-PC user verification. nil keeps the API-key step-up.
func (s *Server) SetPresence(p *presence.Service) { s.presence = p }

// SetPresenceUnavailable records that presence was turned on but couldn't
// start. Privileged at-PC operations are then refused (fail closed): the
// owner asked for the stronger check, so the weaker one doesn't stand in.
func (s *Server) SetPresenceUnavailable(why string) { s.presenceBroken = why }

func (s *Server) refusePresenceBroken(w http.ResponseWriter) bool {
	if s.presence == nil && s.presenceBroken != "" {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error":  "at-PC confirmation is turned on but couldn't start (" + s.presenceBroken + "), so this is refused",
			"reason": "presence-unavailable",
		})
		return true
	}
	return false
}

// requireAtPCPresence is atPC plus a confirmation of op. With presence
// wired it creates or consumes the confirmation; without, it falls back to
// the API-key step-up. It writes the refusal and reports false.
func (s *Server) requireAtPCPresence(w http.ResponseWriter, r *http.Request, scope authz.Scope, op presence.Operation, presenceID string) (presence.Proof, bool) {
	who := principalID(r)
	if err := s.atPC(r); err != nil {
		s.deny(w, r, http.StatusForbidden, scope, "not-at-pc", who)
		return presence.Proof{}, false
	}
	if s.refusePresenceBroken(w) {
		return presence.Proof{}, false
	}
	if s.presence == nil {
		return presence.Proof{}, s.requireAtPCStepUp(w, r, scope)
	}
	nonce, _, _ := s.sessionNonce(r)
	op.Owner = who
	if presenceID == "" {
		info, err := s.presence.NewRequest(op, nonce)
		if err != nil {
			reason := "presence-unavailable"
			if errors.Is(err, presence.ErrNotEnrolled) {
				reason = "presence-not-enrolled"
			}
			s.writeJSON(w, http.StatusForbidden, map[string]string{"error": err.Error(), "reason": reason})
			return presence.Proof{}, false
		}
		s.audit(who, "presence.requested", op.Kind, map[string]any{"action_hash": info.Hash})
		s.writeJSON(w, http.StatusForbidden, map[string]any{
			"error":       "confirm this on this computer with Windows Hello",
			"reason":      "presence-required",
			"presence_id": info.ID,
			"action_hash": info.Hash,
			"confirm_url": info.ConfirmURL,
			"expires":     info.Expires,
		})
		return presence.Proof{}, false
	}
	p, err := s.presence.Consume(presenceID, who, nonce, op.Hash())
	if err != nil {
		s.audit(who, "presence.consume_refused", op.Kind, map[string]any{"why": err.Error()})
		s.writeJSON(w, http.StatusForbidden, map[string]string{"error": err.Error(), "reason": "presence-refused"})
		return presence.Proof{}, false
	}
	// Fail closed (review finding 4): the operation doesn't run unless its
	// confirmation is on record.
	if !s.requireAudit(w, r, "presence.consumed", op.Kind, map[string]any{"action_hash": p.Hash, "credential": p.CredentialID}) {
		return presence.Proof{}, false
	}
	return p, true
}

// handlePresenceGet serves GET /api/presence: whether it's on, and the
// owner's authenticators (no keys).
func (s *Server) handlePresenceGet(w http.ResponseWriter, r *http.Request) {
	if err := s.atPC(r); err != nil {
		s.deny(w, r, http.StatusForbidden, authz.SystemManage, "not-at-pc", principalID(r))
		return
	}
	if s.presence == nil {
		s.writeJSON(w, http.StatusOK, map[string]any{"enabled": false})
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{
		"enabled":     true,
		"origin":      s.presence.Origin(),
		"credentials": s.presence.Credentials(principalID(r)),
		"assurance":   presence.Assurance,
	})
}

// handlePresenceEnroll serves POST /api/presence/enroll {"label","reason"}:
// it makes an enrollment request; the person finishes it on the confirm
// page with the code from `gubern presence enroll-code`.
func (s *Server) handlePresenceEnroll(w http.ResponseWriter, r *http.Request) {
	who := principalID(r)
	if err := s.atPC(r); err != nil {
		s.deny(w, r, http.StatusForbidden, authz.SystemManage, "not-at-pc", who)
		return
	}
	if s.presence == nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "at-PC confirmation is not enabled on this server", "reason": "presence-disabled"})
		return
	}
	var req struct {
		Label  string `json:"label"`
		Reason string `json:"reason"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.Reason) == "" {
		req.Reason = "enroll an authenticator"
	}
	nonce, _, _ := s.sessionNonce(r)
	info, err := s.presence.NewRequest(presence.EnrollOperation(who, strings.TrimSpace(req.Label), req.Reason), nonce)
	if err != nil {
		s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	s.audit(who, "presence.enroll_requested", "presence", map[string]any{"action_hash": info.Hash})
	s.writeJSON(w, http.StatusAccepted, info)
}

// handlePresenceStatus serves GET /api/presence/requests/{id}, for the
// session that made the request.
func (s *Server) handlePresenceStatus(w http.ResponseWriter, r *http.Request) {
	who := principalID(r)
	if err := s.atPC(r); err != nil {
		s.deny(w, r, http.StatusForbidden, authz.SystemManage, "not-at-pc", who)
		return
	}
	if s.presence == nil {
		http.NotFound(w, r)
		return
	}
	nonce, _, _ := s.sessionNonce(r)
	st, err := s.presence.Status(r.PathValue("id"), who, nonce)
	if err != nil {
		s.writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]string{"status": st})
}

// handlePresenceRevoke serves POST /api/presence/credentials/{id}/revoke
// {"reason","presence_id"}: confirmed by an enrolled authenticator, for
// exactly that credential.
func (s *Server) handlePresenceRevoke(w http.ResponseWriter, r *http.Request) {
	who := principalID(r)
	if s.presence == nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "at-PC confirmation is not enabled on this server", "reason": "presence-disabled"})
		return
	}
	var req struct {
		Reason     string `json:"reason"`
		PresenceID string `json:"presence_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	id := r.PathValue("id")
	label := ""
	for _, c := range s.presence.Credentials(who) {
		if c.ID == id && c.RevokedAt == nil {
			label = c.Label
		}
	}
	op := presence.RevokeOperation(who, id, label, req.Reason)
	p, ok := s.requireAtPCPresence(w, r, authz.SystemManage, op, req.PresenceID)
	if !ok {
		return
	}
	if err := s.presence.Revoke(p, who, id); err != nil {
		code := http.StatusUnprocessableEntity
		if errors.Is(err, presence.ErrAudit) {
			code = http.StatusServiceUnavailable
		}
		s.writeJSON(w, code, map[string]string{"error": err.Error()})
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]string{"status": "revoked"})
}
