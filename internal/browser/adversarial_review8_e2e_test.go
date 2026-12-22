package browser

// Re-review 8 (independent, fresh context), real Chrome, real governed
// loop: the real agents.Coordinator runs a chat run (/agent) whose scripted
// model opens a page, types a one-time-code-like value the page echoes next
// to its own private content, and reads the page again. Everything is wired
// as internal/cmd wires it: the approval service (decided by a person
// through Coordinator.DecideApproval with the approval id and hash), the
// run event log as the event sink, run checkpoints saved into that same
// event log (as cmd's runCheckpoints adapter does: JSON of the checkpoint
// with secret patterns redacted), the SQLite conversation store, and an
// audit logger.
//
// Then the raw files (write-ahead logs included) and the audit entries are
// searched for the typed value and the page's private content.
//
// The earlier evidence (privacy_storage_test.go) simulated the loop's events
// and never ran the loop itself, so it couldn't see the loop's other
// stores.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/agents"
	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/eventlog"
	"github.com/sandeepbollavaram/vortex/internal/llm"
)

// rr8Checkpoints is cmd's runCheckpoints adapter (internal/cmd/eventlog.go)
// without the cluster: JSON of the checkpoint, secret patterns redacted
// (redactCheckpoint), stored in the run event log.
type rr8Checkpoints struct{ log *eventlog.Log }

func (c rr8Checkpoints) SaveCheckpoint(runID string, cp agents.RunCheckpoint) error {
	cp.Task = eventlog.Redact(cp.Task)
	msgs := make([]llm.ChatMessage, len(cp.State.Messages))
	for i, m := range cp.State.Messages {
		m.Content = eventlog.Redact(m.Content)
		calls := make([]llm.ToolCall, len(m.ToolCalls))
		for j, tc := range m.ToolCalls {
			tc.RawArgs = eventlog.Redact(tc.RawArgs)
			args := map[string]any{}
			for k, v := range tc.Arguments {
				if s, ok := v.(string); ok {
					v = eventlog.Redact(s)
				}
				args[k] = v
			}
			tc.Arguments = args
			calls[j] = tc
		}
		m.ToolCalls = calls
		msgs[i] = m
	}
	cp.State.Messages = msgs
	// As cmd's adapter does since §13.15 N1: the observed-content rule.
	cp = agents.CheckpointForStorage(cp)
	b, err := json.Marshal(cp)
	if err != nil {
		return err
	}
	return c.log.SaveCheckpoint(runID, b)
}

func (c rr8Checkpoints) LoadCheckpoint(runID string) (agents.RunCheckpoint, error) {
	var cp agents.RunCheckpoint
	b, _, err := c.log.Checkpoint(runID)
	if err != nil {
		return cp, err
	}
	return cp, json.Unmarshal(b, &cp)
}

// rr8Audit collects what the coordinator writes to the signed audit log.
type rr8Audit struct {
	mu  sync.Mutex
	all []string
}

func (a *rr8Audit) Append(_ context.Context, actor, action, resource string, detail map[string]any) error {
	b, _ := json.Marshal(detail)
	a.mu.Lock()
	a.all = append(a.all, actor+" "+action+" "+resource+" "+string(b))
	a.mu.Unlock()
	return nil
}

// rr8Model is a scripted model: open, snapshot, type into "Code",
// snapshot, answer.
type rr8Model struct {
	m      *Manager
	url    string
	typed  string
	turn   int
	sid    string
	failed string
}

var rr8SessRE = regexp.MustCompile(`"browser_session":"(bs_[A-Za-z0-9_-]+)"`)

func (g *rr8Model) Complete(context.Context, string, string) (string, error) { return "text", nil }

func (g *rr8Model) ChatWithTools(ctx context.Context, _ string, msgs []llm.ChatMessage, _ []llm.ToolDef) (llm.ToolChatResult, error) {
	g.turn++
	last := ""
	if n := len(msgs); n > 0 {
		last = msgs[n-1].Content
	}
	if g.sid == "" {
		if mm := rr8SessRE.FindStringSubmatch(last); mm != nil {
			g.sid = mm[1]
		}
	}
	tc := func(name string, args map[string]any) (llm.ToolChatResult, error) {
		raw, _ := json.Marshal(args)
		return llm.ToolChatResult{ToolCalls: []llm.ToolCall{{ID: fmt.Sprintf("c%d", g.turn), Name: name, Arguments: args, RawArgs: string(raw)}}}, nil
	}
	switch g.turn {
	case 1:
		return tc("browser_open", map[string]any{"url": g.url})
	case 2:
		if g.sid == "" {
			g.failed = "no browser session in the open result: " + last
			return llm.ToolChatResult{Text: "stop"}, nil
		}
		s, err := g.m.Lookup(g.sid, "owner")
		if err != nil {
			g.failed = err.Error()
			return llm.ToolChatResult{Text: "stop"}, nil
		}
		sn, err := s.Snapshot(context.Background())
		if err != nil {
			g.failed = err.Error()
			return llm.ToolChatResult{Text: "stop"}, nil
		}
		ref := ""
		for _, e := range sn.Elements {
			if e.Name == "Code" {
				ref = e.Ref
			}
		}
		return tc("browser_type", map[string]any{"browser_session": g.sid, "ref": ref, "text": g.typed})
	case 3:
		time.Sleep(400 * time.Millisecond)
		return tc("browser_snapshot", map[string]any{"browser_session": g.sid})
	}
	return llm.ToolChatResult{Text: "All done."}, nil
}

// rr8Run is one finished loop run.
type rr8Run struct {
	dir   string
	evlog *eventlog.Log
	runID string
	reply string
	aud   *rr8Audit
	url   string
}

const rr8Page = `<!doctype html><title>Statement ` + rr8PageCanary + `</title>
<p>` + rr8PageCanary + `</p><label for=q>Code</label><input id=q name=q type=text><p id=echo></p>
<script>
document.getElementById('q').addEventListener('input', function () {
  document.getElementById('echo').textContent = 'You entered ' + this.value;
  document.title = 'Checking ' + this.value;
});
</script>`

const rr8PageCanary = "RR8PAGECANARY-private-balance-90412"

// rr8RunLoop runs the real coordinator's loop (open, type typed into Code,
// snapshot), every approval decided by a person.
func rr8RunLoop(t *testing.T, typed string) rr8Run {
	t.Helper()
	m := testManager(t)
	a := newRR4(t)
	a.pages["/p"] = rr8Page

	dir := t.TempDir()
	evlog, err := eventlog.Open(filepath.Join(dir, "events.db"), eventlog.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = evlog.Close() })
	svc, _, err := approvals.Open(filepath.Join(dir, "approvals.db"), approvals.Options{
		Authorizer: func(_ context.Context, _ approvals.Approval, d approvals.Decider) (approvals.Decider, error) {
			return d, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	ms, err := agents.NewMemoryStore(filepath.Join(dir, "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	ws := t.TempDir()
	reg := agents.NewToolRegistry()
	if err := agents.RegisterLocalTools(reg, agents.LocalFSConfig{Root: ws}); err != nil {
		t.Fatal(err)
	}
	aud := &rr8Audit{}
	model := &rr8Model{m: m, url: a.srv.URL + "/p", typed: typed}
	c, err := agents.NewCoordinator(agents.CoordinatorConfig{Bus: agents.NewBus(), AIGateway: model, LocalTools: reg, WorkingDir: ws, Audit: aud})
	if err != nil {
		t.Fatal(err)
	}
	c.SetApprovals(svc)
	c.SetMemoryStore(ms)
	c.SetRunCheckpoints(rr8Checkpoints{evlog})
	c.SetExternalTools(func() []agents.Tool { return Tools(m) })

	const session = "chat-rr8"
	run, rctx, _, err := evlog.StartRun(context.Background(), session, "owner", "")
	if err != nil {
		t.Fatal(err)
	}
	sub, err := evlog.Subscribe(run.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for range sub.Live {
		}
	}()
	ctx := agentevents.WithSink(rctx, func(e agentevents.Event) { _, _ = evlog.Append(run.ID, e) })
	ctx = agentevents.WithRunID(ctx, run.ID)
	ctx = authz.WithPrincipal(ctx, "owner")
	// The run is at L2 (approval-gated actions ask a person): a run with no
	// level now gets the L1 default (E3 review F5).
	ctx = agentevents.WithLevel(ctx, agentevents.LevelL2)

	// A person decides every pending approval, naming it and its hash.
	stop := make(chan struct{})
	decided := 0
	var dmu sync.Mutex
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(100 * time.Millisecond):
			}
			list, _ := svc.List(approvals.Filter{Status: approvals.Pending})
			for _, p := range list {
				if _, _, err := c.DecideApproval(context.Background(), agents.DecideRequest{ApprovalID: p.ID, SessionID: p.SessionID, Approve: true,
					ActionHash: p.ActionHash, Decider: approvals.Decider{PrincipalID: "owner", Channel: "api"}}); err == nil {
					dmu.Lock()
					decided++
					dmu.Unlock()
				}
			}
		}
	}()
	// As agents.Runtime.Submit does (runtime.go): every streamed chunk also
	// goes to the run's event sink as a text event.
	send := func(chunk string) {
		agentevents.SinkFrom(ctx)(agentevents.Event{Type: agentevents.Text, SessionID: session, Text: chunk, At: time.Now().UnixMilli()})
	}
	reply, err := c.HandleMessageStream(ctx, "/agent check the statement and enter the code", session, send)
	close(stop)
	if err != nil {
		t.Fatal(err)
	}
	evlog.Finish(run.ID, eventlog.StatusDone)
	_ = ms.Close()
	if model.failed != "" {
		t.Fatalf("scripted model: %s", model.failed)
	}
	dmu.Lock()
	nd := decided
	dmu.Unlock()
	if nd < 2 {
		t.Fatalf("expected the open and the type to be decided by a person, got %d decisions; reply: %s", nd, reply)
	}
	return rr8Run{dir: dir, evlog: evlog, runID: run.ID, reply: reply, aud: aud, url: a.srv.URL + "/p"}
}

func TestRR8_LoopRunStoresTypedValueAndPageContent(t *testing.T) {
	const typed = "otp-RR8-640217-typedvalue"
	const pageCanary = rr8PageCanary
	r := rr8RunLoop(t, typed)
	dir, evlog, reply, aud := r.dir, r.evlog, r.reply, r.aud
	run := struct{ ID string }{r.runID}
	cpRaw, _, cerr := evlog.Checkpoint(run.ID)
	if cerr != nil {
		t.Fatalf("no checkpoint saved: %v", cerr)
	}

	// 1. The run event log (events.db): the checkpoint table.
	if strings.Contains(string(cpRaw), typed) || strings.Contains(string(cpRaw), pageCanary) {
		t.Errorf("FINDING: the run checkpoint stored in events.db (table checkpoints) keeps the typed value (%v) and the page's content (%v): "+
			"LoopState.Messages holds browser_type's arguments and every browser_snapshot result whole; it is kept until the run is pruned "+
			"(7 days after it ends) and replicated in a cluster. Excerpt: %s",
			strings.Contains(string(cpRaw), typed), strings.Contains(string(cpRaw), pageCanary), excerptAround(string(cpRaw), typed, 160))
	}
	if filesHold(t, dir, "events.db", typed) || filesHold(t, dir, "events.db", pageCanary) {
		t.Errorf("FINDING: raw events.db files hold the typed value (%v) or the page content (%v)",
			filesHold(t, dir, "events.db", typed), filesHold(t, dir, "events.db", pageCanary))
	}
	// 2. The conversation store: the run's "reply" is its transcript.
	if filesHold(t, dir, "memory.db", typed) || filesHold(t, dir, "memory.db", pageCanary) {
		t.Errorf("FINDING: the conversation store (memory.db) holds the typed value (%v) or the page content (%v): "+
			"the loop's approver emits the browser approval card (approvalLine + req.Preview: \"Exact text\", \"Page: URL — title\") "+
			"into the run transcript, which recordExchange stores as the agent's reply. Reply excerpt: %s",
			filesHold(t, dir, "memory.db", typed), filesHold(t, dir, "memory.db", pageCanary), excerptAround(reply, typed, 200))
	}
	// 3. The approvals store after settlement (must hold).
	if filesHold(t, dir, "approvals.db", typed) || filesHold(t, dir, "approvals.db", pageCanary) {
		t.Errorf("FINDING: the approvals store still holds the typed value or the page content after settlement")
	}
	// 4. The signed audit log entries the coordinator writes.
	aud.mu.Lock()
	all := strings.Join(aud.all, "\n")
	aud.mu.Unlock()
	if strings.Contains(all, typed) || strings.Contains(all, pageCanary) {
		t.Errorf("FINDING: coordinator audit entries hold the typed value (%v) or page content (%v): %s",
			strings.Contains(all, typed), strings.Contains(all, pageCanary), excerptAround(all, typed, 200))
	}
	// 5. The stored event rows (must hold).
	rep, err := evlog.Subscribe(run.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range rep.Replay {
		b, _ := json.Marshal(e)
		if strings.Contains(string(b), typed) || strings.Contains(string(b), pageCanary) {
			t.Errorf("FINDING: a stored %s event (seq %d) keeps typed (%v) or observed (%v) content: %s", e.Type, e.Seq,
				strings.Contains(string(b), typed), strings.Contains(string(b), pageCanary), excerptAround(string(b), typed, 300))
		}
	}
}

func excerptAround(s, needle string, n int) string {
	i := strings.Index(s, needle)
	if i < 0 {
		if len(s) > n {
			return s[:n]
		}
		return s
	}
	lo, hi := i-n/2, i+len(needle)+n/2
	if lo < 0 {
		lo = 0
	}
	if hi > len(s) {
		hi = len(s)
	}
	return s[lo:hi]
}

// The stored tool_end of browser_type keeps a SHA-256 of its output (it is
// over 64 bytes), but the output is a template around the page's title, and
// every other part of it is in the stored record (action id, session,
// origin, the URL's path hash, the character count). A page that puts a
// typed one-time code in its title makes the code recoverable from the
// stored hash by trying every code.
func TestRR8_ShortTypedValueRecoverableFromStoredOutputHash(t *testing.T) {
	const code = "483920"
	r := rr8RunLoop(t, code)
	sub, err := r.evlog.Subscribe(r.runID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var target, actionID, session, origin string
	for _, e := range sub.Replay {
		if e.Type == agentevents.ToolEnd && e.Tool == "browser_type" && e.Status == "ok" {
			for _, w := range e.Withheld {
				if w.Field == "output" {
					target = w.SHA256
				}
			}
		}
		if e.Type == agentevents.BrowserStep && e.Browser != nil && e.Browser.Action == "type" && e.Browser.Result == "executed" {
			actionID, session, origin = e.Browser.ActionID, e.Browser.Session, e.Browser.Origin
		}
	}
	if actionID == "" {
		t.Fatalf("control: no stored step (action %q)", actionID)
	}
	if target == "" {
		// Fixed (doc 38 §13.15 N5): browser output is stored without a hash,
		// so there is nothing to brute-force.
		t.Logf("the stored browser_type output has no hash: nothing to recover")
		return
	}
	// The URL: the record keeps origin + a path hash; the attacker guesses
	// the path and checks it against that hash.
	url := r.url
	start := time.Now()
	found := ""
	for i := 0; i < 1000000 && found == ""; i++ {
		guess := fmt.Sprintf("%06d", i)
		title := "Checking " + guess
		out := map[string]any{"browser_session": session, "action_id": actionID, "url": url, "origin": origin, "title": title,
			"output": fmt.Sprintf("Done: %s. Now on %s%s, titled %q (page titles are third-party text). Take a browser_snapshot before the next action.",
				fmt.Sprintf("type %d characters into the field", len(guess)), url, "", title)}
		b, _ := json.Marshal(out)
		sum := sha256.Sum256(b)
		if hex.EncodeToString(sum[:]) == target {
			found = guess
		}
	}
	if found == code {
		t.Errorf("FINDING: the typed one-time code %q was recovered in %v from the SHA-256 the stored tool_end keeps "+
			"(the 64-byte rule hashes long content, but this content is a predictable template around the code)", found, time.Since(start).Round(time.Millisecond))
	} else {
		t.Logf("not recovered (found %q) in %v", found, time.Since(start))
	}
}
