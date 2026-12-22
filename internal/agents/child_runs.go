package agents

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/sandeepbollavaram/vortex/internal/a2a"
	"github.com/sandeepbollavaram/vortex/internal/agentevents"
)

// Child runs (R3 G-2) and live delegation limits (G-3).
//
// An orchestration's tasks run as child agent-loop runs instead of calling
// the specialist handlers directly: each child is its own run (its own id,
// checkpoints, approvals and audit entries) in the parent's session and mode,
// offered the same typed tools behind the same decision point. Every event a
// child emits carries its id and its parent's (agentevents.ChildRun), so the
// parent's stream holds the whole tree.
//
// Limits, checked before a child starts:
//   - depth and fan-out: a2a.ValidateDelegation (default depth 3, fan-out per
//     parent from a2a.DefaultMaxChildFanOut);
//   - tokens: every child of one top-level run draws from one budget
//     (MaxChildTreeTokens), so budgets add up across the tree.

// MaxChildTreeTokens bounds the tokens all child runs of one top-level run
// may use together.
const MaxChildTreeTokens = 1_000_000

// Child-run errors.
var (
	ErrChildRunsUnavailable = errors.New("agents: child runs need local tools and an AI provider")
	ErrChildTreeBudget      = errors.New("agents: the run tree's token budget is spent")
	ErrChildRunMode         = errors.New("agents: this chat's mode doesn't allow child runs")
)

// RunTreeRecorder keeps the run tree durably (the event log, in cmd): each
// child run's record under its parent, and its final status.
type RunTreeRecorder interface {
	StartChild(id, parentID, title string) error
	FinishChild(id, status string) error
}

// SetRunTree wires the durable run tree. Without it child runs still run
// and stream; only their records are missing.
func (c *Coordinator) SetRunTree(r RunTreeRecorder) {
	c.mu.Lock()
	c.runTree = r
	c.mu.Unlock()
}

func (c *Coordinator) runTreeRecorder() RunTreeRecorder {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.runTree
}

// childTree is shared by every child run of one top-level run.
type childTree struct {
	mu       sync.Mutex
	session  string
	rootID   string
	children map[string]int // parent run id → children it has started
	tokens   int
	// taint is shared by the whole tree (G-18): once any run in it reads
	// external content, every run in it escalates its consequential actions.
	taint *taintMark
}

type childTreeKey struct{}

// withChildTree starts the child-run tree for a top-level run in session
// (kept when ctx already has one).
func withChildTree(ctx context.Context, session, rootID string) context.Context {
	if _, ok := ctx.Value(childTreeKey{}).(*childTree); ok {
		return ctx
	}
	if rootID == "" {
		rootID = newRunID()
	}
	return context.WithValue(ctx, childTreeKey{}, &childTree{session: session, rootID: rootID, children: map[string]int{},
		taint: &taintMark{parent: taintMarkFrom(ctx)}})
}

func treeFrom(ctx context.Context) *childTree {
	t, _ := ctx.Value(childTreeKey{}).(*childTree)
	return t
}

// addChildTokens charges a finished child run's tokens to its tree.
func addChildTokens(ctx context.Context, tokens int) {
	if _, ok := agentevents.ChildRunFrom(ctx); !ok {
		return
	}
	if t := treeFrom(ctx); t != nil && tokens > 0 {
		t.mu.Lock()
		t.tokens += tokens
		t.mu.Unlock()
	}
}

// capabilityFor maps an orchestration agent type to the capability a child
// is granted for the delegation check.
func capabilityFor(agentType string) string {
	if t := strings.TrimSpace(agentType); t != "" {
		return t
	}
	return "general"
}

// RunChild runs one task as a child agent-loop run of the run in ctx and
// returns its answer. The child inherits the parent's session and mode (an
// Assist parent's child is read-only; Ask runs no children), and is refused
// when it would exceed the delegation depth, the parent's fan-out or the
// tree's token budget.
func (c *Coordinator) RunChild(ctx context.Context, agentType, task string) (string, error) {
	if c.cfg.LocalTools == nil || c.cfg.AIGateway == nil {
		return "", ErrChildRunsUnavailable
	}
	task = strings.TrimSpace(task)
	if task == "" {
		return "", fmt.Errorf("agents: a child run needs a task")
	}
	mode := agentevents.ModeFrom(ctx)
	if mode == agentevents.ModeAsk {
		return "", ErrChildRunMode
	}
	// The autonomy level (Q-4): L0 starts no work on its own; an envelope
	// bounds the tree's depth, fan-out and tokens (narrower than the
	// defaults, never wider).
	level := agentevents.EffectiveLevel(ctx)
	if level == agentevents.LevelL0 {
		return "", fmt.Errorf("%w: %v", ErrChildRunMode, ErrManualLevel)
	}
	var grant *agentevents.Grant
	if grantLevel(ctx) {
		g, gerr := liveGrant(ctx)
		if gerr != nil {
			return "", gerr
		}
		grant = g
	}
	tree := treeFrom(ctx)
	if tree == nil {
		// Each orchestration started outside a chat gets its own session,
		// so one never supersedes, reads or decides another's approvals
		// (doc 38 §13.25 R18-2).
		ctx = withChildTree(ctx, "orchestration:"+newRunID(), "")
		tree = treeFrom(ctx)
	}
	parent, depth := tree.rootID, 1
	if cr, ok := agentevents.ChildRunFrom(ctx); ok {
		parent, depth = cr.ID, cr.Depth+1
	}

	tree.mu.Lock()
	err := a2a.ValidateDelegation(a2a.DelegationRequest{
		ParentTaskID: parent, ChildObjective: task,
		AllowedCapabilities: []string{capabilityFor(agentType)},
		Depth:               depth - 1, // the parent's depth: a direct child of the top-level run is allowed at 0
		SiblingCount:        tree.children[parent],
	})
	treeBudget := MaxChildTreeTokens
	if grant != nil {
		if grant.TokenBudget < treeBudget {
			treeBudget = grant.TokenBudget
		}
		switch {
		case err == nil && depth > grant.MaxDepth:
			err = fmt.Errorf("%w: depth %d is beyond the authorized %d", ErrGrantScope, depth, grant.MaxDepth)
		case err == nil && tree.children[parent] >= grant.MaxFanout:
			err = fmt.Errorf("%w: more than the authorized %d children", ErrGrantScope, grant.MaxFanout)
		}
	}
	if err == nil && tree.tokens >= treeBudget {
		err = fmt.Errorf("%w (%d of %d used)", ErrChildTreeBudget, tree.tokens, treeBudget)
	}
	if err == nil {
		tree.children[parent]++
	}
	tree.mu.Unlock()
	if err != nil {
		c.auditAction(ctx, "agent.child_run.refused", tree.session, "agent", map[string]any{
			"parent": parent, "depth": depth, "agent_type": agentType, "reason": err.Error(),
		})
		return "", err
	}

	child := agentevents.ChildRun{ID: newRunID(), ParentID: parent, Depth: depth}
	cctx := agentevents.WithChildRun(ctx, child)
	// A child never inherits its parent's event-log run or resume request:
	// it would checkpoint over the parent's run.
	cctx = agentevents.WithRunID(cctx, "")
	cctx = agentevents.WithResume(cctx, "")
	// Taint (G-18): the child's run hangs under the run that started it
	// when that run is inside the tree, otherwise under the tree's shared
	// mark (whose parent is the top-level run). Restrictions flow down,
	// and a child's taint flows up to its parent and siblings.
	if p := taintMarkFrom(ctx); p == nil || p == tree.taint.parent {
		cctx = withTaintMark(cctx, tree.taint)
	}
	agentevents.Emit(cctx, agentevents.Event{Type: agentevents.RunStatus, SessionID: tree.session, Status: "child_started",
		Label: capabilityFor(agentType), Text: truncatePreview(task, 200)})

	childTask := fmt.Sprintf("You are handling one task of a larger plan (role: %s). Use the tools that fit; "+
		"report what you did and what you found.\n\nTask: %s", capabilityFor(agentType), task)
	if mode == agentevents.ModeAssist || level == agentevents.LevelL1 {
		childTask = "--read-only " + childTask
	}
	rec := c.runTreeRecorder()
	if rec != nil {
		if rerr := rec.StartChild(child.ID, parent, capabilityFor(agentType)+": "+task); rerr != nil {
			// The parent isn't a recorded run (a direct call): the child
			// still runs; it just has no record of its own.
			slog.Debug("child run not recorded", "child", child.ID, "parent", parent, "err", rerr)
			rec = nil
		}
	}
	reply, err := c.handleAgentLoop(cctx, tree.session, childTask, nil)
	status := "done"
	switch {
	case cctx.Err() != nil || c.Halted():
		status = "cancelled"
	case err != nil:
		status = "failed"
	}
	if rec != nil {
		if ferr := rec.FinishChild(child.ID, status); ferr != nil {
			slog.Warn("recording the child run's end failed", "child", child.ID, "err", ferr)
		}
	}
	agentevents.Emit(cctx, agentevents.Event{Type: agentevents.RunStatus, SessionID: tree.session, Status: "child_finished",
		Label: capabilityFor(agentType), Text: status})
	return reply, err
}
