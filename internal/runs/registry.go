// Package runs keeps agent runs alive across a cluster (Track P.3).
//
// Every /agent run is recorded in a replicated registry with the node that
// runs it, a lease that node keeps renewing, and the run's latest checkpoint.
// When a node dies its leases run out. Each surviving node computes the same
// new home for the run, by rendezvous hashing of the session id over the live
// nodes (so a session's runs stay together), and that node claims the run
// with a conditional write that only one claim can win, then resumes it from
// the checkpoint. Nothing that may already have run is repeated, and an
// approval decided while the run was moving is used once (see approvals'
// Consume and Reuse).
package runs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"sync"
	"time"
)

// StoreName is the registry's name in the replicated log.
const StoreName = "runs"

// Run statuses.
const (
	StatusRunning = "running"
	StatusDone    = "done"
	StatusFailed  = "failed"
	StatusMoved   = "moved" // claimed by another node after its node died
)

// Default timing.
const (
	DefaultLease = 20 * time.Second
	DefaultRenew = 5 * time.Second
)

// ErrNotClaimable is returned when a claim loses: the run finished, its
// lease is still live, or another node claimed it first.
var ErrNotClaimable = errors.New("runs: the run can't be claimed (finished, still owned, or claimed by another node)")

// ErrorCodes maps Apply's error codes to sentinels for the cluster.
func ErrorCodes() map[string]error { return map[string]error{"run_not_claimable": ErrNotClaimable} }

type codedErr struct {
	code string
	err  error
}

func (e *codedErr) Error() string { return e.err.Error() }
func (e *codedErr) Code() string  { return e.code }
func (e *codedErr) Unwrap() error { return e.err }

// Run is one replicated run record.
type Run struct {
	ID         string          `json:"id"`
	Session    string          `json:"session"`
	Principal  string          `json:"principal,omitempty"`
	Message    string          `json:"message"`
	Node       string          `json:"node"`
	Status     string          `json:"status"`
	LeaseUntil time.Time       `json:"lease_until"`
	Checkpoint json.RawMessage `json:"checkpoint,omitempty"`
	MovedTo    string          `json:"moved_to,omitempty"` // the node that claimed it
	ResumedAs  string          `json:"resumed_as,omitempty"`
	StartedAt  time.Time       `json:"started_at"`
}

// Proposer replicates a write (the cluster Replicator).
type Proposer interface {
	Propose(ctx context.Context, store, op string, args any) ([]byte, error)
	NodeID() string
}

// Registry is the replicated run registry. Apply is deterministic: lease
// times come from the command's time (the leader's clock).
type Registry struct {
	mu    sync.RWMutex
	runs  map[string]*Run
	lease time.Duration
}

// NewRegistry returns an empty registry with the given lease (0: default).
func NewRegistry(lease time.Duration) *Registry {
	if lease <= 0 {
		lease = DefaultLease
	}
	return &Registry{runs: map[string]*Run{}, lease: lease}
}

type registerArgs struct {
	Run Run `json:"run"`
}
type checkpointArgs struct {
	ID         string          `json:"id"`
	Checkpoint json.RawMessage `json:"checkpoint"`
}
type renewArgs struct {
	Node string   `json:"node"`
	IDs  []string `json:"ids"`
}
type finishArgs struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}
type claimArgs struct {
	ID        string `json:"id"`
	Owner     string `json:"owner"` // the node the claimer believes holds it
	NewNode   string `json:"new_node"`
	ResumedAs string `json:"resumed_as"`
}

// Apply performs one replicated change.
func (r *Registry) Apply(op string, args []byte, at time.Time, _ string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch op {
	case "register":
		var a registerArgs
		if err := json.Unmarshal(args, &a); err != nil {
			return nil, err
		}
		run := a.Run
		run.Status, run.LeaseUntil, run.StartedAt = StatusRunning, at.Add(r.lease), at
		r.runs[run.ID] = &run
	case "checkpoint":
		var a checkpointArgs
		if err := json.Unmarshal(args, &a); err != nil {
			return nil, err
		}
		if run := r.runs[a.ID]; run != nil && run.Status == StatusRunning {
			run.Checkpoint = a.Checkpoint
		}
	case "renew":
		var a renewArgs
		if err := json.Unmarshal(args, &a); err != nil {
			return nil, err
		}
		for _, id := range a.IDs {
			if run := r.runs[id]; run != nil && run.Status == StatusRunning && run.Node == a.Node {
				run.LeaseUntil = at.Add(r.lease)
			}
		}
	case "finish":
		var a finishArgs
		if err := json.Unmarshal(args, &a); err != nil {
			return nil, err
		}
		if run := r.runs[a.ID]; run != nil && run.Status == StatusRunning {
			run.Status = a.Status
		}
	case "claim":
		var a claimArgs
		if err := json.Unmarshal(args, &a); err != nil {
			return nil, err
		}
		run := r.runs[a.ID]
		if run == nil || run.Status != StatusRunning || run.Node != a.Owner || at.Before(run.LeaseUntil) {
			return nil, &codedErr{"run_not_claimable", ErrNotClaimable}
		}
		run.Status, run.MovedTo, run.ResumedAs = StatusMoved, a.NewNode, a.ResumedAs
		return json.Marshal(run)
	default:
		return nil, fmt.Errorf("runs: unknown op %q", op)
	}
	return nil, nil
}

// Get returns a copy of run id.
func (r *Registry) Get(id string) (Run, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	run, ok := r.runs[id]
	if !ok {
		return Run{}, false
	}
	return *run, true
}

// Running returns every run still marked running, oldest first.
func (r *Registry) Running() []Run {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []Run
	for _, run := range r.runs {
		if run.Status == StatusRunning {
			out = append(out, *run)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartedAt.Before(out[j].StartedAt) })
	return out
}

// Snapshot writes the registry. Finished runs older than a day are dropped
// so the registry stays small.
func (r *Registry) Snapshot(w io.Writer) error {
	r.mu.RLock()
	defer r.mu.RUnlock()
	cut := time.Time{}
	for _, run := range r.runs {
		if run.StartedAt.After(cut) {
			cut = run.StartedAt
		}
	}
	cut = cut.Add(-24 * time.Hour)
	keep := make([]*Run, 0, len(r.runs))
	for _, run := range r.runs {
		if run.Status == StatusRunning || run.StartedAt.After(cut) {
			keep = append(keep, run)
		}
	}
	sort.Slice(keep, func(i, j int) bool { return keep[i].ID < keep[j].ID })
	return json.NewEncoder(w).Encode(keep)
}

// Restore replaces the registry with a snapshot.
func (r *Registry) Restore(rd io.Reader) error {
	data, err := io.ReadAll(rd)
	if err != nil {
		return err
	}
	var list []*Run
	if len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, &list); err != nil {
			return fmt.Errorf("runs: restore: %w", err)
		}
	}
	m := make(map[string]*Run, len(list))
	for _, run := range list {
		m[run.ID] = run
	}
	r.mu.Lock()
	r.runs = m
	r.mu.Unlock()
	return nil
}

// Home returns the node a session's runs belong on among the live nodes, by
// rendezvous (highest random weight) hashing: every node computes the same
// answer, and when a node leaves only its sessions move.
func Home(session string, nodes []string) string {
	best, bestW := "", uint64(0)
	for _, n := range nodes {
		h := sha256.Sum256([]byte(session + "\x00" + n))
		w := binary.BigEndian.Uint64(h[:8])
		if best == "" || w > bestW || (w == bestW && n < best) {
			best, bestW = n, w
		}
	}
	return best
}
