package api

// Fifth E3 core security review (2026-11-28): adversarial tests at the API
// layer against the round-4 fixes. A test that shows a real problem FAILS
// with a message starting "FINDING:"; a test that confirms a property
// passes. They are left in place on purpose.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/identity"
)

// R4-1 evasion: the L4 refusal lives in resolveAutonomy's grant branch, so
// any other entry point that takes a body must not run at L3/L4 when a
// grant_id (or a level) is smuggled in. Direct chat, the submit level field
// and the legacy mode alias are tried with an L4 grant's id.
func TestE3R5_L4_GrantIDOnOtherEntryPointsNeverElevates(t *testing.T) {
	f := newAuthzFixture(t)
	e3r2Autonomy(t, f)
	rt := &e3LevelRuntime{}
	f.s.SetAgentRuntime(rt)
	f.s.agentLimiter = nil
	chat := &e3LevelChat{}
	f.s.SetChatProvider(chat)
	_, owner := f.principal(t, authz.Person, "owner")
	id := e3r2L4Grant(t, f, owner)
	// Direct chat: the body type has no grant_id; the level must be the
	// chat's stored one (L1 by default), never L3/L4.
	rec := f.do(http.MethodPost, "/api/agents/coordinator/chat", owner,
		fmt.Sprintf(`{"message":"nightly tidy","session_id":"e3r2-l4","grant_id":%q,"autonomy_level":"L4"}`, id))
	if chat.called && (chat.level == agentevents.LevelL3 || chat.level == agentevents.LevelL4) {
		t.Errorf("FINDING: direct chat ran at %s with a smuggled grant_id (%d)", chat.level, rec.Code)
	}
	// Submit with the L4 grant and an explicit level: refused (R4-1 fix).
	for _, b := range []string{
		fmt.Sprintf(`{"message":"nightly tidy","session_id":"e3r2-l4","grant_id":%q,"autonomy_level":"L4"}`, id),
		fmt.Sprintf(`{"message":"nightly tidy","session_id":"e3r2-l4","grant_id":%q,"mode":"operate"}`, id),
		fmt.Sprintf(`{"message":"nightly tidy","session_id":"e3r2-l4","grant_id":%q,"autonomy_level":"l3"}`, id),
	} {
		rec := f.do(http.MethodPost, "/api/agents/submit", owner, b)
		if rec.Code == http.StatusOK {
			if l, _, _ := rt.last(); l == agentevents.LevelL4 || l == agentevents.LevelL3 {
				t.Errorf("FINDING: submit ran an L4 grant on demand at %s with %s", l, b)
			}
		}
	}
	// Submit with a lowercase / padded L3/L4 and no grant: refused, never
	// stored as the chat's level.
	for _, lv := range []string{"l4", " L4", "L3 ", "l3"} {
		rec := f.do(http.MethodPost, "/api/agents/submit", owner, fmt.Sprintf(`{"message":"hi","session_id":"e3r5-lv","autonomy_level":%q}`, lv))
		if l, _, n := rt.last(); rec.Code == http.StatusOK && n > 0 && (l == agentevents.LevelL3 || l == agentevents.LevelL4) {
			t.Errorf("FINDING: autonomy_level %q without a grant ran at %s", lv, l)
		}
	}
}

// R4-3 confirm: disabling the grant's person stops the grant at the next
// step (CheckGrant) and at UseGrant; re-enabling the person revives it
// (recorded as Info: disabling is not revocation).
func TestE3R5_L3_HolderCheckOnDisableAndReEnable(t *testing.T) {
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
	if err := f.st.SetStatus(ownerID, identity.StatusDisabled, "e3r5"); err != nil {
		t.Fatal(err)
	}
	if err := st.CheckGrant(out.Grant.ID); err == nil {
		t.Errorf("FINDING: CheckGrant passes for a disabled holder")
	}
	if _, err := st.UseGrant(out.Grant.ID, ownerID, "g1", "fix the build"); err == nil {
		t.Errorf("FINDING: UseGrant passes for a disabled holder")
	}
	if err := f.st.SetStatus(ownerID, identity.StatusActive, "e3r5"); err != nil {
		t.Fatal(err)
	}
	if err := st.CheckGrant(out.Grant.ID); err != nil {
		t.Logf("note: after re-enabling, the grant stays refused: %v", err)
	} else {
		t.Logf("Info: re-enabling the person revives their unexpired grants (disable is not revoke)")
	}
}

// R4-4 confirm: the takeover refuses during the emergency stop and runs at
// the chat's stored level capped by the person's (never above L2 here).
func TestE3R5_Cluster_ResumeDetachedLevelCapped(t *testing.T) {
	f := newAuthzFixture(t)
	e3r2Autonomy(t, f)
	rt := &e3LevelRuntime{}
	f.s.SetAgentRuntime(rt)
	e3r3EventLog(t, f.s)
	pid, key := f.principal(t, authz.Person, "operator")
	f.s.agentLimiter = nil
	f.do(http.MethodPost, "/api/agents/submit", key, `{"message":"hi","session_id":"e3r5-node"}`)
	// The person lowers themselves to L1; the chat was left at L2 earlier.
	f.do(http.MethodPut, "/api/autonomy", key, `{"session_id":"e3r5-node","level":"L2","confirm":true}`)
	if rec := f.do(http.MethodPut, "/api/autonomy", key, `{"scope":"person","level":"L1"}`); rec.Code != http.StatusOK {
		t.Fatalf("set person L1 = %d %s", rec.Code, rec.Body)
	}
	before := len(rt.levels)
	cp := `{"session":"e3r5-node","task":"refactor billing","read_only":false}`
	if _, err := f.s.ResumeDetached(t.Context(), "run-old", pid, []byte(cp)); err != nil {
		t.Fatalf("takeover: %v", err)
	}
	level, _, n := e3r3WaitRun(rt)
	if n > before && level != agentevents.LevelL1 {
		t.Errorf("FINDING: the takeover ran at %q above the person's own L1", level)
	}
}
