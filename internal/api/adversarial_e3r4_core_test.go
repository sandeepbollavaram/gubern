package api

// Fourth E3 core security review (2026-11-27): adversarial tests at the API
// layer. A test that shows a real problem FAILS with a message starting
// "FINDING:"; a test that confirms a property passes. They are left in place
// on purpose.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/identity"
)

// An L4 grant is "L4 Continuous (bounded schedule grant)" (owner decision
// Q-4): created only by a person at the PC, it runs its task unattended on
// its schedule (interval >= 15 minutes) or its webhook (at most once a
// minute). But POST /api/agents/submit with grant_id accepts an L4 grant as
// well as an L3 one (resolveAutonomy -> autonomy.UseGrant), and an L4
// grant's max_uses is 0 (unlimited until expiry). So any of the person's
// credentials, from any address, not at the PC (a remote API key; the
// submit route has no atPC or device check), can start the unattended L4
// run as often as it likes, back to back, outside the schedule and with no
// slot claimed. Each such run acts inside the envelope with no approval.
func TestE3R4_L4_GrantRunsOnDemandFromRemoteKeyOutsideItsSchedule(t *testing.T) {
	f := newAuthzFixture(t)
	e3r2Autonomy(t, f)
	rt := &e3LevelRuntime{}
	f.s.SetAgentRuntime(rt)
	f.s.agentLimiter = nil
	_, owner := f.principal(t, authz.Person, "owner")
	id := e3r2L4Grant(t, f, owner) // every 60 minutes, session e3r2-l4, task "nightly tidy"
	body := fmt.Sprintf(`{"message":"nightly tidy","session_id":"e3r2-l4","grant_id":%q}`, id)
	started := 0
	for i := 0; i < 5; i++ {
		rec := f.do(http.MethodPost, "/api/agents/submit", owner, body) // remote address, key in a header
		if rec.Code == http.StatusOK {
			started++
		}
	}
	level, _, n := rt.last()
	if started > 1 && level == agentevents.LevelL4 {
		t.Errorf("FINDING: an L4 schedule grant (interval 60 min) was started %d times in a row on demand by the person's API key "+
			"from a remote address via POST /api/agents/submit grant_id (runs seen %d, level %q). The schedule/webhook bounds and the at-PC "+
			"rule for unattended authority don't apply to this path: UseGrant allows L4 with max_uses 0", started, n, level)
	}
}

// Confirm (round 3, R3-3): the reserved system session ids can't be
// claimed in any spelling the session-id pattern accepts, and the
// spellings it doesn't accept never reach claim.
func TestE3R4_AuthZ_ReservedSessionSpellings(t *testing.T) {
	f := newAuthzFixture(t)
	rt := &e3LevelRuntime{}
	f.s.SetAgentRuntime(rt)
	f.s.agentLimiter = nil
	_, op := f.principal(t, authz.Person, "operator")
	for _, sid := range []string{"devops", "sandbox", "orchestration", "system"} {
		rec := f.do(http.MethodPost, "/api/agents/submit", op, fmt.Sprintf(`{"message":"hi","session_id":%q}`, sid))
		if rec.Code != http.StatusForbidden {
			t.Errorf("FINDING: reserved session %q was claimable: %d", sid, rec.Code)
		}
	}
	for _, sid := range []string{"devops:x", "sandbox:abc", "devops ", " devops", "devops\u200b", "system:1"} {
		rec := f.do(http.MethodPost, "/api/agents/submit", op, fmt.Sprintf(`{"message":"hi","session_id":%q}`, sid))
		if rec.Code < 400 {
			t.Errorf("FINDING: session %q accepted: %d", sid, rec.Code)
		}
	}
	// Other routes that claim a session id from the request.
	for _, c := range []struct{ method, path, body string }{
		{http.MethodPut, "/api/autonomy", `{"session_id":"devops","level":"L1"}`},
		{http.MethodPost, "/api/agents/x/chat", `{"session_id":"devops","message":"hi"}`},
	} {
		rec := f.do(c.method, c.path, op, c.body)
		if rec.Code == http.StatusOK {
			t.Errorf("FINDING: %s %s claimed the reserved session: %d", c.method, c.path, rec.Code)
		}
	}
}

// Confirm: the start gate (requireStartable) also covers the at-PC-free
// orchestration route when the person is at L2 but the server is stopped,
// and a request can't lift its own level through the body.
func TestE3R4_Start_OrchestrateBodyCantRaiseLevel(t *testing.T) {
	f := newAuthzFixture(t)
	e3r2Autonomy(t, f)
	rt := &stopRuntime{}
	f.s.SetAgentRuntime(rt)
	orch := 0
	f.s.SetOrchestrateProvider(func(_ context.Context, _ string) (string, error) { orch++; return "planned", nil })
	_, owner := f.principal(t, authz.Person, "owner")
	if rec := f.do(http.MethodPut, "/api/autonomy", owner, `{"scope":"person","level":"L1"}`); rec.Code != http.StatusOK {
		t.Fatalf("set L1 = %d", rec.Code)
	}
	for _, b := range []string{
		`{"goal":"x","autonomy_level":"L2"}`, `{"goal":"x","mode":"operate"}`, `{"goal":"x","level":"L4"}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/orchestrate", strings.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+owner)
		req.Header.Set("X-Gubern-Autonomy-Level", "L2")
		req.RemoteAddr = "203.0.113.7:5555"
		if rec := serve(f.s, req); rec.Code == http.StatusOK || orch > 0 {
			t.Errorf("FINDING: an L1 person's orchestration started with %s: %d", b, rec.Code)
		}
	}
}

// R3-4 checks the grant's person at the webhook, at each tick and when a
// scheduled run starts. A run already going under an L3 or L4 envelope
// re-checks its grant at every step (agents.liveGrant -> the store's
// CheckGrant), and that check looks at expiry and revocation only. So a
// person disabled while their authorized run is in flight doesn't stop it:
// its remaining steps keep running inside the envelope with no approval,
// up to the run timeout (child runs inherit the same grant).
func TestE3R4_L3_InFlightGrantSurvivesDisablingThePerson(t *testing.T) {
	f := newAuthzFixture(t)
	st := e3r2Autonomy(t, f)
	rt := &e3LevelRuntime{}
	f.s.SetAgentRuntime(rt)
	f.s.agentLimiter = nil
	ownerID, owner := f.principal(t, authz.Person, "owner")
	f.do(http.MethodPost, "/api/agents/submit", owner, `{"message":"hi","session_id":"g1"}`)
	rec := f.atPCDo(t, http.MethodPost, "/api/autonomy/grants", owner, grantBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create L3 = %d %s", rec.Code, rec.Body)
	}
	var out struct {
		Grant struct {
			ID string `json:"id"`
		} `json:"grant"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec := f.do(http.MethodPost, "/api/agents/submit", owner, fmt.Sprintf(`{"message":"fix the build","session_id":"g1","grant_id":%q}`, out.Grant.ID)); rec.Code != http.StatusOK {
		t.Fatalf("start the L3 run = %d %s", rec.Code, rec.Body)
	}
	if err := f.st.SetStatus(ownerID, identity.StatusDisabled, "e3r4"); err != nil {
		t.Fatal(err)
	}
	// What the running run's next step asks (liveGrant).
	if err := st.CheckGrant(out.Grant.ID); err == nil {
		t.Errorf("FINDING (Low): after the grant's person was disabled, the in-flight L3 run's per-step grant check still passes " +
			"(CheckGrant looks at expiry and revocation only; grantHolderActive is not part of liveGrant), so its remaining steps keep running " +
			"unattended; disabling doesn't revoke the person's grants")
	}
}

// Cluster takeover (ResumeDetached) starts a new run for the dead node's
// run in the recorded principal's name. It sets no level (the agents
// package then runs it at L1, the safe default: confirmed below), but it
// never checks that the principal is still active, unlike R3-4's
// grantHolderActive for unattended work.
func TestE3R4_Cluster_ResumeDetachedForDisabledPrincipal(t *testing.T) {
	f := newAuthzFixture(t)
	rt := &e3LevelRuntime{}
	f.s.SetAgentRuntime(rt)
	e3r3EventLog(t, f.s)
	pid, _ := f.principal(t, authz.Person, "operator")
	if err := f.st.SetStatus(pid, identity.StatusDisabled, "e3r4"); err != nil {
		t.Fatal(err)
	}
	cp := `{"session":"e3r4-node","task":"refactor billing","read_only":false}`
	id, err := f.s.ResumeDetached(t.Context(), "run-old", pid, []byte(cp))
	level, _, n := e3r3WaitRun(rt)
	if n > 0 && level != "" && level != agentevents.LevelL1 && level != agentevents.LevelL0 {
		t.Errorf("FINDING: ResumeDetached ran above L1: %q", level)
	}
	if err == nil && id != "" && n > 0 {
		t.Errorf("FINDING (Low): ResumeDetached started run %s for a DISABLED principal (level %q, which the agents package treats as L1); "+
			"the takeover path doesn't check the principal is still active", id, level)
	}
}
