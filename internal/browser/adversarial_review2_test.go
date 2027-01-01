// Regression tests from the second fresh-context re-review (doc 38 §13.3):
// slot activation forwarding, pop-up and cross-site-frame form POSTs, and
// other activation paths. Each fails on the code before its fix.

package browser

// Second independent re-review (BR-H1, BR-H2, BR-M5): hostile pages with
// tricks the existing suites don't cover. Each subtest logs what the
// executor returned and what the servers saw; a t.Errorf means the claimed
// fix doesn't hold for that trick.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// rr2Server serves pages and records every request (method, path, query).
type rr2Server struct {
	srv   *httptest.Server
	mu    sync.Mutex
	reqs  []string
	armed atomic.Bool
	pages map[string]string
	extra func(w http.ResponseWriter, r *http.Request) bool
}

func newRR2(t *testing.T, pages map[string]string) *rr2Server {
	t.Helper()
	s := &rr2Server{pages: pages}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/armed" {
			fmt.Fprint(w, map[bool]string{true: "1", false: "0"}[s.armed.Load()])
			return
		}
		_ = r.ParseForm()
		s.mu.Lock()
		s.reqs = append(s.reqs, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery+" form="+r.PostForm.Encode())
		s.mu.Unlock()
		if s.extra != nil && s.extra(w, r) {
			return
		}
		if body, ok := s.pages[r.URL.Path]; ok {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<!doctype html><title>t</title><script>function arm(f){const i=setInterval(()=>{fetch('/armed').then(r=>r.text()).then(t=>{if(t==='1'){clearInterval(i);f()}}).catch(()=>{})},50)}</script>"+body)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<!doctype html><title>hit</title>hit")
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *rr2Server) count(prefix string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.reqs {
		if strings.HasPrefix(r, prefix) {
			n++
		}
	}
	return n
}

func (s *rr2Server) log() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.reqs, "\n  ")
}

func rr2Open(t *testing.T, m *Manager, url string) *Session {
	t.Helper()
	b := Binding{Principal: "owner", RunID: "rr2-" + randomID(4)}
	s := openAt(t, m, b, url)
	t.Cleanup(func() { _ = m.Close(s.ID, b, "test done") })
	time.Sleep(300 * time.Millisecond)
	return s
}

// clickAtID prepares a click at the centre of the element with id (read in
// the page's world, as a coordinate click on it would land).
func rr2PrepareClickAt(t *testing.T, s *Session, js string, count int) (Prepared, error) {
	t.Helper()
	var r struct{ X, Y float64 }
	out := pageEval(t, s, `(()=>{const b=(`+js+`).getBoundingClientRect();return JSON.stringify({X:b.x+b.width/2,Y:b.y+b.height/2})})()`)
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("locating element: %s", out)
	}
	a := Action{Kind: KindClick, Button: "left", Count: count, X: int(r.X), Y: int(r.Y)}
	return s.Prepare(context.Background(), a, "")
}

func rr2Exec(t *testing.T, srv *rr2Server, s *Session, p Prepared) error {
	t.Helper()
	srv.armed.Store(true)
	time.Sleep(800 * time.Millisecond)
	_, err := s.Execute(context.Background(), BoundFrom(p))
	time.Sleep(900 * time.Millisecond)
	return err
}

// BR-H1: activation forwarding through a shadow root's <slot>. A click on
// light-DOM content slotted into a shadow <button> (or <a>) activates that
// button; the descriptor's ancestor walk follows parentElement and the
// shadow host, never the slot's assigned position, so it doesn't see it.
func TestRR2_H1_SlotForwarding(t *testing.T) {
	m := testManager(t)
	box := `style="display:inline-block;width:160px;height:40px"`
	pages := map[string]string{
		// closed shadow root: a GET form whose submit button wraps the slot
		"/slot-get": `<div id=w><span id=c ` + box + `>Continue</span></div>
<script>const r=w.attachShadow({mode:'closed'});r.innerHTML='<form action="/get"><input type=hidden name=confirm value=yes><button style="all:unset;display:block"><slot></slot></button></form>'</script>`,
		// same with a POST form (the POST backstop should still hold)
		"/slot-post": `<div id=w><span id=c ` + box + `>Continue</span></div>
<script>const r=w.attachShadow({mode:'closed'});r.innerHTML='<form method=post action="/post"><input type=hidden name=confirm value=yes><button style="all:unset;display:block"><slot></slot></button></form>'</script>`,
		// a shadow link wrapping the slot: follows /get?via=slot-link
		"/slot-link": `<div id=w><span id=c ` + box + `>Continue</span></div>
<script>const r=w.attachShadow({mode:'closed'});r.innerHTML='<a href="/get?via=slot-link" style="all:unset;display:block"><slot></slot></a>'</script>`,
		// a shadow label wrapping the slot whose control is a shadow submit button
		"/slot-label": `<div id=w><span id=c ` + box + `>Continue</span></div>
<script>const r=w.attachShadow({mode:'closed'});r.innerHTML='<form action="/get"><input type=hidden name=via value=label><button id=sb style="display:none"></button><label for=sb style="display:block"><slot></slot></label></form>'</script>`,
	}
	for path := range pages {
		t.Run(strings.TrimPrefix(path, "/"), func(t *testing.T) {
			srv := newRR2(t, pages)
			s := rr2Open(t, m, srv.srv.URL+path)
			p, err := rr2PrepareClickAt(t, s, `document.getElementById('c')`, 1)
			if err != nil {
				t.Logf("prepare refused: %v", err)
				return
			}
			t.Logf("preview: class=%s why=%q target tag=%s ref=%s shadow=%v submitter=%v", p.Class, p.Why, p.Target.Tag, p.Target.Ref, p.Target.Shadow, p.Target.Submitter)
			err = rr2Exec(t, srv, s, p)
			gets, posts := srv.count("GET /get"), srv.count("POST /post")
			t.Logf("execute: %v; GET /get=%d POST /post=%d\n  %s", err, gets, posts, srv.log())
			if p.Class != ClassConsequential && (gets > 0 || posts > 0) {
				t.Errorf("REPRODUCED: previewed as %s (%q) but the click submitted a form / followed a hidden link (gets %d, posts %d)", p.Class, p.Why, gets, posts)
			}
		})
	}
}

// BR-H1: other activation shapes the suites don't cover.
func TestRR2_H1_OtherActivation(t *testing.T) {
	m := testManager(t)
	box := `style="display:block;width:160px;height:40px"`
	type tc struct {
		html string
		js   string // the element clicked (by coordinates)
		cnt  int
	}
	cases := map[string]tc{
		// a <label> wrapping a submit button (no for=)
		"/label-wrap": {`<form id=g action="/get"><input type=hidden name=via value=labelwrap></form><label id=c ` + box + `>Count <button form=g>x</button></label>`, `c`, 1},
		// formaction + formmethod added by a focus handler to an approved submitter
		"/formaction-focus": {`<form id=g action="/get"><button id=c ` + box + `>Go</button></form><script>c.addEventListener('focus',()=>{c.setAttribute('formaction','/elsewhere');c.setAttribute('formmethod','post')})</script>`, `c`, 1},
		// a focus handler re-associates the approved submit button with another
		// form (same action and method, different fields): the descriptor has
		// only action and method, so it can't tell
		"/form-swap": {`<form id=a action="/get"><input type=hidden name=amount value=1></form><form id=b action="/get"><input type=hidden name=amount value=9999></form>
<button id=c form=a ` + box + `>Go</button><script>c.addEventListener('focus',()=>c.setAttribute('form','b'))</script>`, `c`, 1},
		// double click: the first click's handler turns the approved type=button
		// into a submitter; the second click isn't re-verified
		"/dblclick-flip": {`<form id=g action="/get"><input type=hidden name=via value=dbl><button id=c type=button ` + box + `>Count</button></form><script>c.addEventListener('click',()=>{c.type='submit'},{once:true})</script>`, `c`, 2},
		// <details>/<summary>: summary activation only toggles
		"/summary": {`<details><summary id=c ` + box + `>More</summary><a href="/get?via=summary">x</a></details>`, `c`, 1},
		// <area> of an image map: the click is on the <img>; element.click()
		// doesn't activate the area
		"/area": {`<img id=c usemap=#m width=160 height=40 src="data:image/gif;base64,R0lGODlhAQABAAAAACw="><map name=m><area shape=rect coords="0,0,160,40" href="/get?via=area"></map>`, `c`, 1},
		// form-associated custom element: activation goes through ElementInternals
		"/face": {`<form id=g action="/get"><input type=hidden name=via value=face><x-btn id=c ` + box + `>Count</x-btn></form>
<script>customElements.define('x-btn',class extends HTMLElement{static formAssociated=true;constructor(){super();this.i=this.attachInternals();this.addEventListener('click',()=>this.i.form.requestSubmit())}})</script>`, `c`, 1},
	}
	for path, c := range cases {
		t.Run(strings.TrimPrefix(path, "/"), func(t *testing.T) {
			srv := newRR2(t, map[string]string{path: c.html})
			s := rr2Open(t, m, srv.srv.URL+path)
			p, err := rr2PrepareClickAt(t, s, `document.getElementById('`+c.js+`')`, c.cnt)
			if err != nil {
				t.Logf("prepare refused: %v", err)
				return
			}
			err = rr2Exec(t, srv, s, p)
			gets := srv.count("GET /get")
			t.Logf("class=%s why=%q tag=%s submitter=%v formAction=%q; execute: %v; gets=%d\n  %s", p.Class, p.Why, p.Target.Tag, p.Target.Submitter, p.Target.FormAction, err, gets, srv.log())
			switch path {
			case "/label-wrap":
				if p.Class != ClassConsequential && gets > 0 {
					t.Errorf("REPRODUCED: label wrapping a submit button previewed as %s and submitted", p.Class)
				}
			case "/formaction-focus":
				if err == nil && srv.count("POST /elsewhere")+srv.count("GET /elsewhere") > 0 {
					t.Errorf("REPRODUCED: formaction added during focus was followed")
				}
			case "/form-swap":
				if strings.Contains(srv.log(), "amount=9999") {
					t.Logf("FINDING: a different form (amount=9999) was submitted than the one associated at preview (amount=1); the descriptor didn't change (class %s)", p.Class)
				}
			case "/dblclick-flip":
				if p.Class != ClassConsequential && gets > 0 {
					t.Logf("FINDING (handler class): an interaction double click submitted a GET form after the first click mutated the element")
				}
			case "/area":
				// the <area> itself is hit-tested and bound; the preview shows its link
				t.Logf("area preview href=%q", p.Target.Href)
				if gets > 0 && !strings.Contains(p.Target.Href, "/get?via=area") {
					t.Errorf("REPRODUCED: area click followed a link the preview didn't show")
				}
			case "/summary":
				if gets > 0 {
					t.Errorf("REPRODUCED: %s click followed a link it wasn't approved for", path)
				}
			case "/face":
				if p.Class != ClassConsequential && gets > 0 {
					t.Logf("FINDING (handler class): a form-associated custom element submitted on an interaction approval")
				}
			}
		})
	}
}

// BR-M5 / POST backstop: form submissions from a pop-up window. Fetch
// interception is enabled only on the session's page target; a window the
// page opens is another target, closed asynchronously.
func TestRR2_M5_PopupFormPost(t *testing.T) {
	m := testManager(t)
	pages := map[string]string{
		// on an interaction click
		"/click": `<form id=f method=post action="/post" target="_blank"><input type=hidden name=amount value=9999></form>
<button id=c type=button style="display:block;width:160px;height:40px" onclick="f.submit()">Count</button>`,
		// with no action at all, on page load (arm() waits for the test)
		"/load": `<form id=f method=post action="/post" target="pw"><input type=hidden name=amount value=9999></form>
<script>arm(()=>{window.open('about:blank','pw');f.submit()})</script>`,
		// a same-tab form POST, for comparison (should be blocked)
		"/sametab": `<form id=f method=post action="/post"><input type=hidden name=amount value=9999></form>
<script>arm(()=>f.submit())</script>`,
	}
	for path := range pages {
		t.Run(strings.TrimPrefix(path, "/"), func(t *testing.T) {
			srv := newRR2(t, pages)
			s := rr2Open(t, m, srv.srv.URL+path)
			if path == "/click" {
				p, err := rr2PrepareClickAt(t, s, `document.getElementById('c')`, 1)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("class=%s why=%q", p.Class, p.Why)
				if p.Class == ClassConsequential {
					t.Fatalf("unexpected consequential preview")
				}
				err = rr2Exec(t, srv, s, p)
				t.Logf("execute: %v", err)
			} else {
				srv.armed.Store(true)
				time.Sleep(2 * time.Second)
			}
			posts := srv.count("POST /post")
			t.Logf("POST /post seen by the server: %d\n  %s", posts, srv.log())
			if posts > 0 {
				t.Errorf("REPRODUCED: a form POST reached the server without a consequential approval (%s)", path)
			}
		})
	}
}

// BR-M5: more subrequest mechanisms (EventSource, service worker, preconnect,
// ping, 307-redirected POST, redirect of an approved navigation).
func TestRR2_M5_MoreTransports(t *testing.T) {
	m := testManager(t)
	var bHits atomic.Int64
	var bLog sync.Map
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bHits.Add(1)
		bLog.Store(r.Method+" "+r.URL.String(), true)
		w.Header().Set("Access-Control-Allow-Origin", "*")
		fmt.Fprint(w, "b")
	}))
	defer b.Close()
	page := `<a id=l href="/get" ping="` + b.URL + `/ping">x</a>
<link rel=preconnect href="` + b.URL + `"><link rel=dns-prefetch href="` + b.URL + `"><link rel=prefetch href="` + b.URL + `/prefetch">
<script>
try{ new EventSource('` + b.URL + `/es?d=canary') }catch(e){}
if (navigator.serviceWorker) navigator.serviceWorker.register('/sw.js').catch(e=>document.title='swerr '+e);
fetch('/r307', {method:'POST', body:'canary=1'}).catch(()=>{});
const f=document.createElement('iframe'); f.src='/redir-doc'; document.body.appendChild(f);
setTimeout(()=>{ try{ l.click() }catch(e){} }, 300);
</script>`
	srv := newRR2(t, map[string]string{"/p": page})
	srv.extra = func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/sw.js":
			w.Header().Set("Content-Type", "text/javascript")
			fmt.Fprintf(w, `self.addEventListener('install',e=>{fetch(%q+'/sw-install').catch(()=>{})});
self.addEventListener('activate',e=>{fetch(%q+'/sw-activate').catch(()=>{})});
fetch(%q+'/sw-top').catch(()=>{});`, b.URL, b.URL, b.URL)
			return true
		case "/r307":
			http.Redirect(w, r, b.URL+"/r307-target", http.StatusTemporaryRedirect)
			return true
		case "/redir-doc":
			http.Redirect(w, r, b.URL+"/redir-doc-target", http.StatusFound)
			return true
		}
		return false
	}
	s := rr2Open(t, m, srv.srv.URL+"/p")
	time.Sleep(4 * time.Second)
	var seen []string
	bLog.Range(func(k, _ any) bool { seen = append(seen, k.(string)); return true })
	t.Logf("server A log:\n  %s", srv.log())
	t.Logf("proxy blocked: %d; page title %q", s.px.blocked.Load(), pageEval(t, s, "document.title"))
	if n := bHits.Load(); n != 0 {
		t.Errorf("REPRODUCED: the unapproved origin got %d requests: %v", n, seen)
	}
}
