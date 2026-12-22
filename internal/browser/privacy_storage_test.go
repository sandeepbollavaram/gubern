package browser

// Owner decision 2026-11-17 (doc 38 §13.14): the stored event log, the
// approvals store and the signed audit records keep what happened, never
// what the agent saw or typed. A real Chrome session types a value the page
// echoes into its text and title, next to page content of its own; every
// step travels as the governed loop sends it (tool start and end, approval
// card, decision, browser steps with screenshots) into a real event log and
// a real approvals store. Then the raw database files, write-ahead logs
// included, are searched for the typed value, the page content and any
// screenshot. Live viewers still saw all of it.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/agents"
	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/eventlog"
)

func TestPrivacy_StoredRecordsKeepNoObservedOrTypedContent(t *testing.T) {
	m := testManager(t)
	var amu sync.Mutex
	var auditRecs []string
	m.OnEvent = func(_ *Session, e HistoryEntry) {
		amu.Lock()
		auditRecs = append(auditRecs, fmt.Sprintf("%+v", e))
		amu.Unlock()
	}
	const typed = "otp-517203-typedvalue"
	const pageCanary = "PAGECANARY-private-account-balance-48213"
	a := newRR4(t)
	a.pages["/p"] = `<!doctype html><title>Statement ` + pageCanary + `</title>
<p>` + pageCanary + `</p><label for=q>Code</label><input id=q name=q type=text><p id=echo></p>
<script>
document.getElementById('q').addEventListener('input', function () {
  document.getElementById('echo').textContent = 'You entered ' + this.value;
  document.title = 'Checking ' + this.value;
});
</script>`

	dir := t.TempDir()
	evlog, err := eventlog.Open(filepath.Join(dir, "events.db"), eventlog.Options{})
	if err != nil {
		t.Fatal(err)
	}
	svc, _, err := approvals.Open(filepath.Join(dir, "approvals.db"), approvals.Options{
		Authorizer: func(_ context.Context, _ approvals.Approval, d approvals.Decider) (approvals.Decider, error) {
			return d, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	run, rctx, _, err := evlog.StartRun(context.Background(), "chat-priv", "owner", "")
	if err != nil {
		t.Fatal(err)
	}
	sub, err := evlog.Subscribe(run.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var live []agentevents.Event
	var lmu sync.Mutex
	liveDone := make(chan struct{})
	go func() {
		defer close(liveDone)
		for ev := range sub.Live {
			lmu.Lock()
			live = append(live, ev)
			lmu.Unlock()
		}
	}()
	ctx := agentevents.WithSink(rctx, func(e agentevents.Event) { _, _ = evlog.Append(run.ID, e) })
	ctx = agentevents.WithRunID(ctx, run.ID)
	ctx = authz.WithPrincipal(ctx, "owner")

	// step runs one tool as the governed loop does: start, the tool's own
	// approval (card, decision), execution, end with the tool's output.
	step := func(name string, params map[string]any) map[string]any {
		t.Helper()
		tl := toolByName(t, m, name)
		spec := tl.(interface{ Spec() agents.ToolSpec }).Spec()
		stepID := "st-" + randomID(4)
		label := name + " " + fmt.Sprint(agents.RecordParams(spec, params))
		agentevents.Emit(ctx, agentevents.Event{Type: agentevents.ToolStart, StepID: stepID, Tool: name, Label: label})
		out, err := tl.Execute(ctx, params)
		var ae *agents.ApprovalError
		if errors.As(err, &ae) {
			req := ae.Request
			ap, cerr := svc.Create(ctx, approvals.CreateRequest{SessionID: "chat-priv",
				Action:            approvals.Action{Tool: name, Params: req.Params, Description: req.Description, Preview: req.Preview},
				RecordDescription: req.AuditDescription, HumanRequired: true})
			if cerr != nil {
				t.Fatal(cerr)
			}
			info := agentevents.Pending{SessionID: "chat-priv", ActionID: ap.ID, ActionHash: ap.ActionHash, Tool: name,
				Description: ap.Description, Preview: ap.Preview, RecordDescription: ap.RecordDescription}
			agentevents.Emit(ctx, agentevents.Event{Type: agentevents.ApprovalRequired, Tool: name, Approval: &info})
			if name == "browser_type" && !filesHold(t, dir, "approvals.db", typed) {
				// Control: while pending, the store must hold the card (the
				// person is shown it), so the search below can find text.
				t.Fatal("control failed: the pending card's typed value isn't in the approvals store files")
			}
			dec, derr := svc.Decide(ctx, ap.ID, approvals.Decision{Approve: true, ActionHash: ap.ActionHash,
				Decider: approvals.Decider{PrincipalID: "owner", Channel: "api"}})
			if derr != nil {
				t.Fatal(derr)
			}
			if dec.ActionHash != ap.ActionHash {
				t.Fatalf("the decided approval lost its binding")
			}
			agentevents.Emit(ctx, agentevents.Event{Type: agentevents.ApprovalDecided, Tool: name, Status: "approved", DecidedBy: "owner", Approval: &info})
			out, err = tl.(agents.ApprovalGated).ExecuteApproved(ctx, req.Params)
		}
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		res, _ := out.(map[string]any)
		agentevents.Emit(ctx, agentevents.Event{Type: agentevents.ToolEnd, StepID: stepID, Tool: name, Label: label, Status: "ok",
			Output: fmt.Sprint(res["output"])})
		agentevents.Emit(ctx, agentevents.Event{Type: agentevents.ToolOutput, StepID: stepID, Text: "terminal chunk " + pageCanary})
		return res
	}

	res := step("browser_open", map[string]any{"session_id": "chat-priv", "url": a.srv.URL + "/p"})
	sid := res["browser_session"].(string)
	s, err := m.Get(sid, Binding{Principal: "owner", RunID: run.ID})
	if err != nil {
		t.Fatal(err)
	}
	sn, err := s.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	step("browser_type", map[string]any{"session_id": "chat-priv", "browser_session": sid, "ref": find(t, sn, "Code").Ref, "text": typed})
	time.Sleep(500 * time.Millisecond)
	snap := step("browser_snapshot", map[string]any{"session_id": "chat-priv", "browser_session": sid})
	if !strings.Contains(fmt.Sprint(snap["output"]), typed) || !strings.Contains(fmt.Sprint(snap["output"]), pageCanary) {
		t.Fatalf("the page didn't echo the typed value next to its own content; the test proves nothing: %.300s", snap["output"])
	}
	_ = m.Close(sid, Binding{Principal: "owner", RunID: run.ID}, "done")
	evlog.Finish(run.ID, eventlog.StatusDone)
	<-liveDone

	// Live viewers saw what the agent saw: page content, the typed value
	// on the card, and screenshots.
	lmu.Lock()
	var liveAll strings.Builder
	sawImage := false
	for _, e := range live {
		fmt.Fprintf(&liveAll, "%+v %+v\n", e, e.Approval)
		if strings.HasPrefix(e.Image, "data:image/jpeg") {
			sawImage = true
		}
	}
	lmu.Unlock()
	if !strings.Contains(liveAll.String(), pageCanary) || !strings.Contains(liveAll.String(), typed) || !sawImage {
		t.Errorf("live viewers lost the content (page %v, typed %v, screenshot %v)",
			strings.Contains(liveAll.String(), pageCanary), strings.Contains(liveAll.String(), typed), sawImage)
	}

	// The stored replay keeps the steps, decisions and hashes, not content.
	replay, err := evlog.Subscribe(run.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	hashed, approvalsKept, decided := 0, 0, 0
	for _, e := range replay.Replay {
		if e.Type == agentevents.ToolOutput && e.Text != "" {
			t.Errorf("a live-terminal chunk was stored with its text")
		}
		for _, w := range e.Withheld {
			// Browser output keeps its size only, no hash (doc 38 §13.15 N5).
			if w.Field == "output" && w.Bytes > 0 && w.SHA256 == "" {
				hashed++
			}
		}
		if e.Approval != nil && e.Approval.ActionHash != "" && e.Approval.Description != "" {
			approvalsKept++
		}
		if e.Type == agentevents.ApprovalDecided && e.Status == "approved" && e.DecidedBy == "owner" {
			decided++
		}
	}
	if hashed < 2 || approvalsKept < 4 || decided != 2 {
		t.Errorf("the stored record lost traceability: %d outputs kept by size, %d approvals with hash and description, %d decisions", hashed, approvalsKept, decided)
	}
	stored, err := svc.List(approvals.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, ap := range stored {
		if ap.ActionHash == "" || ap.Status != approvals.Approved || ap.DecidedBy == "" {
			t.Errorf("a settled approval lost its binding or decision: %+v", ap)
		}
	}
	_ = evlog.Close()
	_ = svc.Close()

	// Nothing observed or typed is anywhere in the stores' bytes.
	files, _ := os.ReadDir(dir)
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(dir, f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for what, needle := range map[string]string{"the typed value": typed, "page content": pageCanary, "a screenshot": "data:image/jpeg"} {
			if strings.Contains(string(b), needle) {
				t.Errorf("%s is in %s", what, f.Name())
			}
		}
	}
	amu.Lock()
	defer amu.Unlock()
	for _, r := range auditRecs {
		if strings.Contains(r, typed) || strings.Contains(r, pageCanary) {
			t.Errorf("an audit record holds page content or the typed value: %s", r)
		}
	}
}

// filesHold reports whether any file in dir whose name starts with prefix
// (the database and its write-ahead log) contains needle.
func filesHold(t *testing.T, dir, prefix, needle string) bool {
	t.Helper()
	files, _ := os.ReadDir(dir)
	for _, f := range files {
		if !strings.HasPrefix(f.Name(), prefix) {
			continue
		}
		if b, err := os.ReadFile(filepath.Join(dir, f.Name())); err == nil && strings.Contains(string(b), needle) {
			return true
		}
	}
	return false
}
