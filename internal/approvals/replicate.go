package approvals

// Replication (Track P.2b, design: docs/design/track-p2-replicated-state.md).
//
// Every write to the store goes through Apply, with the time and origin node
// fixed by the caller. On a single node the Service calls Apply directly with
// its own clock. In a cluster it proposes the write through Raft and every
// node runs the same Apply in the same order, so all copies agree and a
// decision made on any node wins exactly once everywhere.

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
)

// StoreName is the approvals store's name in the replicated log.
const StoreName = "approvals"

// Proposer replicates a write (the cluster Replicator).
type Proposer interface {
	Propose(ctx context.Context, store, op string, args any) ([]byte, error)
	NodeID() string
}

// codedErr keeps an error's identity across nodes (see cluster.CodedError).
type codedErr struct {
	code string
	err  error
}

func (e *codedErr) Error() string { return e.err.Error() }
func (e *codedErr) Code() string  { return e.code }
func (e *codedErr) Unwrap() error { return e.err }

// ErrClusterNotReady is returned by writes on a clustered store before the
// cluster replicator is attached (during startup).
var ErrClusterNotReady = errors.New("approvals: the cluster isn't ready yet; try again in a moment")

// ErrorCodes maps the codes Apply returns to their sentinels, for
// registering with the cluster so errors.Is works on every node.
func ErrorCodes() map[string]error {
	return map[string]error{"approval_not_pending": ErrNotPending, "approval_not_found": ErrNotFound, "approval_not_consumable": ErrNotConsumable}
}

type createArgs struct {
	A     Approval `json:"a"` // id and the action fields; times and status are set by Apply
	TTLms int64    `json:"ttl_ms"`
}

type finishArgs struct {
	ID         string `json:"id"`
	Status     Status `json:"status"`
	DecidedBy  string `json:"decided_by"`
	DecidedVia string `json:"decided_via"`
	Reason     string `json:"reason"`
	// IfDue finishes only an approval already past its expiry at the
	// command's time (expiry).
	IfDue bool `json:"if_due,omitempty"`
}

type orphanArgs struct {
	Node string `json:"node"`
}

type consumeArgs struct {
	ID      string `json:"id,omitempty"`      // a specific approval, or
	Session string `json:"session,omitempty"` // with Hash: reuse an earlier decision
	Hash    string `json:"hash,omitempty"`
	Run     string `json:"run"`
}

// ErrNotConsumable is returned when an approval isn't approved, or another
// run already acted on it.
var ErrNotConsumable = errors.New("approvals: this approval is not approved or was already used")

// Consume marks approved approval id as used by run. It succeeds once: a
// second run (say, one resumed on another node) can't act on it again.
func (s *Service) Consume(ctx context.Context, id, run string) (Approval, error) {
	return s.consume(ctx, consumeArgs{ID: id, Run: run})
}

// Reuse finds an approved, unused approval for exactly this action in the
// session and consumes it for run. A run resumed on another node after its
// first node died uses it instead of asking again; it succeeds once.
func (s *Service) Reuse(ctx context.Context, session, actionHash, run string) (Approval, error) {
	return s.consume(ctx, consumeArgs{Session: session, Hash: actionHash, Run: run})
}

func (s *Service) consume(ctx context.Context, c consumeArgs) (Approval, error) {
	if p, _ := s.replicated(); p != nil {
		if sy, ok := p.(interface{ Sync(context.Context) error }); ok {
			_ = sy.Sync(ctx)
		}
	}
	out, err := s.write(ctx, "consume", c)
	if err != nil {
		return Approval{}, err
	}
	var a Approval
	if err := json.Unmarshal(out, &a); err != nil {
		return Approval{}, err
	}
	// The full human-only rule (connector browser tools included), which
	// the SQL filter above can't express: refused after the fact.
	if a.DecidedVia == AutomaticChannel && needsPerson(a) {
		return Approval{}, &codedErr{"approval_not_consumable", ErrNotConsumable}
	}
	return a, nil
}

// Replicate switches the Service to cluster mode: from now on every write
// goes through p. Call it before the service is used.
func (s *Service) Replicate(p Proposer) {
	s.mu.Lock()
	s.rep, s.self = p, p.NodeID()
	s.mu.Unlock()
}

// CancelOrphans cancels, cluster-wide, the pending approvals this node
// created before it restarted (their runs died with the old process), and
// any left from before the node joined a cluster. It needs a leader.
func (s *Service) CancelOrphans(ctx context.Context) (int, error) {
	p, self := s.replicated()
	if p == nil {
		return 0, nil
	}
	total := 0
	for _, node := range []string{self, ""} {
		out, err := p.Propose(ctx, StoreName, "cancel_orphans", orphanArgs{Node: node})
		if err != nil {
			return total, fmt.Errorf("approvals: cancelling orphaned approvals: %w", err)
		}
		var n int
		_ = json.Unmarshal(out, &n)
		total += n
	}
	return total, nil
}

// Mine reports whether this node created a: always on a single node; in a
// cluster, only on the node whose run (or parked action) is waiting for it.
func (s *Service) Mine(a Approval) bool {
	_, self := s.replicated()
	return self == "" || a.Node == "" || a.Node == self
}

func (s *Service) replicated() (Proposer, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rep, s.self
}

// write runs one store write: through the cluster when replicated,
// otherwise directly with this node's clock.
func (s *Service) write(ctx context.Context, op string, args any) ([]byte, error) {
	if p, _ := s.replicated(); p != nil {
		return p.Propose(ctx, StoreName, op, args)
	}
	if s.opts.Clustered {
		// Opened for a cluster but not attached yet: a local write would
		// never reach the other nodes.
		return nil, ErrClusterNotReady
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	return s.Apply(op, raw, s.now(), "")
}

// owns reports whether this node created a (or the store isn't replicated).
// Hooks and audit entries fire only on the owning node, so a cluster doesn't
// send one notification per node.
func (s *Service) owns(a Approval) bool {
	p, self := s.replicated()
	return p == nil || a.Node == self
}

// Apply performs one write. It must be deterministic: it uses only its
// arguments, at and node, never the clock or a random source.
func (s *Service) Apply(op string, args []byte, at time.Time, node string) ([]byte, error) {
	switch op {
	case "create":
		var c createArgs
		if err := json.Unmarshal(args, &c); err != nil {
			return nil, err
		}
		a := c.A
		// The card rule holds for a replicated create too, not only for
		// Create on the proposing node (doc 38 §13.21 R14-8). Escaping is
		// idempotent, so the action hash still matches; every node runs
		// the same check, so the outcome is the same everywhere.
		vis, err := visibleAction(Action{Description: a.Description, Command: a.Command, Preview: a.Preview})
		if err != nil {
			return nil, err
		}
		a.Description, a.Command, a.Preview = vis.Description, vis.Command, vis.Preview
		if HumanOnlyTool(a.Tool) || AskAlwaysTool(a.Tool) {
			a.HumanRequired = true
		}
		a.Status, a.CreatedAt, a.ExpiresAt, a.Node = Pending, at, at.Add(time.Duration(c.TTLms)*time.Millisecond), node
		a.DecidedAt, a.DecidedBy, a.DecidedVia, a.Reason = nil, "", "", ""
		if _, err := s.db.Exec(`INSERT INTO approvals (`+cols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,NULL,'','','',?,'',?,?,?)`,
			a.ID, a.SessionID, a.Tool, a.Risk, a.Description, a.Command, a.Preview, a.Workspace, a.ActionHash,
			string(a.Status), a.CreatedAt.UnixMilli(), a.ExpiresAt.UnixMilli(), a.Node, a.HumanRequired, a.RecordDescription,
			encodeConsequences(a.Consequences, a.ReviewRequired, a.OnNode)); err != nil {
			return nil, fmt.Errorf("approvals: create: %w", err)
		}
		a.CreatedAt, a.ExpiresAt = time.UnixMilli(a.CreatedAt.UnixMilli()), time.UnixMilli(a.ExpiresAt.UnixMilli())
		if s.owns(a) {
			s.audit("approval.requested", a)
			s.changed(a)
		}
		return json.Marshal(a)

	case "finish":
		var f finishArgs
		if err := json.Unmarshal(args, &f); err != nil {
			return nil, err
		}
		a, err := s.finishAt(f, at)
		if err != nil {
			return nil, err
		}
		return json.Marshal(a)

	case "consume":
		var c consumeArgs
		if err := json.Unmarshal(args, &c); err != nil {
			return nil, err
		}
		// humanOnlyOK: an approval of a human-only tool (HumanOnlyTool) that
		// the automatic channel decided is never consumable, even one stored
		// before Decide refused that (doc 38 BR-H3, defence in depth).
		const humanOnlyOK = ` AND NOT (decided_via = '` + AutomaticChannel + `' AND (human_required = 1 OR tool = 'browse' OR substr(tool, 1, 8) = 'browser_' OR substr(tool, 1, 4) = 'mcp_' OR substr(tool, 1, 6) = 'devops' OR tool IN ('git_push', 'skill_install', 'ollama_pull', 'ollama_remove', 'config_change', 'restore_checkpoint', 'delete_file', 'network_access', 'node_run', 'run_terminal', 'run_command', 'shell', 'exec', 'terminal', 'build_app') OR trim(command) != ''))`
		q := `UPDATE approvals SET consumed_by = ? WHERE id = ? AND status = 'approved' AND consumed_by = ''` + humanOnlyOK
		qargs := []any{c.Run, c.ID}
		if c.ID == "" { // reuse: the oldest approved, unused approval for this exact action
			q = `UPDATE approvals SET consumed_by = ? WHERE id = (SELECT id FROM approvals WHERE session_id = ? AND action_hash = ? AND status = 'approved' AND consumed_by = ''` + humanOnlyOK + ` ORDER BY created_at LIMIT 1)`
			qargs = []any{c.Run, c.Session, c.Hash}
		}
		res, err := s.db.Exec(q, qargs...)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return nil, &codedErr{"approval_not_consumable", ErrNotConsumable}
		}
		rows, err := s.db.Query(`SELECT `+cols+` FROM approvals WHERE consumed_by = ? ORDER BY decided_at DESC LIMIT 1`, c.Run)
		if err != nil {
			return nil, err
		}
		got, err := scanAll(rows)
		if err != nil || len(got) == 0 {
			return nil, fmt.Errorf("approvals: consumed approval not found: %v", err)
		}
		return json.Marshal(got[0])

	case "cancel_orphans":
		var o orphanArgs
		if err := json.Unmarshal(args, &o); err != nil {
			return nil, err
		}
		rows, err := s.db.Query(`SELECT `+cols+` FROM approvals WHERE status = 'pending' AND node = ?`, o.Node)
		if err != nil {
			return nil, err
		}
		stale, err := scanAll(rows)
		if err != nil {
			return nil, err
		}
		n := 0
		for _, a := range stale {
			if _, err := s.finishAt(finishArgs{ID: a.ID, Status: Cancelled, DecidedVia: "system", Reason: "server restarted"}, at); err == nil {
				n++
			}
		}
		return json.Marshal(n)
	}
	return nil, fmt.Errorf("approvals: unknown op %q", op)
}

// finishAt moves a pending approval to a final status at time at. Exactly one
// finish wins; the rest get ErrNotPending with the current status.
func (s *Service) finishAt(f finishArgs, at time.Time) (Approval, error) {
	q := `UPDATE approvals SET status = ?, decided_at = ?, decided_by = ?, decided_via = ?, reason = ? WHERE id = ? AND status = 'pending'`
	qargs := []any{string(f.Status), at.UnixMilli(), f.DecidedBy, f.DecidedVia, f.Reason, f.ID}
	if f.IfDue {
		q += ` AND expires_at <= ?`
		qargs = append(qargs, at.UnixMilli())
	}
	res, err := s.db.Exec(q, qargs...)
	if err != nil {
		return Approval{}, err
	}
	// Settled: card text with typed values or page content isn't kept.
	if n, _ := res.RowsAffected(); n == 1 {
		w, err := s.db.Exec(withholdSettled+` AND id = ?`, f.ID)
		if err != nil {
			return Approval{}, err
		}
		if k, _ := w.RowsAffected(); k > 0 {
			s.dropOldPages()
		}
	}
	cur, gerr := s.Get(f.ID)
	if gerr != nil {
		return Approval{}, &codedErr{"approval_not_found", ErrNotFound}
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return cur, &codedErr{"approval_not_pending", fmt.Errorf("%w (%s)", ErrNotPending, cur.Status)}
	}
	if s.owns(cur) {
		s.audit("approval."+string(cur.Status), cur)
		s.changed(cur)
	}
	return cur, nil
}

// Snapshot writes every approval as one JSON object per line.
func (s *Service) Snapshot(w io.Writer) error {
	rows, err := s.db.Query(`SELECT ` + cols + ` FROM approvals ORDER BY created_at, id`)
	if err != nil {
		return err
	}
	all, err := scanAll(rows)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(w)
	for _, a := range all {
		if err := enc.Encode(a); err != nil {
			return err
		}
	}
	return nil
}

// Restore replaces every approval with the snapshot's.
func (s *Service) Restore(r io.Reader) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`DELETE FROM approvals`); err != nil {
		return err
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 16<<20)
	for sc.Scan() {
		if len(sc.Bytes()) == 0 {
			continue
		}
		var a Approval
		if err := json.Unmarshal(sc.Bytes(), &a); err != nil {
			return fmt.Errorf("approvals: restore: %w", err)
		}
		// A restored card follows the card rule (doc 38 §13.21 R14-8):
		// escaped, and a pending one too large to show whole is closed
		// rather than left for a person to approve unseen.
		vis, verr := visibleAction(Action{Description: a.Description, Command: a.Command, Preview: a.Preview})
		a.Description, a.Command, a.Preview = vis.Description, vis.Command, vis.Preview
		if verr != nil && a.Status == Pending {
			now := time.Now()
			a.Status, a.DecidedAt, a.Reason = Cancelled, &now, "card too large to show whole"
		}
		if HumanOnlyTool(a.Tool) || AskAlwaysTool(a.Tool) {
			a.HumanRequired = true
		}
		var decided sql.NullInt64
		if a.DecidedAt != nil {
			decided = sql.NullInt64{Int64: a.DecidedAt.UnixMilli(), Valid: true}
		}
		if _, err := tx.Exec(`INSERT INTO approvals (`+cols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			a.ID, a.SessionID, a.Tool, a.Risk, a.Description, a.Command, a.Preview, a.Workspace, a.ActionHash,
			string(a.Status), a.CreatedAt.UnixMilli(), a.ExpiresAt.UnixMilli(), decided, a.DecidedBy, a.DecidedVia, a.Reason, a.Node, a.ConsumedBy, a.HumanRequired, a.RecordDescription,
			encodeConsequences(a.Consequences, a.ReviewRequired, a.OnNode)); err != nil {
			return err
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	// A snapshot from an earlier version can hold settled card text.
	if _, err := tx.Exec(withholdSettled); err != nil {
		return err
	}
	return tx.Commit()
}
