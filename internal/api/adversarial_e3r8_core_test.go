package api

// Eighth E3 core security review (2026-11-28): adversarial tests at the API
// layer. A test that shows a real problem FAILS with a message starting
// "FINDING:"; a test that confirms a property passes. They are left in
// place on purpose.

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/authz"
)

// R3-3 evasion. Sessions belong to whoever claims them first, and only the
// server's own session ids ("devops", "sandbox:", ...) are reserved. The
// Slack bridge keeps each signed Slack person's conversation in the session
// "slack-<team>-<user>" (messaging/slack.go slackSessionID), which is never
// claimed in the identity store and, unlike "telegram:<id>",
// "whatsapp:<n>" and "discord:<u>", passes validSessionID (no colon). Any
// principal with agents:run on its own sessions (the operator role) claims
// it with one submit and from then on reads that person's Slack
// conversation and decides the approvals their Slack runs ask for.
func TestE3R8_AuthZ_OperatorClaimsASlackChannelSession(t *testing.T) {
	f := newStepFixture(t)
	_, operator := f.principal(t, authz.Person, "operator")
	const slack = "slack-T0TEAM1-U0OWNER1" // slackSessionID("T0TEAM1", "U0OWNER1")
	// The Slack person's agent asks for a shell command (the coordinator
	// records the approval in the run's session).
	a, err := f.svc.Create(t.Context(), approvals.CreateRequest{SessionID: slack, Risk: "HIGH RISK",
		Action: approvals.Action{Tool: "run_command", Command: "deploy.sh --prod", Description: "run deploy.sh --prod"}})
	if err != nil {
		t.Fatal(err)
	}
	if code, _ := f.decide(operator, a, true, ""); code == http.StatusOK {
		t.Fatalf("control: the operator decided an unowned session's approval before claiming it")
	}
	// One submit claims the Slack person's session.
	rec := f.do(http.MethodPost, "/api/agents/submit", operator, `{"message":"hi","session_id":"`+slack+`"}`)
	claimed := rec.Code < 300
	hist := f.do(http.MethodGet, "/api/agents/history/"+slack, operator, "")
	a2, err := f.svc.Create(t.Context(), approvals.CreateRequest{SessionID: slack, Risk: "HIGH RISK",
		Action: approvals.Action{Tool: "run_command", Command: "deploy.sh --prod --force", Description: "run deploy.sh --prod --force"}})
	if err != nil {
		t.Fatal(err)
	}
	code, body := f.decide(operator, a2, true, "")
	if claimed && code == http.StatusOK && strings.Contains(body, `"approved"`) {
		t.Errorf("FINDING: an operator claimed the Slack channel session %q with one submit (status %d), can read its history "+
			"(GET /api/agents/history = %d) and APPROVED a command the Slack person's run asked for (status %d). "+
			"Channel sessions without a colon (slack-<team>-<user>) are neither reserved nor owned", slack, rec.Code, hist.Code, code)
	}
}

// Control for the finding above: the colon-separated channel sessions
// (telegram:, whatsapp:, discord:) can't be named through the API at all.
func TestE3R8_AuthZ_ColonChannelSessionsCannotBeClaimed(t *testing.T) {
	f := newStepFixture(t)
	_, operator := f.principal(t, authz.Person, "operator")
	for _, id := range []string{"telegram:12345", "whatsapp:+15550001111", "discord:42", "TELEGRAM:1", "devops", "sandbox:x", "system"} {
		for _, path := range []string{"/api/agents/submit", "/api/agents/coordinator/chat"} {
			rec := f.do(http.MethodPost, path, operator, `{"message":"hi","session_id":"`+id+`"}`)
			if rec.Code < 300 {
				t.Errorf("FINDING: %s claimed the channel/system session %q (status %d)", path, id, rec.Code)
			}
		}
		rec := f.do(http.MethodPut, "/api/autonomy", operator, `{"session_id":"`+id+`","level":"L1"}`)
		if rec.Code < 300 {
			t.Errorf("FINDING: PUT /api/autonomy claimed %q (status %d)", id, rec.Code)
		}
	}
}

// Approval binding at the API: a decision must name the action hash, and a
// decided approval can't be decided again by the same route.
func TestE3R8_Approvals_DecisionNeedsHashAndIsSingleUse(t *testing.T) {
	f := newStepFixture(t)
	_, owner := f.principal(t, authz.Person, "owner")
	a, err := f.svc.Create(t.Context(), approvals.CreateRequest{SessionID: "sa", Risk: "HIGH RISK",
		Action: approvals.Action{Tool: "run_command", Command: "make release"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{`{"approved":true}`, `{"approved":true,"action_hash":""}`, `{"approved":true,"action_hash":"` + strings.Repeat("0", 64) + `"}`} {
		rec := f.do(http.MethodPost, "/api/approvals/"+a.ID+"/decision", owner, b)
		if rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), `"approved"`) {
			t.Errorf("FINDING: decision %s approved without the right action hash (status %d)", b, rec.Code)
		}
	}
	if code, body := f.decide(owner, a, true, ""); code != http.StatusOK {
		t.Fatalf("bound approve = %d %s", code, body)
	}
	if code, body := f.decide(owner, a, true, ""); code == http.StatusOK && strings.Contains(body, `"approved"`) && !strings.Contains(body, "already") {
		t.Errorf("FINDING: a decided approval was decided again (status %d %s)", code, body)
	}
	if code, _ := f.decide(owner, a, false, ""); code == http.StatusOK {
		cur, _ := f.svc.Get(a.ID)
		if cur.Status != approvals.Approved {
			t.Errorf("FINDING: a later reject changed a decided approval to %s", cur.Status)
		}
	}
}
