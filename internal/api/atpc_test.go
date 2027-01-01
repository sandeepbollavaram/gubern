package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/authz"
)

type fakeKeyMaint struct {
	proposed int
	current  string
}

func (f *fakeKeyMaint) AuditKeys() (AuditKeyState, error) {
	if f.current == "" {
		return AuditKeyState{Current: "k0"}, nil
	}
	return AuditKeyState{Current: f.current}, nil
}
func (f *fakeKeyMaint) ProposeRotation(context.Context, string, string, string) (string, error) {
	f.proposed++
	return "ap-1", nil
}

type reqOpt struct {
	cookie, bearer, remote, host string
	guard, relayed               bool
}

func (f *authzFixture) raw(method, path, body string, o reqOpt) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = o.remote
	req.Host = o.host
	if o.cookie != "" {
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: o.cookie})
	}
	if o.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+o.bearer)
	}
	if o.guard {
		req.Header.Set(sessionGuardHeader, "1")
	}
	if o.relayed {
		req.Header.Set("X-Forwarded-For", "198.51.100.9")
	}
	return serve(f.s, req)
}

// Audit-key rotation (and, later, break-glass) needs the person, in the
// dashboard, at this computer, freshly re-authenticated: a key in a header,
// a remote or relayed request, or a stale session is refused.
func TestAtPCAndStepUp(t *testing.T) {
	f := newAuthzFixture(t)
	km := &fakeKeyMaint{}
	f.s.SetAuditKeyMaintainer(km)
	_, ownerKey := f.principal(t, authz.Person, "owner")
	_, otherKey := f.principal(t, authz.Person, "owner")
	local := reqOpt{remote: "127.0.0.1:5555", host: "127.0.0.1:9090"}

	signIn := f.raw(http.MethodPost, "/api/session", "{}", reqOpt{bearer: ownerKey, remote: local.remote, host: local.host})
	var cookie string
	for _, c := range signIn.Result().Cookies() {
		if c.Name == sessionCookie {
			cookie = c.Value
		}
	}
	if cookie == "" {
		t.Fatalf("sign-in = %d %s", signIn.Code, signIn.Body)
	}
	body := `{"reason":"scheduled audit key rotation"}`
	refused := map[string]reqOpt{
		"API key in a header":  {bearer: ownerKey, remote: local.remote, host: local.host, guard: true},
		"from another machine": {cookie: cookie, remote: "203.0.113.7:5555", host: "203.0.113.1:9090", guard: true},
		"relayed by a proxy":   {cookie: cookie, remote: local.remote, host: local.host, guard: true, relayed: true},
		"no write guard":       {cookie: cookie, remote: local.remote, host: local.host},
	}
	for name, o := range refused {
		if rec := f.raw(http.MethodPost, "/api/maintenance/audit-key", body, o); rec.Code != http.StatusForbidden && rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	atPC := reqOpt{cookie: cookie, remote: local.remote, host: local.host, guard: true}
	rec := f.raw(http.MethodPost, "/api/maintenance/audit-key", body, atPC)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "step-up-required") {
		t.Fatalf("at the PC without a step-up: %d %s", rec.Code, rec.Body)
	}
	// Step-up with someone else's key is refused; with your own it works.
	if rec := f.raw(http.MethodPost, "/api/session/step-up", "{}", reqOpt{cookie: cookie, bearer: otherKey, remote: local.remote, host: local.host, guard: true}); rec.Code != http.StatusForbidden {
		t.Fatalf("step-up with another key: %d %s", rec.Code, rec.Body)
	}
	if rec := f.raw(http.MethodPost, "/api/session/step-up", "{}", reqOpt{cookie: cookie, bearer: ownerKey, remote: local.remote, host: local.host, guard: true}); rec.Code != http.StatusOK {
		t.Fatalf("step-up: %d %s", rec.Code, rec.Body)
	}
	if rec := f.raw(http.MethodPost, "/api/maintenance/audit-key", body, atPC); rec.Code != http.StatusAccepted || km.proposed != 1 {
		t.Fatalf("after step-up: %d %s", rec.Code, rec.Body)
	}
	// One step-up, one operation (third review A3).
	if rec := f.raw(http.MethodPost, "/api/maintenance/audit-key", body, atPC); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "step-up-required") {
		t.Fatalf("a used step-up authorized a second operation: %d %s", rec.Code, rec.Body)
	}
	// A step-up through a relay isn't accepted (third review A4).
	if rec := f.raw(http.MethodPost, "/api/session/step-up", "{}", reqOpt{cookie: cookie, bearer: ownerKey, remote: local.remote, host: local.host, guard: true, relayed: true}); rec.Code != http.StatusForbidden {
		t.Fatalf("relayed step-up: %d", rec.Code)
	}
	// Still refused from another machine even after the step-up.
	if rec := f.raw(http.MethodPost, "/api/maintenance/audit-key", body, refused["from another machine"]); rec.Code == http.StatusAccepted {
		t.Fatal("a fresh step-up let a remote request through")
	}
}

// A step-up goes stale after SessionStepUpTTL.
func TestSessionStepUpExpires(t *testing.T) {
	var s sessionStepUps
	now := time.Now()
	s.mark("n1", now)
	if !s.fresh("n1", now.Add(SessionStepUpTTL-time.Second)) || s.fresh("n1", now.Add(SessionStepUpTTL+time.Second)) || s.fresh("other", now) {
		t.Fatal("step-up freshness is wrong")
	}
}
