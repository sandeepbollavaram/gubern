package browser

// Re-review 4: keys other than Enter and Space still run as three separate
// steps (focused-node check, descriptor check, CDP key dispatch). A page
// timer that keeps moving focus can make an approved Backspace land in
// another field while the action reports success.

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestRR4_M1_NonActivatingKeyFocusRace(t *testing.T) {
	m := testManager(t)
	a := newRR4(t)
	a.pages["/p"] = `<!doctype html><title>k</title>
<label for=q>Search</label><input id=q name=q type=text value="search">
<label for=other>Other</label><input id=other name=other type=text value="0123456789">
<script>
let flip = false;
setInterval(() => { flip = !flip; (flip ? document.getElementById('other') : document.getElementById('q')).focus(); }, 0);
</script>`
	s := rr4Open(t, m, a.srv.URL+"/p")
	hits, tries := 0, 0
	for i := 0; i < 40 && hits == 0; i++ {
		pageEval(t, s, `document.getElementById('q').focus()`)
		p, err := s.Prepare(context.Background(), Action{Kind: KindKey, Key: "Backspace"}, "")
		if err != nil || !strings.Contains(p.Target.FieldID, "q") {
			continue // previewed on the other field; try again
		}
		tries++
		before := pageEval(t, s, `document.getElementById('other').value`)
		_, err = s.Execute(context.Background(), BoundFrom(p))
		time.Sleep(20 * time.Millisecond)
		after := pageEval(t, s, `document.getElementById('other').value`)
		if err == nil && after != before {
			hits++
			t.Errorf("FINDING (BR-M1 residual): an approved Backspace on field q reported success but edited field 'other' (%q -> %q)", before, after)
		}
	}
	t.Logf("approved Backspace on q: %d executions tried, %d landed elsewhere", tries, hits)
}
