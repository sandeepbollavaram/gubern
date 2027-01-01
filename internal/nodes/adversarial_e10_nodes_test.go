package nodes

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/agents"
	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/llm"
	"github.com/sandeepbollavaram/vortex/internal/sandbox"
)

// E10 stage 1, independent review: single use on the node, the node's folder
// checks, the stop race on the control plane, and the paths from a run to
// Hub.Dispatch.

// e10Box stands in for an isolating sandbox (the real one is attacked in
// adversarial_e10_sandbox_windows_test.go).
type e10Pass struct{}

func (e10Pass) Info() sandbox.Info {
	return sandbox.Info{Adapter: "test", Level: sandbox.LevelIsolated}
}
func (e10Pass) Prepare(*exec.Cmd, sandbox.Policy) (sandbox.Process, error) { return e10Proc{}, nil }

type e10Proc struct{}

func (e10Proc) Started(*exec.Cmd) error { return nil }
func (e10Proc) Kill()                   {}
func (e10Proc) Close()                  {}

type e10Node struct {
	priv      ed25519.PrivateKey
	state, ws string
}

func e10Setup(t *testing.T) e10Node {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	n := e10Node{priv: priv, state: t.TempDir(), ws: t.TempDir()}
	if err := SaveState(n.state, State{Server: "http://127.0.0.1:1", Cluster: "c", NodeID: "n-1", Name: "lab", Key: "k", GrantKey: hexKey(pub)}); err != nil {
		t.Fatal(err)
	}
	return n
}

func e10Agent(t *testing.T, state, ws string) (*Agent, error) {
	t.Helper()
	a, err := NewAgent(AgentOptions{StateDir: state, Workspace: ws, Box: e10Pass{}, Info: e10Pass{}.Info()})
	if err == nil {
		t.Cleanup(func() { _ = a.ledger.Close() })
	}
	return a, err
}

func (n e10Node) grant(t *testing.T, id, cwd string) SignedGrant {
	t.Helper()
	now := time.Now()
	c := Call{Command: "echo hi", Cwd: cwd, TimeoutSeconds: 5}
	sg, err := Sign(n.priv, Grant{Version: ProtocolVersion, Cluster: "c", ID: id, Node: "n-1", CallHash: c.Hash(), Call: c,
		IssuedAt: now.UnixMilli(), ExpiresAt: now.Add(time.Minute).UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	return sg
}

// One grant runs once, also when two node processes share a state folder.
func TestE10_TwoAgentsOnOneStateFolderRunAGrantOnce(t *testing.T) {
	n := e10Setup(t)
	a, err := e10Agent(t, n.state, n.ws)
	if err != nil {
		t.Fatal(err)
	}
	b, err := e10Agent(t, n.state, n.ws)
	if err != nil {
		return // a second agent on the same state folder is refused: good
	}
	sg := n.grant(t, "g-shared", "")
	_, _, first := a.check(sg)
	_, _, second := b.check(sg)
	if first == nil && second == nil {
		t.Fatalf("FINDING: two agents on one state folder both accepted the same grant (the ledger isn't locked or re-read)")
	}
}

// A used grant stays used across restarts and a line cut short.
func TestE10_ReplayRefusedAfterRestartAndCutLine(t *testing.T) {
	n := e10Setup(t)
	a, err := e10Agent(t, n.state, n.ws)
	if err != nil {
		t.Fatal(err)
	}
	sg := n.grant(t, "g-1", "")
	if _, _, err := a.check(sg); err != nil {
		t.Fatal(err)
	}
	_ = a.ledger.Close()
	f, err := os.OpenFile(filepath.Join(n.state, "ledger"), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("g-cut")
	_ = f.Close()
	b, err := e10Agent(t, n.state, n.ws)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.check(sg); !errors.Is(err, ErrReplay) {
		t.Fatalf("FINDING: replay after a restart: %v", err)
	}
	if _, _, err := b.check(n.grant(t, "g-2", "")); err != nil {
		t.Fatal(err)
	}
	_ = b.ledger.Close()
	c, err := e10Agent(t, n.state, n.ws)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.check(n.grant(t, "g-2", "")); !errors.Is(err, ErrReplay) {
		t.Fatalf("FINDING: replay after a cut line: %v", err)
	}
}

// No spelling of a working folder, and no link inside the workspace, puts a
// command outside it.
func TestE10_WorkingFolderCannotLeaveTheWorkspace(t *testing.T) {
	n := e10Setup(t)
	a, err := e10Agent(t, n.state, n.ws)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(n.ws, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	cwds := []string{"..", "../x", `..\x`, `sub\..\..`, "sub/../..", ".. ", "...", ". .", `sub\.. \..`, "sub/.../..", "/", `\`, `\\?\C:\`, "C:", "c:x", "sub:stream", "~", "%TEMP%", "sub\x00", "CON", "NUL", "COM1"}
	if runtime.GOOS == "windows" {
		for name, target := range map[string]string{"out": n.state, "up": filepath.Dir(n.ws)} {
			if out, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Clean(filepath.Join(n.ws, name)), filepath.Clean(target)).CombinedOutput(); err != nil {
				t.Fatalf("junction: %v %s", err, out)
			}
			cwds = append(cwds, name, name+`\.`, "sub/../"+name, strings.ToUpper(name))
		}
	} else {
		if err := os.Symlink(n.state, filepath.Join(n.ws, "out")); err != nil {
			t.Fatal(err)
		}
		cwds = append(cwds, "out", "sub/../out")
	}
	for i, cwd := range cwds {
		_, dir, err := a.check(n.grant(t, "g-cwd-"+string(rune('a'+i%26))+string(rune('a'+i/26)), cwd))
		if err == nil && !inside(a.workspace, dir) {
			t.Errorf("FINDING: cwd %q was accepted as %q", cwd, dir)
		}
		if err == nil {
			t.Logf("cwd %q accepted inside: %s", cwd, dir)
		}
	}
}

// The state folder can't be reached through another spelling of the
// workspace.
func TestE10_StateAndWorkspaceOverlapThroughLinks(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("junctions")
	}
	n := e10Setup(t)
	link := filepath.Join(t.TempDir(), "ws-link")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, filepath.Dir(n.state)).CombinedOutput(); err != nil {
		t.Fatalf("junction: %v %s", err, out)
	}
	for _, ws := range []string{link, strings.ToUpper(filepath.Dir(n.state)), n.state + `\.`, strings.ToLower(n.state)} {
		if _, err := e10Agent(t, n.state, ws); err == nil {
			t.Errorf("FINDING: a node started with the state folder reachable through the workspace %q", ws)
		}
	}
}

// A command writes the workspace, so the program that is the node must not be
// in it: replacing it gives code outside the sandbox at the next start.
func TestE10_NodeExecutableMustNotBeInTheWorkspace(t *testing.T) {
	n := e10Setup(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e10Agent(t, n.state, filepath.Dir(exe)); err == nil {
		t.Fatalf("FINDING: the node accepts a workspace that holds its own executable (%s)", exe)
	}
}

// The stop is checked and the call handed out under the same lock, so a stop
// engaged before the hand-out wins. The check is made to happen, then the
// stop is engaged while the poll waits for the lock.
func TestE10_StopEngagedBeforeHandOutIsHonoured(t *testing.T) {
	var mu sync.Mutex
	stopped, armed := false, false
	checked := make(chan struct{}, 1)
	h := testHub(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		v := stopped
		if armed {
			armed = false
			checked <- struct{}{}
		}
		return v
	})
	h.mu.Lock()
	st := h.stateOf("n-1")
	mu.Lock()
	armed = true
	mu.Unlock()
	got := make(chan Message, 1)
	go func() { got <- h.Poll(context.Background(), "n-1", time.Second) }()
	var early bool
	select {
	case <-checked: // the poll read "not stopped" outside the lock
		early = true
	case <-time.After(300 * time.Millisecond):
	}
	st.calls = append(st.calls, &pending{id: "g", done: make(chan outcome, 1)})
	mu.Lock()
	stopped = true // the emergency stop is on from here
	mu.Unlock()
	h.mu.Unlock()
	m := <-got
	if m.Type == "execute" {
		t.Fatalf("FINDING: a call was handed to the node after the emergency stop was on (the stop is read before the lock, checked early: %v)", early)
	}
}

// Stop, revoke, cancel, results and polls at once: every dispatch ends, once.
func TestE10_HubConcurrencyEveryDispatchEnds(t *testing.T) {
	var mu sync.Mutex
	stopped := false
	h := testHub(t, func() bool { mu.Lock(); defer mu.Unlock(); return stopped })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	online(h)
	go func() {
		for ctx.Err() == nil {
			m := h.Poll(ctx, "n-1", 5*time.Millisecond)
			if m.Grant != nil {
				g, err := Verify(h.PublicKey(), *m.Grant, "c", "n-1", time.Now())
				if err == nil {
					go func() { _ = h.Complete("n-1", g.ID, Result{Status: "done"}) }()
					go func() { _ = h.Complete("n-1", g.ID, Result{Status: "killed"}) }()
				}
			}
		}
	}()
	var wg sync.WaitGroup
	for i := range 200 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cctx, c := context.WithTimeout(ctx, time.Duration(i%7)*time.Millisecond+time.Millisecond)
			defer c()
			_, _ = h.Dispatch(cctx, "n-1", Call{Command: "echo"})
		}()
		if i == 80 || i == 150 {
			mu.Lock()
			stopped = !stopped
			mu.Unlock()
		}
		if i == 180 {
			if _, err := h.Revoke("n-1"); err != nil {
				t.Fatal(err)
			}
		}
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("FINDING: a dispatch never ended (stop/revoke/cancel/result race)")
	}
}

// ---- from a run to the node ----

type e10Model struct{ replies []llm.ToolChatResult }

func (m *e10Model) ChatWithTools(context.Context, string, []llm.ChatMessage, []llm.ToolDef) (llm.ToolChatResult, error) {
	if len(m.replies) == 0 {
		return llm.ToolChatResult{Text: "done"}, nil
	}
	r := m.replies[0]
	m.replies = m.replies[1:]
	return r, nil
}

// Inside an L3 envelope that lists node_run, a run still asks a person, for
// the node and command that will run, whatever else the model passes; a
// rejection sends nothing.
func TestE10_EnvelopeRunStillAsksForTheExactCall(t *testing.T) {
	h := testHub(t, nil)
	if err := h.Add(Node{ID: "n-2", Name: "prod", PrincipalID: "p2", KeyID: "k2"}); err != nil {
		t.Fatal(err)
	}
	var sent []string
	h.SetRecorder(func(_ context.Context, action, resource string, _ map[string]any) error {
		sent = append(sent, action+" "+resource)
		return nil
	})
	reg := agents.NewToolRegistry()
	if err := reg.Register(Tool{Hub: h}); err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string]map[string]any{
		"plain":              {"node": "lab", "command": "echo hi"},
		"smuggled node_id":   {"node": "lab", "node_id": "n-2", "command": "echo hi"},
		"smuggled session":   {"node": "lab", "command": "echo hi", "session_id": "other"},
		"newline in command": {"node": "lab", "command": "echo hi\r\n\u202eecho bye"},
	} {
		ctx := agentevents.WithGrant(agentevents.WithLevel(context.Background(), agentevents.LevelL3),
			&agentevents.Grant{ID: "gr", Operations: []string{ToolName}, Commands: []string{"echo hi"}, ExpiresAt: time.Now().Add(time.Hour)}, nil)
		var asked []agents.ApprovalRequest
		sent = nil
		model := &e10Model{replies: []llm.ToolChatResult{{ToolCalls: []llm.ToolCall{{ID: "c1", Name: ToolName, Arguments: args}}}}}
		res := agents.RunLoop(ctx, agents.LoopConfig{
			Model: model, Tools: reg, Session: "s-1",
			Approval: func(_ context.Context, req agents.ApprovalRequest) bool { asked = append(asked, req); return false },
		}, "go")
		if res.Err != nil {
			t.Fatalf("%s: %v", name, res.Err)
		}
		for _, s := range res.Steps {
			t.Logf("%s: step %s: %.160s", name, s.Outcome, s.Observed)
		}
		if len(sent) != 0 {
			t.Errorf("FINDING: %s: sent without approval: %v", name, sent)
		}
		for _, req := range asked {
			id, _ := req.Params["node_id"].(string)
			node, _ := req.Params["node"].(string)
			cmd, _ := req.Params["command"].(string)
			if !req.HumanRequired || !strings.Contains(req.Description, id) || !strings.Contains(req.Description, node) {
				t.Errorf("FINDING: %s: card doesn't match the target: %q params %v", name, req.Description, req.Params)
			}
			// The card shows the command with hidden characters escaped.
			if req.Command != approvals.VisibleText(cmd) || req.Params["session_id"] != "s-1" {
				t.Errorf("FINDING: %s: card command %q, params %v", name, req.Command, req.Params)
			}
		}
		t.Logf("%s: asked %d times", name, len(asked))
		if name == "plain" && len(asked) != 1 {
			t.Errorf("the plain call asked %d times", len(asked))
		}
	}
}

// The approval store never lets the automatic channel answer node_run, and a
// card can't be cut: a command too long to show whole is refused.
func TestE10_ApprovalStoreRefusesAutoAndLongCards(t *testing.T) {
	svc, _, err := approvals.Open(filepath.Join(t.TempDir(), "a.db"), approvals.Options{
		Authorizer: func(_ context.Context, _ approvals.Approval, d approvals.Decider) (approvals.Decider, error) {
			return d, nil // allows anyone: the store's own rule must hold
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	h := testHub(t, nil)
	prep := func(cmd string) (agents.ApprovalRequest, approvals.Action) {
		req, err := Tool{Hub: h}.PrepareApproval(context.Background(), map[string]any{"node": "lab", "command": cmd})
		if err != nil {
			t.Fatal(err)
		}
		return req, approvals.Action{Tool: req.Tool, Params: req.Params, Command: req.Command, Description: req.Description, Preview: req.Preview}
	}
	_, act := prep("echo hi")
	a, err := svc.Create(context.Background(), approvals.CreateRequest{SessionID: "s", Action: act})
	if err != nil {
		t.Fatal(err)
	}
	if !a.HumanRequired || a.OnNode == nil || a.OnNode.ID != "n-1" || !strings.Contains(a.Preview, "echo hi") {
		t.Fatalf("FINDING: card: %+v", a)
	}
	_, err = svc.Decide(context.Background(), a.ID, approvals.Decision{Approve: true, ActionHash: a.ActionHash,
		Decider: approvals.Decider{PrincipalID: "p", Channel: approvals.AutomaticChannel}})
	if !errors.Is(err, approvals.ErrHumanRequired) {
		t.Fatalf("FINDING: auto-approve answered node_run: %v", err)
	}
	_, long := prep("echo " + strings.Repeat("a", 2000) + " & echo tail")
	if _, err := svc.Create(context.Background(), approvals.CreateRequest{SessionID: "s2", Action: long}); !errors.Is(err, approvals.ErrCardTooLarge) {
		t.Fatalf("FINDING: a card too long to show whole was opened: %v", err)
	}
	_, other := prep("echo other")
	if approvals.HashAction(act) == approvals.HashAction(other) {
		t.Fatal("FINDING: two commands share one action hash")
	}
}

// The owner's per-tool policy (agents.policy) can name node_run, as it can
// every other tool that runs commands.
func TestE10_OperatorPolicyCanDenyNodeRun(t *testing.T) {
	if err := (agents.ToolPolicy{Deny: []string{ToolName}}).Validate(); err != nil {
		t.Fatalf("FINDING: agents.policy can't deny node_run (the server refuses to start with it): %v", err)
	}
}
