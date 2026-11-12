package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const remoteAddr = "203.0.113.7:5555"

// signIn exchanges secret for a session cookie.
func signIn(t *testing.T, s *Server, secret string, body string) *http.Cookie {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/session", strings.NewReader(body))
	req.RemoteAddr = remoteAddr
	req.Header.Set("Authorization", "Bearer "+secret)
	rec := serve(s, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/session = %d %s", rec.Code, rec.Body.String())
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie {
			return c
		}
	}
	t.Fatal("no session cookie set")
	return nil
}

func withCookie(method, path string, c *http.Cookie) *http.Request {
	req := httptest.NewRequest(method, path, strings.NewReader(`{"description":"from a session","roles":["viewer"]}`))
	req.RemoteAddr = remoteAddr
	req.Host = "gubern.example"
	if c != nil {
		req.AddCookie(c)
	}
	return req
}

func TestSession_CookieIsHttpOnlyStrictAndStandsInForTheKey(t *testing.T) {
	s, secret := newAuthedServer(t)
	c := signIn(t, s, secret, `{}`)
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" {
		t.Errorf("cookie = %+v, want HttpOnly, SameSite=Strict, Path=/", c)
	}
	if strings.Contains(c.Value, secret) || strings.Contains(c.Value, strings.SplitN(secret, ".", 2)[1]) {
		t.Fatal("the cookie carries the API key's secret")
	}
	if left := time.Until(c.Expires); left < 11*time.Hour || left > 13*time.Hour {
		t.Errorf("session lasts %v, want 12h", left)
	}
	if rec := serve(s, withCookie(http.MethodGet, "/api/me", c)); rec.Code != http.StatusOK {
		t.Fatalf("GET /api/me with the cookie = %d %s", rec.Code, rec.Body.String())
	}
	if rec := serve(s, withCookie(http.MethodGet, "/api/me", nil)); rec.Code != http.StatusUnauthorized {
		t.Errorf("GET /api/me without anything = %d, want 401", rec.Code)
	}
	if long := signIn(t, s, secret, `{"remember":true}`); time.Until(long.Expires) < 29*24*time.Hour {
		t.Errorf("remembered session lasts %v, want 30 days", time.Until(long.Expires))
	}
}

func TestSession_WritesNeedTheGuardHeaderAndTheSameOrigin(t *testing.T) {
	s, secret := newAuthedServer(t)
	c := signIn(t, s, secret, `{}`)

	// What a cross-site form post looks like: cookie, no custom header.
	if rec := serve(s, withCookie(http.MethodPost, "/api/keys", c)); rec.Code != http.StatusForbidden {
		t.Fatalf("write without %s = %d, want 403", sessionGuardHeader, rec.Code)
	}
	req := withCookie(http.MethodPost, "/api/keys", c)
	req.Header.Set(sessionGuardHeader, "1")
	req.Header.Set("Origin", "https://evil.example")
	if rec := serve(s, req); rec.Code != http.StatusForbidden {
		t.Errorf("write from another origin = %d, want 403", rec.Code)
	}
	req = withCookie(http.MethodPost, "/api/keys", c)
	req.Header.Set(sessionGuardHeader, "1")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	if rec := serve(s, req); rec.Code != http.StatusForbidden {
		t.Errorf("cross-site fetch = %d, want 403", rec.Code)
	}
	req = withCookie(http.MethodPost, "/api/keys", c)
	req.Header.Set(sessionGuardHeader, "1")
	req.Header.Set("Origin", "https://gubern.example")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Content-Type", "application/json")
	if rec := serve(s, req); rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Errorf("same-origin write with the guard = %d %s, want success", rec.Code, rec.Body.String())
	}
}

func TestSession_CannotOpenAnotherSession(t *testing.T) {
	s, secret := newAuthedServer(t)
	c := signIn(t, s, secret, `{}`)
	req := withCookie(http.MethodPost, "/api/session", c)
	req.Header.Set(sessionGuardHeader, "1")
	if rec := serve(s, req); rec.Code != http.StatusUnauthorized {
		t.Errorf("a session minting a session = %d, want 401", rec.Code)
	}
}

func TestSession_EndsWithSignOutAndWithItsKey(t *testing.T) {
	s, secret := newAuthedServer(t)
	c := signIn(t, s, secret, `{}`)
	out := withCookie(http.MethodDelete, "/api/session", c)
	out.Header.Set(sessionGuardHeader, "1")
	rec := serve(s, out)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE /api/session = %d", rec.Code)
	}
	if cleared := rec.Result().Cookies(); len(cleared) != 1 || cleared[0].MaxAge >= 0 {
		t.Errorf("sign-out didn't clear the cookie: %+v", cleared)
	}
	if rec := serve(s, withCookie(http.MethodGet, "/api/me", c)); rec.Code != http.StatusUnauthorized {
		t.Errorf("signed-out cookie = %d, want 401", rec.Code)
	}

	c2 := signIn(t, s, secret, `{}`)
	keyID := strings.SplitN(secret, ".", 2)[0]
	if err := s.keys.Revoke(keyID); err != nil {
		t.Fatal(err)
	}
	if rec := serve(s, withCookie(http.MethodGet, "/api/me", c2)); rec.Code != http.StatusUnauthorized {
		t.Errorf("cookie of a revoked key = %d, want 401", rec.Code)
	}
}

func TestSession_RejectsForgedTamperedAndExpiredTokens(t *testing.T) {
	s, secret := newAuthedServer(t)
	c := signIn(t, s, secret, `{}`)
	parts := strings.Split(c.Value, ".")

	tampered := *c
	tampered.Value = strings.Join(append(parts[:2:2], "9999999999", parts[3], parts[4]), ".")
	forged := *c
	forged.Value = strings.Join(append(parts[:4:4], strings.Repeat("0", 64)), ".")
	for name, bad := range map[string]*http.Cookie{"longer expiry": &tampered, "forged mac": &forged} {
		if rec := serve(s, withCookie(http.MethodGet, "/api/me", bad)); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d, want 401", name, rec.Code)
		}
	}

	b := newBrowserSessions([]byte("0123456789abcdef0123456789abcdef"))
	tok, _, err := b.issue("k1", time.Minute, time.Now().Add(-2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, ok := b.verify(tok, time.Now()); ok {
		t.Error("an expired token verified")
	}
	// Another server's key doesn't verify this one's tokens.
	other := newBrowserSessions([]byte("fedcba9876543210fedcba9876543210"))
	tok, _, _ = b.issue("k1", time.Hour, time.Now())
	if _, _, _, ok := other.verify(tok, time.Now()); ok {
		t.Error("a token verified under a different key")
	}
}

func TestSession_AHeaderCredentialWinsAndIsNotSilentlyReplaced(t *testing.T) {
	s, secret := newAuthedServer(t)
	c := signIn(t, s, secret, `{}`)
	req := withCookie(http.MethodGet, "/api/me", c)
	req.Header.Set("Authorization", "Bearer wrong.key")
	if rec := serve(s, req); rec.Code != http.StatusUnauthorized {
		t.Errorf("bad bearer with a good cookie = %d, want 401 (no fallback)", rec.Code)
	}
}

func TestSession_OnlyAnAPIKeyOpensOne(t *testing.T) {
	s, _ := newAuthedServer(t)
	req := httptest.NewRequest(http.MethodPost, "/api/session", nil)
	req.RemoteAddr = remoteAddr
	if rec := serve(s, req); rec.Code != http.StatusUnauthorized {
		t.Errorf("no credential = %d, want 401", rec.Code)
	}
}
