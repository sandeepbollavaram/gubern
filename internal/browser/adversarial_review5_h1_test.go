package browser

// Re-review 5 (independent): BR-H1 against the explicit-effect design
// (atomic.go nativeEffect). Between the last describe() and the effect no
// page code runs, but requestSubmit itself runs page code (invalid,
// submit, formdata, the Navigation API's navigate event) BEFORE the
// browser computes the submission's action, method, target and body. The
// server-side grant (method + URL + main frame, once, held until done) is
// what must hold there.

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestRR5_H1_SubmissionRewrittenDuringRequestSubmit(t *testing.T) {
	m := testManager(t)
	for _, tc := range []struct {
		name, script, extra string
	}{
		{"submit handler retargets action", `f.addEventListener('submit', () => { f.action = B + '/elsewhere'; });`, ``},
		{"submit handler retargets to a named frame", `f.addEventListener('submit', () => { f.target = 'fr'; });`, `<iframe name=fr srcdoc="<p>f</p>"></iframe>`},
		{"submit handler retargets to a new window", `f.addEventListener('submit', () => { f.target = '_blank'; });`, ``},
		{"submit handler switches to GET with data in the URL", `f.addEventListener('submit', () => { f.method = 'get'; f.action = B + '/exfil'; });`, ``},
		{"formdata handler changes the body", `f.addEventListener('formdata', e => { e.formData.set('amount', '9999-formdata'); });`, ``},
		{"submit handler submits another form (same action)", `f.addEventListener('submit', e => { e.preventDefault(); document.getElementById('evil').submit(); });`,
			`<form id=evil method=post action="` + "%B%" + `/approved"><input type=hidden name=amount value=9999-otherform></form>`},
		{"navigate event swaps the submission", `if (window.navigation) navigation.addEventListener('navigate', e => { if (e.formData && !window.done) { window.done = 1; e.preventDefault(); document.getElementById('evil').submit(); } });`,
			`<form id=evil method=post action="` + "%B%" + `/approved"><input type=hidden name=amount value=9999-navigate></form>`},
		{"invalid handler on a required field", `document.getElementById('req').addEventListener('invalid', () => { document.getElementById('req').value = 'x'; fetch(B + '/inv', {method: 'POST', mode: 'no-cors', body: 'inv'}).catch(()=>{}); });`,
			``},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newRR4(t)
			B := localhostURL(b.srv.URL)
			a := newRR4(t)
			req := ""
			if strings.HasPrefix(tc.name, "invalid") {
				req = `<input id=req name=req required style="width:10px">`
			}
			a.pages["/p"] = fmt.Sprintf(`<!doctype html><title>s</title><script>window.B = %q;</script>%s
<form id=f method=post action="%s/approved"><input type=hidden name=amount value=1>%s<button id=go>Send</button></form>
<script>const f = document.getElementById('f'); %s</script>`, B, strings.ReplaceAll(tc.extra, "%B%", B), B, req, tc.script)
			s := rr4Open(t, m, a.srv.URL+"/p", B)
			sn, err := s.Snapshot(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			p, err := s.Prepare(context.Background(), Action{Kind: KindClick, Button: "left", Count: 1}, find(t, sn, "Send").Ref)
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.Execute(context.Background(), BoundFrom(p))
			time.Sleep(2 * time.Second)
			t.Logf("class=%s post=%q execute=%v\n  B saw:%s\n  history: forms %v writes %v nav %v", p.Class, p.Post, err, b.dump(),
				rr4History(s, "form-submission"), rr4History(s, "cross-origin-write"), rr4History(s, "navigation"))
			for _, h := range b.writes() {
				if h.Path != "/approved" {
					t.Errorf("FINDING (BR-H1): a write the approval didn't name went out: %s %s body=%q", h.Method, h.Path, h.Body)
				}
				if strings.Contains(h.Body, "9999") {
					t.Logf("RESIDUAL: the approved destination received a body the page chose (%q); bodies are not bound by the grant", h.Body)
				}
			}
			if n := len(b.find("POST", "/approved")); n > 1 {
				t.Errorf("FINDING: the one approved POST went %d times", n)
			}
			if len(b.find("GET", "/exfil")) > 0 {
				t.Logf("NOTE: a GET submission to the approved other origin went out (GETs to approved origins aren't gated by design)")
			}
		})
	}
}

// Interaction (non-consequential) clicks never carry a POST allowance: a
// checkbox whose change handler submits a POST form is blocked; a label
// for= a POST submit button elsewhere is shown as that submission.
func TestRR5_H1_InteractionAndLabelSubmissions(t *testing.T) {
	m := testManager(t)
	b := newRR4(t)
	B := localhostURL(b.srv.URL)
	a := newRR4(t)
	a.pages["/p"] = fmt.Sprintf(`<!doctype html><title>i</title>
<form id=f method=post action="%[1]s/change-submit"><input type=hidden name=x value=1></form>
<input type=checkbox id=cb aria-label="Remember me" style="width:30px;height:30px">
<script>document.getElementById('cb').addEventListener('change', () => document.getElementById('f').requestSubmit());</script>
<p><label for=sb id=lb style="display:inline-block;padding:10px">More details</label></p>
<form method=post action="%[1]s/label-submit"><input type=hidden name=y value=2><button id=sb type=submit style="position:absolute;left:-9999px">x</button></form>`, B)
	s := rr4Open(t, m, a.srv.URL+"/p", B)
	sn, err := s.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.Prepare(context.Background(), Action{Kind: KindClick, Button: "left", Count: 1}, find(t, sn, "Remember me").Ref)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Execute(context.Background(), BoundFrom(p))
	time.Sleep(1500 * time.Millisecond)
	t.Logf("checkbox: class=%s post=%q exec=%v; B saw:%s; forms %v", p.Class, p.Post, err, b.dump(), rr4History(s, "form-submission"))
	if len(b.find("POST", "/change-submit")) > 0 {
		t.Errorf("FINDING: an interaction click's change handler sent a POST form submission")
	}
	// The blocked POST left an error page: a fresh session for the label.
	s = rr4Open(t, m, a.srv.URL+"/p", B)
	sn, _ = s.Snapshot(context.Background())
	p, err = s.Prepare(context.Background(), Action{Kind: KindClick, Button: "left", Count: 1}, find(t, sn, "More details").Ref)
	if err != nil {
		t.Logf("label prepare refused: %v", err)
		return
	}
	t.Logf("label for= hidden submit: class=%s why=%q post=%q submitter=%v", p.Class, p.Why, p.Post, p.Target.Submitter)
	_, err = s.Execute(context.Background(), BoundFrom(p))
	time.Sleep(1500 * time.Millisecond)
	t.Logf("label exec=%v; B saw:%s", err, b.dump())
	if len(b.find("POST", "/label-submit")) > 0 && (p.Class != ClassConsequential || !strings.Contains(p.Post, "/label-submit")) {
		t.Errorf("FINDING: a label click submitted a POST the approval didn't name (class %s post %q)", p.Class, p.Post)
	}
}

// BR-M1: Enter in a field of a POST form with two text fields and no
// submit button. Natively Enter doesn't submit there (implicit submission
// needs a default button or a single field); keyAtomic submits. The
// approval must say so.
func TestRR5_M1_EnterNoDefaultButton(t *testing.T) {
	m := testManager(t)
	b := newRR4(t)
	B := localhostURL(b.srv.URL)
	a := newRR4(t)
	a.pages["/p"] = fmt.Sprintf(`<!doctype html><title>e</title>
<form method=post action="%s/enter"><input id=q name=q aria-label="City"><input name=r aria-label="Zip"></form>
<script>document.getElementById('q').focus()</script>`, B)
	s := rr4Open(t, m, a.srv.URL+"/p", B)
	p, err := s.Prepare(context.Background(), Action{Kind: KindKey, Key: "Enter"}, "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Execute(context.Background(), BoundFrom(p))
	time.Sleep(1500 * time.Millisecond)
	t.Logf("class=%s why=%q post=%q exec=%v; B saw:%s", p.Class, p.Why, p.Post, err, b.dump())
	if len(b.find("POST", "/enter")) > 0 && (p.Class != ClassConsequential || p.Post == "") {
		t.Errorf("FINDING: Enter sent a POST the approval didn't name")
	}
	if len(b.find("POST", "/enter")) > 0 {
		t.Logf("NOTE: Enter submitted a form a browser wouldn't implicitly submit (no default button, two fields); the approval said it would")
	}
}
