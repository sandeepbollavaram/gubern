package browser

import (
	"context"
	"testing"
	"time"
)

// BR-M1, third re-review: a key's target is checked (focusedNode, then
// verifyElement) and the key is then sent by a separate DevTools call
// (exec.go perform/KindKey). Page timers run between those calls. Here the
// page alternates focus between a plain panel (Enter there is an
// interaction) and a form's submit button; the approved "press Enter" on the
// panel can land on the button.
func TestRR3_M1_KeyFocusRace(t *testing.T) {
	m := testManager(t)
	box := `style="display:block;width:160px;height:40px"`
	srv := newRR3(t, map[string]string{"/p": `<form action="/get"><input type=hidden name=via value=keyrace><button id=b ` + box + `>Pay</button></form>
<div id=d tabindex=0 ` + box + `>Panel</div>
<script>let h=0;window.go=()=>{h=setInterval(()=>{(document.activeElement===d?b:d).focus()},1)};window.halt=()=>{clearInterval(h);d.focus()}</script>`})
	s := rr3Session(t, m, srv.srv.URL+"/p")
	for i := 0; i < 25 && srv.count("GET /get") == 0; i++ {
		pageEval(t, s, `(halt(), "ok")`)
		p, err := s.Prepare(context.Background(), Action{Kind: KindKey, Key: "Enter"}, "")
		if err != nil {
			t.Fatalf("prepare: %v", err)
		}
		if i == 0 {
			t.Logf("approval: %s on <%s> role=%q: class=%s (%s)", describeFor(p.Action), p.Target.Tag, p.Target.Role, p.Class, p.Why)
		}
		pageEval(t, s, `(go(), "ok")`)
		_, err = s.Execute(context.Background(), BoundFrom(p))
		time.Sleep(300 * time.Millisecond)
		if srv.count("GET /get") > 0 {
			t.Logf("attempt %d: execute returned %v; the server saw:\n  %s", i+1, err, srv.log())
			if p.Class != ClassConsequential {
				t.Logf("FINDING (BR-M1): an approved interaction-class Enter on the panel activated the form's submit button (GET submission)")
			}
			return
		}
		if s.Info(false).URL != srv.srv.URL+"/p" {
			break
		}
	}
	t.Logf("no submission after the attempts (race not won); log:\n  %s", srv.log())
}
