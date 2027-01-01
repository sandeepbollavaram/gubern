package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/approvals"
)

// ApprovalBroker is the persistent approval service (internal/approvals) as
// the coordinator uses it. With a broker every approval-gated action is a
// stored approval decided once through DecideApproval, whichever channel the
// decision comes from (milestone B, docs/design/approval-service.md).
type ApprovalBroker interface {
	Create(ctx context.Context, req approvals.CreateRequest) (approvals.Approval, error)
	Wait(ctx context.Context, id string) (approvals.Approval, error)
	Decide(ctx context.Context, id string, d approvals.Decision) (approvals.Approval, error)
	Get(id string) (approvals.Approval, error)
	List(f approvals.Filter) ([]approvals.Approval, error)
	Cancel(id, reason string)
}

// ApprovalConsumer is implemented by the approval service: an approved
// approval is acted on once (Track P.3/P.5). Consume claims it for the run
// that waited; Reuse lets a run resumed on another node, after its first
// node died, act on a decision made for the identical action.
type ApprovalConsumer interface {
	Consume(ctx context.Context, id, run string) (approvals.Approval, error)
	Reuse(ctx context.Context, session, actionHash, run string) (approvals.Approval, error)
}

// SetApprovals wires the persistent approval service. Call before serving.
func (c *Coordinator) SetApprovals(b ApprovalBroker) {
	c.mu.Lock()
	c.cfg.Approvals = b
	c.mu.Unlock()
}

func (c *Coordinator) broker() ApprovalBroker {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cfg.Approvals
}

// Errors from DecideApproval besides the approvals package's own.
var (
	ErrNoPendingApproval = errors.New("agents: no pending approval for this session")
	ErrNoApprovalService = errors.New("agents: approval service not configured")
	ErrWrongSession      = errors.New("agents: approval belongs to another session")
	// ErrApprovalUnbound: an approve named neither the approval nor its
	// action hash, so it would approve whatever happens to be pending in
	// the session, possibly an action the person never saw (R3, mission
	// §2.5). Rejecting that way is still allowed: it can't cause an effect.
	ErrApprovalUnbound = errors.New("agents: an approval must name the approval it decides (approval id or action hash)")
)

// DecideRequest is one decision from any channel.
type DecideRequest struct {
	// ApprovalID names the approval. When empty, the session's current
	// pending approval is used (the legacy "/approve" form).
	ApprovalID string
	SessionID  string
	Approve    bool
	// ActionHash, when set, must equal the approval's hash.
	ActionHash string
	Decider    approvals.Decider
	Reason     string
}

// copyParams deep-copies params through JSON so later changes to the live
// map can't alter the approved action.
func copyParams(params map[string]any) map[string]any {
	if params == nil {
		return map[string]any{}
	}
	b, err := json.Marshal(params)
	if err != nil {
		out := make(map[string]any, len(params))
		for k, v := range params {
			out[k] = v
		}
		return out
	}
	var out map[string]any
	if json.Unmarshal(b, &out) != nil {
		return params
	}
	return out
}

// approvalAction is the canonical action an approval request authorizes.
func approvalAction(tool string, params map[string]any, req ApprovalRequest) approvals.Action {
	cmd := req.Command
	if cmd != "" && len(req.Args) > 0 {
		for _, a := range req.Args {
			cmd += " " + a
		}
	}
	// Local terminal tools carry the command as a parameter: show it as the
	// approval's command too, so every client (and an automated eval
	// approver) sees exactly what will run.
	if c, ok := params["command"].(string); ok && cmd == "" {
		cmd = visibleText(c) // hidden characters shown as escapes (doc 38 §13.18 R11-7)
	}
	if tool == "" {
		tool = req.Tool
	}
	if tool == "" && req.Command != "" {
		tool = "run_command"
	}
	return approvals.Action{
		Tool: tool, Params: copyParams(params), Command: cmd,
		Description: req.Description, Preview: req.Preview,
	}
}

// pendingFromApproval is what clients see for a stored approval.
func pendingFromApproval(a approvals.Approval) agentevents.Pending {
	return agentevents.Pending{
		SessionID: a.SessionID, ActionID: a.ID, ActionHash: a.ActionHash, Tool: a.Tool, Risk: a.Risk,
		Description: a.Description, Command: a.Command,
		Preview:   agentevents.Truncate(a.Preview, agentevents.MaxOutput),
		Workspace: a.Workspace, CreatedAt: a.CreatedAt, ExpiresAt: a.ExpiresAt,
		HumanRequired: a.HumanRequired, RecordDescription: a.RecordDescription,
	}
}

// openApproval stores a pending approval for req and registers it for the
// session. tool is set for actions that the decision itself executes (the
// async path); nil when a run waits for the decision.
func (c *Coordinator) openApproval(ctx context.Context, b ApprovalBroker, session, name string, tool Tool, params map[string]any, req ApprovalRequest) (*pendingApproval, approvals.Approval, error) {
	// Every card a person decides on: shown whole, or refused (doc 38
	// §13.18).
	req = visibleCard(req)
	if cardTooLarge(req) {
		return nil, approvals.Approval{}, ErrCardTooLarge
	}
	action := approvalAction(name, params, req)
	// Held until the action is registered below; DecideApproval waits for it
	// (see openMu). Create's change hooks must not decide synchronously.
	c.openMu.Lock()
	defer c.openMu.Unlock()
	a, err := b.Create(ctx, approvals.CreateRequest{
		SessionID: session, Action: action, Risk: req.Risk(), Workspace: c.cfg.WorkingDir,
		HumanRequired: req.HumanRequired,
		// The card can show typed values or page content: once settled,
		// the store keeps the request's audit description instead.
		RecordDescription: req.AuditDescription,
	})
	if err != nil {
		return nil, approvals.Approval{}, err
	}
	pa := &pendingApproval{
		toolName: action.Tool, tool: tool, params: params, result: make(chan bool, 1),
		description: req.Description, actionID: a.ID, actionHash: a.ActionHash, approvalReq: req,
		created: a.CreatedAt, info: pendingFromApproval(a),
	}
	c.mu.Lock()
	if old := c.pending[session]; old != nil && old.actionHash != "" {
		// A session has one open action at a time; the older one can no
		// longer be decided.
		defer b.Cancel(old.actionID, "superseded by a newer action in the session")
	}
	c.pending[session] = pa
	c.mu.Unlock()
	return pa, a, nil
}

// requestApprovalBrokered is ExecuteLocalTool's approval step with the
// approval service: the action is stored and announced, and the call returns
// at once; the decision (from any channel) executes it via DecideApproval.
func (c *Coordinator) requestApprovalBrokered(ctx context.Context, b ApprovalBroker, session, name string, tool Tool, params map[string]any, req ApprovalRequest, emit func(string), stepEnd func(status, output string)) (any, error) {
	pa, a, err := c.openApproval(ctx, b, session, name, tool, params, req)
	if err != nil {
		emit("⚠ approval service unavailable; action not run")
		stepEnd("failed", "approval service unavailable")
		return nil, fmt.Errorf("agents: approval service unavailable: %w", err)
	}
	stepEnd("waiting", "")
	info := pa.info
	agentevents.Emit(ctx, agentevents.Event{Type: agentevents.ApprovalRequired, SessionID: session, Tool: name, Approval: &info})
	emitCard(ctx, emit, req, a.ID)
	return nil, nil
}

// loopApproverBrokered is the loop's approval function with the approval
// service: the run waits for the stored approval's final status.
func (c *Coordinator) loopApproverBrokered(b ApprovalBroker, sessionID string, emit func(string)) ApprovalFunc {
	return func(ctx context.Context, req ApprovalRequest) bool {
		consumer, _ := b.(ApprovalConsumer)
		run := agentevents.RunIDFrom(ctx)
		// A resumed run first looks for a decision already made for exactly
		// this action (its previous node may have died while waiting).
		if consumer != nil && run != "" && agentevents.ResumeFrom(ctx) != "" {
			hash := approvals.HashAction(approvalAction(req.Tool, req.Params, req))
			if prev, err := consumer.Reuse(ctx, sessionID, hash, run); err == nil {
				emit("✓ Using the approval decided while this run was moving between nodes")
				agentevents.Emit(ctx, agentevents.Event{
					Type: agentevents.ApprovalDecided, SessionID: sessionID, Tool: req.Tool, Status: string(prev.Status),
					DecidedVia: prev.DecidedVia, DecidedBy: prev.DecidedBy,
				})
				return true
			}
		}
		pa, a, err := c.openApproval(ctx, b, sessionID, req.Tool, nil, req.Params, req)
		if err != nil {
			emit("⚠ approval service unavailable; action not run")
			return false
		}
		info := pa.info
		agentevents.Emit(ctx, agentevents.Event{Type: agentevents.ApprovalRequired, SessionID: sessionID, Tool: req.Tool, Approval: &info})
		emitCard(ctx, emit, req, a.ID)
		final, err := b.Wait(ctx, a.ID)
		c.mu.Lock()
		if c.pending[sessionID] == pa {
			delete(c.pending, sessionID)
		}
		c.mu.Unlock()
		approved := err == nil && final.Status == approvals.Approved
		// The loop runs req as given: confirm it is still the approved action.
		if approved && approvals.HashAction(approvalAction(req.Tool, req.Params, req)) != final.ActionHash {
			slog.Default().Error("approved action changed before it ran; refusing", "approval", a.ID)
			approved = false
		}
		// Claim the decision for this run, so it is acted on once: if this run
		// was already resumed elsewhere and that run used it, don't run again.
		// Every run claims it, one without an event-log run id too (child
		// runs, the classic stream, channels): an approval acted on and left
		// unclaimed could be reused by a resumed run (doc 38 §13.24 R17-1).
		if approved && consumer != nil {
			claim := run
			if claim == "" {
				claim = "loop:" + a.ID
			}
			if _, cerr := consumer.Consume(ctx, a.ID, claim); cerr != nil {
				slog.Default().Warn("approval already used by another run; not running it again", "approval", a.ID, "err", cerr)
				emit("✗ This approval was already used by the resumed copy of this run; not running it twice")
				approved = false
			}
		}
		status := string(final.Status)
		if status == "" {
			status = "cancelled"
		}
		agentevents.Emit(ctx, agentevents.Event{
			Type: agentevents.ApprovalDecided, SessionID: sessionID, Tool: req.Tool, Status: status,
			DecidedVia: final.DecidedVia, DecidedBy: final.DecidedBy, Approval: &info,
		})
		if !approved && final.Status == approvals.Expired {
			emit("✗ Approval expired; the action was not run")
		}
		return approved
	}
}

// DecideApproval applies one decision from any channel (API and dashboard,
// TUI, Telegram, WhatsApp, Slack, ...). The approval service decides
// atomically and authorizes the decider; when this call wins and the action
// was parked for its decision, the action runs here, after its hash is
// checked again. It returns a transcript for the decider.
func (c *Coordinator) DecideApproval(ctx context.Context, r DecideRequest) (string, approvals.Approval, error) {
	// The transcript carries the approved action's output (a command's
	// stdout) to the API, the TUI and channels: made safe like any stream
	// line (doc 38 §13.24 R17-2).
	tr, a, err := c.decideApproval(ctx, r)
	return streamSafe(tr), a, err
}

func (c *Coordinator) decideApproval(ctx context.Context, r DecideRequest) (string, approvals.Approval, error) {
	b := c.broker()
	if b == nil {
		return "", approvals.Approval{}, ErrNoApprovalService
	}
	// Emergency stop (G-17): nothing is approved while it is on, from any
	// channel, auto-approve included. Rejecting is always allowed.
	if r.Approve && c.Halted() {
		return "", approvals.Approval{}, ErrHalted
	}
	id := r.ApprovalID
	if id == "" && r.Approve && r.ActionHash == "" {
		return "", approvals.Approval{}, ErrApprovalUnbound
	}
	if id == "" {
		c.mu.Lock()
		pa := c.pending[r.SessionID]
		c.mu.Unlock()
		if pa == nil || pa.actionHash == "" {
			return "", approvals.Approval{}, ErrNoPendingApproval
		}
		id = pa.actionID
	} else if r.SessionID != "" {
		cur, err := b.Get(id)
		if err != nil {
			return "", cur, err
		}
		if cur.SessionID != r.SessionID {
			return "", approvals.Approval{}, ErrWrongSession
		}
	}
	a, err := b.Decide(ctx, id, approvals.Decision{
		Approve: r.Approve, ActionHash: r.ActionHash, Decider: r.Decider, Reason: r.Reason,
	})
	if err != nil {
		return "", a, err
	}
	approved := a.Status == approvals.Approved

	// An approval being opened right now is registered before this reads it.
	c.openMu.Lock()
	c.openMu.Unlock() //nolint:staticcheck // a barrier, not a critical section
	c.mu.Lock()
	pa := c.pending[a.SessionID]
	if pa != nil && pa.actionID == a.ID && pa.tool != nil {
		delete(c.pending, a.SessionID)
	} else {
		pa = nil // a run is waiting on the approval, or nothing is parked
	}
	c.mu.Unlock()

	if pa == nil {
		if approved {
			return "✓ Action approved", a, nil
		}
		return "✗ Action rejected", a, nil
	}
	if !approved {
		return "✗ Action rejected by user", a, nil
	}
	if approvals.HashAction(approvalAction(pa.toolName, pa.params, pa.approvalReq)) != a.ActionHash {
		slog.Default().Error("parked action changed after approval; refusing", "approval", a.ID)
		return "⚠ The action changed after it was approved; it was not run", a, nil
	}
	// Single use (doc 38 §13.23 R16-2): the parked action claims its
	// approval before it runs, so no resumed run can Reuse it afterwards.
	if consumer, ok := b.(ApprovalConsumer); ok {
		if _, cerr := consumer.Consume(ctx, a.ID, "parked:"+a.ID); cerr != nil {
			slog.Default().Warn("parked action not run: its approval was already used", "approval", a.ID, "err", cerr)
			return "⚠ This approval was already used; the action was not run again", a, nil
		}
	}
	ectx, cancel := context.WithTimeout(context.WithoutCancel(ctx), handleMessageTimeout)
	defer cancel()
	result, xerr := executeApprovedLocal(ectx, pa.tool, pa.params)
	c.auditExecuted(ectx, a.SessionID, pa.toolName, xerr)
	if xerr != nil {
		return "⚠ " + xerr.Error(), a, nil
	}
	return toolDoneLine(pa.toolName, result), a, nil
}

// pendingApprovalsBrokered lists open approvals from the store, oldest first.
func pendingApprovalsBrokered(b ApprovalBroker) []agentevents.Pending {
	list, err := b.List(approvals.Filter{Status: approvals.Pending, Limit: 500})
	if err != nil {
		slog.Default().Warn("listing approvals failed", "err", err)
		return []agentevents.Pending{}
	}
	out := make([]agentevents.Pending, 0, len(list))
	now := time.Now()
	for _, a := range list {
		if now.Before(a.ExpiresAt) {
			out = append(out, pendingFromApproval(a))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

// runToolBrokered asks the approval service for a sandboxed tool action and
// waits for the decision.
func (c *Coordinator) runToolBrokered(ctx context.Context, b ApprovalBroker, req ApprovalRequest) bool {
	a, err := b.Create(ctx, approvals.CreateRequest{
		// Its own session per request (doc 38 §13.25 R18-3): one request
		// never supersedes or shares another's approval.
		SessionID: "sandbox:" + newRunID(), Action: approvalAction(req.Tool, req.Params, req), Risk: req.Risk(), Workspace: c.cfg.WorkingDir,
		HumanRequired: req.HumanRequired,
	})
	if err != nil {
		return false
	}
	final, err := b.Wait(ctx, a.ID)
	if err != nil || final.Status != approvals.Approved {
		return false
	}
	// Claimed before it runs, so it is acted on once (doc 38 §13.25 R18-3).
	if consumer, ok := b.(ApprovalConsumer); ok {
		if _, cerr := consumer.Consume(ctx, a.ID, "runtool:"+a.ID); cerr != nil {
			return false
		}
	}
	return true
}
