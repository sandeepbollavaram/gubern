package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// atPCDo makes a request the way a person at the PC does (E3 review F4):
// the dashboard's session, signed in with key on this machine, sent from
// loopback with the request guard. Operations that widen authority (release
// the emergency stop, turn auto-approve or PC files on, create an L3/L4
// grant) accept only this.
func (f *authzFixture) atPCDo(t *testing.T, method, path, key, body string) *httptest.ResponseRecorder {
	t.Helper()
	return f.atPCWith(f.atPCSession(t, key), method, path, body)
}

// atPCSession signs in at the PC and returns the session cookie. Signing in
// is itself recorded first (D19), so a test that breaks the audit log signs
// in before it does.
func (f *authzFixture) atPCSession(t *testing.T, key string) string {
	t.Helper()
	rec := f.raw(http.MethodPost, "/api/session", "{}", reqOpt{bearer: key, remote: atPCLocal.remote, host: atPCLocal.host})
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie {
			return c.Value
		}
	}
	t.Fatalf("at-PC sign-in = %d %s", rec.Code, rec.Body)
	return ""
}

// atPCWith sends a request at the PC with an existing session cookie.
func (f *authzFixture) atPCWith(cookie, method, path, body string) *httptest.ResponseRecorder {
	return f.raw(method, path, body, reqOpt{cookie: cookie, remote: atPCLocal.remote, host: atPCLocal.host, guard: true})
}
