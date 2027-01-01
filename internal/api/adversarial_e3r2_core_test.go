package api

// Second E3 core security review (2026-11-27): adversarial tests at the API
// layer. A test that shows a real problem FAILS with a message starting
// "FINDING:"; a test that confirms a property passes. They are left in place
// on purpose.

import (
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/autonomy"
)

func e3r2Autonomy(t *testing.T, f *authzFixture) *autonomy.Store {
	t.Helper()
	st, err := autonomy.Open(filepath.Join(t.TempDir(), "autonomy.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	f.s.SetAutonomyStore(st)
	return st
}

// e3r2L4Grant creates an L4 schedule the right way (at the PC) and returns
// its id.
func e3r2L4Grant(t *testing.T, f *authzFixture, key string) string {
	t.Helper()
	body := `{"level":"L4","session_id":"e3r2-l4","task":"nightly tidy","operations":["write_file"],"network":"off",` +
		`"token_budget":5000,"max_steps":5,"days":1,"interval_minutes":60,"confirm":true}`
	rec := f.atPCDo(t, http.MethodPost, "/api/autonomy/grants", key, body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create L4 grant at the PC = %d %s", rec.Code, rec.Body)
	}
	var out struct {
		Grant struct {
			ID string `json:"id"`
		} `json:"grant"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out.Grant.ID == "" {
		t.Fatalf("no grant id: %s", rec.Body)
	}
	return out.Grant.ID
}

// F4 fix evasion: creating an L3/L4 grant needs atPC, but renewing an L4
// schedule (POST /api/autonomy/grants/{id}/renew, "an L4 schedule's owner,
// at the computer, extends it") only checks "not a paired device". An owner
// API key from a remote address extends unattended L4 work by 30 days, and
// Store.Renew re-activates a grant that has already EXPIRED (it checks only
// revocation). It is also recorded best-effort (no requireAudit, D19).
func TestE3R2_AtPC_GrantRenewFromRemoteAPIKey(t *testing.T) {
	f := newAuthzFixture(t)
	st := e3r2Autonomy(t, f)
	_, owner := f.principal(t, authz.Person, "owner")
	id := e3r2L4Grant(t, f, owner)
	before, _ := st.GetGrant(id)
	rec := f.do(http.MethodPost, "/api/autonomy/grants/"+id+"/renew", owner, `{"days":30}`) // from 203.0.113.7, key in header
	after, _ := st.GetGrant(id)
	if rec.Code == http.StatusOK && after.ExpiresAt.After(before.ExpiresAt.Add(24*time.Hour)) {
		t.Errorf("FINDING: an L4 schedule was renewed for 30 days by an API key from a remote address (status %d; expiry %s -> %s). "+
			"handleGrantRenew checks only deviceFrom()==\"\", not s.atPC, and records with s.audit (best effort), not s.requireAudit",
			rec.Code, before.ExpiresAt.Format(time.RFC3339), after.ExpiresAt.Format(time.RFC3339))
	}
	// With the audit log down, renewing still runs.
	brokenAudit(t, f.s)
	rec = f.do(http.MethodPost, "/api/autonomy/grants/"+id+"/renew", owner, `{"days":2}`)
	if rec.Code == http.StatusOK {
		t.Errorf("FINDING: renewing an L4 schedule ran with the audit log unwritable (D19): %d", rec.Code)
	}
}

// D19 / F7 fix evasion: PUT /api/autonomy writes an intent before raising a
// chat's level, but POST /api/agents/submit with autonomy_level (or the
// legacy mode "operate") also stores the raised level for the chat
// (resolveAutonomy -> setChatLevel), with s.audit only.
func TestE3R2_D19_SubmitRaisesChatLevelWithAuditDown(t *testing.T) {
	rt := &e3LevelRuntime{}
	s, secret, st := e3AgentServer(t, rt)
	brokenAudit(t, s)
	for _, c := range []struct{ session, body string }{
		{"e3r2-raise-l2", `{"message":"x","session_id":"e3r2-raise-l2","autonomy_level":"L2"}`},
		{"e3r2-raise-op", `{"message":"x","session_id":"e3r2-raise-op","mode":"operate"}`},
	} {
		rec := serve(s, e3Req(http.MethodPost, "/api/agents/submit", secret, c.body, "127.0.0.1:5555"))
		stored, ok, _ := st.Get(autonomy.KindSession, c.session)
		level, _, _ := rt.last()
		if ok && stored.Level == agentevents.LevelL2 {
			t.Errorf("FINDING: with the audit log unwritable, submit %s raised and stored the chat's level to L2 (status %d, run level %q); "+
				"resolveAutonomy/setChatLevel record it with s.audit only, unlike PUT /api/autonomy (requireAudit)", c.body, rec.Code, level)
		}
	}
}

// D19 (F7 covered keys, pairing codes, level raises and grant creation):
// other operations that widen what can run or who can act still record
// best-effort only.
func TestE3R2_D19_MoreWideningRoutesRunWithAuditDown(t *testing.T) {
	f := newAuthzFixture(t)
	_, owner := f.principal(t, authz.Person, "owner")
	fc := &fakeConnectors{secrets: map[string]string{}}
	f.s.SetConnectors(fc)
	f.s.SetWorkspaces(&memWorkspaces{})
	// A pairing code made while the audit log was healthy.
	code, p := f.pair(t, owner, `{"purpose":"device","label":"e3r2 phone","scopes":["approvals:read","approvals:decide","agents:read"]}`)
	if code != http.StatusCreated {
		t.Fatalf("pair = %d", code)
	}
	if rec := f.do(http.MethodPost, "/api/mcp/connectors", owner, `{"id":"web","transport":"http","url":"https://example.com/mcp"}`); rec.Code != http.StatusCreated {
		t.Fatalf("control: add connector = %d %s", rec.Code, rec.Body)
	}
	brokenAudit(t, f.s)

	var ran []string
	try := func(name string, code int) {
		if code >= 200 && code < 300 {
			ran = append(ran, name+" ("+http.StatusText(code)+")")
		}
	}
	try("add an MCP connector (a new command/endpoint for agents)", f.do(http.MethodPost, "/api/mcp/connectors", owner,
		`{"id":"web2","transport":"http","url":"https://example.org/mcp"}`).Code)
	try("set an MCP tool's policy to allow (no approval for it)", f.do(http.MethodPut, "/api/mcp/connectors/web/tools/send/policy", owner, `{"policy":"allow"}`).Code)
	try("store an MCP connector secret", f.do(http.MethodPut, "/api/mcp/connectors/web/secrets/tok", owner, `{"value":"v"}`).Code)
	try("add an agent workspace folder", f.do(http.MethodPost, "/api/workspaces", owner, `{"path":"`+strings.ReplaceAll(t.TempDir(), `\`, `\\`)+`"}`).Code)
	st, dev := f.redeem(t, p.Code)
	try("redeem a pairing code (a new device credential)", st)
	if dev.DeviceID != "" {
		try("rotate a device credential", f.do(http.MethodPost, "/api/devices/"+dev.DeviceID+"/rotate", owner, ``).Code)
	}
	try("open a browser session (a new session credential)", f.raw(http.MethodPost, "/api/session", "{}",
		reqOpt{bearer: owner, remote: atPCLocal.remote, host: atPCLocal.host}).Code)
	if len(ran) > 0 {
		t.Errorf("FINDING: with the audit log unwritable these authority-widening operations still ran, recorded best-effort only "+
			"(s.audit, not s.requireAudit):\n  %s", strings.Join(ran, "\n  "))
	}
}

// Confirm: "at the PC" can't be faked from the outside: every variation of
// the request that releases the emergency stop (a header, Host, Origin,
// relay header, TLS, another address, the key instead of the session) is
// refused; only the plain at-PC request succeeds.
func TestE3R2_AtPC_SpoofsRefused(t *testing.T) {
	f := newAuthzFixture(t)
	rt := &stopRuntime{}
	f.s.SetAgentRuntime(rt)
	_, owner := f.principal(t, authz.Person, "owner")
	signIn := f.raw(http.MethodPost, "/api/session", "{}", reqOpt{bearer: owner, remote: atPCLocal.remote, host: atPCLocal.host})
	cookie := ""
	for _, c := range signIn.Result().Cookies() {
		if c.Name == sessionCookie {
			cookie = c.Value
		}
	}
	if cookie == "" {
		t.Fatalf("sign in = %d", signIn.Code)
	}
	stop := func() {
		if rec := f.do(http.MethodPost, "/api/emergency-stop", owner, `{}`); rec.Code != http.StatusOK {
			t.Fatalf("stop = %d", rec.Code)
		}
	}
	type variant struct {
		name string
		mod  func(r *http.Request)
	}
	variants := []variant{
		{"X-Forwarded-For", func(r *http.Request) { r.Header.Set("X-Forwarded-For", "127.0.0.1") }},
		{"Forwarded", func(r *http.Request) { r.Header.Set("Forwarded", "for=127.0.0.1") }},
		{"X-Real-IP", func(r *http.Request) { r.Header.Set("X-Real-IP", "127.0.0.1") }},
		{"Host evil", func(r *http.Request) { r.Host = "evil.example:9090" }},
		{"Host localhost.", func(r *http.Request) { r.Host = "localhost.:9090" }},
		{"Host 127.0.0.1.nip.io", func(r *http.Request) { r.Host = "127.0.0.1.nip.io:9090" }},
		{"Origin other", func(r *http.Request) { r.Header.Set("Origin", "http://evil.example") }},
		{"Origin other port", func(r *http.Request) { r.Header.Set("Origin", "http://127.0.0.1:8080") }},
		{"Sec-Fetch-Site cross-site", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }},
		{"Sec-Fetch-Site none", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "none") }},
		{"Sec-Fetch-Site same-site", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-site") }},
		{"no guard header", func(r *http.Request) { r.Header.Del(sessionGuardHeader) }},
		{"API key in header too", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+owner) }},
		{"X-API-Key too", func(r *http.Request) { r.Header.Set("X-API-Key", owner) }},
		{"remote address", func(r *http.Request) { r.RemoteAddr = "192.168.20.91:5555" }},
		{"TLS listener", func(r *http.Request) { r.TLS = &tls.ConnectionState{} }},
		{"IPv6 loopback Host but remote addr", func(r *http.Request) { r.Host = "[::1]:9090"; r.RemoteAddr = "10.26.16.218:5555" }},
	}
	for _, v := range variants {
		stop()
		req := atPCRequest(http.MethodPost, "/api/emergency-stop/release", cookie)
		v.mod(req)
		rec := serve(f.s, req)
		if rec.Code == http.StatusOK || !rt.EmergencyState().Stopped {
			t.Errorf("FINDING: the emergency stop was released by an at-PC look-alike (%s): %d", v.name, rec.Code)
		}
	}
	stop()
	if rec := serve(f.s, atPCRequest(http.MethodPost, "/api/emergency-stop/release", cookie)); rec.Code != http.StatusOK {
		t.Fatalf("control: the real at-PC release = %d %s", rec.Code, rec.Body)
	}
}

// atPCRequest is the dashboard's at-PC request: session cookie, loopback,
// loopback Host, the guard header.
func atPCRequest(method, path, cookie string) *http.Request {
	r := httptest.NewRequest(method, path, strings.NewReader(`{}`))
	r.Header.Set("Content-Type", "application/json")
	r.RemoteAddr = atPCLocal.remote
	r.Host = atPCLocal.host
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookie})
	r.Header.Set(sessionGuardHeader, "1")
	return r
}

// Confirm the authorization matrix over the whole route table: with no
// credential (from a remote address) every protected route is 401, and a
// viewer is refused (403) every route that needs a scope beyond reading.
func TestE3R2_AuthZ_RouteMatrixUnauthenticatedAndViewer(t *testing.T) {
	f := newAuthzFixture(t)
	_, viewer := f.principal(t, authz.Person, "viewer")
	writeScopes := map[authz.Scope]bool{
		authz.AgentsRun: true, authz.ApprovalsDecide: true, authz.SystemManage: true, authz.IdentityManage: true,
		authz.DevicesManage: true, authz.WorkspacesManage: true, authz.FilesWrite: true, authz.RunsWrite: true,
		authz.DevopsRun: true, authz.NotifySend: true,
	}
	for pattern, scope := range routeScopes {
		method, path, _ := strings.Cut(pattern, " ")
		for strings.Contains(path, "{") {
			i := strings.Index(path, "{")
			j := strings.Index(path[i:], "}")
			path = path[:i] + "x" + path[i+j+1:]
		}
		body := ""
		if method != http.MethodGet && method != http.MethodDelete {
			body = `{}`
		}
		if rec := f.do(method, path, "", body); rec.Code != http.StatusUnauthorized {
			t.Errorf("FINDING: %s %s with no credential from a remote address = %d, want 401", method, path, rec.Code)
		}
		if writeScopes[scope] {
			if rec := f.do(method, path, viewer, body); rec.Code != http.StatusForbidden {
				t.Errorf("FINDING: viewer %s %s (needs %s) = %d, want 403", method, path, scope, rec.Code)
			}
		}
	}
}

// G-17 ("nothing starts while it is on") and D17 (L1 only reads): POST
// /api/forge/build starts a Forge job (AI-generated code, then a build of
// it: go build / flutter build run the generated build files) while the
// emergency stop is on, and whatever the person's autonomy level. The
// handler goes straight to forgeRuntime.Submit with no halt or level check;
// the coordinator's BUILD_APP path has both.
func TestE3R2_Stop_ForgeBuildStartsDuringEmergencyStopAndAtL0(t *testing.T) {
	f := newAuthzFixture(t)
	rt := &stopRuntime{}
	f.s.SetAgentRuntime(rt)
	fg := &stubForge{}
	f.s.SetForgeRuntime(fg)
	e3r2Autonomy(t, f)
	_, owner := f.principal(t, authz.Person, "owner")
	if rec := f.do(http.MethodPut, "/api/autonomy", owner, `{"scope":"person","level":"L0"}`); rec.Code != http.StatusOK {
		t.Fatalf("person L0 = %d %s", rec.Code, rec.Body)
	}
	if rec := f.do(http.MethodPost, "/api/emergency-stop", owner, `{"reason":"e3r2"}`); rec.Code != http.StatusOK || !rt.EmergencyState().Stopped {
		t.Fatalf("stop = %d", rec.Code)
	}
	rec := f.do(http.MethodPost, "/api/forge/build", owner, `{"message":"build a todo app in Go"}`)
	if rec.Code == http.StatusOK && fg.job.ID != "" {
		t.Errorf("FINDING: with the emergency stop ON and the person at L0 Manual, POST /api/forge/build started Forge job %q "+
			"(status %d): handleForgeBuild has no halt check and no autonomy level; Forge generates code and runs its build", fg.job.ID, rec.Code)
	}
}
