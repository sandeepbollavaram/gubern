package nodes

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agents"
	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/sandbox"
)

// N4: a node refuses every grant that isn't exactly the control plane's, for
// this node, now.
func TestGrant_Verify(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	now := time.Now()
	c := Call{Command: "echo hi", TimeoutSeconds: 5}
	good := Grant{Version: ProtocolVersion, Cluster: "c", ID: "g1", Node: "n-1", CallHash: c.Hash(), Call: c,
		IssuedAt: now.UnixMilli(), ExpiresAt: now.Add(time.Minute).UnixMilli()}
	verify := func(sg SignedGrant) error { _, err := Verify(pub, sg, "c", "n-1", now); return err }
	sg, _ := Sign(priv, good)
	if err := verify(sg); err != nil {
		t.Fatalf("a good grant: %v", err)
	}
	forged, _ := Sign(other, good)
	tampered := sg
	tampered.Payload = []byte(strings.Replace(string(sg.Payload), "echo hi", "echo pw", 1))
	for name, tc := range map[string]struct {
		sg   SignedGrant
		want error
	}{
		"another key": {forged, ErrSignature},
		"tampered":    {tampered, ErrSignature},
		"empty":       {SignedGrant{}, ErrSignature},
	} {
		if err := verify(tc.sg); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	for name, tc := range map[string]struct {
		change func(*Grant)
		want   error
	}{
		"version": {func(g *Grant) { g.Version = 2 }, ErrVersion},
		"cluster": {func(g *Grant) { g.Cluster = "d" }, ErrCluster},
		"node":    {func(g *Grant) { g.Node = "n-2" }, ErrNode},
		"hash":    {func(g *Grant) { g.Call.Command = "echo other" }, ErrHash},
		"no id":   {func(g *Grant) { g.ID = "" }, ErrHash},
		"expired": {func(g *Grant) { g.ExpiresAt = now.Add(-time.Second).UnixMilli() }, ErrExpired},
		"from future": {func(g *Grant) {
			g.IssuedAt = now.Add(time.Hour).UnixMilli()
			g.ExpiresAt = now.Add(time.Hour + time.Minute).UnixMilli()
		}, ErrExpired},
		"too long":     {func(g *Grant) { g.ExpiresAt = now.Add(time.Hour).UnixMilli() }, ErrExpired},
		"wrong prefix": {func(_ *Grant) {}, ErrSignature},
	} {
		g := good
		tc.change(&g)
		s, _ := Sign(priv, g)
		if name == "wrong prefix" {
			// A signature over the bare payload isn't a grant.
			s.Sig = ed25519.Sign(priv, s.Payload)
		}
		if err := verify(s); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
}

// The ledger refuses a grant it has seen, across restarts.
func TestLedger_Replay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger")
	l, err := OpenLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Claim("a"); err != nil {
		t.Fatal(err)
	}
	if err := l.Claim("a"); !errors.Is(err, ErrReplay) {
		t.Fatalf("second claim: %v", err)
	}
	_ = l.Close()
	l, err = OpenLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	if err := l.Claim("a"); !errors.Is(err, ErrReplay) {
		t.Fatalf("claim after restart: %v", err)
	}
	if err := l.Claim("b"); err != nil {
		t.Fatal(err)
	}
	if err := l.Claim("c\nd"); err == nil {
		t.Fatal("a grant id with a line break was recorded")
	}
}

func testHub(t *testing.T, stopped func() bool) *Hub {
	t.Helper()
	h, err := Open(t.TempDir(), "c", stopped)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Add(Node{ID: "n-1", Name: "lab", PrincipalID: "p1", KeyID: "k1"}); err != nil {
		t.Fatal(err)
	}
	return h
}

func online(h *Hub) { h.Poll(context.Background(), "n-1", time.Millisecond) }

// Codes work once; names are checked; the registry and key survive a restart.
func TestHub_CodesAndPersistence(t *testing.T) {
	dir := t.TempDir()
	h, err := Open(dir, "c", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "a b", "x\ny", strings.Repeat("a", 41), "no\u202eode"} {
		if _, _, err := h.NewCode(bad); err == nil {
			t.Errorf("name %q accepted", bad)
		}
	}
	code, exp, err := h.NewCode("lab")
	if err != nil || time.Until(exp) > codeLife || len(code) < 20 {
		t.Fatalf("code: %q %v %v", code, exp, err)
	}
	if _, err := h.RedeemCode("wrong"); !errors.Is(err, ErrCode) {
		t.Fatalf("wrong code: %v", err)
	}
	if name, err := h.RedeemCode(code); err != nil || name != "lab" {
		t.Fatalf("redeem: %q %v", name, err)
	}
	if _, err := h.RedeemCode(code); !errors.Is(err, ErrCode) {
		t.Fatalf("second use: %v", err)
	}
	late, _, _ := h.NewCode("late")
	h.now = func() time.Time { return time.Now().Add(codeLife + time.Second) }
	if _, err := h.RedeemCode(late); !errors.Is(err, ErrCode) {
		t.Fatalf("expired code: %v", err)
	}
	h.now = time.Now
	if err := h.Add(Node{ID: "n-1", Name: "lab", PrincipalID: "p1", KeyID: "k1"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.NewCode("LAB"); err == nil {
		t.Fatal("a second node of the same name")
	}
	again, err := Open(dir, "c", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !again.PublicKey().Equal(h.PublicKey()) {
		t.Fatal("the grant key changed across a restart")
	}
	if n, err := again.Find("lab"); err != nil || n.ID != "n-1" {
		t.Fatalf("registry after restart: %+v %v", n, err)
	}
	if err := os.WriteFile(filepath.Join(dir, keyFile), []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, "c", nil); err == nil {
		t.Fatal("a damaged grant key was replaced silently")
	}
}

// A call is sent once; a node that takes it and goes quiet leaves it unknown
// (N10); stop and revocation end calls at once.
func TestHub_DispatchOutcomes(t *testing.T) {
	ctx := context.Background()
	call := Call{Command: "echo hi"}

	h := testHub(t, nil)
	if _, err := h.Dispatch(ctx, "n-1", call); !errors.Is(err, ErrOffline) {
		t.Fatalf("never seen: %v", err)
	}
	online(h)
	done := make(chan error, 1)
	go func() { _, err := h.Dispatch(ctx, "n-1", call); done <- err }()
	m := h.Poll(ctx, "n-1", 2*time.Second)
	if m.Type != "execute" || m.Grant == nil {
		t.Fatalf("poll: %+v", m)
	}
	if again := h.Poll(ctx, "n-1", 300*time.Millisecond); again.Type != "idle" {
		t.Fatalf("a delivered call was sent again: %+v", again)
	}
	g, err := Verify(h.PublicKey(), *m.Grant, "c", "n-1", time.Now())
	if err != nil || g.Call.TimeoutSeconds != defaultTimeout {
		t.Fatalf("grant: %+v %v", g, err)
	}
	if err := h.Complete("n-2", g.ID, Result{Status: "done"}); err == nil {
		t.Fatal("another node completed the call")
	}
	h.mu.Lock()
	h.state["n-1"].lastSeen = time.Now().Add(-time.Hour)
	h.mu.Unlock()
	select {
	case err := <-done:
		if !errors.Is(err, ErrUnknownOutcome) {
			t.Fatalf("a lost node: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the dispatch didn't end")
	}
	if err := h.Complete("n-1", g.ID, Result{Status: "done"}); err == nil {
		t.Fatal("a late result was accepted for a call already given up")
	}
	if m := h.Poll(ctx, "n-1", time.Second); m.Type != "cancel" || len(m.Cancel) != 1 || m.Cancel[0] != g.ID {
		t.Fatalf("the node wasn't told to cancel: %+v", m)
	}

	var stop = make(chan struct{})
	stopped := func() bool {
		select {
		case <-stop:
			return true
		default:
			return false
		}
	}
	h = testHub(t, stopped)
	online(h)
	go func() { _, err := h.Dispatch(ctx, "n-1", call); done <- err }()
	h.Poll(ctx, "n-1", 2*time.Second)
	close(stop)
	select {
	case err := <-done:
		if !errors.Is(err, ErrStopped) {
			t.Fatalf("stop: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the stop didn't end the call")
	}
	if m := h.Poll(ctx, "n-1", time.Second); m.Type != "stop" {
		t.Fatalf("poll while stopped: %+v", m)
	}
	if _, err := h.Dispatch(ctx, "n-1", call); !errors.Is(err, ErrStopped) {
		t.Fatalf("dispatch while stopped: %v", err)
	}

	h = testHub(t, nil)
	online(h)
	go func() { _, err := h.Dispatch(ctx, "n-1", call); done <- err }()
	h.Poll(ctx, "n-1", 2*time.Second)
	if _, err := h.Revoke("n-1"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, ErrRevoked) {
			t.Fatalf("revoke: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("revoking didn't end the call")
	}
	if m := h.Poll(ctx, "n-1", time.Second); m.Type != "revoked" {
		t.Fatalf("poll after revoke: %+v", m)
	}
	if _, err := h.Dispatch(ctx, "n-1", call); !errors.Is(err, ErrRevoked) {
		t.Fatalf("dispatch after revoke: %v", err)
	}
}

// fakeBox stands in for a sandbox in tests that never start a command.
type fakeBox struct{ sandbox.Sandbox }

func hexKey(k ed25519.PublicKey) string { return hex.EncodeToString(k) }

func mkdir(t *testing.T, p string) string {
	t.Helper()
	if err := os.MkdirAll(p, 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

// N5, N7: node_run only ever asks, its approval is a person's, and a call
// bound to a node can't be moved to another.
func TestTool_OnlyAsks(t *testing.T) {
	h := testHub(t, nil)
	tool := Tool{Hub: h}
	_, err := tool.Execute(context.Background(), map[string]any{"node": "lab", "command": "echo hi"})
	var ae *agents.ApprovalError
	if !errors.As(err, &ae) || !ae.Request.HumanRequired || ae.Request.Tool != ToolName || ae.Request.Command != "echo hi" {
		t.Fatalf("Execute = %v", err)
	}
	if !strings.Contains(ae.Request.Description, "lab") || ae.Request.Params["node_id"] != "n-1" {
		t.Fatalf("the card doesn't name the machine: %+v", ae.Request)
	}
	if !tool.Spec().HumanOnly || !approvals.AskAlwaysTool(ToolName) || !approvals.ShellAction(ToolName, "echo hi") {
		t.Fatal("node_run isn't human-only and ask-always")
	}
	for name, p := range map[string]map[string]any{
		"unknown node": {"node": "other", "command": "echo"},
		"no command":   {"node": "lab", "command": "  "},
		"escape":       {"node": "lab", "command": "echo", "cwd": "../x"},
		"absolute":     {"node": "lab", "command": "echo", "cwd": "/etc"},
		"drive":        {"node": "lab", "command": "echo", "cwd": `C:\x`},
		"unc":          {"node": "lab", "command": "echo", "cwd": `\\host\share`},
	} {
		if _, err := tool.PrepareApproval(context.Background(), p); err == nil {
			t.Errorf("%s: prepared", name)
		}
	}
	if _, err := tool.ExecuteApproved(context.Background(), map[string]any{"node": "lab", "command": "echo"}); err == nil {
		t.Fatal("an unprepared call ran")
	}
	if _, err := tool.ExecuteApproved(context.Background(), map[string]any{"node": "renamed", "node_id": "n-1", "command": "echo"}); err == nil {
		t.Fatal("a call for another name ran")
	}
}

// N7, and the state folder rule: no isolation, no node.
func TestAgent_Refusals(t *testing.T) {
	ws, state := t.TempDir(), t.TempDir()
	key, _, _ := ed25519.GenerateKey(rand.Reader)
	st := State{Server: "http://127.0.0.1:1", Cluster: "c", NodeID: "n-1", Name: "lab", Key: "k", GrantKey: hexKey(key)}
	if err := SaveState(state, st); err != nil {
		t.Fatal(err)
	}
	if err := SaveState(state, st); err == nil {
		t.Fatal("an enrolment was overwritten")
	}
	ok := AgentOptions{StateDir: state, Workspace: ws, Box: fakeBox{}, Info: sandbox.Info{Level: sandbox.LevelIsolated}}
	for name, o := range map[string]AgentOptions{
		"no sandbox":   {StateDir: state, Workspace: ws},
		"contained":    {StateDir: state, Workspace: ws, Box: fakeBox{}, Info: sandbox.Info{Level: sandbox.LevelContained}},
		"state inside": {StateDir: filepath.Join(ws, "s"), Workspace: ws, Box: fakeBox{}, Info: ok.Info},
		"same folder":  {StateDir: state, Workspace: state, Box: fakeBox{}, Info: ok.Info},
		"ws in state":  {StateDir: state, Workspace: mkdir(t, filepath.Join(state, "ws")), Box: fakeBox{}, Info: ok.Info},
	} {
		if a, err := NewAgent(o); err == nil {
			_ = a.ledger.Close()
			t.Errorf("%s: started", name)
		}
	}
	for _, server := range []string{"http://10.0.0.5:9090", "http://example.com", "ftp://127.0.0.1", "https://host:9443"} {
		if _, _, err := client(server, ""); err == nil {
			t.Errorf("%s accepted without a pin", server)
		}
	}
	a, err := NewAgent(ok)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.ledger.Close() }()
}

// N4 on the node: the folder, the deny list and replay.
func TestAgent_Check(t *testing.T) {
	ws, state := t.TempDir(), t.TempDir()
	mkdir(t, filepath.Join(ws, "sub"))
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	if err := SaveState(state, State{Server: "http://127.0.0.1:1", Cluster: "c", NodeID: "n-1", Key: "k", GrantKey: hexKey(pub)}); err != nil {
		t.Fatal(err)
	}
	a, err := NewAgent(AgentOptions{StateDir: state, Workspace: ws, Box: fakeBox{}, Info: sandbox.Info{Level: sandbox.LevelIsolated}, Deny: []string{"Format "}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.ledger.Close() }()
	grant := func(id, cmd, cwd string) SignedGrant {
		c := Call{Command: cmd, Cwd: cwd, TimeoutSeconds: 5}
		s, _ := Sign(priv, Grant{Version: ProtocolVersion, Cluster: "c", ID: id, Node: "n-1", CallHash: c.Hash(), Call: c,
			IssuedAt: time.Now().UnixMilli(), ExpiresAt: time.Now().Add(time.Minute).UnixMilli()})
		return s
	}
	if _, dir, err := a.check(grant("1", "echo", "sub")); err != nil || !strings.HasSuffix(dir, "sub") {
		t.Fatalf("a good grant: %q %v", dir, err)
	}
	if _, _, err := a.check(grant("1", "echo", "sub")); !errors.Is(err, ErrReplay) {
		t.Fatalf("replay: %v", err)
	}
	for name, tc := range map[string]struct {
		cmd, cwd string
		want     error
	}{
		"parent":  {"echo", "..", ErrFolder},
		"escape":  {"echo", "sub/../..", ErrFolder},
		"missing": {"echo", "nope", ErrFolder},
		"denied":  {"format c:", "", ErrDenied},
	} {
		if _, _, err := a.check(grant("x-"+name, tc.cmd, tc.cwd)); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
}
