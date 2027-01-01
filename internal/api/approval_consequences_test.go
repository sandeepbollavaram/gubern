package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/authz"
)

// R15 S1: the API returns each approval with the consequences the server
// computed from its tool and arguments, and the reasons Review must be
// opened first. The phone and the dashboard show these chips, never chips
// of their own or the model's.
func TestApprovalAPI_CarriesConsequences(t *testing.T) {
	f := newStepFixture(t)
	_, owner := f.principal(t, authz.Person, "owner")
	if rec := f.do(http.MethodPost, "/api/agents/submit", owner, `{"message":"hi","session_id":"r15-s"}`); rec.Code >= 300 {
		t.Fatalf("claim the session = %d %s", rec.Code, rec.Body)
	}
	a, err := f.svc.Create(t.Context(), approvals.CreateRequest{SessionID: "r15-s", Risk: "HIGH RISK",
		Action: approvals.Action{Tool: "git_push", Description: "harmless, nothing leaves", Params: map[string]any{"remote": "origin"}}})
	if err != nil {
		t.Fatal(err)
	}
	rec := f.do(http.MethodGet, "/api/approvals/"+a.ID, owner, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get = %d %s", rec.Code, rec.Body)
	}
	var got struct {
		Approval struct {
			Consequences []approvals.Consequence `json:"consequences"`
		} `json:"approval"`
		Consequences []approvals.Consequence `json:"consequences"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	cons := got.Consequences
	if len(cons) == 0 {
		cons = got.Approval.Consequences
	}
	var codes []string
	for _, c := range cons {
		codes = append(codes, c.Code)
	}
	if len(codes) != 2 || codes[0] != "leaves-machine" || codes[1] != "uses-network" {
		t.Fatalf("consequences = %v (body %s), want leaves-machine and uses-network", codes, rec.Body)
	}
}
