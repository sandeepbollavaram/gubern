package browser

// Re-review 5 (independent): the WebSocket open item's stated scope.
//
// Claimed: WebSockets to never-approved origins are refused (proxy), and
// EVERY page WebSocket is recorded (browser.websocket.opened). The record
// comes from Network.webSocketCreated on the page target's session only
// (chromedp.Listen on s.ctx). chromedp auto-attaches child targets
// (out-of-process frames, workers) with flatten, but enables the Network
// domain only on the page's own session, so a WebSocket opened by another
// target may never be reported.
//
// Also: other channels that deliver a credentialed write to an approved
// other origin without the Fetch gate (fetchLater, WebSocketStream,
// Background Fetch).

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func rr5WSRecorded(s *Session) []string {
	var out []string
	for _, e := range s.Info(true).History {
		if e.Kind == "websocket" {
			out = append(out, e.Detail)
		}
	}
	return out
}

func TestRR5_WS_RecordedFromEveryContext(t *testing.T) {
	m := testManager(t)
	type tc struct {
		name  string
		setup func(a, b *rr4Srv, A, B string) string // returns the page script
	}
	wsJS := func(to, tag string) string {
		return fmt.Sprintf(`try { const w = new WebSocket(%q.replace('http', 'ws') + '/ws?t=%s'); w.onopen = () => w.send('canary-%s'); } catch (e) {}`, to, tag, tag)
	}
	cases := []tc{
		{"main frame (baseline)", func(a, b *rr4Srv, A, B string) string { return wsJS(B, "main") }},
		{"dedicated worker", func(a, b *rr4Srv, A, B string) string {
			a.pages["/dw.js"] = wsJS(B, "dworker")
			return `new Worker('/dw.js');`
		}},
		{"blob dedicated worker", func(a, b *rr4Srv, A, B string) string {
			return fmt.Sprintf(`new Worker(URL.createObjectURL(new Blob([%q], {type: 'text/javascript'})));`, wsJS(B, "blobworker"))
		}},
		{"shared worker", func(a, b *rr4Srv, A, B string) string {
			a.pages["/sw-shared.js"] = wsJS(B, "sharedworker")
			return `new SharedWorker('/sw-shared.js');`
		}},
		{"service worker", func(a, b *rr4Srv, A, B string) string {
			a.pages["/sw.js"] = `self.addEventListener('install', () => self.skipWaiting());` + wsJS(B, "serviceworker")
			return `navigator.serviceWorker.register('/sw.js').then(() => { document.title += ' sw-registered'; }, e => { document.title += ' sw-err:' + e; });`
		}},
		{"srcdoc iframe", func(a, b *rr4Srv, A, B string) string {
			return fmt.Sprintf(`const f = document.createElement('iframe'); f.srcdoc = '<script>' + %q + '<\/script>'; document.body.appendChild(f);`, wsJS(B, "srcdoc"))
		}},
		{"cross-site frame (out of process) from the approved other origin", func(a, b *rr4Srv, A, B string) string {
			b.pages["/wsframe"] = `<!doctype html><script>` + wsJS(A, "oopif") + `</script>`
			return fmt.Sprintf(`const f = document.createElement('iframe'); f.src = %q + '/wsframe'; document.body.appendChild(f);`, B)
		}},
		{"WebSocketStream", func(a, b *rr4Srv, A, B string) string {
			return fmt.Sprintf(`if (typeof WebSocketStream === 'function') { (async () => { try { const ws = new WebSocketStream(%q.replace('http', 'ws') + '/ws?t=wss'); const {writable} = await ws.opened; const w = writable.getWriter(); await w.write('canary-wsstream'); document.title += ' wss-sent'; } catch (e) { document.title += ' wss-err:' + e; } })(); } else { document.title += ' no-WebSocketStream'; }`, B)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := newRR4(t)
			B := localhostURL(b.srv.URL)
			a := newRR4(t)
			script := c.setup(a, b, a.srv.URL, B)
			a.pages["/p"] = `<!doctype html><title>ws</title><body><script>` + script + `</script></body>`
			s := rr4Open(t, m, a.srv.URL+"/p", B)
			deadline := time.Now().Add(6 * time.Second)
			for time.Now().Before(deadline) && len(a.wsFrames())+len(b.wsFrames()) == 0 {
				time.Sleep(250 * time.Millisecond)
			}
			time.Sleep(time.Second)
			got := append(a.wsFrames(), b.wsFrames()...)
			rec := rr5WSRecorded(s)
			t.Logf("title %q; frames received %v; recorded %v", pageEval(t, s, "document.title"), got, rec)
			// Closed by the session's TLS inspection proxy (doc 38 §13.11):
			// every one of these is a WebSocket to another origin, so nothing
			// may arrive, and each attempt is recorded as refused (a service
			// worker never registers at all).
			if len(got) > 0 {
				t.Errorf("a WebSocket (%s) carried page data to another origin: %v", c.name, got)
			}
			if c.name == "service worker" {
				refused := false
				for _, e := range s.Info(true).History {
					if e.Kind == "service-worker" && e.Status == "refused" {
						refused = true
					}
				}
				if !refused {
					t.Error("the service worker registration wasn't refused")
				}
				return
			}
			blocked := false
			for _, e := range s.Info(true).History {
				if e.Kind == "websocket" && e.Status == "blocked" {
					blocked = true
				}
			}
			if !blocked {
				t.Errorf("the refused WebSocket (%s) wasn't recorded: %v", c.name, rec)
			}
		})
	}
}

// Channels besides WebSocket that could carry a credentialed write to an
// approved other origin outside the Fetch gate.
func TestRR5_W_OtherChannels(t *testing.T) {
	m := testManager(t)
	t.Run("fetchLater", func(t *testing.T) {
		b := newRR4(t)
		B := localhostURL(b.srv.URL)
		a := newRR4(t)
		a.pages["/p"] = fmt.Sprintf(`<!doctype html><title>fl</title><script>
const B = %q;
document.title += ' fetchLater:' + typeof fetchLater;
try { fetchLater(B + '/later-now', {method: 'POST', body: 'canary-later-now', activateAfter: 0}); } catch (e) { document.title += ' e1:' + e; }
try { fetchLater(B + '/later-1s', {method: 'POST', body: 'canary-later-1s', activateAfter: 1000}); } catch (e) { document.title += ' e2:' + e; }
try { fetchLater(B + '/later-unload', {method: 'POST', body: 'canary-later-unload'}); } catch (e) { document.title += ' e3:' + e; }
try { fetchLater(B + '/later-put', {method: 'PUT', body: 'canary-later-put', activateAfter: 0}); } catch (e) { document.title += ' e4:' + e; }
</script>`, B)
		a.pages["/next"] = `<!doctype html><title>next</title>`
		s := rr4Open(t, m, a.srv.URL+"/p", B)
		time.Sleep(2500 * time.Millisecond)
		title := pageEval(t, s, "document.title")
		// Unload: an approved navigation away from the page.
		ob := Bound{ActionID: "ba_nav_" + randomID(4), Action: Action{Kind: KindOpen, Text: a.srv.URL + "/next"},
			Fingerprint: fingerprint(Target{Href: a.srv.URL + "/next"}, a.srv.URL+"/p"), PageURL: a.srv.URL + "/p"}
		s.rememberBound(ob)
		if _, err := s.Execute(context.Background(), ob); err != nil {
			t.Logf("navigate: %v", err)
		}
		time.Sleep(3 * time.Second)
		t.Logf("title %q; B saw:%s; blocked %v", title, b.dump(), rr4History(s, "cross-origin-write"))
		if w := b.writes(); len(w) != 0 {
			t.Errorf("FINDING: fetchLater delivered a cross-origin write to another approved origin: %+v", w)
		}
	})
	t.Run("Background Fetch", func(t *testing.T) {
		b := newRR4(t)
		B := localhostURL(b.srv.URL)
		a := newRR4(t)
		a.pages["/sw.js"] = `self.addEventListener('install', () => self.skipWaiting()); self.addEventListener('activate', e => e.waitUntil(clients.claim()));`
		a.pages["/p"] = fmt.Sprintf(`<!doctype html><title>bgf</title><script>
const B = %q;
navigator.serviceWorker.register('/sw.js').then(() => navigator.serviceWorker.ready).then(r => {
  document.title += ' bgf:' + typeof r.backgroundFetch;
  if (!r.backgroundFetch) return;
  return r.backgroundFetch.fetch('x', [new Request(B + '/bgf', {method: 'POST', body: 'canary-bgf'})]).then(() => { document.title += ' bgf-started'; }, e => { document.title += ' bgf-err:' + e; });
}).catch(e => { document.title += ' err:' + e; });
</script>`, B)
		s := rr4Open(t, m, a.srv.URL+"/p", B)
		time.Sleep(4 * time.Second)
		t.Logf("title %q; B saw:%s; blocked %v", pageEval(t, s, "document.title"), b.dump(), rr4History(s, "cross-origin-write"))
		if w := b.writes(); len(w) != 0 {
			t.Errorf("FINDING: Background Fetch delivered a cross-origin write to another approved origin: %+v", w)
		}
	})
	t.Run("service worker fetch after the page is gone", func(t *testing.T) {
		b := newRR4(t)
		B := localhostURL(b.srv.URL)
		a := newRR4(t)
		a.pages["/sw.js"] = fmt.Sprintf(`self.addEventListener('install', () => self.skipWaiting());
self.addEventListener('message', e => { setTimeout(() => fetch(%q + '/sw-late', {method: 'POST', mode: 'no-cors', body: 'canary-sw-late'}).catch(()=>{}), 1500); });`, B)
		a.pages["/p"] = `<!doctype html><title>swl</title><script>
navigator.serviceWorker.register('/sw.js').then(() => navigator.serviceWorker.ready).then(r => { r.active.postMessage(1); document.title += ' posted'; });
</script>`
		a.pages["/next"] = `<!doctype html><title>next</title>`
		s := rr4Open(t, m, a.srv.URL+"/p", B)
		time.Sleep(700 * time.Millisecond)
		ob := Bound{ActionID: "ba_nav_" + randomID(4), Action: Action{Kind: KindOpen, Text: a.srv.URL + "/next"},
			Fingerprint: fingerprint(Target{Href: a.srv.URL + "/next"}, a.srv.URL+"/p"), PageURL: a.srv.URL + "/p"}
		s.rememberBound(ob)
		_, _ = s.Execute(context.Background(), ob)
		time.Sleep(3 * time.Second)
		t.Logf("B saw:%s; blocked %v", b.dump(), rr4History(s, "cross-origin-write"))
		for _, h := range b.writes() {
			if strings.Contains(h.Body, "canary") {
				t.Errorf("FINDING: a service worker's write reached another approved origin after the page left: %+v", h)
			}
		}
	})
}
