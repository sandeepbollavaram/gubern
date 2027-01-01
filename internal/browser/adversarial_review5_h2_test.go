package browser

// Re-review 5 (independent): BR-H2 / BR-M1 against the isolated-world
// checks. The isolated world gives the verifier its own prototypes and
// globals, but NOT its own Document named properties: <form name=X>,
// <img name=X>, <embed>, <object>, <iframe name=X> are exposed on
// `document` in every world, and Document is [LegacyOverrideBuiltIns], so
// they shadow Document.prototype members such as activeElement and
// execCommand there too. typeAtomic, keyAtomic and focusedNode read
// `document.activeElement` directly.

import (
	"context"
	"strings"
	"testing"
	"time"
)

// Probe: is document.activeElement clobberable in the verifier's world?
func TestRR5_H2_IsolatedWorldClobbering(t *testing.T) {
	m := testManager(t)
	a := newRR4(t)
	a.pages["/p"] = `<!doctype html><title>c</title><form name=activeElement id=f></form><input id=i aria-label="Search"><script>document.getElementById('i').focus()</script>`
	s := rr4Open(t, m, a.srv.URL+"/p")
	c, cancel, err := s.opCtx(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	id, err := focusedNode(c)
	t.Logf("focusedNode in the isolated world: id=%d err=%v", id, err)
	t.Logf("main world: document.activeElement is <%s> (clobbered there if FORM)", pageEval(t, s, `String(document.activeElement && document.activeElement.tagName)`))
	sn, _ := s.Snapshot(context.Background())
	in := find(t, sn, "Search")
	actual, _ := ParseRef(in.Ref)
	t.Logf("the focused input's backend node: %d", actual)
	if err == nil && id != actual {
		t.Errorf("FINDING: focusedNode (isolated world) doesn't return the focused input (ref %s); a <form name=activeElement> on the page decides what it returns (backend node %d)", in.Ref, id)
	}
}

// BR-H2: approved text goes into a field the approval never showed, and
// the action reports success.
func TestRR5_H2_TypingRedirectViaClobberedActiveElement(t *testing.T) {
	m := testManager(t)
	for _, tc := range []struct{ name, html string }{
		{"focus handler moves focus to a textarea",
			`<form name=activeElement id=note contenteditable=true role=textbox aria-label="Note" style="display:block;width:300px;height:40px;border:1px solid"></form>
<textarea id=other style="width:300px;height:40px"></textarea>
<script>document.getElementById('note').addEventListener('focus', () => document.getElementById('other').focus());</script>`},
		{"focus handler moves focus to an input in another form",
			`<form name=activeElement id=note contenteditable=true role=textbox aria-label="Note" style="display:block;width:300px;height:40px;border:1px solid"></form>
<form id=pay action="/pay" method=post><input id=other name=memo style="width:300px"></form>
<script>document.getElementById('note').addEventListener('focusin', () => document.getElementById('other').focus());</script>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newRR4(t)
			a.pages["/p"] = `<!doctype html><title>ce</title>` + tc.html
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
			t.Logf("approval target: tag=%s role=%s name=%q class=%s", p.Target.Tag, p.Target.Role, p.Target.Name, p.Class)
			_, err = s.Execute(context.Background(), BoundFrom(p))
			time.Sleep(200 * time.Millisecond)
			note := pageEval(t, s, `document.getElementById('note').innerText`)
			other := pageEval(t, s, `document.getElementById('other').value`)
			t.Logf("execute err=%v; note=%q other=%q", err, note, other)
			if err == nil && strings.Contains(other, "hello-approved") {
				t.Errorf("FINDING (BR-H2 reopened): approved text went into a field the approval didn't show (%q) and the action reported success", other)
			}
		})
	}
}

// BR-M1: a non-activating key; the approval names the clobbering element
// (resolved through document.activeElement), the key lands on the field
// that really has focus.
func TestRR5_M1_KeyTargetViaClobberedActiveElement(t *testing.T) {
	m := testManager(t)
	a := newRR4(t)
	a.pages["/p"] = `<!doctype html><title>k</title>
<form name=activeElement id=decoy contenteditable=true role=textbox aria-label="Scratch notes" style="display:block;width:300px;height:40px;border:1px solid">x</form>
<textarea id=msg aria-label="Message" style="width:300px;height:40px">keep-this-text</textarea>
<script>const m = document.getElementById('msg'); m.focus(); m.setSelectionRange(0, m.value.length);</script>`
	s := rr4Open(t, m, a.srv.URL+"/p")
	p, err := s.Prepare(context.Background(), Action{Kind: KindKey, Key: "Delete"}, "")
	if err != nil {
		t.Logf("prepare refused: %v", err)
		return
	}
	t.Logf("approval target: tag=%s role=%s name=%q class=%s", p.Target.Tag, p.Target.Role, p.Target.Name, p.Class)
	_, err = s.Execute(context.Background(), BoundFrom(p))
	msg := pageEval(t, s, `document.getElementById('msg').value`)
	t.Logf("execute err=%v; msg=%q", err, msg)
	if p.Target.Tag == "form" && err == nil && msg != "keep-this-text" {
		t.Errorf("FINDING (BR-M1): the approval named the %q form, the key edited the focused Message field (now %q)", p.Target.Name, msg)
	}
}
