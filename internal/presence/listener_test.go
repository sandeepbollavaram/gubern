package presence

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/go-webauthn/webauthn/protocol"

	"github.com/sandeepbollavaram/vortex/internal/presence/presencetest"
)

type lreq struct {
	method, path, body string
	host, remote       string
	headers            map[string]string
	noDefaults         bool
}

func (f *fx) call(h http.Handler, q lreq) *httptest.ResponseRecorder {
	if q.method == "" {
		q.method = http.MethodPost
	}
	req := httptest.NewRequest(q.method, q.path, strings.NewReader(q.body))
	req.Host = "localhost:" + strconv.Itoa(testPort)
	if q.host != "" {
		req.Host = q.host
	}
	req.RemoteAddr = "127.0.0.1:50123"
	if q.remote != "" {
		req.RemoteAddr = q.remote
	}
	if q.method == http.MethodPost && !q.noDefaults {
		req.Header.Set("Origin", f.s.origin)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Gubern-Presence", "1")
	}
	for k, v := range q.headers {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// The whole ceremony through the listener, as the page does it.
func TestListenerCeremonyEndToEnd(t *testing.T) {
	f, a := enrolled(t)
	h := f.s.Handler()
	op := rotateOp("owner", "k0")
	info, err := f.s.NewRequest(op, "n1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(info.ConfirmURL, "http://localhost:39091/confirm#") {
		t.Fatalf("confirm URL %q: the ID belongs in the fragment", info.ConfirmURL)
	}
	idBody := `{"id":"` + info.ID + `"}`
	rec := f.call(h, lreq{path: "/v1/request", body: idBody})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), op.Hash()) || !strings.Contains(rec.Body.String(), "scheduled rotation") {
		t.Fatalf("view: %d %s", rec.Code, rec.Body)
	}
	rec = f.call(h, lreq{path: "/v1/assert/begin", body: idBody})
	if rec.Code != 200 {
		t.Fatalf("begin: %d %s", rec.Code, rec.Body)
	}
	var opts protocol.CredentialAssertion
	if err := json.Unmarshal(rec.Body.Bytes(), &opts); err != nil {
		t.Fatal(err)
	}
	if opts.Response.UserVerification != protocol.VerificationRequired || opts.Response.RelyingPartyID != "localhost" || len(opts.Response.AllowedCredentials) != 1 {
		t.Fatalf("options: %+v", opts.Response)
	}
	cred := a.Get(f.s.origin, &opts, presencetest.Bend{})
	rec = f.call(h, lreq{path: "/v1/assert/finish", body: `{"id":"` + info.ID + `","credential":` + string(cred) + `}`})
	if rec.Code != 200 {
		t.Fatalf("finish: %d %s", rec.Code, rec.Body)
	}
	if _, err := f.s.Consume(info.ID, "owner", "n1", op.Hash()); err != nil {
		t.Fatal(err)
	}
}

func TestListenerEnrollmentEndToEnd(t *testing.T) {
	f := newFx(t)
	h := f.s.Handler()
	info, _ := f.s.NewRequest(EnrollOperation("owner", "laptop", "setup"), "n1")
	code := f.code(false)
	rec := f.call(h, lreq{path: "/v1/enroll/begin", body: `{"id":"` + info.ID + `","code":"` + code + `"}`})
	if rec.Code != 200 {
		t.Fatalf("begin: %d %s", rec.Code, rec.Body)
	}
	var opts protocol.CredentialCreation
	_ = json.Unmarshal(rec.Body.Bytes(), &opts)
	sel := opts.Response.AuthenticatorSelection
	if sel.AuthenticatorAttachment != protocol.Platform || sel.UserVerification != protocol.VerificationRequired || opts.Response.Attestation != protocol.PreferNoAttestation {
		t.Fatalf("creation options: %+v", opts.Response)
	}
	cred := presencetest.New(t).Create(f.s.origin, &opts, presencetest.Bend{})
	rec = f.call(h, lreq{path: "/v1/enroll/finish", body: `{"id":"` + info.ID + `","credential":` + string(cred) + `}`})
	if rec.Code != 200 {
		t.Fatalf("finish: %d %s", rec.Code, rec.Body)
	}
	if st, _ := f.s.Status(info.ID, "owner", "n1"); st != "enrolled" {
		t.Fatalf("status %q", st)
	}
}

func TestListenerRefusesEverythingElse(t *testing.T) {
	f, _ := enrolled(t)
	h := f.s.Handler()
	info, _ := f.s.NewRequest(rotateOp("owner", "k0"), "n1")
	body := `{"id":"` + info.ID + `"}`
	cases := map[string]lreq{
		"forged Host (DNS rebinding)":   {host: "evil.example:39091"},
		"Host by IP":                    {host: "127.0.0.1:39091"},
		"another port in Host":          {host: "localhost:9090"},
		"from another machine":          {remote: "192.168.1.20:5000"},
		"X-Forwarded-For":               {headers: map[string]string{"X-Forwarded-For": "127.0.0.1"}},
		"Forwarded":                     {headers: map[string]string{"Forwarded": "for=127.0.0.1"}},
		"Via":                           {headers: map[string]string{"Via": "1.1 proxy"}},
		"X-Real-IP":                     {headers: map[string]string{"X-Real-IP": "127.0.0.1"}},
		"X-Forwarded-Anything":          {headers: map[string]string{"X-Forwarded-Prefix": "/"}},
		"API key in Authorization":      {headers: map[string]string{"Authorization": "Bearer vtx_x"}},
		"API key in X-API-Key":          {headers: map[string]string{"X-API-Key": "vtx_x"}},
		"paired device token":           {headers: map[string]string{"Authorization": "Device abc"}},
		"no Origin":                     {headers: map[string]string{"Origin": ""}},
		"forged Origin":                 {headers: map[string]string{"Origin": "http://evil.example"}},
		"dashboard Origin":              {headers: map[string]string{"Origin": "http://localhost:9090"}},
		"IP Origin":                     {headers: map[string]string{"Origin": "http://127.0.0.1:39091"}},
		"cross-site fetch":              {headers: map[string]string{"Sec-Fetch-Site": "cross-site"}},
		"same-site, other origin":       {headers: map[string]string{"Sec-Fetch-Site": "same-site"}},
		"no page header (form CSRF)":    {headers: map[string]string{"X-Gubern-Presence": ""}},
		"form content type":             {headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"}},
		"query string":                  {path: "/v1/request?id=" + info.ID},
		"OPTIONS (CORS preflight)":      {method: http.MethodOptions},
		"PUT":                           {method: http.MethodPut},
		"oversized body":                {body: `{"id":"` + info.ID + `","code":"` + strings.Repeat("a", maxBody) + `"}`},
		"unknown field":                 {body: `{"id":"` + info.ID + `","api_key":"x"}`},
		"embedded in a frame":           {method: http.MethodGet, path: "/confirm", headers: map[string]string{"Sec-Fetch-Dest": "iframe"}},
		"GET page from another machine": {method: http.MethodGet, path: "/confirm", remote: "10.0.0.5:4000"},
	}
	for name, q := range cases {
		if q.path == "" {
			q.path = "/v1/request"
		}
		if q.body == "" {
			q.body = body
		}
		rec := f.call(h, q)
		if rec.Code < 400 {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
		if rec.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("%s: a CORS header was sent", name)
		}
	}
	// The page itself: strict headers, no inline script.
	rec := f.call(h, lreq{method: http.MethodGet, path: "/confirm"})
	if rec.Code != 200 {
		t.Fatalf("page: %d", rec.Code)
	}
	hd := rec.Header()
	if !strings.Contains(hd.Get("Content-Security-Policy"), "script-src 'self'") || !strings.Contains(hd.Get("Content-Security-Policy"), "frame-ancestors 'none'") ||
		hd.Get("X-Frame-Options") != "DENY" || hd.Get("Referrer-Policy") != "no-referrer" || hd.Get("Cache-Control") != "no-store" {
		t.Fatalf("page headers: %v", hd)
	}
	if strings.Contains(rec.Body.String(), "<script>") || strings.Contains(rec.Body.String(), "onclick") {
		t.Fatal("inline script in the page")
	}
	// IPv6 loopback is this origin too (Bind holds [::1]): served.
	if rec := f.call(h, lreq{path: "/v1/request", body: body, remote: "[::1]:5000"}); rec.Code != 200 {
		t.Fatalf("from [::1]: %d %s", rec.Code, rec.Body)
	}
	// The valid request still works after all that.
	if rec := f.call(h, lreq{path: "/v1/request", body: body}); rec.Code != 200 {
		t.Fatalf("valid view after refusals: %d %s", rec.Code, rec.Body)
	}
}

func TestListenerRateLimit(t *testing.T) {
	f, _ := enrolled(t)
	h := f.s.Handler()
	limited := false
	for i := 0; i < rateBurst+5; i++ {
		if rec := f.call(h, lreq{path: "/v1/request", body: `{"id":"nonexistent-id"}`}); rec.Code == http.StatusTooManyRequests {
			limited = true
		}
	}
	if !limited {
		t.Fatal("no rate limit")
	}
}

func TestListenRefusesNonLoopback(t *testing.T) {
	f := newFx(t)
	for _, addr := range []string{"0.0.0.0:39091", ":39091", "[::1]:39091", "192.168.1.2:39091", "127.0.0.1:1"} {
		if err := f.s.Listen(t.Context(), addr, nil); err == nil {
			t.Errorf("listened on %s", addr)
		}
	}
}
