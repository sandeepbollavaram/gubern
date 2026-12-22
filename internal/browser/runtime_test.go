package browser

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Real-Chrome tests of the persistent runtime, against local test sites.
// Skipped when no Chrome or Edge is installed.

type sites struct {
	a, b  *httptest.Server
	posts atomic.Int64
}

const homePage = `<!doctype html><title>Home</title>
<h1>Test home</h1>
<p id="out">nothing yet</p>
<button type="button" id="show" onclick="document.getElementById('out').textContent='shown ' + (++window.n || (window.n=1))">Show</button>
<label for="q">Search</label><input id="q" name="q" type="text" oninput="document.getElementById('echo').textContent='typed: ' + this.value">
<p id="echo"></p>
<select id="lang" aria-label="Language"><option value="en">English</option><option value="te">Telugu</option></select>
<form method="post" action="/done"><input name="msg" aria-label="Message"><button>Send message</button></form>
<a id="same" href="/second">Second page</a>
<a id="other" href="%s/">Other site</a>
<input type="file" aria-label="Attach">
<button type="button" id="pop" onclick="window.open('/second')">Pop up</button>`

func newSites(t *testing.T) *sites {
	t.Helper()
	st := &sites{}
	st.b = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `<!doctype html><title>Other</title><p>other site</p>`)
	}))
	st.a = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			_, _ = fmt.Fprintf(w, homePage, st.b.URL)
		case "/second":
			_, _ = fmt.Fprint(w, `<!doctype html><title>Second</title><p>second page</p>`)
		case "/done":
			st.posts.Add(1)
			_, _ = fmt.Fprint(w, `<!doctype html><title>Done</title><p>sent</p>`)
		case "/login":
			_, _ = fmt.Fprint(w, `<!doctype html><title>Sign in</title><label for=u>Email</label><input id=u name=email type=email><label for=p>Password</label><input id=p type=password name=pw><button>Sign in</button>`)
		case "/pay":
			_, _ = fmt.Fprint(w, `<!doctype html><title>Pay</title><label for=c>Card number</label><input id=c name=c type=text><label for=n>Nickname</label><input id=n name=nick autocomplete="cc-name">`)
		case "/redirect":
			http.Redirect(w, r, st.b.URL+"/", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(func() { st.a.Close(); st.b.Close() })
	return st
}

func testManager(t *testing.T) *Manager {
	t.Helper()
	exe := Find()
	if exe == "" {
		t.Skip("no Chrome or Edge installed")
	}
	m, err := NewManager(exe, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m.allowLoopback = true
	t.Cleanup(m.Shutdown)
	return m
}

var owner = Binding{Principal: "owner", RunID: "run-1", Conversation: "chat-1"}

// openAt opens a session at url, as browser_open's approved execution does.
func openAt(t *testing.T, m *Manager, b Binding, url string) *Session {
	t.Helper()
	s, err := m.Open(b)
	if err != nil {
		t.Fatal(err)
	}
	ob := Bound{ActionID: "ba_open_" + randomID(4), Action: Action{Kind: KindOpen, Text: url},
		Fingerprint: fingerprint(Target{Href: url}, "about:blank"), NewOrigin: OriginOf(url)}
	s.rememberBound(ob) // as the approved open would have
	if _, err := s.Execute(context.Background(), ob); err != nil {
		t.Fatalf("open %s: %v", url, err)
	}
	return s
}

func find(t *testing.T, sn Snapshot, name string) Element {
	t.Helper()
	for _, e := range sn.Elements {
		if e.Name == name {
			return e
		}
	}
	t.Fatalf("no element %q in %+v", name, sn.Elements)
	return Element{}
}

func prepare(t *testing.T, s *Session, a Action, ref string) Prepared {
	t.Helper()
	p, err := s.Prepare(context.Background(), a, ref)
	if err != nil {
		t.Fatalf("prepare %v %s: %v", a.Kind, ref, err)
	}
	return p
}

func bound(p Prepared) Bound { return BoundFrom(p) }

func TestRuntime_PersistentSessionActionsAndCleanup(t *testing.T) {
	m := testManager(t)
	st := newSites(t)
	s := openAt(t, m, owner, st.a.URL+"/")
	ctx := context.Background()

	// Observation: nothing on the page changes.
	sn, err := s.Snapshot(ctx)
	if err != nil || sn.Title != "Home" || len(sn.Screenshot) == 0 {
		t.Fatalf("snapshot: %v %q", err, sn.Title)
	}
	if !strings.Contains(sn.Text, "nothing yet") {
		t.Fatalf("text: %q", sn.Text)
	}
	show := find(t, sn, "Show")

	// Preview: nothing happens until it is executed.
	p := prepare(t, s, Action{Kind: KindClick, Button: "left", Count: 1}, show.Ref)
	if p.Class != ClassInteraction || len(p.Preview) == 0 {
		t.Fatalf("click preview: %+v", p.Class)
	}
	if sn2, _ := s.Snapshot(ctx); !strings.Contains(sn2.Text, "nothing yet") {
		t.Fatal("the preview changed the page")
	}
	// Executed once.
	if _, err := s.Execute(ctx, bound(p)); err != nil {
		t.Fatal(err)
	}
	if sn3, _ := s.Snapshot(ctx); !strings.Contains(sn3.Text, "shown 1") {
		t.Fatalf("click didn't run: %q", sn3.Text)
	}
	if _, err := s.Execute(ctx, bound(p)); !errors.Is(err, ErrAlreadyExecuted) {
		t.Fatalf("an approved click ran twice: %v", err)
	}
	if sn4, _ := s.Snapshot(ctx); !strings.Contains(sn4.Text, "shown 1") {
		t.Fatal("the second execution clicked")
	}

	// Typing into an ordinary field, after approval.
	q := find(t, sn, "Search")
	pt := prepare(t, s, Action{Kind: KindType, Text: "hello gubern"}, q.Ref)
	if _, err := s.Execute(ctx, bound(pt)); err != nil {
		t.Fatal(err)
	}
	if sn5, _ := s.Snapshot(ctx); !strings.Contains(sn5.Text, "typed: hello gubern") {
		t.Fatalf("typing didn't land: %q", sn5.Text)
	}

	// Select.
	lang := find(t, sn, "Language")
	ps := prepare(t, s, Action{Kind: KindSelect, Text: "te"}, lang.Ref)
	if _, err := s.Execute(ctx, bound(ps)); err != nil {
		t.Fatalf("select: %v", err)
	}

	// The same session persists across steps: same process, same page.
	if s.pid == 0 || s.ProcessGone() {
		t.Fatal("no live browser process")
	}

	// Stale: preview a click, then the page changes; the approval no longer applies.
	pStale := prepare(t, s, Action{Kind: KindClick, Button: "left", Count: 1}, show.Ref)
	same := find(t, sn, "Second page")
	pNav := prepare(t, s, Action{Kind: KindClick, Button: "left", Count: 1}, same.Ref)
	if _, err := s.Execute(ctx, bound(pNav)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Execute(ctx, bound(pStale)); !errors.Is(err, ErrStale) {
		t.Fatalf("stale approval ran: %v", err)
	}

	// Explicit termination: process gone, profile deleted.
	if err := m.Close(s.ID, owner, "test"); err != nil {
		t.Fatal(err)
	}
	if !s.ProcessGone() || !s.ProfileGone() {
		t.Fatalf("cleanup not verified: process gone %v, profile gone %v", s.ProcessGone(), s.ProfileGone())
	}
	if _, err := m.Get(s.ID, owner); !errors.Is(err, ErrNoSession) {
		t.Fatalf("closed session still reachable: %v", err)
	}
}

func TestRuntime_ClassificationAndSensitiveFields(t *testing.T) {
	m := testManager(t)
	st := newSites(t)
	s := openAt(t, m, owner, st.a.URL+"/")
	ctx := context.Background()
	sn, _ := s.Snapshot(ctx)

	if p := prepare(t, s, Action{Kind: KindClick, Button: "left", Count: 1}, find(t, sn, "Send message").Ref); p.Class != ClassConsequential {
		t.Fatalf("submit button class = %s", p.Class)
	}
	if p := prepare(t, s, Action{Kind: KindKey, Key: "Enter"}, ""); p.Class == ClassConsequential {
		// focus is on <body>: Enter there isn't a form submission
		t.Logf("enter on body: %s", p.Class)
	}
	msg := find(t, sn, "Message")
	pf := prepare(t, s, Action{Kind: KindClick, Button: "left", Count: 1}, msg.Ref)
	if _, err := s.Execute(ctx, bound(pf)); err != nil {
		t.Fatal(err)
	}
	if p := prepare(t, s, Action{Kind: KindKey, Key: "Enter"}, ""); p.Class != ClassConsequential {
		t.Fatalf("Enter in a form field class = %s", p.Class)
	}
	other := find(t, sn, "Other site")
	if p := prepare(t, s, Action{Kind: KindClick, Button: "left", Count: 1}, other.Ref); p.NewOrigin != strings.ToLower(st.b.URL) {
		t.Fatalf("cross-origin link new origin = %q", p.NewOrigin)
	}
	if _, err := s.Prepare(ctx, Action{Kind: KindClick, Button: "left", Count: 1}, find(t, sn, "Attach").Ref); !errors.Is(err, ErrUploadRefused) {
		t.Fatalf("file input: %v", err)
	}

	// Sign-in page: no typing at all; password field refused as sensitive.
	l := openAt(t, m, Binding{Principal: "owner", RunID: "run-2"}, st.a.URL+"/login")
	ln, _ := l.Snapshot(ctx)
	if _, err := l.Prepare(ctx, Action{Kind: KindType, Text: "me@example.com"}, find(t, ln, "Email").Ref); !errors.Is(err, ErrAuthContext) {
		t.Fatalf("email on a sign-in page: %v", err)
	}
	if _, err := l.Prepare(ctx, Action{Kind: KindType, Text: "hunter2"}, find(t, ln, "Password").Ref); !errors.Is(err, ErrSensitiveField) {
		t.Fatalf("password field: %v", err)
	}
	// Payment page: card fields refused (by label and by autocomplete).
	pay := openAt(t, m, Binding{Principal: "owner", RunID: "run-3"}, st.a.URL+"/pay")
	pn, _ := pay.Snapshot(ctx)
	for _, name := range []string{"Card number", "Nickname"} {
		if _, err := pay.Prepare(ctx, Action{Kind: KindType, Text: "4111111111111111"}, find(t, pn, name).Ref); !errors.Is(err, ErrSensitiveField) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestRuntime_NavigationPolicy(t *testing.T) {
	m := testManager(t)
	st := newSites(t)
	ctx := context.Background()
	s, err := m.Open(owner)
	if err != nil {
		t.Fatal(err)
	}
	u := st.a.URL + "/redirect"
	rb := Bound{ActionID: "ba_r", Action: Action{Kind: KindOpen, Text: u}, Fingerprint: fingerprint(Target{Href: u}, "about:blank"), NewOrigin: OriginOf(u)}
	s.rememberBound(rb)
	_, err = s.Execute(ctx, rb)
	if !errors.Is(err, ErrNavigationBlocked) {
		t.Fatalf("redirect to an unapproved origin: %v", err)
	}
	// The redirect to another origin wasn't approved: blocked.
	in := s.Info(false)
	if in.Blocked == 0 {
		t.Fatalf("redirect to another origin not blocked: %+v", in)
	}
	sn, _ := s.Snapshot(ctx)
	if strings.Contains(sn.Text, "other site") {
		t.Fatal("the redirect reached the unapproved origin")
	}
	// A pop-up window is closed; the session stays on one tab.
	s2 := openAt(t, m, Binding{Principal: "owner", RunID: "run-2"}, st.a.URL+"/")
	sn2, _ := s2.Snapshot(ctx)
	pp := prepare(t, s2, Action{Kind: KindClick, Button: "left", Count: 1}, find(t, sn2, "Pop up").Ref)
	if _, err := s2.Execute(ctx, bound(pp)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	popupRefused := false
	for _, h := range s2.Info(true).History {
		if h.Kind == "popup" && h.Status == "refused" {
			popupRefused = true
		}
	}
	if !popupRefused {
		t.Fatal("the pop-up wasn't closed")
	}
	// Bad URLs never reach the browser.
	for _, u := range []string{"file:///C:/Windows/win.ini", "javascript:alert(1)", "data:text/html,hi", "chrome://settings", "http://user:pw@example.com/"} {
		if _, err := CheckURL(u); !errors.Is(err, ErrBadURL) {
			t.Errorf("%s accepted", u)
		}
	}
}

func TestRuntime_OwnershipHandoffAndRunEnd(t *testing.T) {
	m := testManager(t)
	st := newSites(t)
	s := openAt(t, m, owner, st.a.URL+"/")
	for name, b := range map[string]Binding{
		"another user":                  {Principal: "mallory", RunID: "run-1", Conversation: "chat-1"},
		"another run, owner still live": {Principal: "owner", RunID: "run-9", Conversation: "chat-1"},
	} {
		if _, err := m.Get(s.ID, b); !errors.Is(err, ErrNotYourSession) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := m.Lookup(s.ID, "mallory"); !errors.Is(err, ErrNotYourSession) {
		t.Fatal("another user can view the session")
	}
	// The run ends normally: the next run of the same conversation resumes it;
	// another conversation can't.
	m.RunEnded("run-1", "done")
	if _, err := m.Get(s.ID, Binding{Principal: "owner", RunID: "run-5", Conversation: "chat-other"}); !errors.Is(err, ErrNotYourSession) {
		t.Fatalf("another conversation took the session: %v", err)
	}
	// Sharing the conversation isn't enough: taking it over needs an approved open.
	if _, err := m.Get(s.ID, Binding{Principal: "owner", RunID: "run-2", Conversation: "chat-1"}); !errors.Is(err, ErrTakeoverNeedsApproval) {
		t.Fatalf("handoff without approval: %v", err)
	}
	got, err := m.TakeOver(s.ID, Binding{Principal: "owner", RunID: "run-2", Conversation: "chat-1"}, "")
	if err != nil || got.Binding.RunID != "run-2" {
		t.Fatalf("handoff: %v", err)
	}
	if _, err := m.Get(s.ID, owner); !errors.Is(err, ErrNotYourSession) {
		t.Fatal("the old run kept access after the handoff")
	}
	// An explicit resume of an interrupted run also takes it over.
	if _, err := m.GetForRun(s.ID, Binding{Principal: "owner", RunID: "run-3"}, "run-2"); err != nil {
		t.Fatalf("resume: %v", err)
	}
	// Cancelling the run closes the session and cleans up.
	m.RunEnded("run-3", "cancelled")
	if !s.ProcessGone() || !s.ProfileGone() {
		t.Fatal("cancel didn't clean up")
	}
}

func TestRuntime_CrashStopAndLimits(t *testing.T) {
	m := testManager(t)
	st := newSites(t)
	// Browser crash: detected, cleaned up, the session refuses further use.
	s := openAt(t, m, owner, st.a.URL+"/")
	p, err := os.FindProcess(s.pid)
	if err != nil {
		t.Fatal(err)
	}
	_ = p.Kill()
	deadline := time.Now().Add(10 * time.Second)
	for s.Info(false).State != StateCrashed && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if s.Info(false).State != StateCrashed {
		t.Fatal("crash not detected")
	}
	for i := 0; i < 150 && !s.ProfileGone(); i++ {
		time.Sleep(100 * time.Millisecond)
	}
	if !s.ProfileGone() {
		t.Fatal("crashed session's profile left behind")
	}
	if _, err := m.Get(s.ID, owner); err == nil {
		t.Fatal("a crashed session was reachable")
	}

	// Emergency stop: no new sessions, no actions; CloseAll stops everything.
	s2 := openAt(t, m, owner, st.a.URL+"/")
	halted := true
	m.Halted = func() bool { return halted }
	if _, err := s2.Snapshot(context.Background()); !errors.Is(err, ErrStopped) {
		t.Fatalf("acted during the stop: %v", err)
	}
	if _, err := m.Open(owner); !errors.Is(err, ErrStopped) {
		t.Fatal("opened during the stop")
	}
	m.CloseAll("emergency stop")
	if !s2.ProcessGone() || !s2.ProfileGone() {
		t.Fatal("emergency stop didn't clean up")
	}
	halted = false

	// Limits: at most MaxSessions; idle sessions are closed.
	var open []*Session
	for i := 0; i < MaxSessionsPerPrincipal; i++ {
		x, err := m.Open(Binding{Principal: "owner", RunID: "r" + strconv.Itoa(i)})
		if err != nil {
			t.Fatal(err)
		}
		open = append(open, x)
	}
	if _, err := m.Open(Binding{Principal: "owner", RunID: "r-extra"}); !errors.Is(err, ErrTooManySessions) {
		t.Fatalf("limit: %v", err)
	}
	// One user at their cap doesn't lock others out (BR-L5).
	other, err := m.Open(Binding{Principal: "someone-else", RunID: "r-o"})
	if err != nil {
		t.Fatalf("another user was locked out: %v", err)
	}
	defer func() { _ = m.Close(other.ID, other.Binding, "test") }()
	// A run that ended doesn't hold a slot against a live one: its detached
	// session is closed (cleaned up) to make room.
	m.RunEnded("r0", "done")
	extra, err := m.Open(Binding{Principal: "owner", RunID: "r-extra"})
	if err != nil {
		t.Fatalf("no room made from a detached session: %v", err)
	}
	if !open[0].ProcessGone() || !open[0].ProfileGone() {
		t.Fatal("the evicted session wasn't cleaned up")
	}
	open = append(open[1:], extra)
	base := time.Now()
	m.now = func() time.Time { return base.Add(IdleTimeout + time.Minute) }
	m.reapIdle()
	for _, x := range open {
		if !x.ProcessGone() || !x.ProfileGone() {
			t.Fatalf("idle session not cleaned up: process gone %v, profile gone %v, state %s", x.ProcessGone(), x.ProfileGone(), x.Info(false).State)
		}
	}
}

// Profiles left by a Gubern process that died are deleted at the next
// start; a live process's are kept.
func TestManager_SweepsOrphanProfiles(t *testing.T) {
	root := t.TempDir()
	dead := filepath.Join(root, "p999999-x")
	_ = os.MkdirAll(filepath.Join(dead, "s-1", "Default"), 0o700)
	_ = os.WriteFile(filepath.Join(dead, "owner.pid"), []byte("999999"), 0o600)
	_ = os.WriteFile(filepath.Join(dead, "s-1", "Default", "Cookies"), []byte("secret cookie"), 0o600)
	noPid := filepath.Join(root, "p-no-owner")
	_ = os.MkdirAll(noPid, 0o700)
	if n := SweepOrphanProfiles(root); n != 2 {
		t.Fatalf("swept %d", n)
	}
	if _, err := os.Stat(dead); !os.IsNotExist(err) {
		t.Fatal("a dead process's profile survived")
	}
}
