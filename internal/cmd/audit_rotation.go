package cmd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/api"
	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/audit"
)

// auditKeyMaintenance rotates the audit signing key through the protected
// maintenance path: a person proposes it with a reason; a HIGH approval
// binds the key being replaced; on approval (used once) the rotation runs
// if that key is still current. The rotation entry in the audit chain is
// its record. No key material ever leaves the process.
type auditKeyMaintenance struct {
	log       *audit.Log
	keyPath   string
	approvals *approvals.Service
	logger    *slog.Logger
	mu        *sync.Mutex // one rotation at a time
	// stopped reports the emergency stop: an approved change waits while it
	// is on, its approval left unused (tenth E3 review, R10-5; an approval
	// can be decided on another node, where this node's stop isn't seen).
	stopped func() bool
}

var errRotationStale = errors.New("maintenance: the audit key changed since this rotation was proposed")

// AuditKeys reports the keys (identifiers, states, fingerprints; never the keys).
func (m auditKeyMaintenance) AuditKeys() (api.AuditKeyState, error) {
	kf, err := audit.LoadKeyFile(m.keyPath)
	if err != nil {
		return api.AuditKeyState{}, err
	}
	st := api.AuditKeyState{Current: m.log.CurrentKID()}
	if st.Current == "" {
		st.Current = "k0"
	}
	st.Keys = append(st.Keys, api.AuditKeyInfo{ID: "k0", State: map[bool]string{true: "active", false: "retired"}[st.Current == "k0"], Derived: true})
	for _, k := range kf.Keys {
		st.Keys = append(st.Keys, api.AuditKeyInfo{ID: k.ID, State: k.State, CreatedAt: k.CreatedAt, RevokedAt: k.RevokedAt, Fingerprint: audit.Fingerprint(k.Key)})
	}
	return st, nil
}

// ProposeRotation opens the approval that will rotate the key.
func (m auditKeyMaintenance) ProposeRotation(ctx context.Context, reason, sessionID, by string) (string, error) {
	reason = strings.TrimSpace(reason)
	if len(reason) < 10 || len(reason) > 500 {
		return "", fmt.Errorf("maintenance: give a reason of 10–500 characters for rotating the audit key")
	}
	from := m.log.CurrentKID()
	if from == "" {
		from = "k0"
	}
	a, err := m.approvals.Create(ctx, approvals.CreateRequest{
		SessionID: sessionID, Risk: "HIGH RISK", HumanRequired: true,
		Action: approvals.Action{
			Tool:        "audit_key_rotate",
			Params:      map[string]any{"from_kid": from, "reason": reason, "requested_by": by},
			Command:     "rotate the audit signing key " + from,
			Description: "Rotate the audit signing key (" + from + " → a new key). History keeps its signatures; new entries use the new key.",
			Preview:     "Reason: " + reason,
		},
	})
	if err != nil {
		return "", err
	}
	go m.await(a, from, reason)
	return a.ID, nil
}

func (m auditKeyMaintenance) await(a approvals.Approval, from, reason string) {
	wctx, cancel := context.WithDeadline(context.Background(), a.ExpiresAt.Add(time.Minute))
	defer cancel()
	done, err := m.approvals.Wait(wctx, a.ID)
	if err != nil || done.Status != approvals.Approved {
		return
	}
	if err := m.apply(done, from, reason); err != nil {
		m.logger.Warn("audit key rotation not done", "approval", a.ID, "err", err)
	}
}

// apply runs an approved rotation once, if the approved key is still current.
func (m auditKeyMaintenance) apply(a approvals.Approval, from, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopped != nil && m.stopped() {
		return errors.New("the emergency stop is on: the approved rotation waits until a person releases it")
	}
	if _, err := m.approvals.Consume(context.Background(), a.ID, "audit-key:"+a.ID); err != nil {
		return fmt.Errorf("approval already used: %w", err)
	}
	cur := m.log.CurrentKID()
	if cur == "" {
		cur = "k0"
	}
	if cur != from {
		return errRotationStale
	}
	k, err := audit.RotateKey(m.log, m.keyPath, a.DecidedBy, reason+" (approval "+a.ID+")")
	if err != nil {
		return err
	}
	m.logger.Warn("audit signing key rotated", "from", from, "to", k.ID, "by", a.DecidedBy)
	return nil
}
