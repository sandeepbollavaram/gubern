package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/audit"
	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/nodes"
)

// E10 stage 1, independent review: the control plane against a hostile node
// and hostile callers.

// e10Enrol enrols a node over HTTP without running an agent: the caller holds
// the node's key, as a hostile node would.
func e10Enrol(t *testing.T, r *nodeRig, name string) nodes.State {
	t.Helper()
	st, err := nodes.Enroll(context.Background(), r.ts.URL, "", r.code(t, name))
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// e10Post sends one request to the real listener with the node's key.
func e10Post(t *testing.T, r *nodeRig, key, path, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, r.ts.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// One request with a node's key: a result for a call nobody waits for, with a
// huge grant id. It must not damage the audit log: an entry longer than the
// log reader's line limit makes the log unreadable, so the next start can't
// open it and verification fails for good.
func TestE10_NodeResultCannotCorruptTheAuditLog(t *testing.T) {
	for name, id := range map[string]string{
		// JSON escaping turns each '<' into six bytes on disk.
		"escaped": strings.Repeat("<", 200_000),
		// Plain letters filling the request limit.
		"plain": strings.Repeat("a", (1<<20)-120),
	} {
		t.Run(name, func(t *testing.T) {
			r := newNodeRig(t)
			path := filepath.Join(t.TempDir(), "audit.log")
			al, err := audit.NewLog(path, []byte("e10-key"))
			if err != nil {
				t.Fatal(err)
			}
			r.f.s.SetAuditLog(al)
			st := e10Enrol(t, r, "lab")
			if err := al.Verify(); err != nil {
				t.Fatalf("control: the log verifies before: %v", err)
			}
			body := `{"version":1,"grant_id":"` + id + `","result":{"status":"done","exit_code":0}}`
			status, answer := e10Post(t, r, st.Key, "/api/node/result", body)
			t.Logf("result answered %d %.80q (request %d bytes)", status, answer, len(body))
			fi, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("audit log is now %d bytes", fi.Size())
			verr := al.Verify()
			_, oerr := audit.NewLog(path, []byte("e10-key"))
			if verr != nil || oerr != nil {
				t.Fatalf("FINDING: one result from a node key made the audit log unreadable: verify: %v; reopening it (as a server start does): %v", verr, oerr)
			}
		})
	}
}

// What a node can write into the audit log through orphan results is bounded.
func TestE10_NodeOrphanResultIDIsBounded(t *testing.T) {
	r := newNodeRig(t)
	path := filepath.Join(t.TempDir(), "audit.log")
	al, err := audit.NewLog(path, []byte("e10-key"))
	if err != nil {
		t.Fatal(err)
	}
	r.f.s.SetAuditLog(al)
	st := e10Enrol(t, r, "lab")
	before, _ := os.Stat(path)
	forged := strings.Repeat("z", 100_000)
	e10Post(t, r, st.Key, "/api/node/result", `{"version":1,"grant_id":"`+forged+`","result":{"status":"done"}}`)
	after, _ := os.Stat(path)
	if grew := after.Size() - before.Size(); grew > 4096 {
		t.Fatalf("FINDING: an id the server never issued (100000 bytes) was written into the audit log: it grew %d bytes", grew)
	}
}

// A request relayed by a proxy on this computer carries a forwarded header
// naming a public client. Node routes are for this machine and private
// networks only (owner condition: no public exposure).
func TestE10_RelayedPublicClientCannotEnrolOrPoll(t *testing.T) {
	r := newNodeRig(t)
	code := r.code(t, "lab")
	relayed := reqOpt{remote: atPCLocal.remote, host: atPCLocal.host, relayed: true} // X-Forwarded-For: 198.51.100.9
	rec := r.f.raw(http.MethodPost, "/api/nodes/enroll", `{"version":1,"code":"`+code+`"}`, relayed)
	if rec.Code != http.StatusCreated {
		return // refused: good
	}
	var out nodes.EnrollResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	relayed.bearer = out.Key
	done := make(chan int, 1)
	go func() {
		done <- r.f.raw(http.MethodPost, "/api/node/poll", `{"version":1}`, relayed).Code
	}()
	poll := <-done
	t.Fatalf("FINDING: a public client relayed by a local proxy (X-Forwarded-For: 198.51.100.9) enrolled a node (201) and polled (%d)", poll)
}

// Addresses that aren't this machine or a private network are refused.
func TestE10_PublicAddressShapesRefused(t *testing.T) {
	r := newNodeRig(t)
	code := r.code(t, "lab")
	for _, remote := range []string{
		"203.0.113.7:1", "[::ffff:203.0.113.7]:1", "[2001:db8::1]:1", "100.64.0.1:1", "0.0.0.0:1", "[::]:1", "garbage", "", "224.0.0.1:1", "172.32.0.1:1",
	} {
		rec := r.f.raw(http.MethodPost, "/api/nodes/enroll", `{"version":1,"code":"`+code+`"}`, reqOpt{remote: remote, host: "example"})
		if rec.Code != http.StatusForbidden {
			t.Errorf("FINDING: enrolment from %q = %d", remote, rec.Code)
		}
	}
	// The code is still unused.
	if rec := r.f.raw(http.MethodPost, "/api/nodes/enroll", `{"version":1,"code":"`+code+`"}`, reqOpt{remote: atPCLocal.remote, host: atPCLocal.host}); rec.Code != http.StatusCreated {
		t.Fatalf("control: %d %s", rec.Code, rec.Body)
	}
}

// Guessing is rate limited, a code is used once even under a race, and every
// bad code answers the same way.
func TestE10_EnrolmentRaceAndRateLimit(t *testing.T) {
	r := newNodeRig(t)
	code := r.code(t, "lab")
	var mu sync.Mutex
	got := map[int]int{}
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := r.f.raw(http.MethodPost, "/api/nodes/enroll", `{"version":1,"code":"`+code+`"}`, reqOpt{remote: atPCLocal.remote, host: atPCLocal.host})
			mu.Lock()
			got[rec.Code]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	if got[http.StatusCreated] != 1 || got[http.StatusTooManyRequests] < 6 || len(r.hub.List()) != 1 {
		t.Fatalf("FINDING: racing one code: %v, %d nodes", got, len(r.hub.List()))
	}
}

// A node's key reaches nothing but its own protocol, on the handlers that
// sit outside the route table too, and by every way of presenting it.
func TestE10_NodeKeyReachesNothingElse(t *testing.T) {
	r := newNodeRig(t)
	reached := false
	r.f.s.SetStudioHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { reached = true }))
	st := e10Enrol(t, r, "lab")
	local := reqOpt{bearer: st.Key, remote: atPCLocal.remote, host: atPCLocal.host, guard: true}
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/studio/"}, {http.MethodGet, "/studio/terminal"}, {http.MethodPost, "/studio/db/query"},
		{http.MethodGet, "/api/me"}, {http.MethodPost, "/api/session"}, {http.MethodPost, "/api/session/step-up"},
		{http.MethodGet, "/api/agents/comms/stream"}, {http.MethodGet, "/metrics"}, {http.MethodPost, "/internal/shutdown"},
		{http.MethodPost, "/v1/chat/completions"}, {http.MethodPost, "/api/emergency-stop"},
	} {
		rec := r.f.raw(c.method, c.path, "{}", local)
		if rec.Code != http.StatusForbidden {
			t.Errorf("FINDING: node key on %s %s = %d", c.method, c.path, rec.Code)
		}
		if len(rec.Result().Cookies()) != 0 {
			t.Errorf("FINDING: node key got a cookie from %s", c.path)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	req.RemoteAddr, req.Host = atPCLocal.remote, atPCLocal.host
	req.Header.Set("X-API-Key", st.Key)
	if rec := serve(r.f.s, req); rec.Code != http.StatusForbidden {
		t.Errorf("FINDING: node key as X-API-Key on /api/status = %d", rec.Code)
	}
	if reached {
		t.Error("FINDING: the Studio handler ran for a node key")
	}
}

// One node can't take or complete another node's call.
func TestE10_NodeCannotCompleteAnothersCall(t *testing.T) {
	r := newNodeRig(t)
	a, b := e10Enrol(t, r, "alpha"), e10Enrol(t, r, "beta")
	poll := func(key string) nodes.Message {
		_, body := e10Post(t, r, key, "/api/node/poll", `{"version":1}`)
		var m nodes.Message
		_ = json.Unmarshal([]byte(body), &m)
		return m
	}
	first := make(chan nodes.Message, 1)
	go func() { first <- poll(a.Key) }()
	time.Sleep(500 * time.Millisecond)
	got := make(chan string, 1)
	go func() {
		out, err := r.run(context.Background(), "alpha", "echo for-alpha")
		if err != nil {
			got <- err.Error()
			return
		}
		got <- out["stdout"].(string)
	}()
	m := <-first
	if m.Type != "execute" {
		t.Fatalf("alpha polled %q", m.Type)
	}
	var g nodes.Grant
	if err := json.Unmarshal(m.Grant.Payload, &g); err != nil {
		t.Fatal(err)
	}
	if other := poll(b.Key); other.Type != "idle" {
		t.Fatalf("FINDING: beta was sent %q", other.Type)
	}
	res := func(key, out string) int {
		code, _ := e10Post(t, r, key, "/api/node/result", `{"version":1,"grant_id":"`+g.ID+`","result":{"status":"done","stdout":"`+out+`"}}`)
		return code
	}
	if code := res(b.Key, "forged-by-beta"); code != http.StatusConflict {
		t.Fatalf("FINDING: beta completed alpha's call: %d", code)
	}
	if code := res(a.Key, "real"); code != http.StatusOK {
		t.Fatalf("alpha's result = %d", code)
	}
	if out := <-got; out != "real" {
		t.Fatalf("FINDING: the run got %q", out)
	}
	if code := res(a.Key, "again"); code != http.StatusConflict {
		t.Fatalf("FINDING: a second result was accepted: %d", code)
	}
}

// Removing a node must cut it off even when the node registry can't be
// written: revocation only narrows.
func TestE10_RevokeWorksWhenTheRegistryCannotBeWritten(t *testing.T) {
	f := newAuthzFixture(t)
	dir := t.TempDir()
	hub, err := nodes.Open(dir, "test-cluster", nil)
	if err != nil {
		t.Fatal(err)
	}
	r := &nodeRig{f: f, hub: hub}
	f.s.SetNodeHub(hub)
	_, r.owner = f.principal(t, authz.Person, "owner")
	r.ts = httptest.NewServer(f.s.srv.Handler)
	t.Cleanup(r.ts.Close)
	st := e10Enrol(t, r, "lab")
	// The temporary file the registry is written through can't be created.
	if err := os.Mkdir(filepath.Join(dir, "nodes.json.tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	rec := f.atPCDo(t, http.MethodDelete, "/api/nodes/"+st.NodeID, r.owner, "")
	t.Logf("revoke = %d %s", rec.Code, strings.TrimSpace(rec.Body.String()))
	code, body := e10Post(t, r, st.Key, "/api/node/poll", `{"version":1}`)
	if code == http.StatusOK && !strings.Contains(body, `"revoked"`) {
		t.Fatalf("FINDING: revoke answered %d and the node's key still works (poll %d %s)", rec.Code, code, strings.TrimSpace(body))
	}
}

// A node whose key or identity was revoked by the ordinary key or identity
// path (not DELETE /api/nodes) gets nothing more, a poll it already holds
// open included.
func TestE10_KeyRevocationStopsAHeldPoll(t *testing.T) {
	r := newNodeRig(t)
	st := e10Enrol(t, r, "lab")
	n, err := r.hub.Find(st.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	held := make(chan string, 1)
	go func() {
		_, body := e10Post(t, r, st.Key, "/api/node/poll", `{"version":1}`)
		held <- body
	}()
	time.Sleep(500 * time.Millisecond)
	if rec := r.f.atPCDo(t, http.MethodDelete, "/api/keys/"+n.KeyID, r.owner, ""); rec.Code != http.StatusOK {
		t.Fatalf("revoking the key = %d %s", rec.Code, rec.Body)
	}
	if code, _ := e10Post(t, r, st.Key, "/api/node/poll", `{"version":1}`); code != http.StatusUnauthorized {
		t.Fatalf("control: a new poll with the revoked key = %d", code)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	go func() { _, _ = r.run(ctx, "lab", "echo sent-after-revocation") }()
	body := <-held
	if strings.Contains(body, `"execute"`) {
		t.Fatalf("FINDING: a command approved after the node's key was revoked was still delivered to the poll it held open")
	}
}

// A call to a node that isn't connected is not recorded as sent.
func TestE10_DispatchRecordSaysWhenNothingWasSent(t *testing.T) {
	r := newNodeRig(t)
	e10Enrol(t, r, "lab")
	var mu sync.Mutex
	var actions []string
	r.hub.SetRecorder(func(_ context.Context, action, _ string, _ map[string]any) error {
		mu.Lock()
		defer mu.Unlock()
		actions = append(actions, action)
		return nil
	})
	// Enrolled, never polled: offline.
	if _, err := r.run(context.Background(), "lab", "echo never"); !errors.Is(err, nodes.ErrOffline) {
		t.Fatalf("err = %v", err)
	}
	if len(actions) == 1 && actions[0] == "node.call.dispatch" {
		t.Fatalf("FINDING: the only record of a command that was never sent is %q; nothing records that it didn't go", actions[0])
	}
}
