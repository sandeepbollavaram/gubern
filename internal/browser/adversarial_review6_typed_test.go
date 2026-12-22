package browser

// Re-review 6: "typed text never appears in the audit log, events or
// errors". Real typed text (an approved browser_type), echoed by the page
// into places that end in records: the host of a blocked cross-origin
// write, and the page URL quoted by a stale-action record.

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func rr6Audit(m *Manager) (func() []string, *sync.Mutex) {
	var mu sync.Mutex
	var audit []string
	m.OnEvent = func(_ *Session, e HistoryEntry) {
		mu.Lock()
		audit = append(audit, e.Kind+"."+e.Status+" origin="+e.Origin+" "+e.Detail)
		mu.Unlock()
	}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), audit...)
	}, &mu
}

// The page puts the typed text into the HOST of a cross-origin POST; the
// Fetch gate blocks it and records the destination origin raw.
func TestRR6T_TypedTextInBlockedWriteHost(t *testing.T) {
	m := testManager(t)
	audit, _ := rr6Audit(m)
	a := newRR4(t)
	_, port, _ := strings.Cut(strings.TrimPrefix(a.srv.URL, "http://"), ":")
	a.pages["/p"] = fmt.Sprintf(`<!doctype html><title>t</title><label for=q>Search</label><input id=q name=q type=text>
<script>document.getElementById('q').addEventListener('change', function () {
  fetch('http://' + this.value.toLowerCase() + '.localhost:%s/x', {method: 'POST', mode: 'no-cors', body: 'x'}).catch(()=>{});
});</script>`, port)
	s := rr4Open(t, m, a.srv.URL+"/p")
	sn, err := s.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	const secret = "typedsecret4711"
	p, err := s.Prepare(context.Background(), Action{Kind: KindType, Text: secret}, find(t, sn, "Search").Ref)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Execute(context.Background(), BoundFrom(p)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	got := audit()
	t.Logf("audit: %q", got)
	for _, line := range got {
		if strings.Contains(strings.ToLower(line), secret) {
			t.Errorf("FINDING: typed text reached an audit record (host of a blocked cross-origin write): %q", line)
		}
	}
}

// The page puts the typed text into its own URL (history.replaceState); the
// next approved action is stale and its record quotes the page URL.
func TestRR6T_TypedTextInStaleRecordURL(t *testing.T) {
	m := testManager(t)
	audit, _ := rr6Audit(m)
	a := newRR4(t)
	a.pages["/p"] = `<!doctype html><title>t</title><label for=q>Search</label><input id=q name=q type=text>
<button id=b type=button style="display:block;width:160px;height:40px">Next</button>
<script>document.getElementById('q').addEventListener('input', function () {
  history.replaceState(null, '', '/p?q=' + encodeURIComponent(this.value));
});</script>`
	s := rr4Open(t, m, a.srv.URL+"/p")
	sn, err := s.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	const secret = "typedsecret4712"
	pc, err := s.Prepare(context.Background(), click, find(t, sn, "Next").Ref) // previewed before typing
	if err != nil {
		t.Fatal(err)
	}
	pt, err := s.Prepare(context.Background(), Action{Kind: KindType, Text: secret}, find(t, sn, "Search").Ref)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Execute(context.Background(), BoundFrom(pt)); err != nil {
		t.Fatal(err)
	}
	_, cerr := s.Execute(context.Background(), BoundFrom(pc))
	time.Sleep(500 * time.Millisecond)
	got := audit()
	t.Logf("click err %v; audit: %q", cerr, got)
	if cerr != nil && strings.Contains(strings.ToLower(cerr.Error()), secret) {
		t.Errorf("FINDING: typed text in a returned error: %v", cerr)
	}
	for _, line := range got {
		if strings.Contains(strings.ToLower(line), secret) {
			t.Errorf("FINDING: typed text reached an audit record (stale record quotes the page URL): %q", line)
		}
	}
}
