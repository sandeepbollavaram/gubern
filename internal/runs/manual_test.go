package runs

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// localProposer applies commands straight to a registry with a controllable
// clock (a one-node cluster).
type localProposer struct {
	id  string
	reg *Registry
	now *time.Time
}

func (p localProposer) NodeID() string { return p.id }
func (p localProposer) Propose(_ context.Context, store, op string, args any) ([]byte, error) {
	b, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	return p.reg.Apply(op, b, *p.now, p.id)
}

// After a node restarts, a person may resume its interrupted run by hand,
// unless the cluster already moved it elsewhere; and once resumed by hand,
// no other node takes it over. Either way it runs once.
func TestClaimManual_OnlyOneResumeWins(t *testing.T) {
	now := time.Unix(1000, 0)
	reg := NewRegistry(10 * time.Second)
	a := NewNode(NodeConfig{Registry: reg, Proposer: localProposer{"A", reg, &now}, Live: func() []string { return []string{"A", "B"} }})
	b := NewNode(NodeConfig{Registry: reg, Proposer: localProposer{"B", reg, &now}, Live: func() []string { return []string{"B"} },
		Resume: func(context.Context, Run) (string, error) { return "resumed-on-B", nil }})
	ctx := context.Background()

	// Case 1: B moved the run while A was down; A's manual resume is refused.
	_ = a.Started(ctx, "r1", "s1", "sandy", "/agent x")
	_ = a.Checkpointed(ctx, "r1", []byte(`{"task":"x"}`))
	now = now.Add(time.Minute)
	b.Tick(ctx)
	if run, _ := reg.Get("r1"); run.Status != StatusMoved || run.MovedTo != "B" {
		t.Fatalf("B didn't take r1 over: %+v", run)
	}
	if err := a.ClaimManual(ctx, "r1"); err == nil || !strings.Contains(err.Error(), "node B") {
		t.Fatalf("manual resume of a moved run: %v", err)
	}

	// Case 2: A resumes its run by hand first; B then leaves it alone.
	_ = a.Started(ctx, "r2", "s2", "sandy", "/agent y")
	_ = a.Checkpointed(ctx, "r2", []byte(`{"task":"y"}`))
	now = now.Add(time.Minute)
	if err := a.ClaimManual(ctx, "r2"); err != nil {
		t.Fatalf("manual resume: %v", err)
	}
	b.Tick(ctx)
	if run, _ := reg.Get("r2"); run.MovedTo != "A" {
		t.Fatalf("r2 moved to %q after the manual resume, want A", run.MovedTo)
	}

	// A run from before the cluster (not in the registry) isn't blocked.
	if err := a.ClaimManual(ctx, "older-run"); err != nil {
		t.Errorf("unknown run: %v", err)
	}
	// A live lease is never claimed.
	_ = a.Started(ctx, "r3", "s3", "sandy", "/agent z")
	if err := b.ClaimManual(ctx, "r3"); err == nil {
		t.Error("a run with a live lease was claimed")
	}
}
