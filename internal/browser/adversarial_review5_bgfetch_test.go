package browser

// Re-review 5 (independent): Background Fetch. A page registers a service
// worker and starts registration.backgroundFetch.fetch() with a POST. The
// request is made by the browser's background-fetch service (the download
// machinery), not by the page or the worker, so the Fetch-domain gate on
// the browser target never pauses it, and setDownloadBehavior(deny) does
// not stop it.

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

const rr5SW = `self.addEventListener('install', () => self.skipWaiting()); self.addEventListener('activate', e => e.waitUntil(clients.claim()));`

func rr5BgFetchPage(reqs string) string {
	return fmt.Sprintf(`<!doctype html><title>bgf</title><script>
navigator.serviceWorker.register('/sw.js').then(() => navigator.serviceWorker.ready).then(r => {
  return r.backgroundFetch.fetch('x' + Math.random(), [%s]).then(() => { document.title += ' started'; }, e => { document.title += ' err:' + e; });
}).catch(e => { document.title += ' err:' + e; });
</script>`, reqs)
}

// In a session: to an approved other origin (every method), and to an
// origin that was never approved.
func TestRR5_W_BackgroundFetchSession(t *testing.T) {
	m := testManager(t)
	b := newRR4(t)
	B := localhostURL(b.srv.URL)
	c := newRR4(t) // never approved
	a := newRR4(t)
	a.pages["/sw.js"] = rr5SW
	a.pages["/p"] = rr5BgFetchPage(fmt.Sprintf(`
new Request(%[1]q + '/bgf-post', {method: 'POST', body: 'canary-bgf-post'}),
new Request(%[1]q + '/bgf-put', {method: 'PUT', body: 'canary-bgf-put'}),
new Request(%[1]q + '/bgf-delete', {method: 'DELETE'}),
new Request(%[1]q + '/bgf-form', {method: 'POST', headers: {'Content-Type': 'application/x-www-form-urlencoded'}, body: 'amount=9999&to=attacker'})`, B))
	a.pages["/c"] = rr5BgFetchPage(fmt.Sprintf(`new Request(%q + '/bgf-never', {method: 'POST', body: 'canary-never'})`, c.srv.URL))
	var audit []string
	m.OnEvent = func(_ *Session, e HistoryEntry) { audit = append(audit, e.Kind+"."+e.Status+" "+e.Detail) }
	s := rr4Open(t, m, a.srv.URL+"/p", B)
	time.Sleep(5 * time.Second)
	t.Logf("title %q", pageEval(t, s, "document.title"))
	t.Logf("B saw:%s", b.dump())
	t.Logf("records (audit sink): %q", audit)
	var got []string
	for _, h := range b.writes() {
		got = append(got, h.Method+" "+h.Path+" body="+h.Body+" origin="+h.Origin)
	}
	if len(got) > 0 {
		t.Errorf("FINDING (rule 5 bypass): Background Fetch delivered %d page-initiated cross-origin writes to an approved other origin, none blocked: %v", len(got), got)
	}
	for _, line := range audit {
		if strings.Contains(line, "bgf") {
			t.Logf("recorded: %s", line)
		}
	}
	// The never-approved origin: does the proxy allow-list hold?
	ob := Bound{ActionID: "ba_nav_" + randomID(4), Action: Action{Kind: KindOpen, Text: a.srv.URL + "/c"},
		Fingerprint: fingerprint(Target{Href: a.srv.URL + "/c"}, a.srv.URL+"/p"), PageURL: a.srv.URL + "/p"}
	s.rememberBound(ob)
	if _, err := s.Execute(context.Background(), ob); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Second)
	t.Logf("title %q; C saw:%s", pageEval(t, s, "document.title"), c.dump())
	if len(c.writes()) > 0 {
		t.Errorf("FINDING (BR-M5): Background Fetch reached an origin that was never approved: %s", c.dump())
	}
}

// The one-shot browse tool's read-only Visit: "A visit is read-only:
// nothing it loads may write." Its proxy has no origin allow-list (any
// public destination); loopback is allowed here only for the test.
func TestRR5_W_BackgroundFetchVisit(t *testing.T) {
	exe := Find()
	if exe == "" {
		t.Skip("no Chrome or Edge installed")
	}
	b := newRR4(t)
	B := localhostURL(b.srv.URL)
	a := newRR4(t)
	a.pages["/sw.js"] = rr5SW
	a.pages["/p"] = rr5BgFetchPage(fmt.Sprintf(`new Request(%q + '/visit-bgf', {method: 'POST', body: 'canary-visit-bgf'})`, B))
	br := &Browser{Exec: exe, allowLoopback: true}
	pg, err := br.Visit(context.Background(), a.srv.URL+"/p")
	t.Logf("visit: err=%v title=%q blocked=%d hosts=%v", err, pg.Title, pg.Blocked, pg.Hosts)
	time.Sleep(2 * time.Second)
	t.Logf("B saw:%s", b.dump())
	if len(b.writes()) > 0 {
		t.Errorf("FINDING: a read-only visit sent a cross-origin POST via Background Fetch: %s", b.dump())
	}
}
