package api

// E3 core security review (first E3 review, 2026-11-27): adversarial tests.
// A test that shows a real problem FAILS with a message starting "FINDING:";
// a test that confirms a property passes. They are left in place on purpose.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/autoapprove"
	"github.com/sandeepbollavaram/vortex/internal/autonomy"
	"github.com/sandeepbollavaram/vortex/internal/eventlog"
)

// e3LevelRuntime records the autonomy level and intent each submitted run
// carries in its context: what the agents package's levelGate will see.
type e3LevelRuntime struct {
	stubRuntime
	mu     sync.Mutex
	levels []string
	modes  []string
}

func (c *e3LevelRuntime) Submit(ctx context.Context, _, _ string) (<-chan string, error) {
	c.mu.Lock()
	c.levels = append(c.levels, agentevents.LevelFrom(ctx))
	c.modes = append(c.modes, agentevents.ModeFrom(ctx))
	c.mu.Unlock()
	ch := make(chan string)
	close(ch)
	return ch, nil
}

func (c *e3LevelRuntime) last() (string, string, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.levels) == 0 {
		return "", "", 0
	}
	return c.levels[len(c.levels)-1], c.modes[len(c.modes)-1], len(c.levels)
}

// e3LevelChat is a direct-chat provider that records the run's level.
type e3LevelChat struct {
	mu          sync.Mutex
	level, mode string
	called      bool
}

func (c *e3LevelChat) Chat(ctx context.Context, _, _, _ string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.level, c.mode, c.called = agentevents.LevelFrom(ctx), agentevents.ModeFrom(ctx), true
	return "ok", nil
}

func e3Req(method, path, secret, body, remote string) *http.Request {
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, path, nil)
	} else {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	}
	r.RemoteAddr = remote
	if secret != "" {
		r.Header.Set("X-API-Key", secret)
	}
	return r
}

// --- 1. "At the PC" operations -------------------------------------------

// Security rule: the emergency stop is released "only by a person at the
// PC". atpc.go defines what "at the PC" means (loopback, plain listener, a
// dashboard session, no API key in a header). The release handler only
// checks "not a paired device", so an owner API key presented from any
// network address releases the stop.
func TestE3_AtPC_EmergencyReleaseAcceptsRemoteAPIKey(t *testing.T) {
	f := newAuthzFixture(t)
	rt := &stopRuntime{}
	f.s.SetAgentRuntime(rt)
	_, ownerKey := f.principal(t, authz.Person, "owner")
	if rec := f.do(http.MethodPost, "/api/emergency-stop", ownerKey, `{"reason":"e3"}`); rec.Code != http.StatusOK {
		t.Fatalf("stop = %d %s", rec.Code, rec.Body)
	}
	// f.do sends from 203.0.113.7 (a non-loopback, remote address) with the
	// key in a header: the opposite of atPC.
	rec := f.do(http.MethodPost, "/api/emergency-stop/release", ownerKey, ``)
	if rec.Code == http.StatusOK && !rt.EmergencyState().Stopped {
		t.Errorf("FINDING: the emergency stop was released by an API key from a remote address (203.0.113.7), "+
			"not by a person at the PC: status %d. handleEmergencyRelease checks only deviceFrom()==\"\" and Person; "+
			"it does not use s.atPC (loopback, plain listener, dashboard session, no header key)", rec.Code)
	}
}

// D-AUTO1: auto-approve is "enabled only at the PC by a person". Same gap.
func TestE3_AtPC_AutoApproveOnAcceptsRemoteAPIKey(t *testing.T) {
	f := newAuthzFixture(t)
	sw, err := autoapprove.Open(filepath.Join(t.TempDir(), "auto-approve.json"))
	if err != nil {
		t.Fatal(err)
	}
	f.s.SetAutoApprove(sw)
	_, ownerKey := f.principal(t, authz.Person, "owner")
	rec := f.do(http.MethodPut, "/api/approvals/auto", ownerKey, `{"enabled":true,"via":"cli"}`)
	if rec.Code == http.StatusOK && sw.Get().Enabled {
		t.Errorf("FINDING: auto-approve was turned ON by an API key from a remote address (203.0.113.7); "+
			"D-AUTO1 says on only at the PC, by a person. handleAutoApproveSet checks only \"not a paired device\" "+
			"plus system:manage; it does not use s.atPC. status %d", rec.Code)
	}
}

// Confirm: a paired device can neither release the stop nor turn
// auto-approve on (the part that is enforced).
func TestE3_AtPC_DeviceCannotReleaseOrEnableAuto(t *testing.T) {
	f := newAuthzFixture(t)
	rt := &stopRuntime{}
	f.s.SetAgentRuntime(rt)
	sw, err := autoapprove.Open(filepath.Join(t.TempDir(), "auto-approve.json"))
	if err != nil {
		t.Fatal(err)
	}
	f.s.SetAutoApprove(sw)
	_, ownerKey := f.principal(t, authz.Person, "owner")
	_, p := f.pair(t, ownerKey, `{"purpose":"device","label":"phone","scopes":["approvals:read","approvals:decide","system:manage","agents:read"]}`)
	_, phone := f.redeem(t, p.Code)
	if phone.Secret == "" {
		t.Fatal("pairing failed")
	}
	if rec := f.do(http.MethodPost, "/api/emergency-stop", phone.Secret, `{}`); rec.Code != http.StatusOK {
		t.Fatalf("phone stop = %d", rec.Code)
	}
	if rec := f.do(http.MethodPost, "/api/emergency-stop/release", phone.Secret, ``); rec.Code == http.StatusOK || !rt.EmergencyState().Stopped {
		t.Fatalf("a paired device released the emergency stop: %d", rec.Code)
	}
	if rec := f.do(http.MethodPut, "/api/approvals/auto", phone.Secret, `{"enabled":true}`); rec.Code == http.StatusOK || sw.Get().Enabled {
		t.Fatalf("a paired device turned auto-approve on: %d", rec.Code)
	}
}

// --- 2. Autonomy levels at every entry point ------------------------------

func e3AgentServer(t *testing.T, rt AgentRuntime) (*Server, string, *autonomy.Store) {
	t.Helper()
	s, secret := newAuthedAgentServer(t, rt)
	st, err := autonomy.Open(filepath.Join(t.TempDir(), "autonomy.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	s.SetAutonomyStore(st)
	return s, secret, st
}

// Resuming an interrupted run (POST /api/runs/{id}/resume) starts the new
// run without the chat's autonomy level. The agents package's levelGate
// treats an empty level as L2 ("" and L2 share a case), so a chat the
// person set to L1 (or L0) resumes at L2.
func TestE3_Autonomy_ResumeDropsTheChatLevel(t *testing.T) {
	rt := &e3LevelRuntime{}
	s, secret, _ := e3AgentServer(t, rt)
	path := filepath.Join(t.TempDir(), "events.db")
	el, err := eventlog.Open(path, eventlog.Options{})
	if err != nil {
		t.Fatal(err)
	}
	const session = "e3-resume-l1"
	// The person sets the chat to L1 (Assisted: reads only).
	if rec := serve(s, e3Req(http.MethodPut, "/api/autonomy", secret, `{"session_id":"`+session+`","level":"L1"}`, "127.0.0.1:5555")); rec.Code != http.StatusOK {
		t.Fatalf("set L1 = %d %s", rec.Code, rec.Body)
	}
	run, _, _, err := el.StartRun(context.Background(), session, "agent-user", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := el.SaveCheckpoint(run.ID, []byte(`{"session":"`+session+`","task":"rewrite the config"}`)); err != nil {
		t.Fatal(err)
	}
	_ = el.Close()
	el, err = eventlog.Open(path, eventlog.Options{}) // the restart marks it interrupted
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = el.Close() })
	s.SetEventLog(el)

	rec := serve(s, e3Req(http.MethodPost, "/api/runs/"+run.ID+"/resume", secret, ``, "127.0.0.1:5555"))
	level, mode, n := rt.last()
	if n == 0 {
		t.Fatalf("resume did not start a run: %d %s", rec.Code, rec.Body)
	}
	if level == "" && mode == "" {
		t.Errorf("FINDING: a run resumed with POST /api/runs/{id}/resume carries no autonomy level or intent " +
			"(chat stored at L1); agents.levelGate maps an empty level to L2, so the resumed run may act (with approvals) " +
			"where the chat only allowed reads. handleRunResume never calls resolveAutonomy/withAutonomy")
	} else if level != agentevents.LevelL1 {
		t.Errorf("FINDING: resumed run level %q intent %q, chat is L1", level, mode)
	}
}

// POST /api/agents/{id}/chat (the coordinator's direct chat) runs with no
// level either.
func TestE3_Autonomy_DirectChatCarriesNoLevel(t *testing.T) {
	s, secret, _ := e3AgentServer(t, &e3LevelRuntime{})
	chat := &e3LevelChat{}
	s.SetChatProvider(chat)
	const session = "e3-direct-l1"
	if rec := serve(s, e3Req(http.MethodPut, "/api/autonomy", secret, `{"session_id":"`+session+`","level":"L1"}`, "127.0.0.1:5555")); rec.Code != http.StatusOK {
		t.Fatalf("set L1 = %d %s", rec.Code, rec.Body)
	}
	rec := serve(s, e3Req(http.MethodPost, "/api/agents/coordinator/chat", secret, `{"session_id":"`+session+`","message":"edit gubern.cue"}`, "127.0.0.1:5555"))
	if rec.Code != http.StatusOK || !chat.called {
		t.Fatalf("chat = %d %s", rec.Code, rec.Body)
	}
	if chat.level == "" && chat.mode == "" {
		t.Errorf("FINDING: POST /api/agents/coordinator/chat reaches Coordinator.HandleMessage with no autonomy level " +
			"or intent although the chat is stored at L1; levelGate treats that as L2 (handleAgentDirectChat does not resolve autonomy)")
	}
}

// Effective level = min(org, user, channel, workspace, agent, run) (D17,
// the security rules). A person who set their own level to L0 Manual can be
// raised to L2 by any single request that names autonomy_level L2 (or the
// legacy mode "operate"), with no confirm, while PUT /api/autonomy demands
// confirm:true to raise.
func TestE3_Autonomy_PersonLevelIsNotACeiling(t *testing.T) {
	rt := &e3LevelRuntime{}
	s, secret, _ := e3AgentServer(t, rt)
	if rec := serve(s, e3Req(http.MethodPut, "/api/autonomy", secret, `{"scope":"person","level":"L0"}`, "127.0.0.1:5555")); rec.Code != http.StatusOK {
		t.Fatalf("set person L0 = %d %s", rec.Code, rec.Body)
	}
	rec := serve(s, e3Req(http.MethodPost, "/api/agents/submit", secret, `{"message":"hi","session_id":"e3-min","mode":"operate"}`, "127.0.0.1:5555"))
	level, _, n := rt.last()
	if n == 0 {
		t.Fatalf("submit = %d %s", rec.Code, rec.Body)
	}
	if level == agentevents.LevelL2 {
		t.Errorf("FINDING: the person's own level is L0, yet one submit with mode=operate ran at %s (header %q) without confirm; "+
			"the effective level is the most specific setting, not min(person, chat, ...)", level, rec.Header().Get("X-Gubern-Autonomy-Level"))
	}
}

// Confirm: an unknown level never elevates; L3/L4 without a grant are refused.
func TestE3_Autonomy_UnknownOrUngrantedLevelsRefused(t *testing.T) {
	rt := &e3LevelRuntime{}
	s, secret, _ := e3AgentServer(t, rt)
	for _, body := range []string{
		`{"message":"x","session_id":"e3-u1","autonomy_level":"L9"}`,
		`{"message":"x","session_id":"e3-u2","autonomy_level":"L3"}`,
		`{"message":"x","session_id":"e3-u3","autonomy_level":"L4"}`,
		`{"message":"x","session_id":"e3-u4","mode":"root"}`,
		`{"message":"x","session_id":"e3-u5","autonomy_level":"L1","mode":"operate"}`,
		`{"message":"x","session_id":"e3-u6","grant_id":"g-does-not-exist"}`,
	} {
		before := len(rt.levels)
		rec := serve(s, e3Req(http.MethodPost, "/api/agents/submit", secret, body, "127.0.0.1:5555"))
		if rec.Code < 400 || len(rt.levels) != before {
			t.Errorf("%s: accepted (%d)", body, rec.Code)
		}
	}
	for _, body := range []string{`{"session_id":"e3-u7","level":"L3"}`, `{"session_id":"e3-u7","level":"l4","confirm":true}`, `{"session_id":"e3-u7","level":"X"}`} {
		if rec := serve(s, e3Req(http.MethodPut, "/api/autonomy", secret, body, "127.0.0.1:5555")); rec.Code < 400 {
			t.Errorf("PUT %s accepted (%d)", body, rec.Code)
		}
	}
}

// --- 3. AuthZ: ownership between principals --------------------------------

// Confirm: an operator (own-resource grants) can't read, decide, re-level or
// grant on another operator's session.
func TestE3_AuthZ_OperatorCannotTouchAnothersSession(t *testing.T) {
	f := newAuthzFixture(t)
	st, err := autonomy.Open(filepath.Join(t.TempDir(), "autonomy.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	f.s.SetAutonomyStore(st)
	_, ada := f.principal(t, authz.Person, "operator")
	_, bob := f.principal(t, authz.Person, "operator")
	if rec := f.do(http.MethodPost, "/api/agents/submit", bob, `{"message":"x","session_id":"bob-chat"}`); rec.Code != http.StatusOK {
		t.Fatalf("bob submit = %d %s", rec.Code, rec.Body)
	}
	cases := []struct{ method, path, body string }{
		{http.MethodGet, "/api/agents/history/bob-chat", ""},
		{http.MethodPost, "/api/agents/approve", `{"session_id":"bob-chat","approved":true,"action_id":"a1"}`},
		{http.MethodPost, "/api/agents/submit", `{"message":"x","session_id":"bob-chat"}`},
		{http.MethodPut, "/api/autonomy", `{"session_id":"bob-chat","level":"L2","confirm":true}`},
		{http.MethodPost, "/api/autonomy/grants", `{"level":"L3","session_id":"bob-chat","task":"t","operations":["write_file"],"network":"off","minutes":10,"confirm":true}`},
		{http.MethodPost, "/api/agents/coordinator/chat", `{"session_id":"bob-chat","message":"x"}`},
	}
	for _, c := range cases {
		rec := f.do(c.method, c.path, ada, c.body)
		if rec.Code < 400 {
			t.Errorf("FINDING: operator Ada %s %s on Bob's session = %d %s", c.method, c.path, rec.Code, rec.Body)
		}
	}
	// A viewer can't raise anything.
	_, viewer := f.principal(t, authz.Person, "viewer")
	if rec := f.do(http.MethodPut, "/api/autonomy", viewer, `{"session_id":"v-chat","level":"L2","confirm":true}`); rec.Code < 400 {
		t.Errorf("viewer set a level: %d", rec.Code)
	}
}

// Confirm: without a credential, a loopback caller reaches only the
// documented loopback routes; a relay header removes even that.
func TestE3_Loopback_OnlyTheListedRoutesWithoutACredential(t *testing.T) {
	f := newAuthzFixture(t)
	f.s.trustLoopback = true
	i := 0
	for pattern := range routeScopes {
		i++
		if loopbackRoutes[pattern] {
			continue
		}
		method, path, _ := strings.Cut(pattern, " ")
		path = strings.NewReplacer("{id}", "x", "{name}", "x", "{tool}", "x", "{provider}", "x", "{subject}", "x", "{step}", "1", "{grant}", "x").Replace(path)
		// A different loopback address per request keeps the burst limiter
		// (per IP) out of the way, so the status is the authorizer's.
		r := e3Req(method, path, "", `{}`, "127.0.0."+itoa(2+i%250)+":4444")
		r.Host = "127.0.0.1:9090"
		rec := serve(f.s, r)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("FINDING: %s answered %d (want 401) to an unauthenticated loopback caller", pattern, rec.Code)
		}
	}
	r := e3Req(http.MethodGet, "/api/status", "", "", "127.0.0.1:4444")
	r.Host = "127.0.0.1:9090"
	r.Header.Set("X-Forwarded-For", "198.51.100.1")
	if rec := serve(f.s, r); rec.Code < 400 {
		t.Errorf("a relayed request kept loopback trust: %d", rec.Code)
	}
}

// Confirm: a service principal can never decide an approval (person-only
// scope), even with an owner template.
func TestE3_AuthZ_ServicePrincipalCannotDecide(t *testing.T) {
	f := newAuthzFixture(t)
	_, svc := f.principal(t, authz.Service, "owner")
	for _, c := range []struct{ m, p, b string }{
		{http.MethodPost, "/api/agents/approve", `{"session_id":"sa","approved":true,"action_id":"a1"}`},
		{http.MethodPost, "/api/checkpoints/cpa/approve", ``},
		{http.MethodPut, "/api/approvals/auto", `{"enabled":false}`},
	} {
		if rec := f.do(c.m, c.p, svc, c.b); rec.Code < 400 {
			t.Errorf("service principal %s %s = %d", c.m, c.p, rec.Code)
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// GET /api/autonomy?session_id= has no ownership check: any principal with
// sessions:read (a viewer holds it on its own sessions only) reads another
// principal's chat level, intent and pending-approval count.
func TestE3_AuthZ_AutonomyGetReadsAnothersSession(t *testing.T) {
	f := newAuthzFixture(t)
	st, err := autonomy.Open(filepath.Join(t.TempDir(), "autonomy.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	f.s.SetAutonomyStore(st)
	_, viewer := f.principal(t, authz.Person, "viewer")
	_, bob := f.principal(t, authz.Person, "operator")
	if rec := f.do(http.MethodPut, "/api/autonomy", bob, `{"session_id":"bob-secret-chat","level":"L2","confirm":true}`); rec.Code != http.StatusOK {
		t.Fatalf("bob set L2 = %d %s", rec.Code, rec.Body)
	}
	rec := f.do(http.MethodGet, "/api/autonomy?session_id=bob-secret-chat", viewer, "")
	if rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), `"source":"chat"`) && strings.Contains(rec.Body.String(), `"level":"L2"`) {
		t.Errorf("FINDING: a viewer read operator Bob's chat setting (level L2, source chat) and pending count via GET /api/autonomy?session_id=: "+
			"handleAutonomyGet never calls requireAccess(SessionsRead, session). status %d", rec.Code)
	}
}
