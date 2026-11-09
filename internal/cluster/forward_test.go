package cluster

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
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
