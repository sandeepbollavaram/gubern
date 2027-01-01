package cluster

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// twoNodes starts a leader and a follower whose writes go to the leader's
// ApplyHandler over real HTTP.
func twoNodes(t *testing.T, leaderSecret, followerSecret []byte) (leader, follower *member, srv *httptest.Server) {
	t.Helper()
	ln := newRaftNode(t, "L", true)
	if !waitLeader(t, ln, 10*time.Second) {
		t.Fatal("no leader")
	}
	fn := newRaftNode(t, "F", false)
	lrep := NewReplicator(ln, nil)
	lkv := newKV()
	lrep.Register("kv", lkv)
	lrep.RegisterError("taken", errTaken)
	srv = httptest.NewServer(ApplyHandler(leaderSecret, lrep))
	t.Cleanup(srv.Close)
	addr := strings.TrimPrefix(srv.URL, "http://")
	frep := NewReplicator(fn, HTTPForwarder(followerSecret, func(id string) string {
		if id == "L" {
			return addr
		}
		return ""
	}, nil))
	fkv := newKV()
	frep.Register("kv", fkv)
	frep.RegisterError("taken", errTaken)
	if err := ln.AddVoter("F", fn.Addr(), 0); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return fn.LeaderID() == "L" }, "follower sees the leader")
	return &member{ln, lrep, lkv}, &member{fn, frep, fkv}, srv
}

func TestForward_FollowerWritesThroughTheLeaderOverHTTP(t *testing.T) {
	secret := []byte("0123456789abcdef0123456789abcdef")
	leader, follower, _ := twoNodes(t, secret, secret)
	if _, err := follower.rep.Propose(context.Background(), "kv", "claim", kvArgs{"x", "F"}); err != nil {
		t.Fatalf("forwarded write: %v", err)
	}
	if v, _ := follower.kv.get("x"); v != "F" {
		t.Errorf("follower store = %q", v)
	}
	waitFor(t, func() bool { v, _ := leader.kv.get("x"); return v == "F" }, "leader applies it")
	// A coded error crosses HTTP intact.
	_, err := follower.rep.Propose(context.Background(), "kv", "claim", kvArgs{"x", "again"})
	if !errors.Is(err, errTaken) {
		t.Errorf("second claim over HTTP: %v, want errTaken", err)
	}
}

func TestForward_WrongSecretIsRefused(t *testing.T) {
	_, follower, _ := twoNodes(t, []byte("0123456789abcdef0123456789abcdef"), []byte("ffffffffffffffffffffffffffffffff"))
	_, err := follower.rep.Propose(context.Background(), "kv", "put", kvArgs{"k", "v"})
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("err = %v, want a 401 from the leader", err)
	}
	if _, ok := follower.kv.get("k"); ok {
		t.Error("an unauthenticated write was applied")
	}
}

// A captured request can't be replayed later, and an unsigned one is refused.
func TestForward_StaleOrUnsignedRequestsAreRefused(t *testing.T) {
	secret := []byte("0123456789abcdef0123456789abcdef")
	leader, _, srv := twoNodes(t, secret, secret)
	body := []byte(`{"store":"kv","op":"put","args":{"K":"replay","V":"x"}}`)
	old := strconv.FormatInt(time.Now().Add(-5*time.Minute).Unix(), 10)
	for name, hdr := range map[string]map[string]string{
		"stale":    {hdrTime: old, hdrSig: sign(secret, old, body)},
		"unsigned": {hdrTime: strconv.FormatInt(time.Now().Unix(), 10)},
	} {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+ApplyPath, bytes.NewReader(body))
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s request: status %d, want 401", name, resp.StatusCode)
		}
	}
	if _, ok := leader.kv.get("replay"); ok {
		t.Error("a refused request was applied")
	}
}

// A forwarded write that lands on a node that is not the leader is answered
// with 409 and surfaces as ErrNotLeader.
func TestForward_NonLeaderAnswersConflict(t *testing.T) {
	secret := []byte("0123456789abcdef0123456789abcdef")
	_, follower, _ := twoNodes(t, secret, secret)
	srv := httptest.NewServer(ApplyHandler(secret, follower.rep)) // the follower pretends to be asked
	defer srv.Close()
	fwd := HTTPForwarder(secret, func(string) string { return strings.TrimPrefix(srv.URL, "http://") }, nil)
	_, err := fwd(context.Background(), "F", []byte(`{"store":"kv","op":"put","args":{"K":"a","V":"b"}}`))
	if !errors.Is(err, ErrNotLeader) {
		t.Fatalf("err = %v, want ErrNotLeader", err)
	}
}

// A captured write can't be played to another member, such as the next leader,
// nor to the same one after it restarts and has forgotten the nonces it saw.
func TestForward_WriteIsForOneMemberAndRun(t *testing.T) {
	secret := []byte("0123456789abcdef0123456789abcdef")
	leader, follower, srv := twoNodes(t, secret, secret)
	n := 0
	send := func(url, to, run string) (int, string) {
		n++
		body := []byte(`{"store":"kv","op":"put","args":{"K":"for-` + to + `","V":"x"}}`)
		ts, nonce := strconv.FormatInt(time.Now().Unix(), 10), fmt.Sprintf("%032d", n)
		req, _ := http.NewRequest(http.MethodPost, url+ApplyPath, bytes.NewReader(body))
		req.Header.Set(hdrTime, ts)
		req.Header.Set(hdrNonce, nonce)
		req.Header.Set(hdrSig, forwardMAC(secret, "http", forRun(to, run), ts, nonce, body))
		if run != "" {
			req.Header.Set(hdrRun, run)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode, resp.Header.Get(hdrRun)
	}
	if code, run := send(srv.URL, "OLD", ""); code != http.StatusUnauthorized || run != "" {
		t.Errorf("a write for another member: status %d, run %q; want 401 and nothing said", code, run)
	}
	if _, ok := leader.kv.get("for-OLD"); ok {
		t.Error("it was applied")
	}
	code, run := send(srv.URL, "L", "")
	if code != http.StatusPreconditionRequired || len(run) != 32 {
		t.Fatalf("a write for no run in particular: status %d, run %q", code, run)
	}
	if _, ok := leader.kv.get("for-L"); ok {
		t.Error("it was applied")
	}
	// The same process started again: what was signed for the earlier run is
	// refused, though this run has never seen the nonce.
	again := httptest.NewServer(ApplyHandler(secret, leader.rep))
	defer again.Close()
	if code, next := send(again.URL, "L", run); code != http.StatusPreconditionRequired || next == run {
		t.Errorf("a write for an earlier run: status %d, run %q", code, next)
	}
	if _, ok := leader.kv.get("for-L"); ok {
		t.Error("it was applied")
	}
	if code, _ := send(srv.URL, "L", run); code != http.StatusOK {
		t.Errorf("a write for this member and run: status %d", code)
	}
	// A real follower finds its way by itself, also after the restart.
	url := srv.URL
	fwd := HTTPForwarder(secret, func(string) string { return strings.TrimPrefix(url, "http://") }, nil)
	for i, at := range []string{srv.URL, srv.URL, again.URL} {
		url = at
		if _, err := fwd(context.Background(), "L", []byte(`{"store":"kv","op":"put","args":{"K":"real","V":"`+strconv.Itoa(i)+`"}}`)); err != nil {
			t.Errorf("forward %d: %v", i, err)
		}
		if v, _ := leader.kv.get("real"); v != strconv.Itoa(i) {
			t.Errorf("forward %d left %q", i, v)
		}
	}
	_ = follower
}

// Forwarded writes never use the environment's proxy.
func TestForward_IgnoresProxy(t *testing.T) {
	if os.Getenv("FORWARD_PROXY_HELPER") == "1" {
		fwd := HTTPForwarder(make([]byte, 32), func(string) string { return "10.200.200.200:9090" }, nil)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, _ = fwd(ctx, "L", []byte(`{}`))
		return
	}
	var hits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) { hits.Add(1) }))
	defer proxy.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^TestForward_IgnoresProxy$")
	cmd.Env = append(os.Environ(), "FORWARD_PROXY_HELPER=1", "HTTP_PROXY="+proxy.URL, "http_proxy="+proxy.URL, "NO_PROXY=", "no_proxy=")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("helper: %v %s", err, out)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("the proxy saw %d requests", n)
	}
}
