// Package breakglass is the emergency audit override (owner decision Q-3;
// decision D19). It is NOT wired into the server: nothing calls it, so the
// override is disabled. It is built and tested here first, as the decision
// requires ("keep the feature disabled until its independent logging and
// security tests prove it safe"). The independent security review of
// 2026-11-15 (checkpoint N-4) found journal-durability, tamper-evidence and
// permit-authority defects; they are fixed here. Wiring stays blocked on
// the integration guarantees listed in doc 36 §6.
//
// The rules it enforces:
//   - normal consequential actions still fail closed when the primary audit
//     can't write; this package only ever allows an operation that a person
//     bound to an incident beforehand;
//   - only the authenticated owner, a person, at the local PC, with fresh
//     authentication and a recorded reason, may start an incident or permit
//     an operation in it; never a device, a remote channel, a model, an
//     agent or a service (the caller computes these facts on the server;
//     see the integration requirements);
//   - an incident lasts at most 15 minutes and then expires by itself; the
//     emergency stop ends it;
//   - each permitted operation is bound to its exact action hash, scope and
//     incident, permitted once and used once: no blanket bypass;
//   - before an operation is allowed, its record is written and flushed to an
//     independent emergency journal (its own file, HMAC chain and key, not
//     the audit log); if that fails, the operation is refused, and a failed
//     write is rolled back (or the journal is poisoned) so the chain never
//     holds a false record;
//   - when the primary audit recovers, journal records are appended to it as
//     new entries (Reconcile); history is never rewritten or repaired.
package breakglass

import (
	"bufio"
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Limits.
const (
	MaxWindow     = 15 * time.Minute // the longest an incident may last
	FreshAuthMax  = 5 * time.Minute  // how recent the owner's authentication must be
	MaxReasonLen  = 500
	MaxScopeLen   = 128
	MaxFieldLen   = 256
	minReasonText = 10
)

// Errors.
var (
	ErrNotOwner         = errors.New("breakglass: only the authenticated owner may start an emergency override or permit an operation in it")
	ErrNotLocal         = errors.New("breakglass: an emergency override is managed only at the local PC, not from a device or channel")
	ErrStaleAuth        = errors.New("breakglass: authenticate again first (fresh authentication is required)")
	ErrNoReason         = errors.New("breakglass: an incident reason is required")
	ErrTooLong          = errors.New("breakglass: an incident lasts at most 15 minutes")
	ErrActive           = errors.New("breakglass: an incident is already active")
	ErrNoIncident       = errors.New("breakglass: no active incident")
	ErrExpired          = errors.New("breakglass: the incident has expired")
	ErrNotPermitted     = errors.New("breakglass: this exact operation was not permitted for the incident")
	ErrAlreadyPermitted = errors.New("breakglass: this operation is already permitted in the incident")
	ErrAlreadyUsed      = errors.New("breakglass: this permitted operation was already used")
	ErrBadInput         = errors.New("breakglass: malformed action hash, scope or field")
	ErrHalted           = errors.New("breakglass: the emergency stop is on")
	ErrJournal          = errors.New("breakglass: the emergency journal could not record the operation, so it is refused")
	ErrJournalBroken    = errors.New("breakglass: the emergency journal is broken (needs maintenance)")
	ErrJournalPoisoned  = errors.New("breakglass: a failed journal write couldn't be rolled back; the journal refuses everything until repaired")
	ErrJournalInUse     = errors.New("breakglass: the journal is already open in this process")
	ErrAuditStillDown   = errors.New("breakglass: the primary audit still refuses entries; reconciliation stopped")
)

var hashRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// validField reports whether s is short printable ASCII.
func validField(s string, limit int) bool {
	if s == "" || len(s) > limit {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// clip returns valid UTF-8 of at most max bytes, cut at a character
// boundary (review N1: a split character made the record's MAC unverifiable).
func clip(s string, limit int) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	if len(s) <= limit {
		return s
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// sanitize makes every free-text field valid UTF-8 before it is signed.
func (r *Record) sanitize() {
	for _, f := range []*string{&r.Incident, &r.Principal, &r.Reason, &r.ActionHash, &r.Scope, &r.Outcome, &r.Kind, &r.Policy} {
		*f = clip(*f, MaxReasonLen)
	}
}

// Record is one emergency-journal entry.
type Record struct {
	Seq        uint64    `json:"seq"`
	Time       time.Time `json:"time"`
	Kind       string    `json:"kind"` // incident.started, operation.permitted, operation.allowed, operation.refused, incident.ended, reconciled
	Incident   string    `json:"incident,omitempty"`
	Principal  string    `json:"principal,omitempty"`
	Reason     string    `json:"reason,omitempty"`
	ActionHash string    `json:"action_hash,omitempty"`
	Scope      string    `json:"scope,omitempty"`
	Outcome    string    `json:"outcome,omitempty"`
	UpTo       uint64    `json:"up_to,omitempty"` // reconciled: records up to this seq are in the audit
	// Policy is the non-overridable policy version enforced (policy.go), on
	// incident, permit and allow records.
	Policy string `json:"policy,omitempty"`
	Prev   string `json:"prev"`
	Hash   string `json:"hash"`
}

// mac is the record's HMAC under the journal key (over everything but Hash).
func (r Record) mac(key []byte) string {
	c := r
	c.Hash = ""
	b, _ := json.Marshal(c)
	m := hmac.New(sha256.New, key)
	m.Write([]byte("gubern-breakglass-journal\x1f"))
	m.Write(b)
	return hex.EncodeToString(m.Sum(nil))
}

// head is the journal's anchor: its last sequence number and hash, kept in a
// separate file and HMAC'd, so a deleted or truncated journal is detected.
type head struct {
	Seq  uint64 `json:"seq"`
	Hash string `json:"hash"`
	MAC  string `json:"mac"`
}

func (h head) sum(key []byte) string {
	m := hmac.New(sha256.New, key)
	fmt.Fprintf(m, "gubern-breakglass-head\x1f%d\x1f%s", h.Seq, h.Hash)
	return hex.EncodeToString(m.Sum(nil))
}

// Anchor keeps the journal's head (last seq and hash) where the journal's
// own folder can't reach it (review N3): the server passes one backed by its
// protected state store, or the primary audit. The default file anchor sits
// beside the journal, which detects deleting the journal alone but not the
// journal and its anchor together.
type Anchor interface {
	Load() (seq uint64, hash string, err error)
	Store(seq uint64, hash string) error
}

// fileAnchor is the default anchor: an HMAC'd file beside the journal.
type fileAnchor struct {
	path string
	key  []byte
}

func (a fileAnchor) Load() (uint64, string, error) {
	h, err := readHead(a.path, a.key)
	return h.Seq, h.Hash, err
}

func (a fileAnchor) Store(seq uint64, hash string) error { return writeHead(a.path, a.key, seq, hash) }

var openJournals sync.Map // path → struct{}: one Journal per file per process

// Journal is the independent emergency journal: an append-only file of JSON
// lines, each HMAC-chained to the one before under the journal's own key and
// flushed to disk before Append returns, with a separate head anchor.
type Journal struct {
	mu     sync.Mutex
	path   string
	regKey string
	anchor Anchor
	lock   *os.File // holds the exclusive OS lock
	// anchorFails counts consecutive anchor-store failures.
	anchorFails int
	// reconcileMu serializes Reconcile (third review B1) without holding mu
	// while the audit is written.
	reconcileMu sync.Mutex
	manager     bool // a Manager owns it (review N8: one per journal)
	key         []byte
	f           *os.File
	seq         uint64
	last        string
	poisoned    bool
	// sync flushes the file; a test may replace it to simulate a failing
	// disk.
	sync func(*os.File) error
}

// OpenJournal opens (creating) the journal at path with its HMAC key. It
// refuses symlinks and non-regular files, a journal already open in this
// process, a broken chain, and a journal shorter than its head anchor (a
// deleted or truncated journal).
func OpenJournal(path string, key []byte) (*Journal, error) {
	return OpenJournalAnchored(path, key, nil)
}

// OpenJournalAnchored is OpenJournal with the head kept by anchor (nil: the
// file beside the journal). The server should pass an anchor outside the
// journal's folder (review N3).
func OpenJournalAnchored(path string, key []byte, anchor Anchor) (*Journal, error) {
	if len(key) < 32 {
		return nil, fmt.Errorf("%w: the journal key must be 32 bytes", ErrBadInput)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	abs = filepath.Clean(abs)
	regKey := abs
	if runtime.GOOS == "windows" {
		regKey = strings.ToLower(abs) // review N7: case variants are the same file
	}
	if _, loaded := openJournals.LoadOrStore(regKey, struct{}{}); loaded {
		return nil, ErrJournalInUse
	}
	if anchor == nil {
		anchor = fileAnchor{path: abs, key: key}
	}
	// One writer across processes too (review N7): an exclusive OS lock on
	// a sidecar file, held for the Journal's lifetime.
	if fi, lerr := os.Lstat(abs + ".lock"); lerr == nil && !fi.Mode().IsRegular() {
		openJournals.Delete(regKey)
		return nil, fmt.Errorf("%w: the lock file isn't a regular file", ErrJournalBroken)
	}
	lf, err := os.OpenFile(abs+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		openJournals.Delete(regKey)
		return nil, err
	}
	if err := lockFile(lf); err != nil {
		_ = lf.Close()
		openJournals.Delete(regKey)
		return nil, fmt.Errorf("%w: another process holds the journal", ErrJournalInUse)
	}
	j, err := openJournal(abs, key, anchor)
	if err != nil {
		_ = lf.Close()
		openJournals.Delete(regKey)
		return nil, err
	}
	j.lock = lf
	j.regKey = regKey
	return j, nil
}

func openJournal(path string, key []byte, anchor Anchor) (*Journal, error) {
	if _, err := os.Lstat(path + ".poisoned"); err == nil {
		return nil, ErrJournalPoisoned
	}
	created := false
	if fi, err := os.Lstat(path); err == nil {
		if !fi.Mode().IsRegular() {
			return nil, fmt.Errorf("%w: %s is not a regular file", ErrJournalBroken, path)
		}
	} else if errors.Is(err, os.ErrNotExist) {
		created = true
	} else {
		return nil, err
	}
	recs, torn, err := readJournal(path, key)
	if err != nil {
		return nil, err
	}
	if torn {
		return nil, fmt.Errorf("%w: a torn record at its end", ErrJournalBroken)
	}
	hSeq, hHash, err := anchor.Load()
	if err != nil {
		return nil, err
	}
	var seq uint64
	var last string
	if n := len(recs); n > 0 {
		seq, last = recs[n-1].Seq, recs[n-1].Hash
	}
	if hSeq > seq || (hSeq > 0 && recs[hSeq-1].Hash != hHash) {
		return nil, fmt.Errorf("%w: the journal doesn't reach its anchor (records removed or replaced)", ErrJournalBroken)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("breakglass: open journal: %w", err)
	}
	if created {
		syncDir(filepath.Dir(path))
	}
	return &Journal{path: path, key: key, anchor: anchor, f: f, seq: seq, last: last, sync: func(f *os.File) error { return f.Sync() }}, nil
}

func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync() // best effort: unsupported for directories on Windows
		_ = d.Close()
	}
}

func readHead(path string, key []byte) (head, error) {
	var h head
	b, err := os.ReadFile(path + ".head")
	if errors.Is(err, os.ErrNotExist) {
		return h, nil
	}
	if err != nil {
		return h, err
	}
	if err := json.Unmarshal(b, &h); err != nil || !hmac.Equal([]byte(h.MAC), []byte(h.sum(key))) {
		return h, fmt.Errorf("%w: the head anchor is invalid", ErrJournalBroken)
	}
	return h, nil
}

func writeHead(path string, key []byte, seq uint64, hash string) error {
	h := head{Seq: seq, Hash: hash}
	h.MAC = h.sum(key)
	b, _ := json.Marshal(h)
	// A fresh, exclusively created temp file (review N4): a planted
	// symlink at a fixed temp name could otherwise redirect the write.
	f, err := os.CreateTemp(filepath.Dir(path), ".journal-head-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if fi, err := os.Lstat(path + ".head"); err == nil && !fi.Mode().IsRegular() {
		_ = os.Remove(tmp)
		return fmt.Errorf("%w: the head anchor isn't a regular file", ErrJournalBroken)
	}
	return os.Rename(tmp, path+".head")
}

// Close closes the journal.
func (j *Journal) Close() error {
	err := j.f.Close()
	if j.lock != nil {
		_ = j.lock.Close() // releases the OS lock
	}
	openJournals.Delete(j.regKey)
	return err
}

// Append writes r (sequence and chain filled in), flushes it and moves the
// head anchor. A failed write or flush is rolled back (the file truncated to
// its size before the write); if even that fails, the journal is poisoned
// and refuses everything until a person repairs it.
func (j *Journal) Append(r Record, now time.Time) (Record, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.appendLocked(r, now)
}

func (j *Journal) appendLocked(r Record, now time.Time) (Record, error) {
	if j.poisoned {
		return Record{}, ErrJournalPoisoned
	}
	r.sanitize()
	r.Seq, r.Time, r.Prev = j.seq+1, now.UTC(), j.last
	r.Hash = r.mac(j.key)
	b, err := json.Marshal(r)
	if err != nil {
		return Record{}, err
	}
	// Self-check (review N1): the record as it will read back must verify;
	// an encoding surprise becomes a refused write, never a bricked journal.
	var back Record
	if json.Unmarshal(b, &back) != nil || !hmac.Equal([]byte(back.mac(j.key)), []byte(r.Hash)) {
		return Record{}, fmt.Errorf("%w: the record wouldn't verify as written", ErrJournal)
	}
	fi, err := j.f.Stat()
	if err != nil {
		return Record{}, fmt.Errorf("%w: %v", ErrJournal, err)
	}
	size := fi.Size()
	// Never append after a torn fragment (review N5): the two would merge.
	if size > 0 {
		last := make([]byte, 1)
		rf, err := os.Open(j.path)
		if err != nil {
			return Record{}, fmt.Errorf("%w: the journal's tail can't be checked: %v", ErrJournal, err)
		}
		_, rerr := rf.ReadAt(last, size-1)
		_ = rf.Close()
		if rerr != nil || last[0] != '\n' {
			return Record{}, fmt.Errorf("%w: the journal ends in a torn record", ErrJournalBroken)
		}
	}
	fail := func(cause error) (Record, error) {
		// Roll back to the size before the write. An append-only handle
		// can't truncate on Windows, so a separate one does it and flushes.
		ok := false
		if os.Truncate(j.path, size) == nil {
			if f2, err := os.OpenFile(j.path, os.O_WRONLY, 0); err == nil {
				ok = j.sync(f2) == nil
				_ = f2.Close()
			}
		}
		if !ok {
			j.poisoned = true
			// Persisted (review N6): an orphan line may remain; after a
			// restart the journal must not open as if it were sound.
			if pf, err := os.OpenFile(j.path+".poisoned", os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
				_ = pf.Close()
			}
			return Record{}, fmt.Errorf("%w: %v", ErrJournalPoisoned, cause)
		}
		return Record{}, fmt.Errorf("%w: %v", ErrJournal, cause)
	}
	if _, err := j.f.Write(append(b, '\n')); err != nil {
		return fail(err)
	}
	if err := j.sync(j.f); err != nil {
		return fail(err)
	}
	if err := j.anchor.Store(r.Seq, r.Hash); err != nil {
		// The record is durable; the anchor lags. After a few failures in a
		// row the journal is poisoned (third review B4): an anchor that can't
		// keep up can't detect a truncated tail.
		j.anchorFails++
		if j.anchorFails >= 3 {
			j.poisoned = true
		}
		// The record is durable; the anchor lags one record behind, which
		// open tolerates (anchor ≤ journal). Not a refusal.
		_ = err
	}
	j.seq, j.last = r.Seq, r.Hash
	if j.anchorFails > 0 && !j.poisoned {
		if aerr := j.anchor.Store(r.Seq, r.Hash); aerr == nil {
			j.anchorFails = 0
		}
	}
	return r, nil
}

// readJournal reads and verifies every record at path. torn reports a
// final line without its newline (a crash mid-write); the verified prefix
// is returned with it.
func readJournal(path string, key []byte) (recs []Record, torn bool, err error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("breakglass: read journal: %w", err)
	}
	if len(b) > 0 && b[len(b)-1] != '\n' {
		torn = true
		b = b[:bytes.LastIndexByte(b, '\n')+1]
	}
	prev := ""
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var r Record
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			return recs, torn, fmt.Errorf("%w: record %d unreadable", ErrJournalBroken, len(recs)+1)
		}
		if r.Prev != prev || !hmac.Equal([]byte(r.mac(key)), []byte(r.Hash)) || r.Seq != uint64(len(recs)+1) {
			return recs, torn, fmt.Errorf("%w at record %d", ErrJournalBroken, len(recs)+1)
		}
		prev = r.Hash
		recs = append(recs, r)
	}
	if err := sc.Err(); err != nil && !errors.Is(err, io.EOF) {
		return recs, torn, fmt.Errorf("%w: %v", ErrJournalBroken, err)
	}
	return recs, torn, nil
}

// VerifyJournal checks the chain at path and returns how many records it has.
func VerifyJournal(path string, key []byte) (int, error) {
	recs, torn, err := readJournal(path, key)
	if err == nil && torn {
		err = fmt.Errorf("%w: a torn record at its end", ErrJournalBroken)
	}
	return len(recs), err
}

// StartRequest is who asks, as the SERVER verified it: never fields from a
// request body. It is required to start an incident and to permit an
// operation in it.
type StartRequest struct {
	PrincipalID string
	SessionID   string    // the authenticated session; the incident is bound to it
	IsOwner     bool      // the principal is the owner
	IsPerson    bool      // a person, not a service, agent or model
	AtPC        bool      // the local PC, not a paired device, channel or tunnel
	AuthAt      time.Time // when the owner last (step-up) authenticated
	Reason      string
	Window      time.Duration // 0 means MaxWindow
}

type permit struct {
	scope string
	used  bool
}

// Incident is an active emergency override.
type Incident struct {
	ID        string
	StartedBy string
	SessionID string
	Reason    string
	StartedAt time.Time
	ExpiresAt time.Time
	permits   map[string]*permit // action hash → binding
}

// Manager runs incidents against one journal.
type Manager struct {
	mu      sync.Mutex
	j       *Journal
	now     func() time.Time
	halted  func() bool
	active  *Incident
	allowed map[string]bool // incident/hash pairs allowed and not yet completed
}

// NewManager makes a manager. halted reports the emergency stop (nil:
// never); it must not call back into the Manager. An incident left open by
// a previous process is closed in the journal ("process restart").
func NewManager(j *Journal, halted func() bool) *Manager {
	if halted == nil {
		halted = func() bool { return false }
	}
	j.mu.Lock()
	if j.manager {
		j.mu.Unlock()
		panic("breakglass: a journal already has its Manager (one active incident per journal)")
	}
	j.manager = true
	j.mu.Unlock()
	m := &Manager{j: j, now: time.Now, halted: halted, allowed: map[string]bool{}}
	if recs, _, err := readJournal(j.path, j.key); err == nil {
		open := ""
		for _, r := range recs {
			switch r.Kind {
			case "incident.started":
				open = r.Incident
			case "incident.ended":
				if r.Incident == open {
					open = ""
				}
			}
		}
		if open != "" {
			_, _ = j.Append(Record{Kind: "incident.ended", Incident: open, Outcome: "ended: process restart"}, m.now())
		}
	}
	return m
}

func newIncidentID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return "inc-" + hex.EncodeToString(b)
}

// verifyRequester applies the owner, person, PC and fresh-auth rules.
func (m *Manager) verifyRequester(req StartRequest, now time.Time) error {
	switch {
	case !req.IsOwner || !req.IsPerson || !validField(req.PrincipalID, MaxFieldLen):
		return ErrNotOwner
	case !req.AtPC:
		return ErrNotLocal
	case req.AuthAt.IsZero() || now.Sub(req.AuthAt) > FreshAuthMax || req.AuthAt.After(now.Add(time.Minute)):
		return ErrStaleAuth
	}
	return nil
}

// Start opens an incident. Its record is journaled first; without it there
// is no incident.
func (m *Manager) Start(req StartRequest) (Incident, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	if err := m.verifyRequester(req, now); err != nil {
		return Incident{}, err
	}
	switch {
	case len(strings.TrimSpace(req.Reason)) < minReasonText || len(req.Reason) > MaxReasonLen:
		return Incident{}, ErrNoReason
	case req.Window > MaxWindow || req.Window < 0:
		return Incident{}, ErrTooLong
	case !validField(req.SessionID, MaxFieldLen):
		return Incident{}, ErrNotOwner
	case m.halted():
		return Incident{}, ErrHalted
	}
	if m.active != nil && now.Before(m.active.ExpiresAt) {
		return Incident{}, ErrActive
	}
	m.expireLocked(now)
	window := req.Window
	if window == 0 {
		window = MaxWindow
	}
	inc := &Incident{
		ID: newIncidentID(), StartedBy: req.PrincipalID, SessionID: req.SessionID, Reason: strings.TrimSpace(req.Reason),
		StartedAt: now, ExpiresAt: now.Add(window), permits: map[string]*permit{},
	}
	if _, err := m.j.Append(Record{Kind: "incident.started", Policy: PolicyVersion, Incident: inc.ID, Principal: inc.StartedBy, Reason: inc.Reason,
		Outcome: "expires " + inc.ExpiresAt.UTC().Format(time.RFC3339)}, now); err != nil {
		return Incident{}, err
	}
	m.active = inc
	return *inc, nil
}

// Permit binds one exact operation (its action hash and scope) to the active
// incident. The requester is verified like Start (owner, person, PC, fresh
// authentication) and must be in the same session that started it. Each
// hash is permitted once: a used permit can't be re-armed.
func (m *Manager) Permit(incidentID, actionHash, scope string, req StartRequest) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	if err := m.verifyRequester(req, now); err != nil {
		return err
	}
	if !hashRE.MatchString(actionHash) || !validField(scope, MaxScopeLen) {
		return ErrBadInput
	}
	if m.halted() {
		return ErrHalted
	}
	inc, err := m.liveLocked(incidentID, now)
	if err != nil {
		return err
	}
	if req.PrincipalID != inc.StartedBy || req.SessionID != inc.SessionID {
		return ErrNotOwner
	}
	// The non-overridable policy (policy.go): refused and journaled, whatever
	// the owner asks.
	if perr := CheckScope(scope); perr != nil {
		if errors.Is(perr, ErrNonOverridable) {
			_, _ = m.j.Append(Record{Kind: "operation.refused", Incident: inc.ID, Principal: req.PrincipalID, ActionHash: actionHash, Scope: scope, Policy: PolicyVersion, Outcome: clip(perr.Error(), MaxFieldLen)}, now)
		}
		return perr
	}
	if _, ok := inc.permits[actionHash]; ok {
		return ErrAlreadyPermitted
	}
	if _, err := m.j.Append(Record{Kind: "operation.permitted", Incident: inc.ID, Principal: req.PrincipalID, ActionHash: actionHash, Scope: scope, Policy: PolicyVersion}, now); err != nil {
		return err
	}
	inc.permits[actionHash] = &permit{scope: scope}
	return nil
}

// Authorize is asked when the primary audit can't record a consequential
// operation. It allows it only under an active incident that permitted
// exactly this action hash and scope, once, and only after the journal has
// durably recorded it. Refusals are journaled while an incident is active
// (not otherwise: retries during an outage mustn't flood the journal).
func (m *Manager) Authorize(actionHash, scope string) (string, error) {
	if !hashRE.MatchString(actionHash) || !validField(scope, MaxScopeLen) {
		return "", ErrBadInput // nothing journaled: malformed input never reaches the file
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	refuse := func(id string, err error) (string, error) {
		if id != "" {
			_, _ = m.j.Append(Record{Kind: "operation.refused", Incident: id, ActionHash: actionHash, Scope: scope, Outcome: clip(err.Error(), MaxFieldLen)}, now)
		}
		return "", err
	}
	if m.active == nil {
		return "", ErrNoIncident
	}
	inc := m.active
	if m.halted() {
		return refuse(inc.ID, ErrHalted)
	}
	// Checked again here, not only at Permit: a permit recorded under an
	// older or broken policy still can't authorize a refused class.
	if perr := CheckScope(scope); perr != nil {
		return refuse(inc.ID, perr)
	}
	if !now.Before(inc.ExpiresAt) {
		m.expireLocked(now)
		return refuse(inc.ID, ErrExpired)
	}
	p, ok := inc.permits[actionHash]
	if !ok || p.scope != scope {
		return refuse(inc.ID, ErrNotPermitted)
	}
	if p.used {
		return refuse(inc.ID, ErrAlreadyUsed)
	}
	if _, err := m.j.Append(Record{Kind: "operation.allowed", Incident: inc.ID, Principal: inc.StartedBy, ActionHash: actionHash, Scope: scope, Policy: PolicyVersion}, now); err != nil {
		return "", err // not durably recorded: refused
	}
	p.used = true
	m.allowed[inc.ID+"/"+actionHash] = true
	return inc.ID, nil
}

// Complete records the result of an operation this Manager allowed: only
// an (incident, hash) pair it actually allowed, once (review N2).
func (m *Manager) Complete(incidentID, actionHash, result string) error {
	if !hashRE.MatchString(actionHash) || !validField(incidentID, MaxFieldLen) {
		return ErrBadInput
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	k := incidentID + "/" + actionHash
	if !m.allowed[k] {
		return ErrNotPermitted
	}
	delete(m.allowed, k)
	_, err := m.j.Append(Record{Kind: "operation.completed", Incident: incidentID, ActionHash: actionHash, Outcome: clip(result, MaxFieldLen)}, m.now())
	return err
}

// Halt ends the active incident because the emergency stop engaged; the
// stopper calls it.
func (m *Manager) Halt() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active != nil {
		_ = m.endLocked(m.now(), "ended: emergency stop")
	}
}

// End closes the active incident early (its owner, verified).
func (m *Manager) End(req StartRequest, outcome string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active == nil {
		return ErrNoIncident
	}
	if !req.IsPerson || req.PrincipalID != m.active.StartedBy {
		return ErrNotOwner
	}
	return m.endLocked(m.now(), "ended: "+clip(outcome, MaxFieldLen))
}

// Active reports the active incident, if any (expiring it when due).
func (m *Manager) Active() (Incident, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expireLocked(m.now())
	if m.active == nil {
		return Incident{}, false
	}
	return *m.active, true
}

func (m *Manager) liveLocked(id string, now time.Time) (*Incident, error) {
	m.expireLocked(now)
	if m.active == nil || m.active.ID != id {
		return nil, ErrNoIncident
	}
	return m.active, nil
}

func (m *Manager) expireLocked(now time.Time) {
	if m.active != nil && !now.Before(m.active.ExpiresAt) {
		_ = m.endLocked(now, "expired")
	}
}

func (m *Manager) endLocked(now time.Time, outcome string) error {
	inc := m.active
	m.active = nil // permissions are revoked even if the record fails
	_, err := m.j.Append(Record{Kind: "incident.ended", Incident: inc.ID, Principal: inc.StartedBy, Outcome: outcome}, now)
	return err
}

// AuditAppender appends one entry to the primary audit log.
type AuditAppender func(action, resource string, detail map[string]any) error

// reconcileDetail is what a journal record becomes in the primary audit.
func reconcileDetail(r Record) map[string]any {
	return map[string]any{"journal_seq": r.Seq, "journal_hash": r.Hash, "journal_prev": r.Prev, "kind": r.Kind,
		"at": r.Time.Format(time.RFC3339Nano), "incident": r.Incident, "principal": r.Principal, "reason": r.Reason,
		"action_hash": r.ActionHash, "scope": r.Scope, "outcome": r.Outcome}
}

// copyRecords appends records after done to the audit; it returns how many
// and the last seq copied.
func copyRecords(recs []Record, done uint64, appendAudit AuditAppender) (int, uint64, error) {
	n := 0
	var upTo uint64
	for _, r := range recs {
		if r.Seq <= done || r.Kind == "reconciled" {
			continue
		}
		if err := appendAudit("audit.emergency."+r.Kind, "breakglass", reconcileDetail(r)); err != nil {
			return n, upTo, fmt.Errorf("%w: %v", ErrAuditStillDown, err)
		}
		n++
		upTo = r.Seq
	}
	return n, upTo, nil
}

func reconciledUpTo(recs []Record) uint64 {
	var done uint64
	for _, r := range recs {
		if r.Kind == "reconciled" && r.UpTo > done {
			done = r.UpTo
		}
	}
	return done
}

// Reconcile copies the journal's records not yet reconciled into the
// primary audit, as new entries ("audit.emergency.<kind>"), then journals
// how far it got. Existing audit entries are never changed. The records are
// read under the journal's lock but copied without it (review N9: a slow
// audit mustn't block Authorize); the marker is written under the lock only
// if no other Reconcile moved it meanwhile. It stops at the first audit
// failure with ErrAuditStillDown. appendAudit must be the primary audit's
// raw Append and must not call back into this package. If the marker write
// fails after copying, a later run copies those records again; they are
// identifiable by journal seq and hash.
func (j *Journal) Reconcile(appendAudit AuditAppender, now time.Time) (int, error) {
	j.reconcileMu.Lock()
	defer j.reconcileMu.Unlock()
	j.mu.Lock()
	recs, torn, rerr := readJournal(j.path, j.key)
	done := reconciledUpTo(recs)
	j.mu.Unlock()
	n, upTo, cerr := copyRecords(recs, done, appendAudit)
	if upTo > 0 && rerr == nil && !torn {
		j.mu.Lock()
		cur, _, _ := readJournal(j.path, j.key)
		if reconciledUpTo(cur) == done {
			if _, err := j.appendLocked(Record{Kind: "reconciled", UpTo: upTo, Outcome: fmt.Sprintf("%d records copied to the audit log", n)}, now); err != nil {
				j.mu.Unlock()
				return n, err
			}
		}
		j.mu.Unlock()
	}
	switch {
	case cerr != nil:
		return n, cerr
	case rerr != nil:
		return n, rerr
	case torn:
		return n, fmt.Errorf("%w: a torn record at its end (the records before it were reconciled)", ErrJournalBroken)
	}
	return n, nil
}

// ReconcileFile copies the verified records of a journal that can't be
// opened (a crash left a torn or broken tail; review N5) into the primary
// audit, read-only: no marker is written and the file isn't changed.
// Records already in the audit from an earlier run are identifiable by
// journal seq and hash; the integration de-duplicates on them. Repairing
// the journal itself is a maintenance action for a person.
func ReconcileFile(path string, key []byte, appendAudit AuditAppender) (int, error) {
	recs, torn, rerr := readJournal(path, key)
	n, _, cerr := copyRecords(recs, reconciledUpTo(recs), appendAudit)
	switch {
	case cerr != nil:
		return n, cerr
	case rerr != nil:
		return n, rerr
	case torn:
		return n, fmt.Errorf("%w: a torn record at its end (the records before it were copied)", ErrJournalBroken)
	}
	return n, nil
}
