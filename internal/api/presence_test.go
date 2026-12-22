package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-webauthn/webauthn/protocol"

	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/presence"
	"github.com/sandeepbollavaram/vortex/internal/presence/presencetest"
)

// These use a software authenticator (presencetest): they prove the server's
// binding and refusals, not Windows Hello.

const presenceTestPort = 39092

type presenceFx struct {
	*authzFixture
	t        *testing.T
	p        *presence.Service
	listener http.Handler
	km       *fakeKeyMaint
	ownerKey string
	cookie   string
	dir      string
}

var atPCLocal = reqOpt{remote: "127.0.0.1:5555", host: "127.0.0.1:9090"}

func (f *presenceFx) signIn(key string) string {
	f.t.Helper()
	rec := f.raw(http.MethodPost, "/api/session", "{}", reqOpt{bearer: key, remote: atPCLocal.remote, host: atPCLocal.host})
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie {
			return c.Value
		}
	}
	f.t.Fatalf("sign-in = %d %s", rec.Code, rec.Body)
	return ""
}

func (f *presenceFx) atPC(cookie string) reqOpt {
	return reqOpt{cookie: cookie, remote: atPCLocal.remote, host: atPCLocal.host, guard: true}
}

func newPresenceFx(t *testing.T) *presenceFx {
	t.Helper()
	af := newAuthzFixture(t)
	f := &presenceFx{authzFixture: af, t: t, km: &fakeKeyMaint{}, dir: t.TempDir()}
	f.s.SetAuditKeyMaintainer(f.km)
	p, err := presence.New(presence.Config{
		Port:      presenceTestPort,
		StorePath: filepath.Join(f.dir, "presence.json"),
		CodePath:  filepath.Join(f.dir, "presence-enroll.json"),
		Audit:     func(string, string, string, map[string]any) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	f.p = p
	f.listener = p.Handler()
	f.s.SetPresence(p)
	_, f.ownerKey = f.principal(t, authz.Person, "owner")
	f.cookie = f.signIn(f.ownerKey)
	return f
}

// page posts to the confirmation listener as the page does.
func (f *presenceFx) page(path string, body any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(b)))
	req.Host = "localhost:" + strconv.Itoa(presenceTestPort)
	req.RemoteAddr = "127.0.0.1:6000"
	req.Header.Set("Origin", f.p.Origin())
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Gubern-Presence", "1")
	rec := httptest.NewRecorder()
	f.listener.ServeHTTP(rec, req)
	return rec
}

func (f *presenceFx) enroll(a *presencetest.Authenticator) {
	f.t.Helper()
	rec := f.raw(http.MethodPost, "/api/presence/enroll", `{"label":"laptop","reason":"setup"}`, f.atPC(f.cookie))
	if rec.Code != http.StatusAccepted {
		f.t.Fatalf("enroll request: %d %s", rec.Code, rec.Body)
	}
	var info presence.RequestInfo
	_ = json.Unmarshal(rec.Body.Bytes(), &info)
	code, err := presence.IssueEnrollCode(filepath.Join(f.dir, "presence-enroll.json"), false, time.Now())
	if err != nil {
		f.t.Fatal(err)
	}
	rec = f.page("/v1/enroll/begin", map[string]string{"id": info.ID, "code": code})
	if rec.Code != 200 {
		f.t.Fatalf("enroll begin: %d %s", rec.Code, rec.Body)
	}
	var opts protocol.CredentialCreation
	_ = json.Unmarshal(rec.Body.Bytes(), &opts)
	rec = f.page("/v1/enroll/finish", map[string]any{"id": info.ID, "credential": json.RawMessage(a.Create(f.p.Origin(), &opts, presencetest.Bend{}))})
	if rec.Code != 200 {
		f.t.Fatalf("enroll finish: %d %s", rec.Code, rec.Body)
	}
}

// confirm answers presence request id with a.
func (f *presenceFx) confirm(a *presencetest.Authenticator, id string, bd presencetest.Bend) int {
	f.t.Helper()
	rec := f.page("/v1/assert/begin", map[string]string{"id": id})
	if rec.Code != 200 {
		return rec.Code
	}
	var opts protocol.CredentialAssertion
	_ = json.Unmarshal(rec.Body.Bytes(), &opts)
	return f.page("/v1/assert/finish", map[string]any{"id": id, "credential": json.RawMessage(a.Get(f.p.Origin(), &opts, bd))}).Code
}

type presenceRefusal struct {
	Reason     string `json:"reason"`
	PresenceID string `json:"presence_id"`
	Hash       string `json:"action_hash"`
	ConfirmURL string `json:"confirm_url"`
}

func (f *presenceFx) rotate(o reqOpt, presenceID string) (*httptest.ResponseRecorder, presenceRefusal) {
	body, _ := json.Marshal(map[string]string{"reason": "scheduled rotation", "presence_id": presenceID})
	rec := f.raw(http.MethodPost, "/api/maintenance/audit-key", string(body), o)
	var pr presenceRefusal
	_ = json.Unmarshal(rec.Body.Bytes(), &pr)
	return rec, pr
}

// The whole at-PC flow: a request, a confirmation with the authenticator, one
// consumption; the rotation still goes to a human approval.
func TestPresenceRotationFlow(t *testing.T) {
	f := newPresenceFx(t)
	a := presencetest.New(t)

	// Not enrolled yet: refused with a reason the dashboard shows.
	if _, pr := f.rotate(f.atPC(f.cookie), ""); pr.Reason != "presence-not-enrolled" {
		t.Fatalf("before enrollment: %+v", pr)
	}
	f.enroll(a)

	rec, pr := f.rotate(f.atPC(f.cookie), "")
	if rec.Code != http.StatusForbidden || pr.Reason != "presence-required" || pr.PresenceID == "" ||
		!strings.HasPrefix(pr.ConfirmURL, "http://localhost:39092/confirm#") || f.km.proposed != 0 {
		t.Fatalf("first call: %d %s", rec.Code, rec.Body)
	}
	// Not yet confirmed: refused.
	if rec, pr2 := f.rotate(f.atPC(f.cookie), pr.PresenceID); rec.Code != http.StatusForbidden || pr2.Reason != "presence-refused" {
		t.Fatalf("unconfirmed: %d %s", rec.Code, rec.Body)
	}
	// That refusal didn't burn it (not verified ≠ changed); confirm now.
	if code := f.confirm(a, pr.PresenceID, presencetest.Bend{}); code != 200 {
		t.Fatalf("confirm: %d", code)
	}
	if rec := f.raw(http.MethodGet, "/api/presence/requests/"+pr.PresenceID, "", f.atPC(f.cookie)); !strings.Contains(rec.Body.String(), "verified") {
		t.Fatalf("status: %d %s", rec.Code, rec.Body)
	}
	rec, _ = f.rotate(f.atPC(f.cookie), pr.PresenceID)
	if rec.Code != http.StatusAccepted || f.km.proposed != 1 || !strings.Contains(rec.Body.String(), "approval_id") {
		t.Fatalf("after confirmation: %d %s", rec.Code, rec.Body)
	}
	// One confirmation, one operation.
	if rec, _ := f.rotate(f.atPC(f.cookie), pr.PresenceID); rec.Code == http.StatusAccepted || f.km.proposed != 1 {
		t.Fatalf("confirmation reused: %d %s", rec.Code, rec.Body)
	}
}

func TestPresenceRefusals(t *testing.T) {
	f := newPresenceFx(t)
	a := presencetest.New(t)
	f.enroll(a)
	request := func() presenceRefusal {
		_, pr := f.rotate(f.atPC(f.cookie), "")
		if pr.PresenceID == "" {
			t.Fatal("no presence request")
		}
		return pr
	}

	// The API-key step-up isn't offered and authorizes nothing.
	if rec := f.raw(http.MethodPost, "/api/session/step-up", "{}", reqOpt{cookie: f.cookie, bearer: f.ownerKey, remote: atPCLocal.remote, host: atPCLocal.host, guard: true}); rec.Code != http.StatusConflict {
		t.Fatalf("API-key step-up with presence on: %d %s", rec.Code, rec.Body)
	}
	// API key only (no session), from another machine, relayed: not at the PC.
	for name, o := range map[string]reqOpt{
		"API key only":         {bearer: f.ownerKey, remote: atPCLocal.remote, host: atPCLocal.host, guard: true},
		"from another machine": {cookie: f.cookie, remote: "203.0.113.7:5555", host: "203.0.113.1:9090", guard: true},
		"relayed":              {cookie: f.cookie, remote: atPCLocal.remote, host: atPCLocal.host, guard: true, relayed: true},
	} {
		pr := request()
		if f.confirm(a, pr.PresenceID, presencetest.Bend{}) != 200 {
			t.Fatal("confirm")
		}
		if rec, _ := f.rotate(o, pr.PresenceID); rec.Code == http.StatusAccepted {
			t.Errorf("%s: a confirmed presence was used", name)
		}
	}

	// Another session of the same owner can't use this session's confirmation.
	other := f.signIn(f.ownerKey)
	pr := request()
	_ = f.confirm(a, pr.PresenceID, presencetest.Bend{})
	if rec, pr2 := f.rotate(f.atPC(other), pr.PresenceID); rec.Code == http.StatusAccepted || pr2.Reason != "presence-refused" {
		t.Fatalf("other session: %d %s", rec.Code, rec.Body)
	}
	// Another owner can't either.
	_, otherKey := f.principal(t, authz.Person, "owner")
	if rec, _ := f.rotate(f.atPC(f.signIn(otherKey)), pr.PresenceID); rec.Code == http.StatusAccepted {
		t.Fatal("another owner used the confirmation")
	}

	// The operation changed after confirmation (the key rotated meanwhile).
	pr = request()
	_ = f.confirm(a, pr.PresenceID, presencetest.Bend{})
	f.km.current = "k1"
	if rec, pr2 := f.rotate(f.atPC(f.cookie), pr.PresenceID); rec.Code == http.StatusAccepted || pr2.Reason != "presence-refused" {
		t.Fatalf("changed operation: %d %s", rec.Code, rec.Body)
	}
	f.km.current = ""

	// A bad assertion (no user verification) doesn't confirm.
	pr = request()
	if code := f.confirm(a, pr.PresenceID, presencetest.Bend{Flags: presencetest.FlagUP}); code == 200 {
		t.Fatal("assertion without UV accepted")
	}
	if rec, _ := f.rotate(f.atPC(f.cookie), pr.PresenceID); rec.Code == http.StatusAccepted {
		t.Fatal("unverified presence used")
	}
	// A made-up presence ID.
	if rec, _ := f.rotate(f.atPC(f.cookie), "made-up-id-0000000000"); rec.Code == http.StatusAccepted {
		t.Fatal("made-up presence accepted")
	}
	if f.km.proposed != 0 {
		t.Fatalf("proposed %d rotations", f.km.proposed)
	}
}

// Revocation needs a confirmation for exactly that credential; the last one
// can't be revoked through the API.
func TestPresenceRevokeAPI(t *testing.T) {
	f := newPresenceFx(t)
	a := presencetest.New(t)
	f.enroll(a)
	creds := f.p.Credentials(storeOwner(t, f))
	if len(creds) != 1 {
		t.Fatalf("creds %v", creds)
	}
	path := "/api/presence/credentials/" + creds[0].ID + "/revoke"
	rec := f.raw(http.MethodPost, path, `{"reason":"lost"}`, f.atPC(f.cookie))
	var pr presenceRefusal
	_ = json.Unmarshal(rec.Body.Bytes(), &pr)
	if pr.Reason != "presence-required" {
		t.Fatalf("revoke without confirmation: %d %s", rec.Code, rec.Body)
	}
	_ = f.confirm(a, pr.PresenceID, presencetest.Bend{})
	rec = f.raw(http.MethodPost, path, `{"reason":"lost","presence_id":"`+pr.PresenceID+`"}`, f.atPC(f.cookie))
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "only active authenticator") {
		t.Fatalf("revoking the last credential: %d %s", rec.Code, rec.Body)
	}
	// Listing needs the PC too.
	if rec := f.raw(http.MethodGet, "/api/presence", "", reqOpt{bearer: f.ownerKey, remote: atPCLocal.remote, host: atPCLocal.host}); rec.Code != http.StatusForbidden {
		t.Fatalf("list with a key only: %d", rec.Code)
	}
	if rec := f.raw(http.MethodGet, "/api/presence", "", f.atPC(f.cookie)); rec.Code != 200 || strings.Contains(rec.Body.String(), "public_key") {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
}

func storeOwner(t *testing.T, f *presenceFx) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.dir, "presence.json"))
	if err != nil {
		t.Fatal(err)
	}
	var sf struct {
		Owner string `json:"owner"`
	}
	_ = json.Unmarshal(b, &sf)
	return sf.Owner
}

// Presence turned on but unable to start: at-PC operations are refused, not
// downgraded to the API-key step-up.
func TestPresenceUnavailableFailsClosed(t *testing.T) {
	f := newAuthzFixture(t)
	km := &fakeKeyMaint{}
	f.s.SetAuditKeyMaintainer(km)
	f.s.SetPresenceUnavailable("port in use")
	_, key := f.principal(t, authz.Person, "owner")
	rec := f.raw(http.MethodPost, "/api/session", "{}", reqOpt{bearer: key, remote: atPCLocal.remote, host: atPCLocal.host})
	var cookie string
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie {
			cookie = c.Value
		}
	}
	at := reqOpt{cookie: cookie, remote: atPCLocal.remote, host: atPCLocal.host, guard: true}
	if rec := f.raw(http.MethodPost, "/api/session/step-up", "{}", reqOpt{cookie: cookie, bearer: key, remote: atPCLocal.remote, host: atPCLocal.host, guard: true}); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("step-up: %d %s", rec.Code, rec.Body)
	}
	if rec := f.raw(http.MethodPost, "/api/maintenance/audit-key", `{"reason":"x"}`, at); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "presence-unavailable") || km.proposed != 0 {
		t.Fatalf("rotate: %d %s", rec.Code, rec.Body)
	}
}
