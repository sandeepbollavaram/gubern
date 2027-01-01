package api

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/autoapprove"
)

func autoState(t *testing.T, f *authzFixture, key string) autoApproveView {
	t.Helper()
	rec := f.do(http.MethodGet, "/api/approvals/auto", key, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET auto = %d %s", rec.Code, rec.Body)
	}
	var v autoApproveView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// D-AUTO1: on only at the PC, by the owner; off from anywhere, the phone
// included; the state is in the approvals list every client polls.
func TestAutoApprove_OnAtThePCOffFromAnywhere(t *testing.T) {
	f := newAuthzFixture(t)
	sw, err := autoapprove.Open(filepath.Join(t.TempDir(), "auto-approve.json"))
	if err != nil {
		t.Fatal(err)
	}
	f.s.SetAutoApprove(sw)
	owner, ownerKey := f.principal(t, authz.Person, "owner")
	_, operatorKey := f.principal(t, authz.Person, "operator")

	if v := autoState(t, f, ownerKey); v.Enabled || !v.Available {
		t.Fatalf("a new server: %+v; want available and off", v)
	}

	// The owner's phone.
	_, p := f.pair(t, ownerKey, `{"purpose":"device","label":"phone","scopes":["approvals:read","approvals:decide"]}`)
	_, phone := f.redeem(t, p.Code)
	if phone.Secret == "" {
		t.Fatal("pairing failed")
	}

	// A phone cannot turn it on, even the owner's.
	if rec := f.do(http.MethodPut, "/api/approvals/auto", phone.Secret, `{"enabled":true}`); rec.Code != http.StatusForbidden {
		t.Fatalf("phone turned it on: %d %s", rec.Code, rec.Body)
	}
	// A person without the owner's rights cannot either.
	if rec := f.do(http.MethodPut, "/api/approvals/auto", operatorKey, `{"enabled":true,"via":"dashboard"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("operator turned it on: %d %s", rec.Code, rec.Body)
	}
	if on, _ := sw.Enabled(); on {
		t.Fatal("refused requests changed the switch")
	}

	// The owner, at the PC.
	if rec := f.atPCDo(t, http.MethodPut, "/api/approvals/auto", ownerKey, `{"enabled":true,"via":"dashboard"}`); rec.Code != http.StatusOK {
		t.Fatalf("owner at the PC = %d %s", rec.Code, rec.Body)
	}
	if on, who := sw.Enabled(); !on || who != owner {
		t.Fatalf("switch = (%v, %q), want on as %s", on, who, owner)
	}
	// Every client sees it in the approvals list, the phone included.
	var list struct {
		Auto autoApproveView `json:"auto_approve"`
	}
	_ = json.Unmarshal(f.do(http.MethodGet, "/api/approvals", phone.Secret, "").Body.Bytes(), &list)
	if !list.Auto.Enabled || list.Auto.ChangedVia != "dashboard" {
		t.Fatalf("approvals list auto_approve = %+v", list.Auto)
	}

	// The phone turns it off in one tap; recorded as mobile.
	if rec := f.do(http.MethodPut, "/api/approvals/auto", phone.Secret, `{"enabled":false,"via":"dashboard"}`); rec.Code != http.StatusOK {
		t.Fatalf("phone turning it off = %d %s", rec.Code, rec.Body)
	}
	if v := autoState(t, f, ownerKey); v.Enabled || v.ChangedVia != "mobile" {
		t.Fatalf("after the phone turned it off: %+v", v)
	}

	// A made-up channel label is refused.
	if rec := f.do(http.MethodPut, "/api/approvals/auto", ownerKey, `{"enabled":true,"via":"auto"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("via=auto accepted: %d", rec.Code)
	}
}

// A server without the switch says so; nothing can turn it on.
func TestAutoApprove_NotWired(t *testing.T) {
	f := newAuthzFixture(t)
	_, ownerKey := f.principal(t, authz.Person, "owner")
	if v := autoState(t, f, ownerKey); v.Enabled || v.Available {
		t.Fatalf("unwired: %+v", v)
	}
	if rec := f.do(http.MethodPut, "/api/approvals/auto", ownerKey, `{"enabled":true}`); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unwired PUT = %d", rec.Code)
	}
}

// "auto" is not a channel an API caller may claim on a decision.
func TestAutoApprove_ClientsCannotClaimTheAutoChannel(t *testing.T) {
	if clientChannels[autoapprove.Channel] {
		t.Fatal("API clients must not be able to label a decision as auto")
	}
}
