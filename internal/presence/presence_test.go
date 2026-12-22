package presence

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/presence/presencetest"
)

// Tests use softAuth, a software authenticator. They prove the server's
// checks; they say nothing about Windows Hello itself.

type fx struct {
	t        *testing.T
	s        *Service
	dir      string
	now      time.Time
	mu       sync.Mutex
	audits   []string
	auditErr error
}

const testPort = 39091

func newFx(t *testing.T) *fx {
	t.Helper()
	f := &fx{t: t, dir: t.TempDir(), now: time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)}
	f.s = f.open()
	return f
}

func (f *fx) open() *Service {
	f.t.Helper()
	s, err := New(Config{
		Port:      testPort,
		StorePath: filepath.Join(f.dir, "presence.json"),
		CodePath:  filepath.Join(f.dir, "presence-enroll.json"),
		Audit: func(actor, action, resource string, detail map[string]any) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.audits = append(f.audits, action)
			return f.auditErr
		},
		Now: func() time.Time { f.mu.Lock(); defer f.mu.Unlock(); return f.now },
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

func (f *fx) advance(d time.Duration) { f.mu.Lock(); f.now = f.now.Add(d); f.mu.Unlock() }

func (f *fx) audited(action string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, a := range f.audits {
		if a == action {
			return true
		}
	}
	return false
}

func (f *fx) code(recover bool) string {
	f.t.Helper()
	c, err := IssueEnrollCode(f.s.cfg.CodePath, recover, f.now)
	if err != nil {
		f.t.Fatal(err)
	}
	return c
}

// enroll runs a whole enrollment; with an existing credential, confirmer
// confirms it first.
func (f *fx) enroll(a *presencetest.Authenticator, owner, nonce string, confirmer *presencetest.Authenticator, recover bool) (CredentialView, error) {
	f.t.Helper()
	info, err := f.s.NewRequest(EnrollOperation(owner, "laptop", "first setup"), nonce)
	if err != nil {
		return CredentialView{}, err
	}
	code := f.code(recover)
	opts, err := f.s.beginEnroll(info.ID, code)
	if errors.Is(err, ErrNeedAssertion) && confirmer != nil {
		ao, aerr := f.s.beginAssert(info.ID)
		if aerr != nil {
			return CredentialView{}, aerr
		}
		if aerr := f.s.finishAssert(info.ID, confirmer.Get(f.s.origin, ao, presencetest.Bend{})); aerr != nil {
			return CredentialView{}, aerr
		}
		opts, err = f.s.beginEnroll(info.ID, code)
	}
	if err != nil {
		return CredentialView{}, err
	}
	return f.s.finishEnroll(info.ID, a.Create(f.s.origin, opts, presencetest.Bend{}))
}

func rotateOp(owner, fromKID string) Operation {
	return Operation{Kind: "audit_key_rotate", Target: "audit log", Summary: "Rotate the audit signing key",
		Params: map[string]string{"from_kid": fromKID}, Reason: "scheduled rotation", Owner: owner}
}

// confirm makes a request for op and answers it with a (bent as bd).
func (f *fx) confirm(a *presencetest.Authenticator, op Operation, nonce string, bd presencetest.Bend) (RequestInfo, error) {
	f.t.Helper()
	info, err := f.s.NewRequest(op, nonce)
	if err != nil {
		f.t.Fatal(err)
	}
	opts, err := f.s.beginAssert(info.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	return info, f.s.finishAssert(info.ID, a.Get(f.s.origin, opts, bd))
}

func enrolled(t *testing.T) (*fx, *presencetest.Authenticator) {
	t.Helper()
	f := newFx(t)
	a := presencetest.New(t)
	if _, err := f.enroll(a, "owner", "n1", nil, false); err != nil {
		t.Fatalf("enroll: %v", err)
	}
	return f, a
}

func TestValidAssertionAuthorizesOnlyThatOperationOnce(t *testing.T) {
	f, a := enrolled(t)
	op := rotateOp("owner", "k0")
	info, err := f.confirm(a, op, "n1", presencetest.Bend{})
	if err != nil {
		t.Fatalf("valid assertion refused: %v", err)
	}
	if st, _ := f.s.Status(info.ID, "owner", "n1"); st != "verified" {
		t.Fatalf("status = %q", st)
	}
	p, err := f.s.Consume(info.ID, "owner", "n1", op.Hash())
	if err != nil || p.Hash != op.Hash() || p.CredentialID == "" {
		t.Fatalf("consume = %+v %v", p, err)
	}
	if _, err := f.s.Consume(info.ID, "owner", "n1", op.Hash()); !errors.Is(err, ErrUnknownRequest) {
		t.Fatalf("a confirmation was used twice: %v", err)
	}
	if !f.audited("presence.verified") || !f.audited("presence.credential_enrolled") {
		t.Fatalf("not audited: %v", f.audits)
	}
}

func TestAssertionRefusals(t *testing.T) {
	cases := map[string]presencetest.Bend{
		"missing UV":      {Flags: presencetest.FlagUP},
		"missing UP":      {Flags: presencetest.FlagUV},
		"wrong origin":    {Origin: "http://localhost:9090"},
		"evil origin":     {Origin: "http://evil.example"},
		"wrong RP ID":     {RPID: "evil.localhost"},
		"wrong challenge": {Challenge: []byte("not the challenge, not at all!!")},
		"wrong type":      {Type: "webauthn.create"},
		"backup eligible": {Flags: presencetest.FlagUP | presencetest.FlagUV | presencetest.FlagBE},
	}
	for name, bd := range cases {
		t.Run(name, func(t *testing.T) {
			f, a := enrolled(t)
			op := rotateOp("owner", "k0")
			info, err := f.confirm(a, op, "n1", bd)
			if !errors.Is(err, ErrAssertion) && !errors.Is(err, ErrPolicy) {
				t.Fatalf("not refused as a bad assertion: %v", err)
			}
			t.Log(err)
			if _, err := f.s.Consume(info.ID, "owner", "n1", op.Hash()); !errors.Is(err, ErrNotVerified) {
				t.Fatalf("consume after a refused assertion: %v", err)
			}
			if !f.audited("presence.refused") {
				t.Fatal("refusal not audited")
			}
		})
	}
}

func TestUnknownWrongAndRevokedCredential(t *testing.T) {
	f, a := enrolled(t)
	stranger := presencetest.New(t)
	if _, err := f.confirm(stranger, rotateOp("owner", "k0"), "n1", presencetest.Bend{}); err == nil {
		t.Fatal("an unenrolled credential was accepted")
	}
	// A second credential, then revoke the first; the first then fails.
	b := presencetest.New(t)
	if _, err := f.enroll(b, "owner", "n1", a, false); err != nil {
		t.Fatalf("second enrollment: %v", err)
	}
	creds := f.s.Credentials("owner")
	op := RevokeOperation("owner", creds[0].ID, creds[0].Label, "lost")
	info, err := f.confirm(b, op, "n1", presencetest.Bend{})
	if err != nil {
		t.Fatal(err)
	}
	p, err := f.s.Consume(info.ID, "owner", "n1", op.Hash())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.Revoke(p, "owner", creds[0].ID); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if _, err := f.confirm(a, rotateOp("owner", "k0"), "n1", presencetest.Bend{}); err == nil {
		t.Fatal("a revoked credential was accepted")
	}
	// The last one can't be revoked.
	op = RevokeOperation("owner", creds[1].ID, "", "x")
	info, _ = f.confirm(b, op, "n1", presencetest.Bend{})
	p, _ = f.s.Consume(info.ID, "owner", "n1", op.Hash())
	if err := f.s.Revoke(p, "owner", creds[1].ID); !errors.Is(err, ErrLastCredential) {
		t.Fatalf("revoked the last credential: %v", err)
	}
	// A proof for one credential doesn't revoke another.
	if err := f.s.Revoke(Proof{Kind: KindRevoke, Params: map[string]string{"credential": "other"}}, "owner", creds[1].ID); !errors.Is(err, ErrOperationChanged) {
		t.Fatalf("revoke with another proof: %v", err)
	}
}

func TestExpiryReplayAndCancellation(t *testing.T) {
	f, a := enrolled(t)
	op := rotateOp("owner", "k0")

	// Replay: the same response twice; and an old response to a new challenge.
	info, _ := f.s.NewRequest(op, "n1")
	opts, _ := f.s.beginAssert(info.ID)
	resp := a.Get(f.s.origin, opts, presencetest.Bend{})
	if err := f.s.finishAssert(info.ID, resp); err != nil {
		t.Fatal(err)
	}
	if err := f.s.finishAssert(info.ID, resp); err == nil {
		t.Fatal("replayed response accepted")
	}
	info2, _ := f.s.NewRequest(op, "n1")
	_, _ = f.s.beginAssert(info2.ID)
	if err := f.s.finishAssert(info2.ID, resp); err == nil {
		t.Fatal("old response accepted for a new challenge")
	}

	// Expired challenge.
	info3, _ := f.s.NewRequest(op, "n1")
	opts3, _ := f.s.beginAssert(info3.ID)
	f.advance(CeremonyTTL + time.Second)
	if err := f.s.finishAssert(info3.ID, a.Get(f.s.origin, opts3, presencetest.Bend{})); err == nil {
		t.Fatal("expired challenge accepted")
	}
	// Expired request.
	f.advance(RequestTTL)
	if _, err := f.s.beginAssert(info3.ID); err == nil {
		t.Fatal("expired request still usable")
	}
	// Confirmed but not consumed in time.
	info4, err := f.confirm(a, op, "n1", presencetest.Bend{})
	if err != nil {
		t.Fatal(err)
	}
	f.advance(ProofTTL + time.Second)
	if _, err := f.s.Consume(info4.ID, "owner", "n1", op.Hash()); err == nil {
		t.Fatal("stale confirmation consumed")
	}

	// Cancellation: the browser never answers; nothing is verified, and the
	// person can start again.
	info5, _ := f.s.NewRequest(op, "n1")
	_, _ = f.s.beginAssert(info5.ID)
	if st, _ := f.s.Status(info5.ID, "owner", "n1"); st != "pending" {
		t.Fatalf("cancelled ceremony status %q", st)
	}
	opts5, err := f.s.beginAssert(info5.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.finishAssert(info5.ID, a.Get(f.s.origin, opts5, presencetest.Bend{})); err != nil {
		t.Fatalf("retry after cancel: %v", err)
	}
}

func TestBindingToOperationSessionAndOwner(t *testing.T) {
	f, a := enrolled(t)
	op := rotateOp("owner", "k0")
	info, err := f.confirm(a, op, "n1", presencetest.Bend{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Consume(info.ID, "intruder", "n1", op.Hash()); !errors.Is(err, ErrWrongSession) {
		t.Fatalf("wrong owner: %v", err)
	}
	if _, err := f.s.Consume(info.ID, "owner", "n2", op.Hash()); !errors.Is(err, ErrWrongSession) {
		t.Fatalf("wrong session: %v", err)
	}
	// The operation changed after confirmation (the key rotated meanwhile,
	// or the reason was edited): its hash differs; refused and used up.
	changed := rotateOp("owner", "k1")
	if _, err := f.s.Consume(info.ID, "owner", "n1", changed.Hash()); !errors.Is(err, ErrOperationChanged) {
		t.Fatalf("changed operation: %v", err)
	}
	if _, err := f.s.Consume(info.ID, "owner", "n1", op.Hash()); err == nil {
		t.Fatal("request survived a changed-operation refusal")
	}
	// Another owner can't even ask.
	if _, err := f.s.NewRequest(rotateOp("intruder", "k0"), "n9"); !errors.Is(err, ErrWrongOwner) {
		t.Fatalf("other owner's request: %v", err)
	}
	// Different reason, different hash.
	op2 := op
	op2.Reason = "something else"
	if op2.Hash() == op.Hash() {
		t.Fatal("reason not covered by the hash")
	}
}

func TestConcurrentConsumeOnlyOnce(t *testing.T) {
	f, a := enrolled(t)
	op := rotateOp("owner", "k0")
	info, err := f.confirm(a, op, "n1", presencetest.Bend{})
	if err != nil {
		t.Fatal(err)
	}
	var ok atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := f.s.Consume(info.ID, "owner", "n1", op.Hash()); err == nil {
				ok.Add(1)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 1 {
		t.Fatalf("%d consumers succeeded", ok.Load())
	}
}

func TestRestartDropsPendingChallenges(t *testing.T) {
	f, a := enrolled(t)
	op := rotateOp("owner", "k0")
	info, _ := f.s.NewRequest(op, "n1")
	opts, _ := f.s.beginAssert(info.ID)
	f.s = f.open() // a restart: credentials load from disk, requests don't
	if err := f.s.finishAssert(info.ID, a.Get(f.s.origin, opts, presencetest.Bend{})); !errors.Is(err, ErrUnknownRequest) {
		t.Fatalf("pending challenge survived a restart: %v", err)
	}
	if _, err := f.confirm(a, op, "n1", presencetest.Bend{}); err != nil {
		t.Fatalf("enrolled credential lost across restart: %v", err)
	}
}

func TestEnrollmentNeedsTheLocalCode(t *testing.T) {
	f := newFx(t)
	a := presencetest.New(t)
	info, _ := f.s.NewRequest(EnrollOperation("owner", "laptop", "setup"), "n1")
	// No code issued.
	if _, err := f.s.beginEnroll(info.ID, "AAAA-BBBB-CCCC-DDDD"); !errors.Is(err, ErrCode) {
		t.Fatalf("enrolled without a code: %v", err)
	}
	// Wrong codes count; five burn the code.
	info, _ = f.s.NewRequest(EnrollOperation("owner", "laptop", "setup"), "n1")
	code := f.code(false)
	for i := 0; i < maxCodeFailures; i++ {
		_, _ = checkCode(f.s.cfg.CodePath, "WRONG-CODE", f.now)
	}
	if _, err := f.s.beginEnroll(info.ID, code); !errors.Is(err, ErrCode) {
		t.Fatalf("code survived %d failures: %v", maxCodeFailures, err)
	}
	// Expired code.
	code = f.code(false)
	f.advance(CodeTTL + time.Second)
	info, _ = f.s.NewRequest(EnrollOperation("owner", "laptop", "setup"), "n1")
	if _, err := f.s.beginEnroll(info.ID, code); !errors.Is(err, ErrCode) {
		t.Fatalf("expired code accepted: %v", err)
	}
	// A good code works once.
	if _, err := f.enroll(a, "owner", "n1", nil, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f.s.cfg.CodePath); !os.IsNotExist(err) {
		t.Fatal("the code wasn't used up")
	}
	// The store holds the public key and policy fields, no secret.
	b, _ := os.ReadFile(f.s.cfg.StorePath)
	if !strings.Contains(string(b), `"backup_eligible": false`) || !strings.Contains(string(b), `"owner": "owner"`) {
		t.Fatalf("store: %s", b)
	}
}

func TestAdditionalEnrollmentNeedsAnEnrolledAuthenticator(t *testing.T) {
	f, a := enrolled(t)
	b := presencetest.New(t)
	// Code alone isn't enough once one is enrolled.
	if _, err := f.enroll(b, "owner", "n1", nil, false); !errors.Is(err, ErrNeedAssertion) {
		t.Fatalf("second enrollment with only a code: %v", err)
	}
	if _, err := f.enroll(b, "owner", "n1", a, false); err != nil {
		t.Fatalf("second enrollment confirmed by the first: %v", err)
	}
	if n := f.s.store.ActiveCount("owner"); n != 2 {
		t.Fatalf("active = %d", n)
	}
	// Another owner can't enroll (owner transfer isn't supported).
	if _, err := f.enroll(presencetest.New(t), "intruder", "n9", nil, false); !errors.Is(err, ErrWrongOwner) {
		t.Fatalf("other owner enrolled: %v", err)
	}
}

func TestRecoveryReplacesEveryCredential(t *testing.T) {
	f, a := enrolled(t)
	lost := a
	repl := presencetest.New(t)
	if _, err := f.enroll(repl, "owner", "n1", nil, true); err != nil {
		t.Fatalf("recovery: %v", err)
	}
	if n := f.s.store.ActiveCount("owner"); n != 1 {
		t.Fatalf("active after recovery = %d", n)
	}
	if _, err := f.confirm(lost, rotateOp("owner", "k0"), "n1", presencetest.Bend{}); err == nil {
		t.Fatal("the lost authenticator still works after recovery")
	}
	if _, err := f.confirm(repl, rotateOp("owner", "k0"), "n1", presencetest.Bend{}); err != nil {
		t.Fatal(err)
	}
	if !f.audited("presence.recovered") {
		t.Fatal("recovery not audited")
	}
}

func TestEnrollmentPolicy(t *testing.T) {
	for name, bd := range map[string]presencetest.Bend{
		"backup eligible (synced passkey)": {Flags: presencetest.FlagUP | presencetest.FlagUV | presencetest.FlagBE | presencetest.FlagBS},
		"no user verification":             {Flags: presencetest.FlagUP},
		"roaming authenticator":            {Attach: "cross-platform"},
		"wrong origin":                     {Origin: "http://127.0.0.1:39091"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFx(t)
			a := presencetest.New(t)
			info, _ := f.s.NewRequest(EnrollOperation("owner", "x", "setup"), "n1")
			opts, err := f.s.beginEnroll(info.ID, f.code(false))
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.s.finishEnroll(info.ID, a.Create(f.s.origin, opts, bd))
			if !errors.Is(err, ErrAssertion) && !errors.Is(err, ErrPolicy) {
				t.Fatalf("not refused by policy: %v", err)
			}
			t.Log(err)
			if f.s.store.ActiveCount("owner") != 0 {
				t.Fatal("stored")
			}
		})
	}
	// Garbage instead of a credential.
	f := newFx(t)
	info, _ := f.s.NewRequest(EnrollOperation("owner", "x", "setup"), "n1")
	_, _ = f.s.beginEnroll(info.ID, f.code(false))
	if _, err := f.s.finishEnroll(info.ID, []byte(`{"id":"x","type":"public-key"}`)); err == nil {
		t.Fatal("garbage accepted")
	}
}

func TestAuditFailureRefusesEnrollmentAndConfirmation(t *testing.T) {
	f := newFx(t)
	f.auditErr = errors.New("disk full")
	if _, err := f.enroll(presencetest.New(t), "owner", "n1", nil, false); !errors.Is(err, ErrAudit) {
		t.Fatalf("enrolled without an audit record: %v", err)
	}
	if f.s.store.ActiveCount("owner") != 0 {
		t.Fatal("stored without an audit record")
	}
	f.auditErr = nil
	a := presencetest.New(t)
	if _, err := f.enroll(a, "owner", "n1", nil, false); err != nil {
		t.Fatal(err)
	}
	f.auditErr = errors.New("disk full")
	info, err := f.confirm(a, rotateOp("owner", "k0"), "n1", presencetest.Bend{})
	if !errors.Is(err, ErrAudit) {
		t.Fatalf("confirmed without an audit record: %v", err)
	}
	if st, _ := f.s.Status(info.ID, "owner", "n1"); st == "verified" {
		t.Fatal("verified without an audit record")
	}
}

func TestOperationValidation(t *testing.T) {
	ok := rotateOp("owner", "k0")
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := []func(o *Operation){
		func(o *Operation) { o.Kind = "Rotate Key" },
		func(o *Operation) { o.Owner = "" },
		func(o *Operation) { o.Reason = "  " },
		func(o *Operation) { o.Summary = "Rotate‮yek" },
		func(o *Operation) { o.Target = "audit\nlog" },
		func(o *Operation) { o.Params = map[string]string{"x": strings.Repeat("a", 600)} },
	}
	for i, mut := range bad {
		o := rotateOp("owner", "k0")
		mut(&o)
		if err := o.Validate(); !errors.Is(err, ErrBadOperation) {
			t.Errorf("case %d accepted", i)
		}
	}
	// Parameter order doesn't change the hash; values do.
	a := Operation{Kind: "k", Target: "t", Summary: "s", Reason: "r", Owner: "o", Params: map[string]string{"a": "1", "b": "2"}}
	b := a
	b.Params = map[string]string{"b": "2", "a": "1"}
	c := a
	c.Params = map[string]string{"a": "1", "b": "3"}
	if a.Hash() != b.Hash() || a.Hash() == c.Hash() {
		t.Fatal("hash isn't canonical")
	}
}

func TestBusyAndFailureBurn(t *testing.T) {
	f, a := enrolled(t)
	// One session can hold only maxPerSession requests.
	for i := 0; i < maxPerSession; i++ {
		if _, err := f.s.NewRequest(rotateOp("owner", "k0"), "busy"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.s.NewRequest(rotateOp("owner", "k0"), "busy"); !errors.Is(err, ErrBusy) {
		t.Fatalf("one session filled the table: %v", err)
	}
	if _, err := f.s.NewRequest(rotateOp("owner", "k0"), "other-session"); err != nil {
		t.Fatalf("another session locked out: %v", err)
	}
	for i := 0; len(f.s.reqs) < maxPending; i++ {
		if _, err := f.s.NewRequest(rotateOp("owner", "k0"), fmt.Sprintf("s%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.s.NewRequest(rotateOp("owner", "k0"), "fresh"); !errors.Is(err, ErrBusy) {
		t.Fatalf("unbounded pending requests: %v", err)
	}
	f.advance(RequestTTL + time.Second)
	info, _ := f.s.NewRequest(rotateOp("owner", "k0"), "n1")
	for i := 0; i < maxFailures; i++ {
		opts, err := f.s.beginAssert(info.ID)
		if err != nil {
			t.Fatalf("attempt %d: %v", i, err)
		}
		_ = f.s.finishAssert(info.ID, a.Get(f.s.origin, opts, presencetest.Bend{Flags: presencetest.FlagUP}))
	}
	if _, err := f.s.beginAssert(info.ID); !errors.Is(err, ErrUnknownRequest) {
		t.Fatalf("request survived %d failures: %v", maxFailures, err)
	}
}
