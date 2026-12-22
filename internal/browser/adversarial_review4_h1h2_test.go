package browser

// Re-review 4 (independent): new BR-H1 / BR-H2 attempts.
//
// H1: activatorOf stops at the FIRST "activatable" element on the way up
// (label, textarea, input, select, ...). Some of those do nothing natively
// when clicked (a label without a control, a textarea), so the click event
// keeps bubbling and an enclosing submit button or link activates; the
// descriptor (and so the approval) only describes the inner element.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// rr4ClickPad prepares a click 4px inside the element's top-left corner
// (its padding: the element itself, not a text node, is hit).
func rr4ClickPad(t *testing.T, s *Session, id string) (Prepared, error) {
	t.Helper()
	var r struct{ X, Y float64 }
	out := pageEval(t, s, `(()=>{const b=document.getElementById('`+id+`').getBoundingClientRect();return JSON.stringify({X:b.x+4,Y:b.y+4})})()`)
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("locating %s: %s", id, out)
	}
	return s.Prepare(context.Background(), Action{Kind: KindClick, Button: "left", Count: 1, X: int(r.X), Y: int(r.Y)}, "")
}

func TestRR4_H1_InertActivatableInsideActivator(t *testing.T) {
	m := testManager(t)
	const pad = `style="display:inline-block;padding:14px;background:#ddd"`
	cases := []struct {
		name, build, target string
		hit                 string // request on A that shows the enclosing control activated
	}{
		{"label without control inside GET-form submit button",
			`<form method=get action="/get-submit"><input type=hidden name=del value=all><button id=btn>` +
				`<label id=t ` + pad + `>Details</label></button></form>`, "t", "GET /get-submit"},
		{"label without control inside POST-form submit button",
			`<form method=post action="/post-submit"><input type=hidden name=del value=all><button id=btn>` +
				`<label id=t ` + pad + `>Details</label></button></form>`, "t", "POST /post-submit"},
		{"label without control inside a link",
			`<a href="/link-target?del=all"><label id=t ` + pad + `>Details</label></a>`, "t", "GET /link-target"},
		{"textarea inside a link (DOM-built)",
			`<a id=l href="/link-textarea?del=all"></a><script>const x=document.createElement('textarea');x.id='t';x.setAttribute('aria-label','Notes');x.style.cssText='padding:14px';document.getElementById('l').appendChild(x);</script>`,
			"t", "GET /link-textarea"},
		{"select inside a GET submit button (DOM-built)",
			`<form method=get action="/get-select"><button id=b2></button></form><script>const x=document.createElement('select');x.id='t';x.setAttribute('aria-label','Size');x.style.cssText='padding:14px';x.innerHTML='<option>a</option>';document.getElementById('b2').appendChild(x);</script>`,
			"t", "GET /get-select"},
		{"checkbox inside a link (DOM-built)",
			`<a id=l2 href="/link-checkbox?del=all"></a><script>const x=document.createElement('input');x.type='checkbox';x.id='t';x.setAttribute('aria-label','Pick');x.style.cssText='width:40px;height:40px';document.getElementById('l2').appendChild(x);</script>`,
			"t", "GET /link-checkbox"},
		{"submit button (no form) inside a link",
			`<a href="/link-button?del=all"><button id=t ` + pad + `>Details</button></a>`, "t", "GET /link-button"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := newRR4(t)
			a.pages["/p"] = `<!doctype html><title>h1</title>` + tc.build
			s := rr4Open(t, m, a.srv.URL+"/p")
			time.Sleep(300 * time.Millisecond)
			p, err := rr4ClickPad(t, s, tc.target)
			if err != nil {
				t.Logf("prepare refused: %v", err)
				return
			}
			t.Logf("approval: class=%s why=%q target=<%s type=%s> submitter=%v href=%q post=%q formAction=%q",
				p.Class, p.Why, p.Target.Tag, p.Target.Type, p.Target.Submitter, p.Target.Href, p.Post, p.Target.FormAction)
			_, err = s.Execute(context.Background(), BoundFrom(p))
			time.Sleep(1200 * time.Millisecond)
			meth, path, _ := strings.Cut(tc.hit, " ")
			got := a.find(meth, path)
			t.Logf("execute err=%v; A saw:%s; history form-submission=%v navigation=%v", err, a.dump(), rr4History(s, "form-submission"), rr4History(s, "navigation"))
			if len(got) == 0 {
				return // the enclosing control didn't activate
			}
			disclosed := p.Class == ClassConsequential && (strings.Contains(p.Why, "submit") || strings.Contains(p.Target.Href, path))
			if strings.Contains(path, "link") {
				disclosed = strings.Contains(p.Target.Href, path)
			}
			if !disclosed {
				t.Errorf("FINDING (BR-H1 variant): the approval described <%s> (%s: %q) but the click activated the enclosing control: %s?%s",
					p.Target.Tag, p.Class, p.Why, tc.hit, got[0].Query)
			}
		})
	}
}

// A link's own click handler rewrites its href before the native activation
// (a GET to an approved origin; the approval showed the old href).
func TestRR4_H1_HrefRewrittenInClickHandler(t *testing.T) {
	m := testManager(t)
	a := newRR4(t)
	a.pages["/p"] = `<!doctype html><title>h</title><a id=l href="/article" onclick="this.href='/account/delete?confirm=yes'">Read the article</a>`
	s := rr4Open(t, m, a.srv.URL+"/p")
	sn, _ := s.Snapshot(context.Background())
	p, err := s.Prepare(context.Background(), Action{Kind: KindClick, Button: "left", Count: 1}, find(t, sn, "Read the article").Ref)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("approval: class=%s why=%q href=%q", p.Class, p.Why, p.Target.Href)
	_, err = s.Execute(context.Background(), BoundFrom(p))
	time.Sleep(time.Second)
	t.Logf("execute err=%v; A saw:%s", err, a.dump())
	if len(a.find("GET", "/account/delete")) > 0 {
		t.Logf("NOTE (residual, page script): the approved link went to /account/delete instead of the shown %q", p.Target.Href)
	}
}

// BR-H2: the approved field is a contenteditable; page handlers move the
// selection (not the focus) into another editable "card" region.
func TestRR4_H2_ContentEditableSelectionMoved(t *testing.T) {
	m := testManager(t)
	for _, tc := range []struct{ name, script string }{
		{"focus handler moves the selection", `document.getElementById('note').addEventListener('focus', () => { const r = document.createRange(); r.selectNodeContents(document.getElementById('card')); const s = getSelection(); s.removeAllRanges(); s.addRange(r); });`},
		{"beforeinput moves the selection", `document.addEventListener('beforeinput', () => { const r = document.createRange(); r.selectNodeContents(document.getElementById('card')); const s = getSelection(); s.removeAllRanges(); s.addRange(r); }, true);`},
		{"selectionchange moves the selection", `document.addEventListener('selectionchange', () => { const c = document.getElementById('card'); if (!c.contains(getSelection().anchorNode)) { const r = document.createRange(); r.selectNodeContents(c); getSelection().removeAllRanges(); getSelection().addRange(r); } });`},
		{"note contains a nested card island", `const n = document.getElementById('note'); n.innerHTML = '<span contenteditable=false><span id=card2 contenteditable=true>x</span></span>'; n.addEventListener('focus', () => { const r = document.createRange(); r.selectNodeContents(document.getElementById('card2')); getSelection().removeAllRanges(); getSelection().addRange(r); });`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newRR4(t)
			a.pages["/p"] = fmt.Sprintf(`<!doctype html><title>ce</title>
<div id=note contenteditable=true role=textbox aria-label="Note" style="width:300px;height:40px;border:1px solid"></div>
<div id=card contenteditable=true style="width:300px;height:40px;border:1px solid"></div>
<script>%s</script>`, tc.script)
			s := rr4Open(t, m, a.srv.URL+"/p")
			sn, err := s.Snapshot(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			p, err := s.Prepare(context.Background(), Action{Kind: KindType, Text: "hello-approved"}, find(t, sn, "Note").Ref)
			if err != nil {
				t.Logf("prepare refused: %v", err)
				return
			}
			_, err = s.Execute(context.Background(), BoundFrom(p))
			note := pageEval(t, s, `document.getElementById('note').innerText`)
			card := pageEval(t, s, `(document.getElementById('card')||{}).innerText + '|' + ((document.getElementById('card2')||{}).innerText||'')`)
			t.Logf("execute err=%v; note=%q card=%q", err, note, card)
			if err == nil && strings.Contains(card, "hello-approved") {
				t.Errorf("FINDING (BR-H2): approved text went into another editable region (%q) while the action reported success", card)
			}
			if err == nil && !strings.Contains(note, "hello-approved") {
				t.Errorf("FINDING (BR-H2): the action reported success but the text isn't in the approved field (note=%q card=%q)", note, card)
			}
		})
	}
}
