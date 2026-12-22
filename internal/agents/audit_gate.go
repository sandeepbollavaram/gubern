package agents

import (
	"context"
	"errors"
	"fmt"
)

// Risk-based audit failure (decision D19, R3 G-16). A consequential action,
// meaning any tool whose ToolSpec has a side effect, runs only after a record
// that it is about to run has been durably written to the audit log
// (audit.Log.Append fsyncs before it returns). If that record can't be
// written, the action is refused: it never runs unrecorded. Read-only tools
// keep the best-effort audit they always had.
//
// There is no emergency override yet: its limits (who may start one, for how
// long) are an open owner decision (doc 34 Q-3), and the safe default is to
// stay closed. A deployment without an audit log at all (AuditLogger nil:
// tests and embedded uses) has nothing to fail and is not gated.

// ErrAuditUnavailable: a consequential action was refused because its audit
// record couldn't be written.
var ErrAuditUnavailable = errors.New("agents: refused because the audit log can't be written; this action would go unrecorded (decision D19)")

// auditIntent durably records that a side-effecting tool is about to run in
// session, or returns ErrAuditUnavailable.
func auditIntent(ctx context.Context, a AuditLogger, session, tool string, params map[string]any) error {
	if a == nil {
		return nil
	}
	detail := map[string]any{"session": session, "params": truncateForAudit(describeParams(params))}
	if err := a.Append(ctx, "agent", "agent.action.intent", tool, detail); err != nil {
		return fmt.Errorf("%w: %v", ErrAuditUnavailable, err)
	}
	return nil
}
