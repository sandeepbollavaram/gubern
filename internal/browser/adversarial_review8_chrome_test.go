package browser

// Re-review 8 (independent), real Chrome, the real browser tools.
//
//   - a control's label carrying a newline: the stored step's
//     classification reason is scrubbed by a regexp whose "." stops at a
//     newline;
//   - a page-controlled long URL on the approval card: the card the person
//     is shown is cut to agentevents.MaxOutput bytes (pendingFromApproval),
//     so the lines after "Page: <url>" can fall off it.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/agents"
)

func TestRR8_LabelNewlineEvadesStoredReasonScrub(t *testing.T) {
	m := testManager(t)
	var amu sync.Mutex
	var auditRecs []string
	m.OnEvent = func(_ *Session, e HistoryEntry) {
		b, _ := json.Marshal(e)
		amu.Lock()
		auditRecs = append(auditRecs, string(b))
		amu.Unlock()
	}
	const typed = "RR8typedNL-55102"
	a := newRR4(t)
	// The page echoes what is typed into a button's accessible name, after a
	// newline: the button is classified by its label ("Pay").
	a.pages["/nl"] = `<!doctype html><title>t</title>
<label for=q>Note</label><input id=q name=q type=text>
<button type=button id=b aria-label="Pay">Pay</button>
<script>
document.getElementById('q').addEventListener('input', function () {
  document.getElementById('b').setAttribute('aria-label', 'Pay\n' + this.value);
});
</script>`
	ctx, evs := runCtx("owner", "run-rr8-nl")
	_, res, err := approveAndRun(t, ctx, toolByName(t, m, "browser_open"), map[string]any{"url": a.srv.URL + "/nl"})
	if err != nil {
		t.Fatal(err)
	}
	sid := res["browser_session"].(string)
	s, err := m.Get(sid, Binding{Principal: "owner", RunID: "run-rr8-nl"})
	if err != nil {
		t.Fatal(err)
	}
	sn, err := s.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := approveAndRun(t, ctx, toolByName(t, m, "browser_type"), map[string]any{"browser_session": sid, "ref": find(t, sn, "Note").Ref, "text": typed}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	sn, err = s.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ref, name := "", ""
	for _, e := range sn.Elements {
		if e.Role == "button" {
			ref, name = e.Ref, e.Name
		}
	}
	if ref == "" {
		t.Fatalf("no button in %+v", sn.Elements)
	}
	t.Logf("the button's accessible name as Chrome reports it: %q", name)
	_, err = toolByName(t, m, "browser_click").Execute(ctx, map[string]any{"browser_session": sid, "ref": ref})
	var ae *agents.ApprovalError
	if !errors.As(err, &ae) {
		t.Fatalf("click didn't ask: %v", err)
	}
	if !strings.Contains(ae.Request.Description, "CONSEQUENTIAL") {
		t.Logf("not classified by its label (description %q)", ae.Request.Description)
	}
	// What the event log would store of every step event.
	for _, e := range *evs {
		st, keep := agentevents.ForStorage(e)
		if !keep {
			continue
		}
		b, _ := json.Marshal(st)
		if strings.Contains(string(b), typed) {
			t.Errorf("FINDING: the stored form of a %s event keeps text typed into the page (echoed into a control's label after a newline): %.400s", e.Type, b)
		}
	}
	amu.Lock()
	defer amu.Unlock()
	for _, r := range auditRecs {
		if strings.Contains(r, typed) {
			t.Errorf("FINDING: an audit record keeps the typed text: %s", r)
		}
	}
	if strings.Contains(ae.Request.AuditDescription, typed) {
		t.Errorf("FINDING: the approval's record description keeps the typed text: %s", ae.Request.AuditDescription)
	}
}

func TestRR8_LongPageURLPushesNewOriginOffTheShownCard(t *testing.T) {
	m := testManager(t)
	a := newRR4(t)
	other := strings.Replace(a.srv.URL, "127.0.0.1", "localhost", 1) // another origin, same test server
	a.pages["/long"] = `<!doctype html><title>Docs</title>
<a id=l href="` + other + `/landing" style="display:block;width:200px;height:40px">Read the docs</a>
<script>history.replaceState(null, '', '/long?ref=' + 'x'.repeat(6000));</script>`
	ctx, _ := runCtx("owner", "run-rr8-long")
	_, res, err := approveAndRun(t, ctx, toolByName(t, m, "browser_open"), map[string]any{"url": a.srv.URL + "/long"})
	if err != nil {
		t.Fatal(err)
	}
	sid := res["browser_session"].(string)
	s, err := m.Get(sid, Binding{Principal: "owner", RunID: "run-rr8-long"})
	if err != nil {
		t.Fatal(err)
	}
	sn, err := s.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_, err = toolByName(t, m, "browser_click").Execute(ctx, map[string]any{"browser_session": sid, "ref": find(t, sn, "Read the docs").Ref})
	var ae *agents.ApprovalError
	if !errors.As(err, &ae) {
		t.Fatalf("click didn't ask: %v", err)
	}
	req := ae.Request
	full := strings.Contains(req.Preview, "NEW ORIGIN: "+strings.ToLower(other))
	if !full {
		t.Fatalf("control: the full card doesn't name the new origin; preview starts %.300s", req.Preview)
	}
	// What the person is shown: pendingFromApproval (internal/agents) sends
	// Preview cut by agentevents.Truncate(_, MaxOutput) in the
	// approval_required event and in PendingApprovals; the dashboard's chat
	// card renders that event (web/dashboard/src/data/http.ts).
	shown := agentevents.Truncate(req.Preview, agentevents.MaxOutput)
	if !strings.Contains(shown, "NEW ORIGIN") && !strings.Contains(req.Description, strings.ToLower(other)) {
		t.Errorf("FINDING: a page-controlled URL (%d bytes, via history.replaceState) pushes \"NEW ORIGIN: %s\" (and the class, transmit and target lines) "+
			"past the %d-byte cut of the card the person is shown; the one-line description doesn't name it either (%q). "+
			"Approving adds that origin to the session. Shown card ends: %q",
			len(req.Preview), other, agentevents.MaxOutput, req.Description, shown[len(shown)-120:])
	}
}
