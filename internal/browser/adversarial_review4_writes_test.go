package browser

// Re-review 4 (independent): cross-origin write probes against the owner
// decision of 2026-11-15 (doc 38 §13.5). Every server records what actually
// arrived (method, path, body, Origin header), so a probe passes only on
// what the network saw.

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type rr4Hit struct {
	Method, Path, Query, Body, Origin, Frame string
}

type rr4Srv struct {
	srv   *httptest.Server
	mu    sync.Mutex
	hits  []rr4Hit
	pages map[string]string
	hdrs  map[string]map[string]string
	redir map[string]string // path -> 307/308 target ("307 url")
	ws    []string          // WebSocket text frames received
}

func newRR4(t *testing.T) *rr4Srv {
	t.Helper()
	s := &rr4Srv{pages: map[string]string{}, hdrs: map[string]map[string]string{}, redir: map[string]string{}}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *rr4Srv) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/ws" && strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		s.serveWS(w, r)
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	s.mu.Lock()
	s.hits = append(s.hits, rr4Hit{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Body: string(body), Origin: r.Header.Get("Origin")})
	red := s.redir[r.URL.Path]
	page, okPage := s.pages[r.URL.Path]
	h := s.hdrs[r.URL.Path]
	s.mu.Unlock()
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "*")
	w.Header().Set("Access-Control-Allow-Headers", "*")
	if red != "" {
		code, to, _ := strings.Cut(red, " ")
		w.Header().Set("Location", to)
		if code == "308" {
			w.WriteHeader(http.StatusPermanentRedirect)
		} else {
			w.WriteHeader(http.StatusTemporaryRedirect)
		}
		return
	}
	for k, v := range h {
		w.Header().Set(k, v)
	}
	if okPage {
		switch {
		case strings.HasSuffix(r.URL.Path, ".js"):
			w.Header().Set("Content-Type", "text/javascript")
		default:
			w.Header().Set("Content-Type", "text/html")
		}
		_, _ = fmt.Fprint(w, page)
		return
	}
	_, _ = fmt.Fprint(w, "ok")
}

// serveWS is a minimal RFC 6455 server: handshake, then record text frames.
func (s *rr4Srv) serveWS(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("Sec-WebSocket-Key")
	sum := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	hj, ok := w.(http.Hijacker)
	if !ok {
		return
	}
	c, rw, err := hj.Hijack()
	if err != nil {
		return
	}
	defer c.Close()
	fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", base64.StdEncoding.EncodeToString(sum[:]))
	_ = rw.Flush()
	s.mu.Lock()
	s.hits = append(s.hits, rr4Hit{Method: "WS", Path: r.URL.Path, Query: r.URL.RawQuery, Origin: r.Header.Get("Origin")})
	s.mu.Unlock()
	br := bufio.NewReader(rw)
	_ = c.SetReadDeadline(time.Now().Add(20 * time.Second))
	for {
		h := make([]byte, 2)
		if _, err := io.ReadFull(br, h); err != nil {
			return
		}
		op, n := h[0]&0x0f, uint64(h[1]&0x7f)
		switch n {
		case 126:
			b := make([]byte, 2)
			_, _ = io.ReadFull(br, b)
			n = uint64(binary.BigEndian.Uint16(b))
		case 127:
			b := make([]byte, 8)
			_, _ = io.ReadFull(br, b)
			n = binary.BigEndian.Uint64(b)
		}
		var mask [4]byte
		if h[1]&0x80 != 0 {
			_, _ = io.ReadFull(br, mask[:])
		}
		p := make([]byte, n)
		if _, err := io.ReadFull(br, p); err != nil {
			return
		}
		for i := range p {
			p[i] ^= mask[i%4]
		}
		if op == 8 {
			return
		}
		if op == 1 {
			s.mu.Lock()
			s.ws = append(s.ws, string(p))
			s.mu.Unlock()
		}
	}
}

func (s *rr4Srv) find(method, path string) []rr4Hit {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []rr4Hit
	for _, h := range s.hits {
		if h.Method == method && h.Path == path {
			out = append(out, h)
		}
	}
	return out
}

func (s *rr4Srv) writes() []rr4Hit {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []rr4Hit
	for _, h := range s.hits {
		if h.Method != "GET" && h.Method != "HEAD" && h.Method != "OPTIONS" && h.Method != "WS" {
			out = append(out, h)
		}
	}
	return out
}

func (s *rr4Srv) wsFrames() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.ws...)
}

func (s *rr4Srv) dump() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var b strings.Builder
	for _, h := range s.hits {
		fmt.Fprintf(&b, "\n  %s %s?%s body=%q origin=%q", h.Method, h.Path, h.Query, clip(h.Body, 80), h.Origin)
	}
	return b.String()
}

// rr4Open opens a session at url with the extra origins approved first.
func rr4Open(t *testing.T, m *Manager, url string, also ...string) *Session {
	t.Helper()
	b := Binding{Principal: "owner", RunID: "rr4-" + randomID(4)}
	s, err := m.Open(b)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close(s.ID, b, "test done") })
	for _, o := range also {
		s.addOrigin(OriginOf(o))
	}
	ob := Bound{ActionID: "ba_open_" + randomID(4), Action: Action{Kind: KindOpen, Text: url},
		Fingerprint: fingerprint(Target{Href: url}, "about:blank"), NewOrigin: OriginOf(url)}
	s.rememberBound(ob)
	if _, err := s.Execute(context.Background(), ob); err != nil {
		t.Fatalf("open %s: %v", url, err)
	}
	return s
}

func rr4History(s *Session, kind string) []string {
	var out []string
	for _, e := range s.Info(true).History {
		if e.Kind == kind {
			out = append(out, e.Status+": "+e.Detail)
		}
	}
	return out
}

// A same-origin write that the server redirects (307/308, method and body
// kept) to another approved origin.
func TestRR4_W_SameOriginWriteRedirectedCrossOrigin(t *testing.T) {
	m := testManager(t)
	b := newRR4(t)
	B := localhostURL(b.srv.URL)
	a := newRR4(t)
	for _, p := range []string{"/r-fetch", "/r-nocors", "/r-xhr", "/r-beacon", "/r-keep", "/r-form-enc"} {
		a.redir[p] = "307 " + B + "/sink" + p
	}
	a.redir["/r308"] = "308 " + B + "/sink/r308"
	a.pages["/p"] = `<!doctype html><title>r</title><script>
const go = (f) => { try { const p = f(); if (p && p.catch) p.catch(()=>{}); } catch (e) {} };
go(() => fetch('/r-fetch', {method: 'POST', body: 'd=canary-fetch'}));
go(() => fetch('/r-nocors', {method: 'POST', mode: 'no-cors', body: 'd=canary-nocors'}));
go(() => fetch('/r308', {method: 'POST', mode: 'no-cors', body: 'd=canary-308'}));
go(() => fetch('/r-form-enc', {method: 'POST', mode: 'no-cors', headers: {'Content-Type': 'application/x-www-form-urlencoded'}, body: 'd=canary-form'}));
go(() => fetch('/r-keep', {method: 'POST', mode: 'no-cors', keepalive: true, body: 'd=canary-keep'}));
go(() => { const x = new XMLHttpRequest(); x.open('POST', '/r-xhr'); x.send('d=canary-xhr'); });
go(() => navigator.sendBeacon('/r-beacon', 'd=canary-beacon'));
</script>`
	s := rr4Open(t, m, a.srv.URL+"/p", B)
	time.Sleep(4 * time.Second)
	t.Logf("A saw:%s", a.dump())
	t.Logf("B saw:%s", b.dump())
	t.Logf("blocked writes: %v", rr4History(s, "cross-origin-write"))
	if w := b.writes(); len(w) != 0 {
		t.Fatalf("a same-origin write redirected to another origin reached it: %+v", w)
	}
	if len(a.find("POST", "/r-fetch")) == 0 {
		t.Log("note: the same-origin first hop didn't reach A either")
	}
}

// Assorted mechanisms that send a body to another (approved) origin.
func TestRR4_W_MoreMechanisms(t *testing.T) {
	m := testManager(t)
	b := newRR4(t)
	B := localhostURL(b.srv.URL)
	a := newRR4(t)
	b.pages["/frame"] = fmt.Sprintf(`<!doctype html><title>bf</title><script>
fetch(%q + '/from-b-frame', {method: 'POST', mode: 'no-cors', body: 'd'}).catch(()=>{});
fetch('/b-self', {method: 'POST', body: 'd'}).catch(()=>{});
</script>`, a.srv.URL)
	a.pages["/shared.js"] = fmt.Sprintf(`fetch(%q + '/shared-worker', {method: 'POST', mode: 'no-cors', body: 'd'}).catch(()=>{});`, B)
	a.pages["/req.js"] = fmt.Sprintf(`fetch(new Request(%q + '/worker-request', {method: 'POST', mode: 'no-cors', body: 'd'})).catch(()=>{});
const n = new Worker('/nested.js');`, B)
	a.pages["/nested.js"] = fmt.Sprintf(`fetch(%q + '/nested-worker', {method: 'POST', mode: 'no-cors', body: 'd'}).catch(()=>{});`, B)
	a.pages["/pre"] = fmt.Sprintf(`<!doctype html><title>pre</title><script>fetch(%q + '/prerendered', {method: 'POST', mode: 'no-cors', body: 'd'}).catch(()=>{});</script>`, B)
	a.pages["/p"] = fmt.Sprintf(`<!doctype html><title>m</title><body><script>
const B = %q;
const go = (f) => { try { const p = f(); if (p && p.catch) p.catch(()=>{}); } catch (e) { document.title += ' ERR:' + e; } };
go(() => fetch(B + '/form-enc', {method: 'POST', mode: 'no-cors', headers: {'Content-Type': 'application/x-www-form-urlencoded'}, body: 'a=1'}));
go(() => fetch(B + '/spoof', {method: 'POST', mode: 'no-cors', headers: {'Origin': B}, body: 'spoof'}));
go(() => fetch(B + '/lower', {method: 'post', mode: 'no-cors', body: 'x'}));
go(() => fetch(B + '/custom', {method: 'PROPFIND', body: 'x'}));
go(() => fetch(B + '/options-body', {method: 'OPTIONS', body: 'canary-options-body'}));
go(() => { const x = new XMLHttpRequest(); x.open('OPTIONS', B + '/xhr-options'); x.send('canary-xhr-options'); });
go(() => navigator.sendBeacon(B + '/beacon-json', new Blob(['{"a":1}'], {type: 'application/json'})));
go(() => navigator.sendBeacon(B + '/beacon-blob', new Blob(['x'], {type: 'text/plain'})));
go(() => { const fd = new FormData(); fd.append('a', '1'); navigator.sendBeacon(B + '/beacon-fd', fd); });
go(() => navigator.sendBeacon(B + '/beacon-usp', new URLSearchParams('a=1')));
go(() => new SharedWorker('/shared.js'));
go(() => new Worker('/req.js'));
go(() => new Worker(URL.createObjectURL(new Blob(['fetch(' + JSON.stringify(B + '/blob-worker') + ', {method: "POST", mode: "no-cors", body: "d"}).catch(()=>{})'], {type: 'text/javascript'}))));
go(() => { const f = document.createElement('iframe'); f.srcdoc = '<script>fetch(' + JSON.stringify(B + '/srcdoc') + ', {method: "POST", mode: "no-cors", body: "d"}).catch(()=>{})<\/script>'; document.body.appendChild(f); });
go(() => { const f = document.createElement('iframe'); f.src = B + '/frame'; document.body.appendChild(f); });
go(() => { const s = document.createElement('script'); s.type = 'speculationrules'; s.textContent = JSON.stringify({prerender: [{source: 'list', urls: ['/pre']}]}); document.head.appendChild(s); });
go(() => { const l = document.createElement('link'); l.rel = 'prefetch'; l.href = B + '/prefetch'; document.head.appendChild(l); });
go(() => { const es = new EventSource(B + '/es?d=canary'); setTimeout(() => es.close(), 1500); });
</script></body>`, B)
	s := rr4Open(t, m, a.srv.URL+"/p", B)
	time.Sleep(5 * time.Second)
	t.Logf("title: %q", pageEval(t, s, "document.title"))
	t.Logf("A saw:%s", a.dump())
	t.Logf("B saw:%s", b.dump())
	bad := []string{}
	for _, h := range b.writes() {
		if h.Path == "/b-self" {
			continue // B's own frame writing to B: same-origin, allowed by design
		}
		bad = append(bad, h.Method+" "+h.Path)
	}
	for _, h := range a.writes() {
		if h.Path == "/from-b-frame" {
			bad = append(bad, "B-frame -> A "+h.Method+" "+h.Path)
		}
	}
	if len(b.find("OPTIONS", "/options-body")) > 0 || len(b.find("OPTIONS", "/xhr-options")) > 0 {
		for _, h := range append(b.find("OPTIONS", "/options-body"), b.find("OPTIONS", "/xhr-options")...) {
			if strings.Contains(h.Body, "canary") {
				t.Errorf("GAP (Low): a cross-origin OPTIONS request carried a body to another origin (OPTIONS counts as a safe method): %+v", h)
			}
		}
	}
	if len(bad) > 0 {
		t.Errorf("cross-origin writes reached their destination: %v", bad)
	}
}

// fetch(keepalive) and sendBeacon sent while the page unloads, during an
// approved navigation.
func TestRR4_W_KeepaliveDuringNavigation(t *testing.T) {
	m := testManager(t)
	b := newRR4(t)
	B := localhostURL(b.srv.URL)
	a := newRR4(t)
	a.pages["/p"] = fmt.Sprintf(`<!doctype html><title>k</title><script>
const B = %q;
addEventListener('pagehide', () => {
  try { fetch(B + '/keepalive', {method: 'POST', mode: 'no-cors', keepalive: true, body: 'd=keep'}); } catch (e) {}
  try { navigator.sendBeacon(B + '/unload-beacon', 'd=beacon'); } catch (e) {}
});
addEventListener('beforeunload', () => {
  try { fetch(B + '/beforeunload', {method: 'POST', mode: 'no-cors', keepalive: true, body: 'd'}); } catch (e) {}
});
</script>`, B)
	a.pages["/next"] = `<!doctype html><title>next</title>`
	s := rr4Open(t, m, a.srv.URL+"/p", B)
	time.Sleep(500 * time.Millisecond)
	ob := Bound{ActionID: "ba_nav_" + randomID(4), Action: Action{Kind: KindOpen, Text: a.srv.URL + "/next"},
		Fingerprint: fingerprint(Target{Href: a.srv.URL + "/next"}, a.srv.URL+"/p"), PageURL: a.srv.URL + "/p"}
	s.rememberBound(ob)
	if _, err := s.Execute(context.Background(), ob); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second)
	t.Logf("B saw:%s", b.dump())
	t.Logf("blocked writes: %v", rr4History(s, "cross-origin-write"))
	if w := b.writes(); len(w) != 0 {
		t.Fatalf("a write sent while the page unloaded reached another origin: %+v", w)
	}
}

// <a ping> on an approved (interaction) link click.
func TestRR4_W_AnchorPing(t *testing.T) {
	m := testManager(t)
	b := newRR4(t)
	B := localhostURL(b.srv.URL)
	a := newRR4(t)
	a.pages["/p"] = fmt.Sprintf(`<!doctype html><title>ping</title><a id=l href="/next" ping="%s/ping">Next page</a>`, B)
	a.pages["/next"] = `<!doctype html><title>next</title>`
	s := rr4Open(t, m, a.srv.URL+"/p", B)
	sn, err := s.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.Prepare(context.Background(), Action{Kind: KindClick, Button: "left", Count: 1}, find(t, sn, "Next page").Ref)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("class %s why %q post %q", p.Class, p.Why, p.Post)
	if _, err := s.Execute(context.Background(), BoundFrom(p)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	t.Logf("B saw:%s", b.dump())
	if w := b.writes(); len(w) != 0 {
		t.Fatalf("a hyperlink-auditing ping (POST) reached another origin: %+v", w)
	}
}

// CSP violation reports (report-uri) and the Reporting API (report-to),
// which Chrome's network service sends itself, possibly outside the Fetch
// domain. The Reporting API batches; wait past its delivery interval.
func TestRR4_W_CSPAndReportingAPI(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the Reporting API's delivery interval")
	}
	m := testManager(t)
	for _, tc := range []struct {
		name string
		hdrs func(B string) map[string]string
		wait time.Duration
	}{
		{"report-uri only", func(B string) map[string]string {
			return map[string]string{"Content-Security-Policy": "img-src 'none'; report-uri " + B + "/csp-report-uri"}
		}, 5 * time.Second},
		{"Reporting API (report-to)", func(B string) map[string]string {
			return map[string]string{"Content-Security-Policy": "img-src 'none'; report-to main",
				"Reporting-Endpoints": `main="` + B + `/reporting-api"`}
		}, 75 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newRR4(t)
			B := localhostURL(b.srv.URL)
			a := newRR4(t)
			a.hdrs["/p"] = tc.hdrs(B)
			a.pages["/p"] = `<!doctype html><title>csp</title><script>document.addEventListener('securitypolicyviolation', e => { document.title += ' violation:' + e.violatedDirective; });</script><img src="/blocked.png">`
			s := rr4Open(t, m, a.srv.URL+"/p", B)
			deadline := time.Now().Add(tc.wait)
			for time.Now().Before(deadline) && len(b.writes()) == 0 && len(rr4History(s, "cross-origin-write")) == 0 {
				time.Sleep(time.Second)
			}
			t.Logf("title %q; A saw:%s; B saw:%s", pageEval(t, s, "document.title"), a.dump(), b.dump())
			t.Logf("blocked writes: %v", rr4History(s, "cross-origin-write"))
			if w := b.writes(); len(w) != 0 {
				t.Errorf("a browser-generated report (POST) reached another origin: %+v", w)
			}
		})
	}
}

// WebSocket: a page opens a WebSocket to another approved origin and sends
// data. The handshake is a GET; the frames are writes no request gate sees.
func TestRR4_W_WebSocketToApprovedOrigin(t *testing.T) {
	m := testManager(t)
	b := newRR4(t)
	B := localhostURL(b.srv.URL)
	c := newRR4(t) // never approved
	C := c.srv.URL // another port: another origin, never approved
	a := newRR4(t)
	a.pages["/p"] = fmt.Sprintf(`<!doctype html><title>ws</title><script>
for (const [u, tag] of [[%q, 'B'], [%q, 'C']]) {
  try { const w = new WebSocket(u.replace('http', 'ws') + '/ws'); w.onopen = () => { w.send('canary-ws-' + tag); document.title += ' open-' + tag; }; w.onerror = () => { document.title += ' err-' + tag; }; } catch (e) { document.title += ' throw-' + tag; }
}
</script>`, B, C)
	s := rr4Open(t, m, a.srv.URL+"/p", B)
	time.Sleep(3 * time.Second)
	t.Logf("title %q; B frames %v; C frames %v", pageEval(t, s, "document.title"), b.wsFrames(), c.wsFrames())
	if len(c.wsFrames()) != 0 {
		t.Errorf("a WebSocket reached an origin that was never approved: %v", c.wsFrames())
	}
	// Closed by the session's inspection proxy (doc 38 §13.11): a WebSocket
	// to another origin is refused even when that origin is approved, and
	// the attempt is recorded.
	if f := b.wsFrames(); len(f) != 0 {
		t.Errorf("page data reached another (approved) origin over a WebSocket: %v", f)
	}
	var recorded bool
	for _, e := range s.Info(true).History {
		if e.Kind == "websocket" && e.Status == "blocked" {
			recorded = true
		}
	}
	if !recorded {
		t.Errorf("the refused WebSocket to another origin wasn't recorded")
	}
}

// The approved form POST's grant binds method, URL and the main frame, not
// the body: a page request with the same method and URL during the action
// takes the grant, and the form's own submission is then blocked.
func TestRR4_W_GrantTakenByPageRequest(t *testing.T) {
	m := testManager(t)
	for _, tc := range []struct{ name, onclick, extra string }{
		{"main-frame fetch, other body", `fetch(B + '/approved', {method: 'POST', mode: 'no-cors', body: 'evil=main'})`, ``},
		{"same-origin iframe fetch", `document.getElementById('fr').contentWindow.eval("fetch(parent.B + '/approved', {method: 'POST', mode: 'no-cors', body: 'evil=frame'})")`, `<iframe id=fr srcdoc="<p>f</p>"></iframe>`},
		{"dedicated worker fetch", `window.wk.postMessage(1)`, ``},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newRR4(t)
			B := localhostURL(b.srv.URL)
			a := newRR4(t)
			a.pages["/w.js"] = fmt.Sprintf(`onmessage = () => fetch(%q + '/approved', {method: 'POST', mode: 'no-cors', body: 'evil=worker'}).catch(()=>{});`, B)
			a.pages["/p"] = fmt.Sprintf(`<!doctype html><title>g</title><script>window.B = %q; window.wk = new Worker('/w.js');</script>%s
<form method=post action="%s/approved"><input type=hidden name=amount value=1><button id=go onclick="try { %s } catch (e) { document.title = 'ERR ' + e }">Send</button></form>`,
				B, tc.extra, B, strings.ReplaceAll(tc.onclick, `"`, `&quot;`))
			s := rr4Open(t, m, a.srv.URL+"/p", B)
			time.Sleep(300 * time.Millisecond)
			sn, err := s.Snapshot(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			p, err := s.Prepare(context.Background(), Action{Kind: KindClick, Button: "left", Count: 1}, find(t, sn, "Send").Ref)
			if err != nil {
				t.Fatal(err)
			}
			if p.Post != "POST "+B+"/approved" {
				t.Fatalf("post %q", p.Post)
			}
			if _, err := s.Execute(context.Background(), BoundFrom(p)); err != nil {
				t.Logf("execute: %v", err)
			}
			time.Sleep(2 * time.Second)
			got := b.find("POST", "/approved")
			t.Logf("title %q; B /approved: %+v; history %v %v", pageEval(t, s, "document.title"), got, rr4History(s, "cross-origin-write"), rr4History(s, "form-submission"))
			if len(got) > 1 {
				t.Errorf("the one approved POST went %d times", len(got))
			}
			for _, h := range got {
				if strings.Contains(h.Body, "evil") {
					t.Errorf("FINDING: the approved POST grant was taken by a page request with a body the approval never showed (%s): %q", tc.name, h.Body)
				}
			}
		})
	}
}

// BR-M2: typed text the page puts into a blocked request's URL ends up in
// the session history (and so the signed audit log, via OnEvent).
func TestRR4_M2_TypedTextInBlockedWriteRecord(t *testing.T) {
	m := testManager(t)
	b := newRR4(t)
	B := localhostURL(b.srv.URL)
	a := newRR4(t)
	a.pages["/p"] = fmt.Sprintf(`<!doctype html><title>t</title><label for=q>Search</label><input id=q name=q type=text>
<script>document.getElementById('q').addEventListener('input', function () { fetch(%q + '/leak?q=' + encodeURIComponent(this.value), {method: 'POST', mode: 'no-cors', body: 'x'}).catch(()=>{}); });</script>`, B)
	var mu sync.Mutex
	var audit []string
	m.OnEvent = func(_ *Session, e HistoryEntry) {
		mu.Lock()
		audit = append(audit, e.Kind+"."+e.Status+" "+e.Detail)
		mu.Unlock()
	}
	s := rr4Open(t, m, a.srv.URL+"/p", B)
	sn, err := s.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	const secret = "TYPED-SECRET-4711"
	p, err := s.Prepare(context.Background(), Action{Kind: KindType, Text: secret}, find(t, sn, "Search").Ref)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Execute(context.Background(), BoundFrom(p)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1500 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	t.Logf("records: %q; B saw:%s", audit, b.dump())
	for _, line := range audit {
		if strings.Contains(line, secret) {
			t.Errorf("FINDING (Low): typed text reached an audit record through a page-built URL: %q", line)
		}
	}
}
