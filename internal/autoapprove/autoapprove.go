// Package autoapprove holds the owner's "auto-approve everything" switch
// (owner decision D-AUTO1, 2026-11-14).
//
// While it is on, every new approval is decided "approved" at once, through
// the same decision path a person uses: the approval service's authorizer
// checks that the owner who turned it on may decide that approval, the
// decision is recorded as that owner with decided_via "auto", and the HMAC
// audit log records it. Auto-approve skips the person, never the guardrails:
// sandbox and policy denials happen before an approval exists, and an
// action whose hash changed after approval still does not run.
//
// It is off by default. Turning it on is allowed only from the PC (a
// person's own credential, not a paired phone; the API enforces this);
// turning it off is allowed from anywhere an approval can be decided.
package autoapprove

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/approvals"
)

// Channel is the decided_via label of an automatic decision. It is the
// approval service's automatic channel, which may never decide an approval
// that requires a person (R3 G-18).
const Channel = approvals.AutomaticChannel

// Policy is the switch's state.
type Policy struct {
	Enabled bool `json:"enabled"`
	// PrincipalID is the person who turned it on; automatic decisions are
	// made, and authorized, as this principal.
	PrincipalID string `json:"principal_id,omitempty"`
	// Since is when it was last turned on or off.
	Since time.Time `json:"since,omitzero"`
	// ChangedBy and ChangedVia record the last change (who, from where).
	ChangedBy  string `json:"changed_by,omitempty"`
	ChangedVia string `json:"changed_via,omitempty"`
	// Decided counts automatic approvals since it was turned on.
	Decided int `json:"decided"`
}

// Switch is the persisted policy. The zero state (no file) is off.
type Switch struct {
	path string

	mu       sync.Mutex
	p        Policy
	watchers []func(Policy)
}

// Open loads the switch from path; a missing file means off. An unreadable
// or corrupt file is an error rather than a silent "off" or "on", so a
// tampered file is noticed.
func Open(path string) (*Switch, error) {
	s := &Switch{path: path}
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return s, nil
	case err != nil:
		return nil, fmt.Errorf("autoapprove: reading %s: %w", path, err)
	}
	if err := json.Unmarshal(b, &s.p); err != nil {
		return nil, fmt.Errorf("autoapprove: %s is not valid: %w", path, err)
	}
	if s.p.Enabled && s.p.PrincipalID == "" {
		return nil, fmt.Errorf("autoapprove: %s is on without an owner", path)
	}
	return s, nil
}

// Get returns the current policy.
func (s *Switch) Get() Policy {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.p
}

// Enabled reports whether automatic approval is on, and as whom.
func (s *Switch) Enabled() (bool, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.p.Enabled, s.p.PrincipalID
}

// Set turns the switch on (as principal) or off, persists it, and tells the
// watchers. via is where the change came from (dashboard, mobile, cli, api).
func (s *Switch) Set(enabled bool, principal, via string) (Policy, error) {
	if enabled && principal == "" {
		return Policy{}, errors.New("autoapprove: turning it on needs the owner's principal")
	}
	s.mu.Lock()
	next := Policy{Enabled: enabled, Since: time.Now().UTC(), ChangedBy: principal, ChangedVia: via}
	if enabled {
		next.PrincipalID = principal
		if s.p.Enabled {
			// Already on: keep its start and count.
			next.Since, next.Decided = s.p.Since, s.p.Decided
		}
	}
	if err := s.save(next); err != nil {
		s.mu.Unlock()
		return s.Get(), err
	}
	s.p = next
	ws := append([]func(Policy){}, s.watchers...)
	s.mu.Unlock()
	for _, w := range ws {
		w(next)
	}
	return next, nil
}

// Count records one automatic approval.
func (s *Switch) Count() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.p.Enabled {
		return
	}
	s.p.Decided++
	_ = s.save(s.p) // the count is informational; the audit log is the record
}

// Watch registers fn for every change.
func (s *Switch) Watch(fn func(Policy)) {
	s.mu.Lock()
	s.watchers = append(s.watchers, fn)
	s.mu.Unlock()
}

// save writes p atomically (temp file and rename), owner-only.
func (s *Switch) save(p Policy) error {
	if s.path == "" {
		return nil
	}
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("autoapprove: %w", err)
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return fmt.Errorf("autoapprove: %w", err)
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("autoapprove: %w", err)
	}
	return nil
}
