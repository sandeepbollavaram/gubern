package breakglass

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

const hashA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const hashB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

var testKey = []byte("disposable-test-journal-key-0123456789")

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func fixture(t *testing.T) (*Manager, *Journal, string, *clock) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "emergency.journal")
	j, err := OpenJournal(path, testKey)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = j.Close() })
	c := &clock{t: time.Date(2026, 11, 15, 1, 0, 0, 0, time.UTC)}
	m := NewManager(j, nil)
	m.now = c.now
	return m, j, path, c
}

func owner(c *clock) StartRequest {
	return StartRequest{PrincipalID: "owner", SessionID: "sess-1", IsOwner: true, IsPerson: true, AtPC: true, AuthAt: c.t.Add(-time.Minute),
		Reason: "audit disk full; must restart the proxy"}
}

// Only the owner, a person, at the PC, freshly authenticated, with a reason,
// for at most 15 minutes.
func TestStart_WhoMayStart(t *testing.T) {
	m, _, _, c := fixture(t)
	bad := map[string]func(*StartRequest){
		"not owner":    func(r *StartRequest) { r.IsOwner = false },
		"service":      func(r *StartRequest) { r.IsPerson = false },
		"phone":        func(r *StartRequest) { r.AtPC = false },
		"stale auth":   func(r *StartRequest) { r.AuthAt = c.t.Add(-6 * time.Minute) },
		"no auth":      func(r *StartRequest) { r.AuthAt = time.Time{} },
		"no reason":    func(r *StartRequest) { r.Reason = "  " },
		"too long":     func(r *StartRequest) { r.Window = 16 * time.Minute },
		"no principal": func(r *StartRequest) { r.PrincipalID = "" },
		"no session":   func(r *StartRequest) { r.SessionID = "" },
	}
	for name, mod := range bad {
		req := owner(c)
		mod(&req)
		if _, err := m.Start(req); err == nil {
			t.Errorf("%s: started", name)
		}
	}
	inc, err := m.Start(owner(c))
	if err != nil {
		t.Fatal(err)
	}
	if inc.ExpiresAt.Sub(inc.StartedAt) != MaxWindow || !strings.HasPrefix(inc.ID, "inc-") || len(inc.ID) != 36 {
		t.Fatalf("incident = %+v", inc)
	}
	if _, err := m.Start(owner(c)); !errors.Is(err, ErrActive) {
		t.Fatalf("second incident: %v", err)
	}
}

// Review finding 2: Permit needs the same verified requester, in the
// incident's own session; a permit can't be re-armed (finding 8).
func TestPermit_Authority(t *testing.T) {
	m, _, _, c := fixture(t)
	inc, _ := m.Start(owner(c))
	for name, mod := range map[string]func(*StartRequest){
		"phone":         func(r *StartRequest) { r.AtPC = false },
		"stale":         func(r *StartRequest) { r.AuthAt = c.t.Add(-10 * time.Minute) },
		"other session": func(r *StartRequest) { r.SessionID = "stolen" },
		"other person":  func(r *StartRequest) { r.PrincipalID = "mallory" },
		"agent":         func(r *StartRequest) { r.IsPerson = false },
	} {
		req := owner(c)
		mod(&req)
		if err := m.Permit(inc.ID, hashA, "proxy.restart", req); err == nil {
			t.Errorf("%s: permitted", name)
		}
	}
	if err := m.Permit(inc.ID, hashA, "proxy.restart", owner(c)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Authorize(hashA, "proxy.restart"); err != nil {
		t.Fatal(err)
	}
	if err := m.Permit(inc.ID, hashA, "other.scope", owner(c)); !errors.Is(err, ErrAlreadyPermitted) {
		t.Fatalf("re-arming a used permit: %v", err)
	}
	if _, err := m.Authorize(hashA, "proxy.restart"); !errors.Is(err, ErrAlreadyUsed) {
		t.Fatalf("replay: %v", err)
	}
}

// Each operation is bound to its exact hash and scope, used once; nothing
// else passes; the incident expires by itself.
func TestAuthorize_BoundSingleUseAndExpiring(t *testing.T) {
	m, _, _, c := fixture(t)
	if _, err := m.Authorize(hashA, "proxy.restart"); !errors.Is(err, ErrNoIncident) {
		t.Fatalf("without an incident: %v", err)
	}
	inc, _ := m.Start(owner(c))
	_ = m.Permit(inc.ID, hashA, "proxy.restart", owner(c))
	_ = m.Permit(inc.ID, hashB, "proxy.restart", owner(c))
	if _, err := m.Authorize(hashA, "shell"); !errors.Is(err, ErrNotPermitted) {
		t.Fatalf("another scope: %v", err)
	}
	if _, err := m.Authorize(strings.ToUpper(hashA), "proxy.restart"); !errors.Is(err, ErrBadInput) {
		t.Fatalf("upper-case hash (no case folding): %v", err)
	}
	if id, err := m.Authorize(hashA, "proxy.restart"); err != nil || id != inc.ID {
		t.Fatalf("permitted: %q %v", id, err)
	}
	c.t = c.t.Add(MaxWindow)
	if _, err := m.Authorize(hashB, "proxy.restart"); !errors.Is(err, ErrExpired) {
		t.Fatalf("after 15 minutes: %v", err)
	}
	if _, ok := m.Active(); ok {
		t.Fatal("the incident outlived its window")
	}
}

// The emergency stop always wins and ends the incident (finding 10).
func TestEmergencyStop(t *testing.T) {
	m, _, _, c := fixture(t)
	stopped := false
	m.halted = func() bool { return stopped }
	inc, _ := m.Start(owner(c))
	_ = m.Permit(inc.ID, hashA, "x", owner(c))
	stopped = true
	if _, err := m.Authorize(hashA, "x"); !errors.Is(err, ErrHalted) {
		t.Fatalf("while stopped: %v", err)
	}
	m.Halt()
	stopped = false
	if _, err := m.Authorize(hashA, "x"); !errors.Is(err, ErrNoIncident) {
		t.Fatalf("after release the halted incident still authorizes: %v", err)
	}
}

// Finding 1: a failed flush is rolled back; the journal stays verifiable
// and holds no false "allowed" record; the permit stays unused.
func TestJournal_FailedWriteRolledBack(t *testing.T) {
	m, j, path, c := fixture(t)
	inc, _ := m.Start(owner(c))
	_ = m.Permit(inc.ID, hashA, "x", owner(c))
	j.sync = func(_ *os.File) error {
		j.sync = func(f *os.File) error { return f.Sync() } // the rollback's own flush succeeds
		return errors.New("disk full")
	}
	if _, err := m.Authorize(hashA, "x"); !errors.Is(err, ErrJournal) {
		t.Fatalf("journal failing: %v", err)
	}
	if n, err := VerifyJournal(path, testKey); err != nil || n != 2 {
		t.Fatalf("after the rollback: %d %v", n, err)
	}
	if _, err := m.Authorize(hashA, "x"); err != nil {
		t.Fatalf("the still-unused permit after recovery: %v", err)
	}
	if n, err := VerifyJournal(path, testKey); err != nil || n != 3 {
		t.Fatalf("final: %d %v", n, err)
	}
}

// A journal whose rollback fails is poisoned: everything is refused.
func TestJournal_Poisoned(t *testing.T) {
	m, j, _, c := fixture(t)
	inc, _ := m.Start(owner(c))
	_ = m.Permit(inc.ID, hashA, "x", owner(c))
	j.sync = func(*os.File) error { return errors.New("dead disk") }
	if _, err := m.Authorize(hashA, "x"); !errors.Is(err, ErrJournalPoisoned) {
		t.Fatalf("poisoned: %v", err)
	}
	j.sync = func(f *os.File) error { return f.Sync() }
	if _, err := m.Authorize(hashA, "x"); err == nil {
		t.Fatal("a poisoned journal allowed an operation")
	}
}

// Finding 3: keyed chain plus anchor. A rewritten record, truncated tail,
// deleted journal and wrong key are all detected.
func TestJournal_TamperEvidence(t *testing.T) {
	build := func(t *testing.T) string {
		m, j, path, c := fixture(t)
		inc, _ := m.Start(owner(c))
		_ = m.Permit(inc.ID, hashA, "x", owner(c))
		_, _ = m.Authorize(hashA, "x")
		_ = j.Close()
		return path
	}
	t.Run("rewritten", func(t *testing.T) {
		path := build(t)
		b, _ := os.ReadFile(path)
		_ = os.WriteFile(path, []byte(strings.Replace(string(b), "proxy", "prxxy", 1)), 0o600)
		b2, _ := os.ReadFile(path)
		_ = os.WriteFile(path, []byte(strings.Replace(string(b2), `"x"`, `"y"`, 1)), 0o600)
		if _, err := OpenJournal(path, testKey); !errors.Is(err, ErrJournalBroken) {
			t.Fatalf("rewritten record: %v", err)
		}
	})
	t.Run("truncated", func(t *testing.T) {
		path := build(t)
		b, _ := os.ReadFile(path)
		ls := strings.SplitAfter(string(b), "\n")
		_ = os.WriteFile(path, []byte(strings.Join(ls[:len(ls)-2], "")), 0o600) // drop "operation.allowed"
		if _, err := OpenJournal(path, testKey); !errors.Is(err, ErrJournalBroken) {
			t.Fatalf("truncated tail: %v", err)
		}
	})
	t.Run("deleted", func(t *testing.T) {
		path := build(t)
		_ = os.Remove(path)
		if _, err := OpenJournal(path, testKey); !errors.Is(err, ErrJournalBroken) {
			t.Fatalf("deleted journal with its anchor left: %v", err)
		}
	})
	t.Run("wrong key", func(t *testing.T) {
		path := build(t)
		if _, err := OpenJournal(path, []byte("another-key-another-key-another-key!")); !errors.Is(err, ErrJournalBroken) {
			t.Fatalf("wrong key: %v", err)
		}
	})
}

// Finding 4: malformed or oversized input is refused before the journal.
func TestInputValidation(t *testing.T) {
	m, _, path, c := fixture(t)
	inc, _ := m.Start(owner(c))
	huge := strings.Repeat("s", 2<<20)
	for _, tc := range [][2]string{{hashA, huge}, {"zz", "x"}, {hashA, "bad\nscope"}, {strings.Repeat("A", 64), "x"}} {
		if err := m.Permit(inc.ID, tc[0], tc[1], owner(c)); !errors.Is(err, ErrBadInput) {
			t.Errorf("permit %q: %v", tc[1][:min(len(tc[1]), 10)], err)
		}
		if _, err := m.Authorize(tc[0], tc[1]); !errors.Is(err, ErrBadInput) {
			t.Errorf("authorize: %v", err)
		}
	}
	if n, err := VerifyJournal(path, testKey); err != nil || n != 1 {
		t.Fatalf("journal after bad input: %d %v", n, err)
	}
}

// Finding 5: a torn last record keeps the journal from opening, but the
// verified records before it still reconcile.
func TestJournal_TornTail(t *testing.T) {
	m, j, path, c := fixture(t)
	inc, _ := m.Start(owner(c))
	_ = m.Permit(inc.ID, hashA, "x", owner(c))
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	_, _ = f.WriteString(`{"seq":3,"kind":"operation.al`)
	_ = f.Close()
	var copied []string
	n, err := j.Reconcile(func(a, _ string, _ map[string]any) error { copied = append(copied, a); return nil }, c.t)
	if n != 2 || !errors.Is(err, ErrJournalBroken) {
		t.Fatalf("reconcile of a torn journal = %d %v", n, err)
	}
	_ = j.Close()
	if _, err := OpenJournal(path, testKey); !errors.Is(err, ErrJournalBroken) {
		t.Fatalf("opened a torn journal: %v", err)
	}
}

// Reconcile: new audit entries only, with who acted; idempotent; stops at
// the first audit failure with ErrAuditStillDown (finding 7).
func TestReconcile(t *testing.T) {
	m, j, _, c := fixture(t)
	inc, _ := m.Start(owner(c))
	_ = m.Permit(inc.ID, hashA, "x", owner(c))
	_, _ = m.Authorize(hashA, "x")
	_ = m.End(owner(c), "recovered")
	var audit []map[string]any
	down := true
	app := func(_, _ string, d map[string]any) error {
		if down && len(audit) >= 2 {
			return errors.New("still down")
		}
		audit = append(audit, d)
		return nil
	}
	if n, err := j.Reconcile(app, c.t); n != 2 || !errors.Is(err, ErrAuditStillDown) {
		t.Fatalf("partial = %d %v", n, err)
	}
	down = false
	if n, err := j.Reconcile(app, c.t); n != 2 || err != nil {
		t.Fatalf("rest = %d %v", n, err)
	}
	if n, _ := j.Reconcile(app, c.t); n != 0 {
		t.Fatalf("reconciled twice: %d", n)
	}
	if len(audit) != 4 || audit[0]["principal"] != "owner" || audit[2]["principal"] != "owner" {
		t.Fatalf("audit = %+v", audit)
	}
}

// Findings 6, 11, 12: one journal per file per process; a symlink is
// refused; an incident left open by a crashed process is closed.
func TestJournal_FileHandlingAndRestart(t *testing.T) {
	m, j, path, c := fixture(t)
	if _, err := OpenJournal(path, testKey); !errors.Is(err, ErrJournalInUse) {
		t.Fatalf("second open: %v", err)
	}
	_, _ = m.Start(owner(c))
	_ = j.Close() // "crash": no incident.ended
	j2, err := OpenJournal(path, testKey)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = j2.Close() }()
	m2 := NewManager(j2, nil)
	if _, ok := m2.Active(); ok {
		t.Fatal("an incident survived a restart")
	}
	recs, _, _ := readJournal(path, testKey)
	if last := recs[len(recs)-1]; last.Kind != "incident.ended" || !strings.Contains(last.Outcome, "restart") {
		t.Fatalf("dangling incident not closed: %+v", last)
	}
	link := filepath.Join(t.TempDir(), "link.journal")
	if err := os.Symlink(path, link); err != nil {
		t.Skipf("symlinks unavailable here: %v", err)
	}
	if _, err := OpenJournal(link, testKey); err == nil {
		t.Fatal("opened a journal through a symlink")
	}
}

// Re-review N1: long non-ASCII text and invalid UTF-8 never brick the
// journal; N2: Complete only for an allowed pair, once.
func TestJournal_TextAndComplete(t *testing.T) {
	m, j, path, c := fixture(t)
	inc, _ := m.Start(owner(c))
	_ = m.Permit(inc.ID, hashA, "x", owner(c))
	if err := m.Complete(inc.ID, hashA, "early"); !errors.Is(err, ErrNotPermitted) {
		t.Fatalf("complete before allowed: %v", err)
	}
	if _, err := m.Authorize(hashA, "x"); err != nil {
		t.Fatal(err)
	}
	if err := m.Complete(inc.ID, hashA, strings.Repeat("తెలుగు ", 80)+"\xff\xfe"); err != nil {
		t.Fatal(err)
	}
	if err := m.Complete(inc.ID, hashA, "again"); !errors.Is(err, ErrNotPermitted) {
		t.Fatalf("second complete: %v", err)
	}
	if err := m.Complete(strings.Repeat("i", 2<<20), hashA, "x"); !errors.Is(err, ErrBadInput) {
		t.Fatalf("huge incident id: %v", err)
	}
	_ = m.End(owner(c), strings.Repeat("ఎ", 120))
	_ = j.Close()
	j2, err := OpenJournal(path, testKey)
	if err != nil {
		t.Fatalf("the journal no longer opens after non-ASCII text: %v", err)
	}
	_ = j2.Close()
}

// Re-review N5 and N6: a crash-torn journal's verified prefix reconciles
// read-only; nothing is appended after a torn fragment; a poisoned journal
// stays refused after a restart.
func TestJournal_CrashedAndPoisoned(t *testing.T) {
	m, j, path, c := fixture(t)
	inc, _ := m.Start(owner(c))
	_ = m.Permit(inc.ID, hashA, "x", owner(c))
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	_, _ = f.WriteString(`{"seq":3,"kind":"operation.al`)
	_ = f.Close()
	if _, err := m.Authorize(hashA, "x"); !errors.Is(err, ErrJournalBroken) {
		t.Fatalf("appended after a torn fragment: %v", err)
	}
	_ = j.Close()
	var copied int
	n, err := ReconcileFile(path, testKey, func(string, string, map[string]any) error { copied++; return nil })
	if n != 2 || copied != 2 || !errors.Is(err, ErrJournalBroken) {
		t.Fatalf("read-only reconcile = %d %v", n, err)
	}

	m2, j2, path2, c2 := fixture(t)
	inc2, _ := m2.Start(owner(c2))
	_ = m2.Permit(inc2.ID, hashA, "x", owner(c2))
	j2.sync = func(*os.File) error { return errors.New("dead disk") }
	if _, err := m2.Authorize(hashA, "x"); !errors.Is(err, ErrJournalPoisoned) {
		t.Fatalf("poison: %v", err)
	}
	_ = j2.Close()
	if _, err := OpenJournal(path2, testKey); !errors.Is(err, ErrJournalPoisoned) {
		t.Fatalf("reopened a poisoned journal: %v", err)
	}
}

// Re-review N7 and N8: a case variant of the path is the same journal on
// Windows; a journal has one Manager.
func TestJournal_OneOwner(t *testing.T) {
	_, j, path, _ := fixture(t)
	if runtime.GOOS == "windows" {
		if _, err := OpenJournal(strings.ToUpper(path), testKey); !errors.Is(err, ErrJournalInUse) {
			t.Fatalf("case variant: %v", err)
		}
	}
	defer func() {
		if recover() == nil {
			t.Fatal("a second Manager on one journal was allowed")
		}
	}()
	_ = NewManager(j, nil)
}

// memAnchor stands in for an anchor kept outside the journal's folder.
type memAnchor struct {
	seq  uint64
	hash string
}

func (a *memAnchor) Load() (uint64, string, error) { return a.seq, a.hash, nil }
func (a *memAnchor) Store(seq uint64, hash string) error {
	a.seq, a.hash = seq, hash
	return nil
}

// Review N3: with the anchor outside the journal's folder, deleting the
// journal and everything beside it is still detected.
func TestJournal_ExternalAnchor(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "emergency.journal")
	anchor := &memAnchor{}
	j, err := OpenJournalAnchored(path, testKey, anchor)
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(j, nil)
	c := &clock{t: time.Date(2026, 11, 15, 1, 0, 0, 0, time.UTC)}
	m.now = c.now
	if _, err := m.Start(owner(c)); err != nil {
		t.Fatal(err)
	}
	_ = j.Close()
	for _, f := range []string{path, path + ".head", path + ".lock"} {
		_ = os.Remove(f)
	}
	if _, err := OpenJournalAnchored(path, testKey, anchor); !errors.Is(err, ErrJournalBroken) {
		t.Fatalf("journal deleted with its folder's files, external anchor kept: %v", err)
	}
}

// Review N7: an exclusive OS lock held through another handle (as another
// process would) refuses a second writer.
func TestJournal_CrossProcessLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "emergency.journal")
	lf, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := lockFile(lf); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenJournal(path, testKey); !errors.Is(err, ErrJournalInUse) {
		t.Fatalf("opened while another holder had the lock: %v", err)
	}
	_ = lf.Close() // the other holder goes away
	j, err := OpenJournal(path, testKey)
	if err != nil {
		t.Fatalf("after the lock was released: %v", err)
	}
	_ = j.Close()
}

// Third review B1: concurrent reconciles never copy a record twice.
func TestReconcile_Concurrent(t *testing.T) {
	m, j, _, c := fixture(t)
	inc, _ := m.Start(owner(c))
	_ = m.Permit(inc.ID, hashA, "x", owner(c))
	var mu sync.Mutex
	seen := map[float64]int{}
	app := func(_, _ string, d map[string]any) error {
		mu.Lock()
		defer mu.Unlock()
		switch v := d["journal_seq"].(type) {
		case uint64:
			seen[float64(v)]++
		}
		time.Sleep(5 * time.Millisecond)
		return nil
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = j.Reconcile(app, c.t) }()
	}
	wg.Wait()
	for seq, n := range seen {
		if n != 1 {
			t.Fatalf("record %v copied %d times", seq, n)
		}
	}
	if len(seen) != 2 {
		t.Fatalf("copied %d records, want 2", len(seen))
	}
}
