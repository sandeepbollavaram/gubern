package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/presence"
)

// Audit-key rotation over the maintenance API: the key state (identifiers
// and fingerprints only) and a rotation proposal, which a person approves.

// AuditKeyInfo is one audit signing key as clients see it.
type AuditKeyInfo struct {
	ID          string     `json:"kid"`
	State       string     `json:"state"`
	Derived     bool       `json:"derived,omitempty"` // k0: derived from the master key, not stored
	CreatedAt   time.Time  `json:"created_at,omitempty"`
	RevokedAt   *time.Time `json:"revoked_at,omitempty"`
	Fingerprint string     `json:"fingerprint,omitempty"`
}

// AuditKeyState is GET /api/maintenance/audit-key.
type AuditKeyState struct {
	Current string         `json:"current"`
	Keys    []AuditKeyInfo `json:"keys"`
}

// AuditKeyMaintainer is implemented in internal/cmd.
type AuditKeyMaintainer interface {
	AuditKeys() (AuditKeyState, error)
	ProposeRotation(ctx context.Context, reason, sessionID, by string) (string, error)
}

// SetAuditKeyMaintainer wires audit-key rotation.
func (s *Server) SetAuditKeyMaintainer(m AuditKeyMaintainer) { s.auditKeys = m }

func (s *Server) handleAuditKeyGet(w http.ResponseWriter, _ *http.Request) {
	if s.auditKeys == nil {
		http.Error(w, "audit-key maintenance is not available on this server", http.StatusServiceUnavailable)
		return
	}
	st, err := s.auditKeys.AuditKeys()
	if err != nil {
		http.Error(w, "reading the audit keys failed", http.StatusInternalServerError)
		return
	}
	s.writeJSON(w, http.StatusOK, st)
}

// handleAuditKeyRotate serves POST /api/maintenance/audit-key {"reason"}: a
// person at the computer proposes a rotation; it runs after a person
// approves it (an action-bound, single-use, human-only approval).
func (s *Server) handleAuditKeyRotate(w http.ResponseWriter, r *http.Request) {
	if s.auditKeys == nil {
		http.Error(w, "audit-key maintenance is not available on this server", http.StatusServiceUnavailable)
		return
	}
	who := principalID(r)
	if err := s.atPC(r); err != nil {
		s.deny(w, r, http.StatusForbidden, authz.SystemManage, "not-at-pc", who)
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
	// The operation is rebuilt from the current key on every call: if the
	// key rotated after the person confirmed, the hash differs and the
	// confirmation doesn't apply.
	st, err := s.auditKeys.AuditKeys()
	if err != nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	op := presence.Operation{
		Kind:    "audit_key_rotate",
		Target:  "audit log signing key",
		Summary: "Rotate the audit signing key (old entries stay verifiable)",
		Params:  map[string]string{"from_kid": st.Current},
		Reason:  req.Reason,
	}
	// The owner, in person, in the dashboard at this computer, confirming
	// this exact rotation with Windows Hello (presence.go), or, while that
	// isn't enabled, freshly re-authenticated (atpc.go). Not a script holding
	// a key, a phone, a channel, or a request relayed from elsewhere.
	if _, ok := s.requireAtPCPresence(w, r, authz.SystemManage, op, req.PresenceID); !ok {
		return
	}
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	session := "maintenance-" + hex.EncodeToString(b)
	s.recordOwner(r, resSession, session)
	id, err := s.auditKeys.ProposeRotation(r.Context(), req.Reason, session, who)
	if err != nil {
		s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	s.audit(who, "audit.key.rotation_proposed", "audit", map[string]any{"approval": id})
	s.writeJSON(w, http.StatusAccepted, map[string]any{"approval_id": id, "session_id": session})
}
