package api

import (
	"net/http"
	"testing"
)

// E12 stage 1: the Studio terminal is a WebSocket the dashboard opens with
// its session cookie. A browser sends the Strict cookie to another port of
// the same host (same-site), so a cookie-authenticated upgrade must come
// from this exact origin; a header credential is unaffected.
func TestSession_WebSocketUpgradeMustBeSameOrigin(t *testing.T) {
	s, secret := newAuthedServer(t)
	reached := 0
	s.SetStudioHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { reached++; w.WriteHeader(http.StatusTeapot) }))
	c := signIn(t, s, secret, `{}`)
	upgrade := func(origin, site string) int {
		req := withCookie(http.MethodGet, "/studio/terminal?workspace=app", c)
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if site != "" {
			req.Header.Set("Sec-Fetch-Site", site)
		}
		return serve(s, req).Code
	}
	for _, tc := range []struct{ name, origin, site string }{
		{"another port of the same host (same-site)", "https://gubern.example:5173", "same-site"},
		{"another site", "https://evil.example", "cross-site"},
		{"no Origin", "", ""},
		{"a lying Sec-Fetch-Site", "https://gubern.example", "same-site"},
	} {
		if code := upgrade(tc.origin, tc.site); code != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", tc.name, code)
		}
	}
	if reached != 0 {
		t.Fatalf("a refused upgrade reached the terminal %d times", reached)
	}
	if code := upgrade("https://gubern.example", "same-origin"); code != http.StatusTeapot {
		t.Fatalf("same-origin upgrade = %d, want it to reach the terminal", code)
	}
	// A plain GET with the cookie is unchanged.
	if rec := serve(s, withCookie(http.MethodGet, "/api/me", c)); rec.Code != http.StatusOK {
		t.Fatalf("GET /api/me = %d", rec.Code)
	}
	// A header credential (the CLI, scripts) isn't a browser: no Origin needed.
	req := withCookie(http.MethodGet, "/studio/terminal", nil)
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("Upgrade", "websocket")
	if code := serve(s, req).Code; code != http.StatusTeapot {
		t.Fatalf("header-credential upgrade = %d", code)
	}
}
