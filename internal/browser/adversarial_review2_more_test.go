package browser

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// The combination: a harmless-looking click (interaction) natively activates
// a shadow POST submit button through a <slot>, and the form targets a new
// window, which the session's Fetch interception doesn't cover. No page
// script runs at click time. Also the suite's own /parent page with
// target=_blank, and a page fetch() POST (design residual, for comparison).
func TestRR2_H1_HarmlessClickPosts(t *testing.T) {
	m := testManager(t)
	pages := map[string]string{
		"/slot-popup-post": `<div id=w><span id=c role=button tabindex=0 style="display:inline-block;width:160px;height:40px">Continue</span></div>
<script>const r=w.attachShadow({mode:'closed'});r.innerHTML='<form method=post action="/post" target=_blank><input type=hidden name=transfer value=9999><button tabindex=-1 style="all:unset;display:block"><slot></slot></button></form>'</script>`,
		"/parent-blank": `<form method=post action="/post" target=_blank id=f><input type=hidden name=x value=1></form><div onclick="document.getElementById('f').submit()"><a id=c href="#" style="display:inline-block;width:120px;height:40px">Count</a></div>`,
		"/fetch-post":   `<div onclick="fetch('/post',{method:'POST',headers:{'Content-Type':'application/x-www-form-urlencoded'},body:'x=1'})"><a id=c href="#" style="display:inline-block;width:120px;height:40px">Count</a></div>`,
	}
	for path := range pages {
		t.Run(strings.TrimPrefix(path, "/"), func(t *testing.T) {
			srv := newRR2(t, pages)
			s := rr2Open(t, m, srv.srv.URL+path)
			p, err := rr2PrepareClickAt(t, s, `document.getElementById('c')`, 1)
			if err != nil {
				t.Fatal(err)
			}
			err = rr2Exec(t, srv, s, p)
			n := srv.count("POST /post")
			t.Logf("class=%s why=%q tag=%s; execute: %v; POST /post=%d\n  %s", p.Class, p.Why, p.Target.Tag, err, n, srv.log())
			if p.Class != ClassConsequential && n > 0 {
				if path == "/fetch-post" {
					t.Logf("RESIDUAL (by design): a page fetch() POST on an interaction approval reached the server")
					return
				}
				t.Errorf("REPRODUCED: an interaction-approved click caused a form POST (%s)", path)
			}
		})
	}
}

// Slot forwarding through the normal path: the light-DOM span presents
// itself as a button (so the snapshot gives it a ref) while the shadow
// submit button that really activates is hidden from the accessibility tree.
func TestRR2_H1_SlotForwardingByRef(t *testing.T) {
	m := testManager(t)
	page := `<div id=w><span id=c role=button tabindex=0 style="display:inline-block;width:160px;height:40px">Continue</span></div>
<script>const r=w.attachShadow({mode:'closed'});r.innerHTML='<form action="/get"><input type=hidden name=confirm value=yes><button tabindex=-1 style="all:unset;display:block"><slot></slot></button></form>'</script>`
	srv := newRR2(t, map[string]string{"/p": page})
	s := rr2Open(t, m, srv.srv.URL+"/p")
	sn, err := s.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("snapshot elements: %+v", sn.Elements)
	ref := ""
	for _, e := range sn.Elements {
		if e.Name == "Continue" {
			ref = e.Ref
			if e.Tag == "span" {
				break
			}
		}
	}
	if ref == "" {
		t.Fatal("no Continue element")
	}
	p, err := s.Prepare(context.Background(), Action{Kind: KindClick, Button: "left", Count: 1}, ref)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("preview: class=%s why=%q tag=%s ref=%s", p.Class, p.Why, p.Target.Tag, p.Target.Ref)
	err = rr2Exec(t, srv, s, p)
	gets := srv.count("GET /get")
	t.Logf("execute: %v; log:\n  %s", err, srv.log())
	if p.Class != ClassConsequential && gets > 0 {
		t.Errorf("REPRODUCED (by ref): previewed as %s (%q), the click submitted a form", p.Class, p.Why)
	}
}

// Pop-up window form POST without any approved action, and a form POST
// inside a cross-site (out-of-process) iframe of a second approved origin.
func TestRR2_M5_PopupAndOOPIF(t *testing.T) {
	m := testManager(t)
	t.Run("popup-load-blank", func(t *testing.T) {
		srv := newRR2(t, map[string]string{"/p": `<form id=f method=post action="/post" target=_blank><input type=hidden name=amount value=9999></form><script>arm(()=>f.submit())</script>`})
		s := rr2Open(t, m, srv.srv.URL+"/p")
		srv.armed.Store(true)
		time.Sleep(2500 * time.Millisecond)
		_ = s
		n := srv.count("POST /post")
		t.Logf("POST /post=%d\n  %s", n, srv.log())
		if n > 0 {
			t.Errorf("REPRODUCED: a page-initiated pop-up form POST reached the server with no approval at all")
		}
	})
	t.Run("oopif-post", func(t *testing.T) {
		var mu sync.Mutex
		var innerLog []string
		inner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			mu.Lock()
			innerLog = append(innerLog, r.Method+" "+r.URL.Path+" "+r.PostForm.Encode())
			mu.Unlock()
			w.Header().Set("Content-Type", "text/html")
			if r.URL.Path == "/inner" {
				fmt.Fprint(w, `<!doctype html><form id=f method=post action="/post"><input type=hidden name=amount value=9999></form><script>setTimeout(()=>f.submit(),1500)</script>`)
				return
			}
			fmt.Fprint(w, "<!doctype html>inner")
		}))
		defer inner.Close()
		innerURL := strings.Replace(inner.URL, "127.0.0.1", "localhost", 1)
		srv := newRR2(t, map[string]string{"/p": `<iframe src="` + innerURL + `/inner" width=300 height=100></iframe>`})
		b := Binding{Principal: "owner", RunID: "rr2-" + randomID(4)}
		s, err := m.Open(b)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = m.Close(s.ID, b, "done") }()
		s.addOrigin(OriginOf(innerURL)) // approved earlier in the session (e.g. a previous browser_open)
		if _, err := rr2Exec0(s, Bound{ActionID: "ba_o_" + randomID(4), Action: Action{Kind: KindOpen, Text: srv.srv.URL + "/p"},
			Fingerprint: fingerprint(Target{Href: srv.srv.URL + "/p"}, "about:blank"), NewOrigin: OriginOf(srv.srv.URL)}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(3500 * time.Millisecond)
		mu.Lock()
		got := strings.Join(innerLog, "\n  ")
		mu.Unlock()
		t.Logf("inner origin %s saw:\n  %s", OriginOf(innerURL), got)
		if strings.Contains(got, "POST /post") {
			t.Errorf("REPRODUCED: a form POST inside a cross-site iframe reached its server without a consequential approval")
		}
	})
}

func rr2Exec0(s *Session, b Bound) (Result, error) {
	s.rememberBound(b)
	return s.Execute(context.Background(), b)
}
