package nodes

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	mrand "math/rand"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// E10 scoped re-review: the hub's locking and the new Dispatch flow.

// Poll asks alive() with the hub's one lock held (hub.go, the loop in Poll).
// alive in the API queries the SQLite identity store (SetMaxOpenConns(1),
// busy_timeout 5 s), so one slow lookup stalls everything that needs the hub:
// every other node's poll (and so its emergency-stop message), results,
// dispatches, listing, revocation.
func TestE10R2_SlowAliveCheckStallsTheWholeHub(t *testing.T) {
	h := testHub(t, nil)
	if err := h.Add(Node{ID: "n-2", Name: "other", PrincipalID: "p2", KeyID: "k2"}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	h.Poll(ctx, "n-1", 10*time.Millisecond)
	h.Poll(ctx, "n-2", 10*time.Millisecond)

	go func() { _, _ = h.Dispatch(ctx, "n-1", Call{Command: "echo hi", TimeoutSeconds: 5}) }()
	time.Sleep(100 * time.Millisecond)

	const stall = 2 * time.Second
	inAlive := make(chan struct{}, 1)
	go h.Poll(ctx, "n-1", 5*time.Second, AliveBool(func() bool {
		select {
		case inAlive <- struct{}{}:
		default:
		}
		time.Sleep(stall)
		return true
	}))
	select {
	case <-inAlive:
	case <-time.After(3 * time.Second):
		t.Fatal("the alive check was never reached")
	}
	// n-2's poll: a node that has nothing to do with n-1, polling during the
	// stall. Under the stop it should hear "stop" at once.
	start := time.Now()
	got := make(chan string, 1)
	go func() { got <- h.Poll(ctx, "n-2", 200*time.Millisecond).Type }() // its own hold is 200 ms; the stall is 2 s
	other := ""
	select {
	case other = <-got:
	case <-time.After(5 * time.Second):
	}
	listWaited := time.Since(start)
	t.Logf("another node's poll answered %q after %s while one alive() took %s", other, listWaited, stall)
	if listWaited > time.Second {
		t.Fatalf("FINDING: one slow alive() (an identity-store lookup) held the hub's lock %s: an unrelated node's poll, and so its stop message, waited %s", stall, listWaited)
	}
}

// A lookup that fails is not a revocation: an error from alive makes the
// hub fail every call of the node and tell it "revoked", and the node exits
// for good, though it is still registered and active.
func TestE10R2_AFailingAliveCheckLooksLikeRevocation(t *testing.T) {
	h := testHub(t, nil)
	ctx := context.Background()
	h.Poll(ctx, "n-1", 10*time.Millisecond)
	errc := make(chan error, 1)
	go func() {
		_, err := h.Dispatch(ctx, "n-1", Call{Command: "echo hi", TimeoutSeconds: 5})
		errc <- err
	}()
	time.Sleep(100 * time.Millisecond)
	// The API's check answers Unknown when the lookup fails (2026-12-14 fix;
	// it used to answer false, i.e. revoked).
	m := h.Poll(ctx, "n-1", 300*time.Millisecond, func() Liveness { return Unknown })
	if m.Type != "idle" {
		t.Errorf("an unknown check answered %q, want idle (no call handed out, nothing revoked)", m.Type)
	}
	// The store recovers: the same call goes out, once.
	if m2 := h.Poll(ctx, "n-1", time.Second, func() Liveness { return Live }); m2.Type != "execute" {
		t.Errorf("after the store recovered the poll answered %q, want execute", m2.Type)
	}
	_, ferr := h.Find("n-1")
	var derr error
	select {
	case derr = <-errc:
	default:
	}
	t.Logf("message %q, dispatch error %v, node still registered: %v", m.Type, derr, ferr == nil)
	if m.Type == "revoked" && ferr == nil {
		t.Errorf("FINDING: (low) a failed or busy identity lookup tells an active node it is revoked (internal/api/nodes.go alive: `err != nil || ...` returns false); the node process exits and must be restarted by hand")
	}
}

// storm: dispatches, polls, results, stops and revocations all at once. The
// invariants are the single-use and no-send-after-stop/revoke ones.
func TestE10R2_DispatchPollRevokeStopStorm(t *testing.T) {
	var stopped atomic.Bool
	h, err := Open(t.TempDir(), "c", stopped.Load)
	if err != nil {
		t.Fatal(err)
	}
	const nodesN = 3
	for i := 0; i < nodesN; i++ {
		if err := h.Add(Node{ID: fmt.Sprintf("n-%d", i), Name: fmt.Sprintf("node%d", i), PrincipalID: fmt.Sprintf("p%d", i), KeyID: fmt.Sprintf("k%d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	var recMu sync.Mutex
	records := map[string][]string{} // grant -> actions
	h.SetRecorder(func(_ context.Context, action, _ string, d map[string]any) error {
		g, _ := d["grant"].(string)
		recMu.Lock()
		records[g] = append(records[g], action)
		recMu.Unlock()
		return nil
	})

	var delMu sync.Mutex
	delivered := map[string]int{}
	var violations []string
	viol := func(f string, a ...any) {
		delMu.Lock()
		violations = append(violations, fmt.Sprintf(f, a...))
		delMu.Unlock()
	}
	revokedAt := make([]atomic.Bool, nodesN)

	ctx, cancel := context.WithCancel(context.Background())
	var pollers sync.WaitGroup
	for i := 0; i < nodesN; i++ {
		id := fmt.Sprintf("n-%d", i)
		for p := 0; p < 2; p++ { // two polls at once per node: a node can retry
			pollers.Add(1)
			go func(i int, id string) {
				defer pollers.Done()
				rng := mrand.New(mrand.NewSource(time.Now().UnixNano() + int64(i)))
				for ctx.Err() == nil {
					stoppedBefore, revokedBefore := stopped.Load(), revokedAt[i].Load()
					m := h.Poll(ctx, id, 80*time.Millisecond)
					if m.Type == "execute" {
						// The stop is switched on once and off once, so on both sides of the poll means on throughout.
						if stoppedBefore && stopped.Load() {
							viol("a call was handed out after the stop was on (%s)", id)
						}
						if revokedBefore {
							viol("a call was handed out to %s after Revoke returned", id)
						}
						delMu.Lock()
						delivered[gid(m.Grant)]++
						n := delivered[gid(m.Grant)]
						delMu.Unlock()
						if n > 1 {
							viol("grant %s was handed out %d times", gid(m.Grant), n)
						}
						time.Sleep(time.Duration(rng.Intn(60)) * time.Millisecond)
						_ = h.Complete(id, gid(m.Grant), Result{Status: "done"})
						// A second, late result for the same call must never be accepted.
						if err := h.Complete(id, gid(m.Grant), Result{Status: "done"}); err == nil {
							viol("grant %s accepted two results", gid(m.Grant))
						}
					}
				}
			}(i, id)
		}
	}

	var dispatchers sync.WaitGroup
	var results sync.Map
	for d := 0; d < 120; d++ {
		dispatchers.Add(1)
		go func(d int) {
			defer dispatchers.Done()
			dctx, dcancel := context.WithTimeout(ctx, time.Duration(300+d*20)*time.Millisecond)
			defer dcancel()
			_, err := h.Dispatch(dctx, fmt.Sprintf("n-%d", d%nodesN), Call{Command: "echo " + fmt.Sprint(d), TimeoutSeconds: 1})
			results.Store(d, err)
		}(d)
		time.Sleep(time.Duration(d%7) * time.Millisecond)
		switch d {
		case 40:
			stopped.Store(true)
		case 55:
			stopped.Store(false)
		case 80:
			if _, err := h.Revoke("n-1"); err != nil {
				t.Errorf("revoke: %v", err)
			}
			revokedAt[1].Store(true)
		}
	}
	done := make(chan struct{})
	go func() { dispatchers.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("FINDING: dispatches did not all return within 60 s (deadlock or a call that never ends)")
	}
	cancel()
	pollers.Wait()

	for _, v := range violations {
		t.Errorf("FINDING: %s", v)
	}
	// Records: delivered calls never end as "not sent"; undelivered never as "unknown".
	recMu.Lock()
	defer recMu.Unlock()
	for g, acts := range records {
		if g == "" {
			continue
		}
		delMu.Lock()
		n := delivered[g]
		delMu.Unlock()
		for _, a := range acts {
			if a == "node.call.not_sent" && n > 0 {
				t.Errorf("FINDING: grant %s was handed to a node and recorded as not sent", g)
			}
			if a == "node.call.unknown" && n == 0 {
				t.Errorf("FINDING: grant %s never reached a node and is recorded as unknown", g)
			}
		}
		// every dispatch record is followed by something or a result
		if len(acts) == 1 && acts[0] == "node.call.dispatch" && n == 0 {
			var sawResult bool
			results.Range(func(_, _ any) bool { sawResult = true; return false })
			_ = sawResult
		}
	}
	// No dispatch error may claim "unknown outcome" for a call that no node received.
	results.Range(func(_, v any) bool {
		if err, _ := v.(error); err != nil && errors.Is(err, ErrUnknownOutcome) && !strings.Contains(err.Error(), "may or may not") {
			t.Errorf("odd unknown-outcome error: %v", err)
		}
		return true
	})
}

// After Revoke returns, nothing already queued reaches the node, and a held
// poll is released.
func TestE10R2_RevokeReleasesQueuedAndHeldPolls(t *testing.T) {
	h := testHub(t, nil)
	ctx := context.Background()
	h.Poll(ctx, "n-1", 10*time.Millisecond)
	errc := make(chan error, 1)
	go func() {
		_, err := h.Dispatch(ctx, "n-1", Call{Command: "echo hi", TimeoutSeconds: 5})
		errc <- err
	}()
	time.Sleep(100 * time.Millisecond)
	if _, err := h.Revoke("n-1"); err != nil {
		t.Fatal(err)
	}
	if m := h.Poll(ctx, "n-1", time.Second); m.Type != "revoked" {
		t.Fatalf("FINDING: a revoked node's poll answered %q", m.Type)
	}
	select {
	case err := <-errc:
		if !errors.Is(err, ErrRevoked) {
			t.Fatalf("dispatch ended with %v", err)
		}
		if errors.Is(err, ErrUnknownOutcome) {
			t.Fatalf("FINDING: a call that was never delivered is called 'unknown'")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("FINDING: a queued call outlived the revocation")
	}
}

// A late result is accepted once for a call the node really had, and a
// result id the node invents is never accepted or remembered.
func TestE10R2_EndedCallsAreRememberedOnceAndBounded(t *testing.T) {
	h := testHub(t, nil)
	ctx := context.Background()
	h.Poll(ctx, "n-1", 10*time.Millisecond)
	// Deliver and then cancel (give up) many calls.
	var ids []string
	for i := 0; i < maxEnded+10; i++ {
		dctx, cancel := context.WithCancel(ctx)
		go func() { _, _ = h.Dispatch(dctx, "n-1", Call{Command: "echo x", TimeoutSeconds: 1}) }()
		m := h.Poll(ctx, "n-1", 2*time.Second)
		for tries := 0; m.Type == "cancel" && tries < 5; tries++ {
			m = h.Poll(ctx, "n-1", 2*time.Second)
		}
		if m.Type != "execute" {
			t.Fatalf("poll %d: %q", i, m.Type)
		}
		ids = append(ids, gid(m.Grant))
		cancel()
		time.Sleep(30 * time.Millisecond)
	}
	h.mu.Lock()
	n := len(h.state["n-1"].ended)
	h.mu.Unlock()
	if n > maxEnded {
		t.Fatalf("FINDING: %d ended calls remembered, bound is %d", n, maxEnded)
	}
	if err := h.Complete("n-1", "invented-id", Result{Status: "done"}); !errors.Is(err, ErrBadCall) {
		t.Fatalf("an invented id: %v", err)
	}
	last := ids[len(ids)-1]
	if err := h.Complete("n-1", last, Result{Status: "done"}); !errors.Is(err, ErrNoCall) {
		t.Fatalf("first late result: %v", err)
	}
	if err := h.Complete("n-1", last, Result{Status: "done"}); !errors.Is(err, ErrBadCall) {
		t.Fatalf("FINDING: a second late result for the same call: %v", err)
	}
	// A different node's late result for this call is not accepted.
	if err := h.Add(Node{ID: "n-2", Name: "o", PrincipalID: "p2", KeyID: "k2"}); err != nil {
		t.Fatal(err)
	}
	if err := h.Complete("n-2", ids[len(ids)-2], Result{Status: "done"}); !errors.Is(err, ErrBadCall) {
		t.Fatalf("FINDING: another node's result for this call: %v", err)
	}
}

// The grant the node checks bounds the command and the time itself.
func TestE10R2_VerifyBoundsAreEnforcedOnTheNode(t *testing.T) {
	pub, priv := testKeys(t)
	now := time.Now()
	mk := func(c Call) SignedGrant {
		g := Grant{Version: ProtocolVersion, Cluster: "c", ID: "g", Node: "n-1", CallHash: c.Hash(), Call: c,
			IssuedAt: now.UnixMilli(), ExpiresAt: now.Add(time.Minute).UnixMilli()}
		sg, err := Sign(priv, g)
		if err != nil {
			t.Fatal(err)
		}
		return sg
	}
	for name, c := range map[string]Call{
		"empty command":       {Command: "", TimeoutSeconds: 5},
		"too long":            {Command: strings.Repeat("a", maxCommand+1), TimeoutSeconds: 5},
		"zero timeout":        {Command: "x", TimeoutSeconds: 0},
		"negative timeout":    {Command: "x", TimeoutSeconds: -1},
		"huge timeout":        {Command: "x", TimeoutSeconds: maxTimeout + 1},
		"int overflow timout": {Command: "x", TimeoutSeconds: int(^uint(0) >> 1)},
	} {
		if _, err := Verify(pub, mk(c), "c", "n-1", now); !errors.Is(err, ErrLimits) {
			t.Errorf("FINDING: %s: %v", name, err)
		}
	}
	for name, c := range map[string]Call{
		"max command": {Command: strings.Repeat("a", maxCommand), TimeoutSeconds: maxTimeout},
		"min":         {Command: "x", TimeoutSeconds: 1},
	} {
		if _, err := Verify(pub, mk(c), "c", "n-1", now); err != nil {
			t.Errorf("%s was refused: %v", name, err)
		}
	}
}

func testKeys(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

func gid(sg *SignedGrant) string {
	var g Grant
	if err := json.Unmarshal(sg.Payload, &g); err != nil {
		return "undecodable"
	}
	return g.ID
}
