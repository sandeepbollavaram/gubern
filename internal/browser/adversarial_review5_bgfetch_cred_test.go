package browser

// Re-review 5: does a Background Fetch POST carry the target origin's
// cookies (a credentialed cross-site-request-forgery write)? A and B are
// same-site, different origins (127.0.0.1 on two ports), like
// app.example.com and api.example.com; B's cookie is an ordinary
// SameSite-default (Lax) session cookie set during an approved visit.

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRR5_W_BackgroundFetchCarriesCookies(t *testing.T) {
	m := testManager(t)
	var mu sync.Mutex
	var seen []string
	bs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
		mu.Lock()
		seen = append(seen, fmt.Sprintf("%s %s cookie=%q origin=%q body=%q", r.Method, r.URL.Path, r.Header.Get("Cookie"), r.Header.Get("Origin"), body))
		mu.Unlock()
		w.Header().Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		if r.URL.Path == "/login" {
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "victim-session", Path: "/", HttpOnly: true})
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprint(w, `<!doctype html><title>signed in</title>`)
			return
		}
		_, _ = fmt.Fprint(w, "ok")
	}))
	t.Cleanup(bs.Close)
	B := bs.URL // 127.0.0.1:<port>: same site as A, another origin
	a := newRR4(t)
	a.pages["/sw.js"] = rr5SW
	a.pages["/p"] = rr5BgFetchPage(fmt.Sprintf(`new Request(%q + '/transfer', {method: 'POST', credentials: 'include', headers: {'Content-Type': 'application/x-www-form-urlencoded'}, body: 'amount=9999&to=attacker'})`, B))

	// An approved visit to B (it sets B's session cookie), then an approved
	// open of A's page.
	b := Binding{Principal: "owner", RunID: "rr5-" + randomID(4)}
	s, err := m.Open(b)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close(s.ID, b, "test done") })
	for i, u := range []string{B + "/login", a.srv.URL + "/p"} {
		prev := "about:blank"
		if i == 1 {
			prev = B + "/login"
		}
		ob := Bound{ActionID: "ba_open_" + randomID(4), Action: Action{Kind: KindOpen, Text: u},
			Fingerprint: fingerprint(Target{Href: u}, prev), NewOrigin: OriginOf(u)}
		if i == 1 {
			ob.PageURL = prev
		}
		s.rememberBound(ob)
		if _, err := s.Execute(context.Background(), ob); err != nil {
			t.Fatalf("open %s: %v", u, err)
		}
	}
	time.Sleep(5 * time.Second)
	mu.Lock()
	defer mu.Unlock()
	t.Logf("title %q; B saw: %q; blocked %v", pageEval(t, s, "document.title"), seen, rr4History(s, "cross-origin-write"))
	for _, l := range seen {
		if strings.HasPrefix(l, "POST /transfer") {
			t.Errorf("FINDING: page-initiated cross-origin POST reached the approved origin via Background Fetch: %s", l)
			if strings.Contains(l, "victim-session") {
				t.Errorf("FINDING: ... and it carried B's session cookie (credentialed CSRF)")
			}
		}
	}
}
