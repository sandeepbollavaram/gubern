// Package ledger is a run's record of what it knows and how it knows it
// (E4 stage 1, doc 25 P4; gates G-MEM-1, 2 and 5). Each entry has an
// epistemic status:
//
//   - observed: a tool returned something (call ID, tool, size; for tools
//     that don't observe third-party content, a SHA-256 of the result). The
//     content itself stays in the model's live context only (owner
//     decision 2026-11-17, Option 3);
//   - inferred: the model claimed it (the agent's own words);
//   - verified: an inferred claim with an evidence pointer to a passing
//     completion check or a person's confirmation; nothing else verifies;
//   - uncertain: two claims about the same subject disagree. Neither
//     overwrites the other; both are shown to the person.
package ledger

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// Status is an entry's epistemic status.
type Status string

const (
	Observed  Status = "observed"
	Inferred  Status = "inferred"
	Verified  Status = "verified"
	Uncertain Status = "uncertain"
)

// Evidence is what verifies a claim.
type Evidence struct {
	// Kind is "check" (a completion check) or "person" (a person confirmed).
	Kind string `json:"kind"`
	// Ref names it: the check command, or who confirmed.
	Ref string `json:"ref"`
	// Passed: the check passed (a person's confirmation is always true).
	Passed bool      `json:"passed"`
	At     time.Time `json:"at"`
}

// Entry is one ledger item.
type Entry struct {
	ID     int       `json:"id"`
	Status Status    `json:"status"`
	At     time.Time `json:"at"`
	// Observed entries.
	ToolCallID string `json:"tool_call_id,omitempty"`
	Tool       string `json:"tool,omitempty"`
	Bytes      int    `json:"bytes,omitempty"`
	SHA256     string `json:"sha256,omitempty"`
	// Claims (inferred, verified, uncertain): a subject and the claim.
	Subject string `json:"subject,omitempty"`
	Claim   string `json:"claim,omitempty"`
	// Evidence verifies a claim; ConflictsWith names the other claim when
	// uncertain.
	Evidence      *Evidence `json:"evidence,omitempty"`
	ConflictsWith int       `json:"conflicts_with,omitempty"`
}

// Errors.
var (
	ErrNoEvidence = errors.New("ledger: a claim is verified only by a passing check or a person's confirmation")
	ErrNotClaim   = errors.New("ledger: only a claim can be verified")
	ErrUnknown    = errors.New("ledger: no such entry")
)

// minHashed: content shorter than this keeps no hash (a hash of a short
// value could be guessed back).
const minHashed = 64

// Ledger is one run's ledger. Safe for concurrent use.
type Ledger struct {
	mu      sync.Mutex
	entries []Entry
	now     func() time.Time
}

// New returns an empty ledger.
func New() *Ledger { return &Ledger{now: time.Now} }

// Observe records that tool call callID of tool returned content (G-MEM-1).
// observing marks a tool whose output is third-party content (browser,
// connectors, web): no hash is kept for it.
func (l *Ledger) Observe(callID, tool, content string, observing bool) Entry {
	e := Entry{Status: Observed, ToolCallID: callID, Tool: tool, Bytes: len(content)}
	if !observing && len(content) >= minHashed {
		sum := sha256.Sum256([]byte(content))
		e.SHA256 = hex.EncodeToString(sum[:])
	}
	return l.add(e)
}

// Infer records a claim about subject. If an earlier claim on the same
// subject says something else, neither overwrites: both become uncertain
// (G-MEM-5). The same claim again returns the existing entry.
func (l *Ledger) Infer(subject, claim string) Entry {
	subject, claim = norm(subject), strings.TrimSpace(claim)
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := len(l.entries) - 1; i >= 0; i-- {
		old := &l.entries[i]
		if old.Subject != subject || old.Status == Observed {
			continue
		}
		if old.Claim == claim {
			return *old
		}
		if old.Status == Uncertain && old.ConflictsWith != 0 {
			continue // already in a conflict; record the new one against an earlier claim
		}
		e := l.addLocked(Entry{Status: Uncertain, Subject: subject, Claim: claim, ConflictsWith: old.ID})
		old = &l.entries[i] // addLocked may have moved the slice
		old.Status, old.ConflictsWith = Uncertain, e.ID
		return e
	}
	return l.addLocked(Entry{Status: Inferred, Subject: subject, Claim: claim})
}

// Verify marks claim id verified with ev, which must be a passing check or
// a person's confirmation (G-MEM-2). An uncertain claim can be verified by
// a person only (they resolve the conflict); the other claim stays
// uncertain.
func (l *Ledger) Verify(id int, ev Evidence) (Entry, error) {
	if !ev.Passed || strings.TrimSpace(ev.Ref) == "" || (ev.Kind != "check" && ev.Kind != "person") {
		return Entry{}, ErrNoEvidence
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range l.entries {
		e := &l.entries[i]
		if e.ID != id {
			continue
		}
		switch e.Status {
		case Observed:
			return *e, ErrNotClaim
		case Uncertain:
			if ev.Kind != "person" {
				return *e, fmt.Errorf("%w: a conflicting claim needs a person", ErrNoEvidence)
			}
		}
		if ev.At.IsZero() {
			ev.At = l.now()
		}
		e.Status, e.Evidence = Verified, &ev
		return *e, nil
	}
	return Entry{}, ErrUnknown
}

// Entries returns a copy of the ledger, oldest first.
func (l *Ledger) Entries() []Entry {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]Entry(nil), l.entries...)
}

// Digest is the ledger for the model's prompt (context tier 3): verified
// facts, then uncertain ones (flagged), then inferred, then a count of
// observations; at most max bytes, verified first so they survive.
func (l *Ledger) Digest(limit int) string {
	es := l.Entries()
	rank := map[Status]int{Verified: 0, Uncertain: 1, Inferred: 2}
	claims := make([]Entry, 0, len(es))
	obs := 0
	for _, e := range es {
		if e.Status == Observed {
			obs++
			continue
		}
		claims = append(claims, e)
	}
	sort.SliceStable(claims, func(i, j int) bool { return rank[claims[i].Status] < rank[claims[j].Status] })
	var b strings.Builder
	b.WriteString("Run ledger:\n")
	for _, e := range claims {
		line := fmt.Sprintf("- [%s] %s: %s\n", e.Status, e.Subject, e.Claim)
		if b.Len()+len(line) > limit {
			b.WriteString("- (more claims not shown)\n")
			break
		}
		b.WriteString(line)
	}
	fmt.Fprintf(&b, "- %d tool results observed this run\n", obs)
	return b.String()
}

func (l *Ledger) add(e Entry) Entry {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.addLocked(e)
}

func (l *Ledger) addLocked(e Entry) Entry {
	e.ID = len(l.entries) + 1
	if e.At.IsZero() {
		e.At = l.now()
	}
	l.entries = append(l.entries, e)
	return e
}

func norm(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }
