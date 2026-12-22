package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/nodes"
	"github.com/sandeepbollavaram/vortex/internal/sandbox"
)

// passSandbox stands in for an isolating sandbox so the node protocol can be
// tested everywhere; real isolation is tested in internal/sandbox and on the
// real binary.
type passSandbox struct{}

func (passSandbox) Info() sandbox.Info {
	return sandbox.Info{Adapter: "test", Level: sandbox.LevelIsolated}
}
func (passSandbox) Prepare(*exec.Cmd, sandbox.Policy) (sandbox.Process, error) {
	return passProcess{}, nil
}

type passProcess struct{}

func (passProcess) Started(*exec.Cmd) error { return nil }
func (passProcess) Kill()                   {}
func (passProcess) Close()                  {}

type nodeRig struct {
	f       *authzFixture
	hub     *nodes.Hub
	stopped atomic.Bool
	owner   string
	ts      *httptest.Server
}

func newNodeRig(t *testing.T) *nodeRig {
	t.Helper()
	r := &nodeRig{f: newAuthzFixture(t)}
	hub, err := nodes.Open(t.TempDir(), "test-cluster", r.stopped.Load)
	if err != nil {
		t.Fatal(err)
	}
	r.hub = hub
	r.f.s.SetNodeHub(hub)
	_, r.owner = r.f.principal(t, authz.Person, "owner")
	r.ts = httptest.NewServer(r.f.s.srv.Handler)
	t.Cleanup(r.ts.Close)
	return r
}

func (r *nodeRig) code(t *testing.T, name string) string {
	t.Helper()
	rec := r.f.atPCDo(t, http.MethodPost, "/api/nodes/codes", r.owner, `{"name":"`+name+`"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("code = %d %s", rec.Code, rec.Body)
	}
	var out struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return out.Code
}

// start enrols a node and runs its agent; done gets Run's result.
func (r *nodeRig) start(t *testing.T, name string, deny ...string) (st nodes.State, ws string, done chan error) {
	t.Helper()
	st, err := nodes.Enroll(context.Background(), r.ts.URL, "", r.code(t, name))
	if err != nil {
		t.Fatal(err)
	}
	state, ws := t.TempDir(), t.TempDir()
	if err := nodes.SaveState(state, st); err != nil {
		t.Fatal(err)
	}
	agent, err := nodes.NewAgent(nodes.AgentOptions{StateDir: state, Workspace: ws, Box: passSandbox{}, Info: passSandbox{}.Info(), Deny: deny, Log: discardLogger()})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done = make(chan error, 1)
	finished := make(chan struct{})
	go func() { done <- agent.Run(ctx); close(finished) }()
	t.Cleanup(func() { cancel(); <-finished })
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		for _, v := range r.hub.List() {
			if v.ID == st.NodeID && v.Online {
				return st, ws, done
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the node never came online")
		}
	}
}

func (r *nodeRig) run(ctx context.Context, node, command string) (map[string]any, error) {
	tool := nodes.Tool{Hub: r.hub}
	req, err := tool.PrepareApproval(ctx, map[string]any{"node": node, "command": command, "timeout": float64(60)})
	if err != nil {
		return nil, err
	}
	out, err := tool.ExecuteApproved(ctx, req.Params)
	m, _ := out.(map[string]any)
	return m, err
}

// slowThenMark waits several seconds, then writes marker: if it was killed
// in time the file never appears.
func slowThenMark() string {
	if runtime.GOOS == "windows" {
		return "ping -n 8 127.0.0.1 >NUL && echo done> marker.txt"
	}
	return "sleep 7 && echo done > marker.txt"
}

// endsAndNeverMarks waits for the dispatch to fail with want, then long
// enough that a surviving command would have written its marker.
func endsAndNeverMarks(t *testing.T, got chan error, want error, ws string, within time.Duration) {
	t.Helper()
	started := time.Now()
	select {
	case err := <-got:
		if !errors.Is(err, want) {
			t.Fatalf("the call ended with %v, want %v", err, want)
		}
	case <-time.After(within):
		t.Fatalf("the call didn't end within %s", within)
	}
	time.Sleep(time.Until(started.Add(10 * time.Second)))
	if _, err := os.Stat(filepath.Join(ws, "marker.txt")); err == nil {
		t.Fatal("the command survived: it finished after it should have been killed")
	}
}

// N1: off, nothing answers.
func TestNodes_OffByDefault(t *testing.T) {
	f := newAuthzFixture(t)
	_, owner := f.principal(t, authz.Person, "owner")
	for _, c := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/nodes/codes", `{"name":"a"}`},
		{http.MethodGet, "/api/nodes", ""},
		{http.MethodDelete, "/api/nodes/x", ""},
	} {
		if rec := f.atPCDo(t, c.method, c.path, owner, c.body); rec.Code != http.StatusNotFound {
			t.Errorf("%s %s while off = %d", c.method, c.path, rec.Code)
		}
	}
	rec := f.raw(http.MethodPost, "/api/nodes/enroll", `{"version":1,"code":"x"}`, reqOpt{remote: atPCLocal.remote, host: atPCLocal.host})
	if rec.Code != http.StatusNotFound {
		t.Errorf("enroll while off = %d", rec.Code)
	}
}

// N2, N3: codes only at the PC, once, from a private address; a node key does
// nothing but poll and report, and nobody else can do that.
func TestNodes_EnrolmentAndAuthz(t *testing.T) {
	r := newNodeRig(t)
	if rec := r.f.do(http.MethodPost, "/api/nodes/codes", r.owner, `{"name":"lab"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("a remote owner key made a code: %d %s", rec.Code, rec.Body)
	}
	_, operator := r.f.principal(t, authz.Person, "operator")
	if rec := r.f.atPCDo(t, http.MethodPost, "/api/nodes/codes", operator, `{"name":"lab"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("an operator made a code: %d", rec.Code)
	}
	code := r.code(t, "lab")
	// A public address can't redeem it (f.do sends from 203.0.113.7).
	if rec := r.f.do(http.MethodPost, "/api/nodes/enroll", "", `{"version":1,"code":"`+code+`"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("enrolment from a public address = %d", rec.Code)
	}
	if _, err := nodes.Enroll(context.Background(), r.ts.URL, "", "wrong-code"); err == nil {
		t.Fatal("a wrong code enrolled")
	}
	st, err := nodes.Enroll(context.Background(), r.ts.URL, "", code)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := nodes.Enroll(context.Background(), r.ts.URL, "", code); err == nil {
		t.Fatal("a code worked twice")
	}

	local := func(method, path, key, body string) int {
		return r.f.raw(method, path, body, reqOpt{bearer: key, remote: atPCLocal.remote, host: atPCLocal.host}).Code
	}
	for pattern, scope := range routeScopes {
		if scope == authz.NodesConnect {
			continue
		}
		method, path, ok := strings.Cut(pattern, " ")
		if !ok {
			continue
		}
		for strings.Contains(path, "{") {
			i, j := strings.Index(path, "{"), strings.Index(path, "}")
			path = path[:i] + "x" + path[j+1:]
		}
		if got := local(method, path, st.Key, "{}"); got != http.StatusForbidden {
			t.Errorf("a node key on %s = %d, want 403", pattern, got)
		}
	}
	// Nobody but a node can poll: not the owner, not a service with the
	// admin role, and not from a public address.
	_, admin := r.f.principal(t, authz.Service, "admin")
	for name, key := range map[string]string{"owner": r.owner, "admin service": admin} {
		if got := local(http.MethodPost, "/api/node/poll", key, `{"version":1}`); got != http.StatusForbidden {
			t.Errorf("%s polled as a node: %d", name, got)
		}
	}
	if rec := r.f.do(http.MethodPost, "/api/node/poll", st.Key, `{"version":1}`); rec.Code != http.StatusForbidden {
		t.Errorf("a node polled from a public address: %d", rec.Code)
	}
	if got := local(http.MethodPost, "/api/node/poll", st.Key, `{"version":2}`); got != http.StatusBadRequest {
		t.Errorf("another protocol version = %d", got)
	}
}

// N5, N8: an approved call runs once on the node and its output returns; the
// deny list refuses; the emergency stop kills a running command and nothing
// more is sent.
func TestNodes_RunStopAndDeny(t *testing.T) {
	r := newNodeRig(t)
	_, ws, _ := r.start(t, "lab", "forbidden-word")
	ctx := context.Background()
	out, err := r.run(ctx, "lab", "echo from-the-node")
	if err != nil || !strings.Contains(out["stdout"].(string), "from-the-node") || out["exit_code"] != 0 {
		t.Fatalf("run: %v %v", out, err)
	}
	if _, err := r.run(ctx, "lab", "echo forbidden-word"); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("deny list: %v", err)
	}

	got := make(chan error, 1)
	go func() { _, err := r.run(ctx, "lab", slowThenMark()); got <- err }()
	time.Sleep(1500 * time.Millisecond)
	r.stopped.Store(true)
	endsAndNeverMarks(t, got, nodes.ErrStopped, ws, 5*time.Second)
	if _, err := r.run(ctx, "lab", "echo while-stopped"); !errors.Is(err, nodes.ErrStopped) {
		t.Fatalf("dispatch while stopped: %v", err)
	}
	r.stopped.Store(false)
	// After release the node works again, and the stopped call isn't re-run.
	time.Sleep(1500 * time.Millisecond)
	if _, err := r.run(ctx, "lab", "echo after-release"); err != nil {
		t.Fatalf("after release: %v", err)
	}
}

// N9: revoking ends the node at once and kills what it runs.
func TestNodes_Revoke(t *testing.T) {
	r := newNodeRig(t)
	st, ws, done := r.start(t, "lab")
	got := make(chan error, 1)
	go func() { _, err := r.run(context.Background(), "lab", slowThenMark()); got <- err }()
	time.Sleep(1500 * time.Millisecond)
	if rec := r.f.atPCDo(t, http.MethodDelete, "/api/nodes/"+st.NodeID, r.owner, ""); rec.Code != http.StatusOK {
		t.Fatalf("revoke = %d %s", rec.Code, rec.Body)
	}
	select {
	case err := <-done:
		if !errors.Is(err, nodes.ErrRevoked) {
			t.Fatalf("the agent ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the revoked agent kept running")
	}
	endsAndNeverMarks(t, got, nodes.ErrRevoked, ws, 5*time.Second)
	rec := r.f.raw(http.MethodPost, "/api/node/poll", `{"version":1}`, reqOpt{bearer: st.Key, remote: atPCLocal.remote, host: atPCLocal.host})
	if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
		t.Fatalf("a revoked key polled: %d", rec.Code)
	}
}

// A node that loses the control plane stops what it is running.
func TestNodes_LostServerKillsCommands(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the lost-contact limit")
	}
	r := newNodeRig(t)
	_, ws, _ := r.start(t, "lab")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := "ping -n 20 127.0.0.1 >NUL && echo done> marker.txt"
	if runtime.GOOS != "windows" {
		cmd = "sleep 19 && echo done > marker.txt"
	}
	go func() { _, _ = r.run(ctx, "lab", cmd) }()
	time.Sleep(1500 * time.Millisecond)
	r.ts.CloseClientConnections()
	r.ts.Listener.Close()
	time.Sleep(23 * time.Second)
	if _, err := os.Stat(filepath.Join(ws, "marker.txt")); err == nil {
		t.Fatal("the command kept running after the node lost the server")
	}
}

// A code or node credential is only made when it can be recorded (D19).
func TestNodes_NoAuditNoEnrolment(t *testing.T) {
	r := newNodeRig(t)
	cookie := r.f.atPCSession(t, r.owner)
	code := r.code(t, "lab")
	brokenAudit(t, r.f.s)
	if rec := r.f.atPCWith(cookie, http.MethodPost, "/api/nodes/codes", `{"name":"lab2"}`); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("a code with the audit down = %d", rec.Code)
	}
	if _, err := nodes.Enroll(context.Background(), r.ts.URL, "", code); err == nil {
		t.Error("enrolment with the audit down")
	}
	if n := len(r.hub.List()); n != 0 {
		t.Errorf("%d nodes enrolled", n)
	}
}

// The card a person reads names the node, never this server.
func TestNodes_ApprovalViewNamesTheNode(t *testing.T) {
	f := newAuthzFixture(t)
	v := f.s.viewApproval(approvals.Approval{ID: "a", Tool: "node_run", OnNode: &approvals.NodeRef{Name: "lab", ID: "n-1"}})
	if v.Machine.Name != "node lab (n-1)" || v.Machine.TLS != nil {
		t.Fatalf("machine = %+v", v.Machine)
	}
}

// A stray machine grant never makes a person a machine.
func TestNodes_PersonWithStrayGrantKeepsAccess(t *testing.T) {
	if machineSubject(&authz.Subject{ID: "p", Kind: authz.Person, Grants: []authz.Grant{{Scope: authz.NodesConnect}}}) {
		t.Fatal("a person was treated as a machine")
	}
	if !machineSubject(&authz.Subject{ID: "m", Kind: authz.Service, Grants: []authz.Grant{{Scope: authz.NodesConnect}}}) {
		t.Fatal("a node wasn't treated as a machine")
	}
}

// The dispatch is recorded before anything is sent: no record, nothing
// reaches the node (D19). A lot of output still reports as done.
func TestNodes_DispatchRecordedFirstAndOutputCapped(t *testing.T) {
	r := newNodeRig(t)
	var failing atomic.Bool
	var records atomic.Int32
	r.hub.SetRecorder(func(_ context.Context, action, _ string, detail map[string]any) error {
		if failing.Load() {
			return errors.New("disk full")
		}
		if action == "node.call.dispatch" && detail["grant"] != "" {
			records.Add(1)
		}
		return nil
	})
	_, ws, _ := r.start(t, "lab")
	big := strings.Repeat("0123456789abcdef", 64) + "\n"
	if err := os.WriteFile(filepath.Join(ws, "big.txt"), []byte(strings.Repeat(big, 1500)), 0o600); err != nil {
		t.Fatal(err)
	}
	read := "type big.txt"
	if runtime.GOOS != "windows" {
		read = "cat big.txt"
	}
	out, err := r.run(context.Background(), "lab", read)
	if err != nil || !strings.Contains(out["stdout"].(string), "cut by the node") {
		t.Fatalf("large output: %v", err)
	}
	if records.Load() != 1 {
		t.Fatalf("%d dispatch records", records.Load())
	}
	failing.Store(true)
	if _, err := r.run(context.Background(), "lab", "echo ran> marker.txt"); !errors.Is(err, nodes.ErrNotRecorded) {
		t.Fatalf("dispatch with no audit: %v", err)
	}
	time.Sleep(1500 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(ws, "marker.txt")); err == nil {
		t.Fatal("an unrecorded command ran")
	}
}
