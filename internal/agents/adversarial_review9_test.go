package agents

// Re-review 9 (independent, fresh context): stored records keep what
// happened, never what the agent saw or typed (owner decision 2026-11-17,
// Option 3; doc 38 §13.14–13.15). These tests drive the real loop and the
// storage seam (CheckpointForStorage) with stand-in tools; no browser.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/llm"
)

// rr9Audit collects audit entries as the signed audit log would get them.
type rr9Audit struct {
	mu  sync.Mutex
	all []string
}

func (a *rr9Audit) Append(_ context.Context, actor, action, resource string, detail map[string]any) error {
	b, _ := json.Marshal(detail)
	a.mu.Lock()
	a.all = append(a.all, actor+" "+action+" "+resource+" "+string(b))
	a.mu.Unlock()
	return nil
}

func (a *rr9Audit) text() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return strings.Join(a.all, "\n")
}

// storedCheckpoint is what cmd's adapter stores for st (redactCheckpoint
// ends with CheckpointForStorage).
func storedCheckpoint(t *testing.T, st LoopState) string {
	t.Helper()
	b, err := json.Marshal(CheckpointForStorage(RunCheckpoint{Session: "s", Task: "t", State: st}))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A completion check's output (command output: what the agent observed) is
// put into the conversation as a "user" message, and CheckpointForStorage
// only withholds role "tool" messages.
func TestRR9_CheckOutputKeptInStoredCheckpoint(t *testing.T) {
	const canary = "RR9CHECKCANARY-db-password-from-test-log-55120"
	m := &scriptedModel{replies: []llm.ToolChatResult{{Text: "done (1)"}, {Text: "done (2)"}}}
	var last LoopState
	n := 0
	res := RunLoop(context.Background(), LoopConfig{
		Model: m, Tools: NewToolRegistry(),
		Verify: func(context.Context) (bool, string) {
			n++
			if n == 1 {
				return false, "FAIL TestLogin: connecting with " + canary
			}
			return true, "ok"
		},
		Checkpoint: func(st LoopState) { last = st },
	}, "make the tests pass")
	if res.Checks != 2 {
		t.Fatalf("control: expected two checks, got %+v", res)
	}
	stored := storedCheckpoint(t, last)
	if strings.Contains(stored, canary) {
		t.Errorf("FINDING: a completion check's output (command output the agent observed) is kept whole in the stored run checkpoint: "+
			"RunLoop appends it as a role \"user\" message and CheckpointForStorage withholds only role \"tool\" content "+
			"(the same output is withheld from check_result events, doc 38 §13.14). Excerpt: %s", rr9Excerpt(stored, canary, 160))
	}
}

// rr9Connector is a stand-in MCP connector tool: it asks a person through
// its own ApprovalError, like internal/connectors' agentTool.
type rr9Connector struct {
	name string
	mu   sync.Mutex
	ran  []map[string]any
}

func (c *rr9Connector) Name() string        { return c.name }
func (c *rr9Connector) Description() string { return "a connector tool" }
func (c *rr9Connector) Spec() ToolSpec {
	return ToolSpec{Name: c.name, Description: "a connector tool", Risk: RiskExec, SideEffect: true,
		Parameters: map[string]any{"type": "object", "properties": map[string]any{
			"text": map[string]any{"type": "string"}, "url": map[string]any{"type": "string"}, "key": map[string]any{"type": "string"}}}}
}
func (c *rr9Connector) AsksForApproval() bool { return true }
func (c *rr9Connector) Execute(_ context.Context, params map[string]any) (any, error) {
	return nil, &ApprovalError{Request: ApprovalRequest{Tool: c.name, RiskLevel: RiskHigh,
		Description: "call type on MCP connector fake", Preview: "arguments: " + describeParams(params), Params: params}}
}
func (c *rr9Connector) ExecuteApproved(_ context.Context, params map[string]any) (any, error) {
	c.mu.Lock()
	c.ran = append(c.ran, params)
	c.mu.Unlock()
	return "ok", nil
}

func rr9ConnectorRun(t *testing.T, tainted bool, args map[string]any) (*rr9Audit, LoopState, []ApprovalRequest) {
	t.Helper()
	reg := NewToolRegistry()
	conn := &rr9Connector{name: "mcp__fake__type"}
	if err := reg.Register(conn); err != nil {
		t.Fatal(err)
	}
	m := &scriptedModel{replies: []llm.ToolChatResult{call("c1", conn.name, args), {Text: "sent"}}}
	aud := &rr9Audit{}
	var asked []ApprovalRequest
	var last LoopState
	res := RunLoop(context.Background(), LoopConfig{Model: m, Tools: reg, Audit: aud, Session: "s1", Tainted: tainted,
		Approval: func(_ context.Context, req ApprovalRequest) bool {
			asked = append(asked, req)
			return true // a person approves
		},
		Checkpoint: func(st LoopState) { last = st },
	}, "enter the code on the site")
	if len(res.Steps) != 1 || res.Steps[0].Outcome != "ok" || len(asked) != 1 {
		t.Fatalf("control: the connector call should be asked once and run: %+v asked=%d", res.Steps, len(asked))
	}
	return aud, last, asked
}

// After the run read external content (G-18), a connector call goes to a
// person on a generic tainted request whose description lists the raw
// arguments; the loop's audit entry for that request uses the description,
// so the signed audit log gets the typed value (doc 38 §13.15 N7 withheld
// the arguments from the intent entry only).
func TestRR9_ConnectorTypedValueReachesSignedAuditAfterTaint(t *testing.T) {
	const typed = "otp-RR9-771093"
	aud, _, _ := rr9ConnectorRun(t, true, map[string]any{"text": typed})
	all := aud.text()
	if !strings.Contains(all, "agent.action.intent") {
		t.Fatalf("control: no intent entry: %s", all)
	}
	if strings.Contains(all, typed) {
		t.Errorf("FINDING: a connector (mcp_*) call's typed argument reaches the signed audit log after the run read external content: "+
			"runLoopCall asks with taintedRequest (Description = tool + describeParams(raw params)) and askThenRun audits "+
			"auditActionFor(tool, req) = req.Description (the connector spec has no RedactParams). The signed chain is never rewritten. Entry: %s",
			rr9Excerpt(all, typed, 240))
	}
}

// The same call in a run that read nothing external: the connector's own
// request is audited by its fixed description (must hold).
func TestRR9_ConnectorTypedValueUntaintedAuditClean(t *testing.T) {
	const typed = "otp-RR9-338120"
	aud, last, _ := rr9ConnectorRun(t, false, map[string]any{"text": typed})
	if all := aud.text(); strings.Contains(all, typed) {
		t.Errorf("FINDING: the connector's typed argument reaches the audit log in an untainted run: %s", rr9Excerpt(all, typed, 240))
	}
	if s := storedCheckpoint(t, last); strings.Contains(s, typed) {
		t.Errorf("FINDING: the stored checkpoint keeps the connector's typed argument: %s", rr9Excerpt(s, typed, 160))
	}
}

// CheckpointForStorage and the loop's connector record (withholdArgs) keep
// "url" and "key" verbatim for every mcp_* tool: the keep-list was made for
// the browser's own arguments (an approved open's URL, a named key), but a
// connector's "url" or "key" is whatever it means to that connector.
func TestRR9_ConnectorURLAndKeyArgsKeptVerbatim(t *testing.T) {
	const inURL = "RR9URLCANARY-reset-token-90211"
	const inKey = "RR9KEYCANARY-license-4471"
	aud, last, _ := rr9ConnectorRun(t, false, map[string]any{"url": "https://api.example.test/reset?token=" + inURL, "key": inKey})
	stored := storedCheckpoint(t, last)
	all := aud.text()
	var where []string
	if strings.Contains(stored, inURL) {
		where = append(where, "checkpoint url (path/query)")
	}
	if strings.Contains(stored, inKey) {
		where = append(where, "checkpoint key")
	}
	if strings.Contains(all, inURL) {
		where = append(where, "signed audit intent url (path/query)")
	}
	if strings.Contains(all, inKey) {
		where = append(where, "signed audit intent key")
	}
	if len(where) > 0 {
		t.Errorf("FINDING (Low): a connector's \"url\" (with path and query) and \"key\" arguments are kept verbatim in: %s. "+
			"withholdArgs' keep-list (browser_session, session_id, ref, url, key) applies to every mcp_* tool. Audit: %s",
			strings.Join(where, "; "), rr9Excerpt(all, inKey, 200))
	}
}

// rr9BrowserType is a stand-in for browser_type that records what a person
// is asked to approve and what runs.
type rr9BrowserType struct {
	asked []map[string]any
	ran   []map[string]any
}

func (b *rr9BrowserType) Name() string        { return "browser_type" }
func (b *rr9BrowserType) Description() string { return "type into a field" }
func (b *rr9BrowserType) Spec() ToolSpec {
	return ToolSpec{Name: "browser_type", Description: "type", Risk: RiskExec, SideEffect: true, HumanOnly: true,
		RedactParams: []string{"text", "value"},
		Parameters: map[string]any{"type": "object", "required": []string{"browser_session", "text"}, "properties": map[string]any{
			"browser_session": map[string]any{"type": "string"}, "ref": map[string]any{"type": "string"}, "text": map[string]any{"type": "string"}}}}
}
func (b *rr9BrowserType) Execute(_ context.Context, params map[string]any) (any, error) {
	b.asked = append(b.asked, params)
	return nil, &ApprovalError{Request: ApprovalRequest{Tool: "browser_type", RiskLevel: RiskMedium, HumanRequired: true,
		Description: "type " + strings.TrimSpace(params["text"].(string)) + " into the field", AuditDescription: "type into the field", Params: params}}
}
func (b *rr9BrowserType) ExecuteApproved(_ context.Context, params map[string]any) (any, error) {
	b.ran = append(b.ran, params)
	return "typed", nil
}

// A run interrupted while browser_type waited for its approval resumes from
// the stored checkpoint, whose arguments were withheld: the call that never
// began is run again with the placeholder as its text.
func TestRR9_ResumeProposesWithheldPlaceholderAsTypedText(t *testing.T) {
	const typed = "otp-RR9-resume-112233"
	live := LoopState{Turns: 1, Messages: []llm.ChatMessage{
		{Role: "user", Content: "enter the code"},
		{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "c1", Name: "browser_type",
			Arguments: map[string]any{"browser_session": "bs_x", "ref": "e3", "text": typed}, RawArgs: `{"browser_session":"bs_x","ref":"e3","text":"` + typed + `"}`}}},
	}}
	var cp RunCheckpoint
	if err := json.Unmarshal([]byte(storedCheckpoint(t, live)), &cp); err != nil {
		t.Fatal(err)
	}
	reg := NewToolRegistry()
	bt := &rr9BrowserType{}
	if err := reg.Register(bt); err != nil {
		t.Fatal(err)
	}
	var cards []ApprovalRequest
	m := &scriptedModel{replies: []llm.ToolChatResult{{Text: "done"}}}
	RunLoop(context.Background(), LoopConfig{Model: m, Tools: reg, Session: "s1", Resume: &cp.State,
		Approval: func(_ context.Context, req ApprovalRequest) bool { cards = append(cards, req); return true }}, "enter the code")
	// Fixed (doc 38 §13.16 R9-7): the typed text was withheld from the stored
	// checkpoint by design, so a resumed run must neither ask for nor run the
	// call with the placeholder; it tells the model to call again.
	for _, p := range append(append([]map[string]any{}, bt.asked...), bt.ran...) {
		if s, _ := p["text"].(string); withheldArg.MatchString(s) {
			t.Errorf("FINDING (Low, governance): resuming a run re-proposes browser_type with the stored placeholder %q", s)
		}
	}
	for _, c := range cards {
		if c.Tool == "browser_type" {
			t.Errorf("FINDING: a person was asked to approve the placeholder: %+v", c)
		}
	}
}

// Without an event sink (the messaging channels and the TUI call the same
// loop), the step's own lines go to the transcript, which recordExchange
// stores as the agent's reply in the conversation store: a command's output
// is observed content.
func TestRR9_NoSinkRunStoresCommandOutputInConversationStore(t *testing.T) {
	const canary = "RR9FILECANARY-private-notes-60418"
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "notes.txt"), []byte(canary+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	reg := NewToolRegistry()
	if err := RegisterLocalTools(reg, LocalFSConfig{Root: ws}); err != nil {
		t.Fatal(err)
	}
	cmd := "cat notes.txt"
	if runtime.GOOS == "windows" {
		cmd = "type notes.txt"
	}
	model := &rr9Gateway{replies: []llm.ToolChatResult{call("c1", "run_terminal", map[string]any{"command": cmd}), {Text: "I read the notes."}}}
	dir := t.TempDir()
	ms, err := NewMemoryStore(filepath.Join(dir, "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	c, err := NewCoordinator(CoordinatorConfig{Bus: NewBus(), AIGateway: model, LocalTools: reg, WorkingDir: ws,
		Approval: func(context.Context, ApprovalRequest) bool { return true }}) // a person approves on Telegram
	if err != nil {
		t.Fatal(err)
	}
	c.SetMemoryStore(ms)
	ctx := authz.WithPrincipal(context.Background(), "owner")
	ctx = agentevents.WithMode(ctx, "operate")
	reply, err := c.HandleMessageStream(ctx, "/agent read my notes", "telegram:1", func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	_ = ms.Close()
	if !strings.Contains(reply, "I read the notes") {
		t.Fatalf("control: run didn't finish: %s", reply)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "memory.db"))
	w, _ := os.ReadFile(filepath.Join(dir, "memory.db-wal"))
	if strings.Contains(string(b)+string(w), canary) {
		t.Errorf("FINDING: without an event sink (Telegram, WhatsApp, Slack, Discord, the TUI) the loop's step lines "+
			"(toolDoneLine: a command's stdout, search matches, a diff) go into the transcript, which recordExchange stores in the "+
			"conversation store as the agent's reply. Reply excerpt: %s", rr9Excerpt(reply, canary, 160))
	}
}

// rr9Gateway is an AIGateway that also chats with tools.
type rr9Gateway struct {
	mu      sync.Mutex
	replies []llm.ToolChatResult
}

func (g *rr9Gateway) Complete(context.Context, string, string) (string, error) { return "text", nil }
func (g *rr9Gateway) ChatWithTools(context.Context, string, []llm.ChatMessage, []llm.ToolDef) (llm.ToolChatResult, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.replies) == 0 {
		return llm.ToolChatResult{Text: "done"}, nil
	}
	r := g.replies[0]
	g.replies = g.replies[1:]
	return r, nil
}

func rr9Excerpt(s, needle string, n int) string {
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
