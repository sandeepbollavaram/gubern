package cmd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/audit"
	"github.com/sandeepbollavaram/vortex/internal/config"
)

// configMaintenance is the one sanctioned way to change Gubern's active
// configuration from inside Gubern (decision D18, R3 G-15b). Ordinary file
// tools can't touch it (the protected boundary). Here:
//  1. a person proposes the new text; it is validated before anything else;
//  2. a HIGH-risk approval shows the change (a line diff) and binds the exact
//     current and new contents by hash;
//  3. on approval the change is re-checked (the file must still be what the
//     person saw, the new text must still validate), its audit record is
//     written first (decision D19), the approval is claimed once, and the
//     file is replaced atomically with a rollback copy beside it;
//  4. the running server reloads it.
//
// A proposal's text lives only in memory until applied: approvals left
// pending at a restart are cancelled by the approval service, so nothing is
// applied that the person can't see again.
type configMaintenance struct {
	path      string
	approvals *approvals.Service
	audit     *audit.Log
	reload    func() error
	log       *slog.Logger
	// stopped reports the emergency stop: an approved change waits while it
	// is on, its approval left unused (tenth E3 review, R10-5; an approval
	// can be decided on another node, where this node's stop isn't seen).
	stopped func() bool
}

// Maintenance errors.
var (
	errConfigUnchanged = errors.New("maintenance: the proposed configuration is the same as the current one")
	errConfigInvalid   = errors.New("maintenance: the proposed configuration is not valid")
	errConfigChanged   = errors.New("maintenance: the configuration changed since this proposal")
)

func sha(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// CurrentConfig returns the active configuration's text and hash.
func (m configMaintenance) CurrentConfig() (string, string, error) {
	b, err := os.ReadFile(m.path)
	if err != nil {
		return "", "", err
	}
	return string(b), sha(b), nil
}

// validate checks text as a configuration file next to the real one (so
// relative references resolve the same way).
func (m configMaintenance) validate(text string) error {
	f, err := os.CreateTemp(filepath.Dir(m.path), ".gubern-maintenance-*.cue")
	if err != nil {
		return err
	}
	name := f.Name()
	defer func() { _ = os.Remove(name) }()
	if _, err := f.WriteString(text); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if _, err := config.Load(name); err != nil {
		return fmt.Errorf("%w: %v", errConfigInvalid, err)
	}
	return nil
}

// ProposeConfig validates text and opens the approval that will apply it.
func (m configMaintenance) ProposeConfig(ctx context.Context, text, sessionID, requestedBy string) (string, error) {
	cur, curHash, err := m.CurrentConfig()
	if err != nil {
		return "", err
	}
	if text == cur {
		return "", errConfigUnchanged
	}
	if err := m.validate(text); err != nil {
		return "", err
	}
	newHash := sha([]byte(text))
	diff := lineDiff(cur, text, 2600)
	if diff == "" {
		// Too large to show whole on a card: refused, never summarised or
		// cut (doc 38 §13.21 R14-4).
		return "", approvals.ErrCardTooLarge
	}
	a, err := m.approvals.Create(ctx, approvals.CreateRequest{
		SessionID: sessionID,
		Risk:      "HIGH RISK",
		Workspace: filepath.Dir(m.path),
		Action: approvals.Action{
			Tool:        "config_change",
			Params:      map[string]any{"path": m.path, "from": curHash, "to": newHash, "requested_by": requestedBy},
			Command:     "replace " + m.path,
			Description: "Change Gubern's configuration (" + filepath.Base(m.path) + ")",
			Preview:     diff,
		},
	})
	if err != nil {
		return "", err
	}
	go m.await(a, text, curHash)
	return a.ID, nil
}

func (m configMaintenance) await(a approvals.Approval, text, fromHash string) {
	wctx, cancel := context.WithDeadline(context.Background(), a.ExpiresAt.Add(time.Minute))
	defer cancel()
	done, err := m.approvals.Wait(wctx, a.ID)
	if err != nil || done.Status != approvals.Approved {
		return
	}
	if err := m.apply(done, text, fromHash); err != nil {
		m.log.Warn("configuration change not applied", "approval", a.ID, "err", err)
	}
}

// apply writes an approved change: audit first, claim once, re-check,
// replace atomically with a rollback copy, reload.
func (m configMaintenance) apply(a approvals.Approval, text, fromHash string) error {
	ctx := context.Background()
	if m.stopped != nil && m.stopped() {
		return errors.New("the emergency stop is on: the approved configuration change waits until a person releases it")
	}
	detail := map[string]any{"path": m.path, "approval": a.ID, "from": fromHash, "to": sha([]byte(text))}
	if m.audit != nil {
		if err := m.audit.Append(ctx, a.DecidedBy, "config.change.intent", m.path, detail); err != nil {
			return fmt.Errorf("audit unavailable (decision D19): %w", err)
		}
	}
	if _, err := m.approvals.Consume(ctx, a.ID, "config:"+a.ID); err != nil {
		return fmt.Errorf("approval already used: %w", err)
	}
	cur, err := os.ReadFile(m.path)
	if err != nil {
		return err
	}
	if sha(cur) != fromHash {
		m.auditDone(ctx, a, "config.change_refused", detail, "changed-since-proposal")
		return errConfigChanged
	}
	if err := m.validate(text); err != nil {
		m.auditDone(ctx, a, "config.change_refused", detail, "invalid")
		return err
	}
	if err := os.WriteFile(m.path+".bak", cur, 0o600); err != nil {
		return fmt.Errorf("writing the rollback copy: %w", err)
	}
	tmp := m.path + ".new"
	if err := os.WriteFile(tmp, []byte(text), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, m.path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if m.reload != nil {
		if rerr := m.reload(); rerr != nil {
			detail["reload_error"] = rerr.Error()
		}
	}
	m.auditDone(ctx, a, "config.changed", detail, "")
	m.log.Warn("configuration changed through maintenance", "path", m.path, "approval", a.ID, "by", a.DecidedBy)
	return nil
}

func (m configMaintenance) auditDone(ctx context.Context, a approvals.Approval, action string, detail map[string]any, reason string) {
	if m.audit == nil {
		return
	}
	if reason != "" {
		detail["reason"] = reason
	}
	_ = m.audit.Append(ctx, a.DecidedBy, action, m.path, detail)
}

// lineDiff is a compact line diff of a and b ("- old", "+ new") for the
// approval preview. It is the whole change or nothing: "" when the change
// is too large to diff, or its diff is over max bytes, and the proposal is
// then refused; a person approves only what they can see (doc 38 §13.21
// R14-4). Lines the two share at the start and end are skipped first, so a
// small edit to a large file still diffs.
func lineDiff(a, b string, limit int) string {
	al, bl := strings.Split(a, "\n"), strings.Split(b, "\n")
	for len(al) > 0 && len(bl) > 0 && al[0] == bl[0] {
		al, bl = al[1:], bl[1:]
	}
	for len(al) > 0 && len(bl) > 0 && al[len(al)-1] == bl[len(bl)-1] {
		al, bl = al[:len(al)-1], bl[:len(bl)-1]
	}
	if len(al)*len(bl) > 4_000_000 {
		return ""
	}
	// Longest common subsequence table.
	lcs := make([][]int, len(al)+1)
	for i := range lcs {
		lcs[i] = make([]int, len(bl)+1)
	}
	for i := len(al) - 1; i >= 0; i-- {
		for j := len(bl) - 1; j >= 0; j-- {
			if al[i] == bl[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else if lcs[i+1][j] >= lcs[i][j+1] {
				lcs[i][j] = lcs[i+1][j]
			} else {
				lcs[i][j] = lcs[i][j+1]
			}
		}
	}
	var out strings.Builder
	i, j := 0, 0
	for i < len(al) || j < len(bl) {
		switch {
		case i < len(al) && j < len(bl) && al[i] == bl[j]:
			i++
			j++
		case j < len(bl) && (i == len(al) || lcs[i][j+1] >= lcs[i+1][j]):
			out.WriteString("+ " + bl[j] + "\n")
			j++
		default:
			out.WriteString("- " + al[i] + "\n")
			i++
		}
		if out.Len() > limit {
			return ""
		}
	}
	return out.String()
}
